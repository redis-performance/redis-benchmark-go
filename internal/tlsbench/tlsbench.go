// Package tlsbench instruments the TLS transport at physical connection setup.
package tlsbench

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	hdr "github.com/HdrHistogram/hdrhistogram-go"
)

// Options select explicit benchmark settings; empty fields retain transport defaults.
type Options struct{ Groups, Version, ExpectedSuite, Percentiles string }

func LoadClientConfig(ca, cert, key string) (*tls.Config, error) {
	cfg := &tls.Config{}
	if ca != "" {
		b, err := os.ReadFile(ca)
		if err != nil {
			return nil, err
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(b) {
			return nil, fmt.Errorf("no certificates in %s", ca)
		}
		cfg.RootCAs = pool
	}
	if (cert == "") != (key == "") {
		return nil, errors.New("client certificate and private key must be supplied together")
	}
	if cert != "" {
		c, err := tls.LoadX509KeyPair(cert, key)
		if err != nil {
			return nil, err
		}
		cfg.Certificates = []tls.Certificate{c}
	}
	return cfg, nil
}

type Recorder struct {
	verifyPeer      bool
	sessionCache    bool
	mu              sync.Mutex
	opts            Options
	tails           []float64
	suite           uint16
	start           time.Time
	totals          outcomes
	seconds         [60]*bucket
	last            int64
	tcpFailures     int64
	suiteMismatches int64
	first           *Negotiated
}

type Negotiated struct {
	Protocol             string `json:"protocol"`
	Group                string `json:"group"`
	Suite                string `json:"cipher_suite"`
	CertificateAlgorithm string `json:"peer_certificate_key_algorithm"`
}
type outcomes struct {
	full, resumed, failed int64
	histogram             *hdr.Histogram
	max                   int64
}
type bucket struct {
	second int64
	data   outcomes
}

func (o Options) Configure(base *tls.Config) (*Recorder, error) {
	if base == nil {
		return nil, errors.New("TLS configuration is required")
	}
	var groups []tls.CurveID
	if o.Groups != "" {
		for _, name := range strings.Split(strings.ReplaceAll(o.Groups, ":", ","), ",") {
			var id tls.CurveID
			switch name {
			case "X25519":
				id = tls.X25519
			case "X25519MLKEM768":
				id = tls.X25519MLKEM768
			default:
				return nil, fmt.Errorf("unsupported TLS group %q (supported: X25519, X25519MLKEM768)", name)
			}
			for _, g := range groups {
				if g == id {
					return nil, fmt.Errorf("duplicate TLS group %q", name)
				}
			}
			groups = append(groups, id)
		}
	}
	if o.Version == "" && (len(groups) > 0 || o.ExpectedSuite != "") {
		o.Version = "1.3"
	}
	var version uint16
	switch o.Version {
	case "":
	case "1.3", "TLSv1.3":
		version = tls.VersionTLS13
	case "1.2", "TLSv1.2":
		version = tls.VersionTLS12
	default:
		return nil, fmt.Errorf("unsupported exact TLS version %q", o.Version)
	}
	if (len(groups) > 0 || o.ExpectedSuite != "") && version != tls.VersionTLS13 {
		return nil, errors.New("explicit TLS groups and expected TLS 1.3 suites require TLS 1.3")
	}
	var suite uint16
	switch o.ExpectedSuite {
	case "":
	case "TLS_AES_128_GCM_SHA256":
		suite = tls.TLS_AES_128_GCM_SHA256
	case "TLS_AES_256_GCM_SHA384":
		suite = tls.TLS_AES_256_GCM_SHA384
	case "TLS_CHACHA20_POLY1305_SHA256":
		suite = tls.TLS_CHACHA20_POLY1305_SHA256
	default:
		return nil, fmt.Errorf("unsupported TLS 1.3 cipher suite %q", o.ExpectedSuite)
	}
	if o.Percentiles == "" {
		o.Percentiles = "50,99,99.9"
	}
	var tails []float64
	for _, str := range strings.Split(o.Percentiles, ",") {
		p, err := strconv.ParseFloat(str, 64)
		if err != nil || math.IsNaN(p) || p < 0 || p > 100 {
			return nil, fmt.Errorf("invalid TLS percentile %q", str)
		}
		for _, old := range tails {
			if old == p {
				return nil, fmt.Errorf("duplicate TLS percentile %q", str)
			}
		}
		tails = append(tails, p)
	}
	if version != 0 {
		base.MinVersion = version
		base.MaxVersion = version
	}
	if len(groups) > 0 {
		base.CurvePreferences = groups
	}
	return &Recorder{
		opts: o, tails: tails, suite: suite, start: time.Now(),
		verifyPeer: !base.InsecureSkipVerify, sessionCache: base.ClientSessionCache != nil && !base.SessionTicketsDisabled,
	}, nil
}

// Dial preserves the caller's TCP settings and measures only the TLS handshake.
func (r *Recorder) Dial(ctx context.Context, network, address string, d *net.Dialer, cfg *tls.Config) (net.Conn, error) {
	if d == nil {
		d = &net.Dialer{}
	}
	// Bound TCP and TLS together, as crypto/tls.Dialer does.
	if d.Timeout != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, d.Timeout)
		defer cancel()
	}
	if !d.Deadline.IsZero() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, d.Deadline)
		defer cancel()
	}
	raw, err := d.DialContext(ctx, network, address)
	if err != nil {
		r.mu.Lock()
		r.tcpFailures++
		r.mu.Unlock()
		return nil, err
	}
	return r.Handshake(ctx, raw, address, cfg)
}

