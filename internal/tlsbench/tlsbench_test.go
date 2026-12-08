package tlsbench

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"testing"
	"time"
)

// A fresh CA signs a leaf valid only for the loopback IP used by this test.
func fixture(t *testing.T, group tls.CurveID) (string, *x509.CertPool) {
	t.Helper()
	now := time.Now()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.CreateCertificate(rand.Reader, leaf, ca, &leafKey.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{group}, Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: leafKey}}}
	listener, err := tls.Listen("tcp4", "127.0.0.1:0", cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			c, e := listener.Accept()
			if e != nil {
				return
			}
			go func() { defer c.Close(); c.SetDeadline(time.Now().Add(5 * time.Second)); c.Write([]byte{1}) }()
		}
	}()
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	return listener.Addr().String(), roots
}

func TestPhysicalHandshakes(t *testing.T) {
	for _, g := range []tls.CurveID{tls.X25519, tls.X25519MLKEM768} {
		t.Run(g.String(), func(t *testing.T) {
			addr, roots := fixture(t, g)
			cfg := &tls.Config{RootCAs: roots, ClientSessionCache: tls.NewLRUClientSessionCache(1)}
			rec, err := (Options{Groups: g.String()}).Configure(cfg)
			if err != nil {
				t.Fatal(err)
			}
			d := &net.Dialer{Timeout: 3 * time.Second}
			ctx := context.Background()
			for i := 0; i < 2; i++ {
				c, err := rec.Dial(ctx, "tcp", addr, d, cfg)
				if err != nil {
					t.Fatal(err)
				}
				var buf [1]byte
				_, err = io.ReadFull(c, buf[:])
				c.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			s := rec.Snapshot()
			if s.Full != 1 || s.Resumed != 1 || s.Failed != 0 || s.First.Group != g.String() || s.First.Protocol != "TLS 1.3" || s.First.CertificateAlgorithm != "ECDSA" || s.Percentiles["p50"] == nil || s.Percentiles["p99"] != nil || s.Max == nil {
				t.Fatalf("%+v %+v", s, s.First)
			}
			other := tls.X25519
			if g == tls.X25519 {
				other = tls.X25519MLKEM768
			}
			badCfg := &tls.Config{RootCAs: roots}
			bad, _ := (Options{Groups: other.String()}).Configure(badCfg)
			if c, err := bad.Dial(ctx, "tcp", addr, d, badCfg); err == nil {
				c.Close()
				t.Fatal("mismatched groups connected")
			}
			if s := bad.Snapshot(); s.Failed != 1 || s.Observations != 0 || s.TCPFailures != 0 || s.First != nil || s.Max != nil {
				t.Fatalf("%+v", s)
			}
			untrusted := &tls.Config{RootCAs: x509.NewCertPool()}
			bad, _ = (Options{Groups: g.String()}).Configure(untrusted)
			if c, err := bad.Dial(ctx, "tcp", addr, d, untrusted); err == nil {
				c.Close()
				t.Fatal("untrusted CA accepted")
			}
			expected := "TLS_CHACHA20_POLY1305_SHA256"
			if expected == s.First.Suite {
				expected = "TLS_AES_256_GCM_SHA384"
			}
			mismatchCfg := &tls.Config{RootCAs: roots}
			wrong, _ := (Options{Groups: g.String(), ExpectedSuite: expected}).Configure(mismatchCfg)
			if c, err := wrong.Dial(ctx, "tcp", addr, d, mismatchCfg); err == nil {
				c.Close()
				t.Fatal("unexpected suite accepted")
			}
			if s := wrong.Snapshot(); s.SuiteMismatches != 1 || s.Full != 1 || s.Failed != 0 {
				t.Fatalf("%+v", s)
			}
		})
	}
}

func TestPercentileResolutionAndRing(t *testing.T) {
	r, err := (Options{Percentiles: "0,99.9,99.999,100"}).Configure(&tls.Config{})
	if err != nil {
		t.Fatal(err)
	}
	start := r.start
	for i := 0; i < 999; i++ {
		r.record(start, time.Microsecond, tls.ConnectionState{}, nil)
	}
	if r.Snapshot().Percentiles["p99.9"] != nil {
		t.Fatal("resolved with 999 samples")
	}
	r.record(start.Add(60*time.Second), 12345*time.Microsecond, tls.ConnectionState{}, nil)
	r.record(start, time.Microsecond, tls.ConnectionState{}, fmt.Errorf("delayed failure"))
	r.record(start.Add(60*time.Second), 0, tls.ConnectionState{}, errors.New("mismatch"))
	s := r.Snapshot()
	if s.Observations != 1000 || s.Failed != 2 || *s.Max != 12345 || s.Percentiles["p99.9"] == nil || s.Percentiles["p99.999"] != nil || s.Omitted != 1000 || len(s.Seconds) != 1 || s.Seconds[0].Failed != 1 {
		t.Fatalf("%+v", s)
	}
}
func TestInvalidOptions(t *testing.T) {
	for _, o := range []Options{{Groups: "nope"}, {Groups: "X25519,"}, {Groups: "X25519,X25519"}, {Version: "any"}, {Version: "1.2", Groups: "X25519"}, {ExpectedSuite: "AES"}, {Percentiles: "NaN"}, {Percentiles: "100.1"}, {Percentiles: "1,1"}} {
		if _, err := o.Configure(&tls.Config{}); err == nil {
			t.Errorf("accepted %+v", o)
		}
	}
}

func TestTCPFailureIsSeparate(t *testing.T) {
	cfg := &tls.Config{}
	r, err := (Options{}).Configure(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c, err := r.Dial(ctx, "tcp", "127.0.0.1:0", nil, cfg)
	if err == nil {
		c.Close()
		t.Fatal("canceled dial connected")
	}
	s := r.Snapshot()
	if s.TCPFailures != 1 || s.Failed != 0 || s.Observations != 0 || len(s.Seconds) != 0 {
		t.Fatalf("%+v", s)
	}
}
