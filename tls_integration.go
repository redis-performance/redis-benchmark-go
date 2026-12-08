package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/filipecosta90/redis-benchmark-go/internal/tlsbench"
	"github.com/mediocregopher/radix/v4"
	"github.com/mediocregopher/radix/v4/resp/resp3"
	"github.com/redis/rueidis"
)

var benchmarkContext, stopBenchmark = context.WithCancel(context.Background())
var runReport *benchmarkReport

type benchmarkTLS struct {
	config   *tls.Config
	recorder *tlsbench.Recorder
	dialer   net.Dialer
}

func newBenchmarkTLS(ca, cert, key string, insecure bool, ciphers string, options tlsbench.Options) (*benchmarkTLS, error) {
	if strings.ContainsAny(options.Groups, ",:") {
		return nil, fmt.Errorf("--tls-groups requires exactly one group to prevent fallback")
	}
	config, err := tlsbench.LoadClientConfig(ca, cert, key)
	if err != nil {
		return nil, err
	}
	config.InsecureSkipVerify = insecure
	config.CipherSuites, err = parseCiphers(ciphers)
	if err != nil {
		return nil, err
	}
	recorder, err := options.Configure(config)
	if err != nil {
		return nil, err
	}
	return &benchmarkTLS{config: config, recorder: recorder}, nil
}

func (t *benchmarkTLS) dial(ctx context.Context, network, address string, d *net.Dialer, config *tls.Config) (net.Conn, error) {
	return t.recorder.Dial(ctx, network, address, d, config)
}

func (t *benchmarkTLS) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	return t.dial(ctx, network, address, &t.dialer, t.config)
}

func (t *benchmarkTLS) configureRueidis(options *rueidis.ClientOption) {
	options.TLSConfig = t.config
	// The pinned fork returns DialFn's connection directly, without TLS wrapping.
	options.DialFn = func(address string, d *net.Dialer, config *tls.Config) (net.Conn, error) {
		return t.dial(benchmarkContext, "tcp", address, d, config)
	}
}

type benchmarkReport struct {
	once            sync.Once
	recorder        *tlsbench.Recorder
	output          string
	workload        map[string]interface{}
	mu              sync.Mutex
	servers         map[string]interface{}
	redisErrors     atomic.Uint64
	transportErrors atomic.Uint64
}

func (r *benchmarkReport) finish(result *TestResult, terminalError string) {
	r.once.Do(func() {
		if result == nil {
			result = NewTestResult("Partial results at terminal error", 0, 0)
		}
		result.TLS = r.recorder.Snapshot()
		result.Workload = r.workload
		result.Error = terminalError
		result.RedisErrors = r.redisErrors.Load()
		result.CommandTransportErrors = r.transportErrors.Load()
		result.Environment = map[string]interface{}{
			"toolchain": runtime.Version(), "os": runtime.GOOS, "arch": runtime.GOARCH,
			"git_sha": toolGitSHA1(), "git_dirty": toolGitDirty(),
			"crypto_library": "Go crypto/tls", "session_policy": "client session cache disabled",
		}
		if info, ok := debug.ReadBuildInfo(); ok {
			result.Environment["dependencies"] = info.Deps
		}
		r.mu.Lock()
		result.Environment["servers"] = r.servers
		r.recorder.Print(os.Stdout)
		fmt.Printf("Redis command errors: %d; command transport errors: %d\n", result.RedisErrors, result.CommandTransportErrors)
		defer r.mu.Unlock()
		// Avoid re-entering the fatal reporting path if writing the report fails.
		if err := writeJSONResult(result, r.output); err != nil {
			log.Printf("Saving JSON results failed: %v", err)
			if terminalError == "" {
				os.Exit(1)
			}
		}
	})
}

func fatalf(format string, args ...interface{}) {
	message := fmt.Sprintf(format, args...)
	if runReport != nil {
		runReport.finish(nil, message)
	}
	log.Fatal(message)
}

func benchmarkDelay(delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-benchmarkContext.Done():
		return false
	}
}

func recordCommandError(err error) {
	if runReport == nil || err == nil {
		return
	}
	if isRedisError(err) {
		runReport.redisErrors.Add(1)
	} else {
		runReport.transportErrors.Add(1)
	}
}

func isRedisError(err error) bool {
	var simple resp3.SimpleError
	var blob resp3.BlobError
	_, redisError := rueidis.IsRedisErr(err)
	return redisError || errors.As(err, &simple) || errors.As(err, &blob)
}

func recordSetupError(err error) {
	if runReport != nil && isRedisError(err) {
		runReport.redisErrors.Add(1)
	}
}

func observeRadixServer(address string, client Client) {
	if runReport != nil {
		runReport.observeServer(address, func() (string, error) {
			var info string
			err := client.Do(benchmarkContext, radix.Cmd(&info, "INFO", "server"))
			return info, err
		})
	}
}

func (r *benchmarkReport) observeServer(address string, fetch func() (string, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.servers == nil {
		r.servers = make(map[string]interface{})
	}
	if _, ok := r.servers[address]; ok {
		return
	}
	info, err := fetch()
	if err != nil {
		r.servers[address] = map[string]string{"info_unavailable": err.Error()}
		return
	}
	fields := map[string]string{"crypto_library_provider": "unavailable via INFO server"}
	for _, line := range strings.Split(info, "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), ":")
		if ok {
			fields[key] = value
		}
	}
	r.servers[address] = fields
}