// Handshake takes ownership of raw, including closing it on failure.
func (r *Recorder) Handshake(ctx context.Context, raw net.Conn, address string, cfg *tls.Config) (net.Conn, error) {
	if cfg.ServerName == "" {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			raw.Close()
			return nil, fmt.Errorf("TLS server name: %w", err)
		}
		cfg = cfg.Clone()
		cfg.ServerName = host
	}
	conn := tls.Client(raw, cfg)
	start := time.Now()
	err := conn.HandshakeContext(ctx)
	end := time.Now()
	state := conn.ConnectionState()
	r.record(end, end.Sub(start), state, err)
	if err == nil && r.suite != 0 && state.CipherSuite != r.suite {
		r.mu.Lock()
		r.suiteMismatches++
		r.mu.Unlock()
		raw.Close()
		return nil, fmt.Errorf("TLS suite validation: negotiated %s, expected %s", tls.CipherSuiteName(state.CipherSuite), r.opts.ExpectedSuite)
	}
	if err != nil {
		raw.Close()
		return nil, fmt.Errorf("TLS handshake: %w", err)
	}
	return conn, nil
}

func (r *Recorder) record(end time.Time, elapsed time.Duration, s tls.ConnectionState, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	second := int64(end.Sub(r.start) / time.Second)
	if second > r.last {
		r.last = second
	}
	r.totals.add(elapsed, s.DidResume, err, 3)
	if second >= r.last-int64(len(r.seconds))+1 {
		pos := second % int64(len(r.seconds))
		if r.seconds[pos] == nil || r.seconds[pos].second != second {
			r.seconds[pos] = &bucket{second: second}
		}
		r.seconds[pos].data.add(elapsed, s.DidResume, err, 2)
	}
	if err == nil && r.first == nil {
		group := "unavailable"
		if s.CurveID != 0 {
			group = s.CurveID.String()
		}
		alg := "unavailable"
		if len(s.PeerCertificates) > 0 {
			alg = s.PeerCertificates[0].PublicKeyAlgorithm.String()
		}
		r.first = &Negotiated{Protocol: tls.VersionName(s.Version), Group: group, Suite: tls.CipherSuiteName(s.CipherSuite), CertificateAlgorithm: alg}
	}
}

func (o *outcomes) add(elapsed time.Duration, resumed bool, err error, precision int) {
	if err != nil {
		o.failed++
		return
	}
	if resumed {
		o.resumed++
	} else {
		o.full++
	}
	us := elapsed.Microseconds()
	if us > o.max {
		o.max = us
	}
	if o.histogram == nil {
		o.histogram = hdr.New(1, math.MaxInt64/int64(time.Microsecond), precision)
	}
	// Every representable time.Duration fits the configured range, including zero.
	_ = o.histogram.RecordValue(us)
}

type Row struct {
	Full         int64             `json:"full"`
	Resumed      int64             `json:"resumed"`
	Failed       int64             `json:"failed"`
	Observations int64             `json:"observations"`
	Max          *int64            `json:"max_us"`
	Percentiles  map[string]*int64 `json:"percentiles_us"`
}
type Interval struct {
	Second int64 `json:"elapsed_second"`
	Row
}
type Report struct {
	VerifyPeer       bool        `json:"verify_certificate_and_hostname"`
	SessionCache     bool        `json:"session_cache_enabled"`
	GroupSource      string      `json:"group_verification_method"`
	RequestedGroups  string      `json:"requested_groups"`
	RequestedVersion string      `json:"requested_version"`
	ExpectedSuite    string      `json:"expected_suite"`
	Runtime          string      `json:"tls_runtime"`
	Architecture     string      `json:"architecture"`
	First            *Negotiated `json:"first_negotiated"`
	TCPFailures      int64       `json:"tcp_failures"`
	SuiteMismatches  int64       `json:"suite_mismatches"`
	Row
	Seconds []Interval `json:"seconds"`
	Omitted int64      `json:"omitted_outcomes"`
}

func label(p float64) string { return "p" + strconv.FormatFloat(p, 'f', -1, 64) }
func row(o *outcomes, tails []float64) Row {
	n := o.full + o.resumed
	result := Row{Full: o.full, Resumed: o.resumed, Failed: o.failed, Observations: n, Percentiles: make(map[string]*int64)}
	if n > 0 {
		m := o.max
		result.Max = &m
	}
	for _, p := range tails {
		// Decimal percentiles such as 99.9 have an exact threshold (1,000).
		// Use decimal arithmetic here, outside the connection and command paths.
		pct, _ := new(big.Rat).SetString(strings.TrimPrefix(label(p), "p"))
		tail := new(big.Rat).Sub(big.NewRat(100, 1), pct)
		enough := p == 100 || tail.Mul(tail, new(big.Rat).SetInt64(n)).Cmp(big.NewRat(100, 1)) >= 0
		if n > 0 && enough {
			v := o.histogram.ValueAtQuantile(p)
			result.Percentiles[label(p)] = &v
		} else {
			result.Percentiles[label(p)] = nil
		}
	}
	return result
}
func (r *Recorder) Snapshot() Report {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := Report{
		RequestedGroups: r.opts.Groups, RequestedVersion: r.opts.Version, ExpectedSuite: r.opts.ExpectedSuite,
		Runtime: "Go crypto/tls " + runtime.Version(), Architecture: runtime.GOOS + "/" + runtime.GOARCH,
		VerifyPeer: r.verifyPeer, SessionCache: r.sessionCache, GroupSource: "tls.ConnectionState.CurveID",
		TCPFailures: r.tcpFailures, SuiteMismatches: r.suiteMismatches,
		Row: row(&r.totals, r.tails), Seconds: []Interval{},
	}
	if r.first != nil {
		first := *r.first
		s.First = &first
	}
	s.Omitted = s.Observations + s.Failed
	for _, b := range r.seconds {
		if b != nil && b.second > r.last-int64(len(r.seconds)) {
			v := row(&b.data, r.tails)
			s.Seconds = append(s.Seconds, Interval{b.second, v})
			s.Omitted -= v.Observations + v.Failed
		}
	}
	sort.Slice(s.Seconds, func(i, j int) bool { return s.Seconds[i].Second < s.Seconds[j].Second })
	return s
}
func (r *Recorder) Print(w io.Writer) {
	s := r.Snapshot()
	fmt.Fprintf(w, "TLS runtime: %s (%s); requested groups: %q, version: %q, expected suite: %q\n", s.Runtime, s.Architecture, s.RequestedGroups, s.RequestedVersion, s.ExpectedSuite)
	fmt.Fprintf(w, "TLS verification: peer=%t; negotiated group source=%s; session cache enabled=%t\n", s.VerifyPeer, s.GroupSource, s.SessionCache)
	if s.First != nil {
		fmt.Fprintf(w, "First TLS connection: %s, %s, group %s, certificate %s\n", s.First.Protocol, s.First.Suite, s.First.Group, s.First.CertificateAlgorithm)
	}
	fmt.Fprintf(w, "TLS handshakes: %d full, %d resumed, %d failed; TCP failures: %d; suite mismatches: %d\n", s.Full, s.Resumed, s.Failed, s.TCPFailures, s.SuiteMismatches)
	printRow := func(v Row) {
		value := func(p *int64) string {
			if p == nil {
				return "N/A"
			}
			return strconv.FormatInt(*p, 10)
		}
		fmt.Fprintf(w, "n=%d", v.Observations)
		for _, p := range r.tails {
			l := label(p)
			fmt.Fprintf(w, " %s %s", l, value(v.Percentiles[l]))
		}
		fmt.Fprintf(w, " max %s\n", value(v.Max))
	}
	fmt.Fprint(w, "TLS handshake latency (us): ")
	printRow(s.Row)
	for _, b := range s.Seconds {
		fmt.Fprintf(w, "TLS handshake (us) [s=%d] failed=%d ", b.Second, b.Failed)
		printRow(b.Row)
	}
	if s.Omitted > 0 {
		fmt.Fprintf(w, "TLS interval outcomes before retained 60 seconds: %d\n", s.Omitted)
	}
}
