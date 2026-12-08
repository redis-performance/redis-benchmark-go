package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/filipecosta90/redis-benchmark-go/internal/tlsbench"
	"github.com/mediocregopher/radix/v4"
	"github.com/redis/rueidis"
)

type tlsFixture struct {
	dir, ca, cert, key string
}

func newTLSFixture(t *testing.T, includeIP ...bool) tlsFixture {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "redis-benchmark-tls-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "per-run test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name, kind string, data []byte) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: data}), 0644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	f := tlsFixture{dir: dir, ca: write("ca.pem", "CERTIFICATE", caDER)}
	for i, name := range []string{"server", "client"} {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		cert := &x509.Certificate{SerialNumber: big.NewInt(int64(i + 2)),
			Subject: pkix.Name{CommonName: name}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter,
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
			DNSNames: []string{"localhost"}}
		if len(includeIP) > 0 && includeIP[0] {
			cert.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
		}
		der, err := x509.CreateCertificate(rand.Reader, cert, ca, &key.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		keyDER, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		certFile := write(name+".pem", "CERTIFICATE", der)
		keyFile := write(name+".key", "PRIVATE KEY", keyDER)
		if name == "client" {
			f.cert, f.key = certFile, keyFile
		}
	}
	return f
}

func dockerTLSAvailable(t *testing.T) string {
	t.Helper()
	image := os.Getenv("REDIS_TLS_IMAGE")
	if image == "" {
		image = "redis:8.6"
	}
	if out, err := exec.Command("docker", "info", "--format", "{{.ServerVersion}}").CombinedOutput(); err != nil {
		if os.Getenv("REDIS_TLS_REQUIRED") == "1" {
			t.Fatalf("Docker required: %v: %s", err, out)
		}
		t.Skipf("TLS Redis integration requires Docker: %v: %s", err, out)
	}
	return image
}

func dockerCommand(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func startTLSRedis(t *testing.T, f tlsFixture, group, version string) string {
	t.Helper()
	image := dockerTLSAvailable(t)
	args := []string{"create", "-p", "127.0.0.1::6379", image,
		"redis-server", "--protected-mode", "no", "--port", "0", "--tls-port", "6379", "--save", "", "--appendonly", "no",
		"--tls-cert-file", "/tls/server.pem", "--tls-key-file", "/tls/server.key", "--tls-ca-cert-file", "/tls/ca.pem",
		"--tls-auth-clients", "yes", "--tls-protocols", version}
	if group != "" {
		args = append(args, "--tls-groups", group)
	}
	if version == "TLSv1.3" {
		args = append(args, "--tls-ciphersuites", "TLS_AES_128_GCM_SHA256")
	}
	id := dockerCommand(t, args...)
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", id).Run() })
	dockerCommand(t, "cp", f.dir, id+":/tls")
	dockerCommand(t, "start", id)
	time.Sleep(200 * time.Millisecond)
	if dockerCommand(t, "inspect", "--format", "{{.State.Running}}", id) != "true" {
		logs := dockerCommand(t, "logs", id)
		if group != "" && strings.Contains(logs, "tls-groups") && os.Getenv("REDIS_TLS_REQUIRE_GROUPS") != "1" {
			t.Skipf("Redis image lacks tls-groups; set REDIS_TLS_IMAGE to a capable build and REDIS_TLS_REQUIRE_GROUPS=1: %s", logs)
		}
		t.Fatalf("Redis exited: %s", logs)
	}
	address := dockerCommand(t, "port", id, "6379/tcp")
	waitRedisTLS(t, f, address)
	t.Logf("Redis image %s, group %s: %s", image, group, dockerCommand(t, "exec", id, "redis-server", "--version"))
	return address
}

func adminTLS(t *testing.T, f tlsFixture, address string) radix.Conn {
	t.Helper()
	cfg, err := tlsbench.LoadClientConfig(f.ca, f.cert, f.key)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerName = "localhost"
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	client, err := (radix.Dialer{NetDialer: &tls.Dialer{NetDialer: &net.Dialer{Timeout: time.Second}, Config: cfg}}).Dial(ctx, "tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func waitRedisTLS(t *testing.T, f tlsFixture, address string) {
	t.Helper()
	cfg, err := tlsbench.LoadClientConfig(f.ca, f.cert, f.key)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerName = "localhost"
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", address, cfg)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("TLS Redis did not become ready at " + address)
}

func cliTLS(t *testing.T, f tlsFixture, address string, flags []string, command []string, wantSuccess bool) (tlsbench.Report, string) {
	t.Helper()
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(t.TempDir(), "result.json")
	args := []string{"--tls", "--cacert", f.ca, "--cert", f.cert, "--key", f.key,
		"-h", "localhost", "-p", port, "-c", "1", "-n", "8", "--json-out-file", output}
	args = append(args, flags...)
	args = append(args, command...)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := benchmarkCommand(ctx, args...).CombinedOutput()
	if (err == nil) != wantSuccess || ctx.Err() != nil {
		t.Fatalf("CLI success=%v, want %v: %v\n%s", err == nil, wantSuccess, err, out)
	}
	if bytes.Count(out, []byte("TLS handshakes:")) != 1 {
		t.Fatalf("expected exactly one final TLS report:\n%s", out)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		TLS         tlsbench.Report
		Error       string
		Workload    map[string]interface{}
		RedisErrors uint64
	}
	if err := json.Unmarshal(data, &result); err != nil {
		t.Fatal(err)
	}
	if (result.Error == "") != wantSuccess || result.Workload == nil {
		t.Fatalf("missing terminal status/workload: %s", data)
	}
	if command[0] == "NOT_A_REDIS_COMMAND" && result.RedisErrors == 0 {
		t.Fatalf("Redis error was not classified separately: %s", data)
	}
	return result.TLS, string(out)
}

func TestTLSRedisCLI(t *testing.T) {
	dockerTLSAvailable(t)
	f := newTLSFixture(t)
	for _, endpoint := range []struct{ mode, group string }{
		{"stock", "X25519"}, {"proxy", "X25519"}, {"proxy", "X25519MLKEM768"},
		{"native", "X25519"}, {"native", "X25519MLKEM768"},
	} {
		group := endpoint.group
		t.Run(endpoint.mode+"-"+group, func(t *testing.T) {
			var address string
			switch endpoint.mode {
			case "stock":
				address = startTLSRedis(t, f, "", "TLSv1.3")
			case "proxy":
				address = startTLSRedisProxy(t, f, group)
			default:
				address = startTLSRedis(t, f, group, "TLSv1.3")
			}
			for _, rue := range []bool{false, true} {
				clientFlags := []string{"--tls-groups", group, "--tls-version", "TLSv1.3", "--tls-ciphersuites", "TLS_AES_128_GCM_SHA256", "--tls-percentiles", "50,99,99.9,100"}
				if rue {
					clientFlags = append(clientFlags, "-rueidis")
				}
				t.Run(fmt.Sprintf("rueidis=%v", rue), func(t *testing.T) {
					for _, mode := range []string{"normal", "pipeline", "multi", "wait", "pipeline-wait", "csc", "csc-multi"} {
						if strings.HasPrefix(mode, "csc") && !rue || strings.HasPrefix(mode, "pipeline") && rue {
							continue
						}
						t.Run(mode, func(t *testing.T) {
							flags := append([]string(nil), clientFlags...)
							command := []string{"SET", "integration:__key__", "__data__"}
							switch mode {
							case "pipeline":
								flags = append(flags, "-P", "4")
							case "multi":
								flags = append(flags, "-multi")
							case "wait":
								flags = append(flags, "-wait-replicas", "1", "-wait-replicas-timeout-ms", "1")
							case "pipeline-wait":
								flags = append(flags, "-P", "4", "-wait-replicas", "1", "-wait-replicas-timeout-ms", "1")
							case "csc", "csc-multi":
								flags = append(flags, "-csc")
								if mode == "csc-multi" {
									flags = append(flags, "-csc-use-multi-exec")
								}
								command = []string{"GET", "integration:cached"}
							}
							r, out := cliTLS(t, f, address, flags, command, true)
							if r.Full < 1 || r.Failed != 0 || r.Resumed != 0 || r.First == nil || r.First.Group != group || r.First.Suite != "TLS_AES_128_GCM_SHA256" || r.First.Protocol != "TLS 1.3" {
								t.Fatalf("unexpected TLS report: %+v\n%s", r, out)
							}
							if r.Percentiles["p99.9"] != nil || r.Max == nil || len(r.Seconds) == 0 || !strings.Contains(out, "Total Errors 0") {
								t.Fatalf("invalid samples or workload errors: %+v\n%s", r, out)
							}
						})
					}
					t.Run("suite mismatch", func(t *testing.T) {
						flags := append(append([]string(nil), clientFlags...), "--tls-ciphersuites", "TLS_AES_256_GCM_SHA384")
						r, _ := cliTLS(t, f, address, flags, []string{"GET", "key"}, false)
						if r.SuiteMismatches < 1 {
							t.Fatalf("missing suite mismatch: %+v", r)
						}
					})
					t.Run("group mismatch", func(t *testing.T) {
						if endpoint.mode == "stock" {
							t.Skip("requires an endpoint restricted to one group")
						}
						other := "X25519"
						if group == other {
							other = "X25519MLKEM768"
						}
						flags := append(append([]string(nil), clientFlags...), "--tls-groups", other)
						r, _ := cliTLS(t, f, address, flags, []string{"GET", "key"}, false)
						if r.Failed < 1 || r.Full != 0 {
							t.Fatalf("silent group fallback: %+v", r)
						}
					})
					t.Run("command error", func(t *testing.T) {
						r, _ := cliTLS(t, f, address, clientFlags, []string{"NOT_A_REDIS_COMMAND", "key"}, false)
						if r.Full < 1 || r.Failed != 0 {
							t.Fatalf("command error misclassified: %+v", r)
						}
					})
				})
			}
		})
	}
}

func TestTLSOrdinaryAndVerification(t *testing.T) {
	dockerTLSAvailable(t)
	f := newTLSFixture(t)
	address := startTLSRedis(t, f, "", "TLSv1.3")
	for _, rue := range []bool{false, true} {
		flags := []string{}
		if rue {
			flags = append(flags, "-rueidis")
		}
		t.Run(fmt.Sprintf("rueidis=%v", rue), func(t *testing.T) {
			r, _ := cliTLS(t, f, address, flags, []string{"GET", "key"}, true)
			if r.RequestedGroups != "" || r.Full == 0 {
				t.Fatalf("ordinary TLS not measured: %+v", r)
			}
			r, _ = cliTLS(t, f, address, append(append([]string{}, flags...), "-h", "127.0.0.1"), []string{"GET", "key"}, false)
			if r.Failed == 0 {
				t.Fatal("hostname mismatch accepted")
			}
			r, out := cliTLS(t, f, address, append(append([]string{}, flags...), "-u", "nonexistent-test-user", "-a", "wrong-password"), []string{"GET", "key"}, false)
			if r.Full == 0 || !strings.Contains(out, "Redis command errors: 1") {
				t.Fatalf("Redis authentication error not classified: %+v\n%s", r, out)
			}
			untrusted := newTLSFixture(t)
			r, _ = cliTLS(t, f, address, append(append([]string{}, flags...), "--cacert", untrusted.ca), []string{"GET", "key"}, false)
			if r.Failed == 0 {
				t.Fatal("untrusted CA accepted")
			}
			r, _ = cliTLS(t, f, address, append(append([]string{}, flags...), "--cert=", "--key="), []string{"GET", "key"}, false)
			if r.Failed+r.Full == 0 {
				t.Fatal("missing mTLS handshake outcome")
			}
		})
	}
}

func TestTLS12Ciphers(t *testing.T) {
	dockerTLSAvailable(t)
	f := newTLSFixture(t)
	address := startTLSRedis(t, f, "", "TLSv1.2")
	for _, rue := range []bool{false, true} {
		flags := []string{"--tls-version", "TLSv1.2", "--tls-ciphers", "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256"}
		if rue {
			flags = append(flags, "-rueidis")
		}
		r, _ := cliTLS(t, f, address, flags, []string{"GET", "key"}, true)
		if r.First == nil || r.First.Protocol != "TLS 1.2" || r.First.Suite != "TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256" {
			t.Fatalf("TLS 1.2 ciphers not honored: %+v", r)
		}
	}
}

func TestTLSReconnect(t *testing.T) {
	dockerTLSAvailable(t)
	f := newTLSFixture(t)
	address := startTLSRedis(t, f, "", "TLSv1.3")
	admin := adminTLS(t, f, address)
	defer admin.Close()
	for _, rue := range []bool{false, true} {
		t.Run(fmt.Sprintf("rueidis=%v", rue), func(t *testing.T) {
			transport, err := newBenchmarkTLS(f.ca, f.cert, f.key, false, "", tlsbench.Options{Groups: "X25519"})
			if err != nil {
				t.Fatal(err)
			}
			transport.config.ServerName = "localhost"
			var do func(string, ...string) (string, error)
			if rue {
				opts := rueidis.ClientOption{InitAddress: []string{address}, ForceSingleClient: true, DisableCache: true, PipelineMultiplex: -1, BlockingPoolSize: 1}
				transport.configureRueidis(&opts)
				client, err := rueidis.NewClient(opts)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				// CLIENT ID is an integer reply, so use RedisResult.ToInt64 here.
				do = func(cmd string, args ...string) (string, error) {
					r := client.Do(context.Background(), client.B().Arbitrary(cmd).Args(args...).Build())
					if cmd == "CLIENT" {
						id, err := r.ToInt64()
						return strconv.FormatInt(id, 10), err
					}
					return r.ToString()
				}
			} else {
				client, err := (radix.PoolConfig{Size: 1, PingInterval: -1, Dialer: radix.Dialer{NetDialer: transport}}).New(context.Background(), "tcp", address)
				if err != nil {
					t.Fatal(err)
				}
				defer client.Close()
				do = func(cmd string, args ...string) (string, error) {
					var result string
					err := client.Do(context.Background(), radix.Cmd(&result, cmd, args...))
					return result, err
				}
			}
			id, err := do("CLIENT", "ID")
			if err != nil {
				t.Fatal(err)
			}
			before := transport.recorder.Snapshot().Full
			if err := admin.Do(context.Background(), radix.Cmd(nil, "CLIENT", "KILL", "ID", id)); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				if _, err := do("PING"); err == nil && transport.recorder.Snapshot().Full > before {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Fatalf("replacement connection bypassed TLS recorder: before=%d after=%+v", before, transport.recorder.Snapshot())
		})
	}
}

func TestTLSInvalidCLI(t *testing.T) {
	for _, flags := range [][]string{
		{"--tls-groups", "X25519"},
		{"--tls", "--tls-groups", "unknown"},
		{"--tls", "--tls-groups", "X25519,X25519MLKEM768"},
		{"--tls", "--tls-groups", "X25519:X25519MLKEM768"},
		{"--tls", "--tls-version", "TLSv1.1"},
		{"--tls", "--tls-version", "TLSv1.2", "--tls-groups", "X25519"},
		{"--tls", "--tls-ciphersuites", "TLS_AES_128_GCM_SHA256,TLS_AES_256_GCM_SHA384"},
		{"--tls", "--tls-ciphers", "unknown"},
		{"--tls", "--tls-percentiles", "NaN"},
		{"--tls", "--cert", "missing.pem"},
	} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			out, err := benchmarkCommand(ctx, append(flags, "GET", "key")...).CombinedOutput()
			if err == nil || ctx.Err() != nil || strings.Contains(string(out), "Total clients:") {
				t.Fatalf("invalid settings were not rejected before connecting: %v\n%s", err, out)
			}
		})
	}
}

func startTLSCluster(t *testing.T, f tlsFixture) []string {
	t.Helper()
	image := dockerTLSAvailable(t)
	args := []string{"create"}
	var addresses, ports []string
	var listeners []net.Listener
	for i := 0; i < 3; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, ln)
		address := ln.Addr().String()
		_, port, _ := net.SplitHostPort(address)
		addresses = append(addresses, address)
		ports = append(ports, port)
		args = append(args, "-p", "127.0.0.1:"+port+":"+port)
	}
	var script strings.Builder
	script.WriteString("set -e\n")
	for i, port := range ports {
		fmt.Fprintf(&script, "redis-server --protected-mode no --port 0 --tls-port %s --save '' --appendonly no --tls-cert-file /tls/server.pem --tls-key-file /tls/server.key --tls-ca-cert-file /tls/ca.pem --tls-auth-clients yes --tls-protocols TLSv1.3 --tls-ciphersuites TLS_AES_128_GCM_SHA256 --tls-cluster yes --cluster-enabled yes --cluster-config-file /tmp/nodes-%s.conf --cluster-announce-ip 127.0.0.1 --cluster-port %d --daemonize yes --logfile /tmp/redis-%s.log\n", port, port, 9000+i, port)
	}
	// Redis daemonization returns before every TLS listener is ready.
	fmt.Fprintf(&script, `for port in %s; do
    attempts=0
    until [ "$(redis-cli --tls --cacert /tls/ca.pem --cert /tls/client.pem --key /tls/client.key -p "$port" PING 2>/dev/null)" = PONG ]; do
        attempts=$((attempts+1))
        if [ "$attempts" -ge 100 ]; then cat /tmp/redis-*.log; exit 1; fi
        sleep 0.1
    done
done
`, strings.Join(ports, " "))
	fmt.Fprintf(&script, "redis-cli --tls --cacert /tls/ca.pem --cert /tls/client.pem --key /tls/client.key --cluster create %s --cluster-yes\ntouch /tmp/cluster-ready\nexec tail -f /dev/null\n", strings.Join(addresses, " "))
	args = append(args, image, "sh", "-c", script.String())
	for _, ln := range listeners {
		ln.Close()
	}
	id := dockerCommand(t, args...)
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := exec.Command("docker", "logs", id).CombinedOutput()
			t.Logf("cluster logs: %s", out)
		}
		exec.Command("docker", "rm", "-f", id).Run()
	})
	dockerCommand(t, "cp", f.dir, id+":/tls")
	dockerCommand(t, "start", id)
	for _, address := range addresses {
		waitRedisTLS(t, f, address)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		ready := exec.Command("docker", "exec", id, "test", "-f", "/tmp/cluster-ready").Run() == nil
		for _, address := range addresses {
			admin := adminTLS(t, f, address)
			var info string
			err := admin.Do(context.Background(), radix.Cmd(&info, "CLUSTER", "INFO"))
			admin.Close()
			ready = ready && err == nil && strings.Contains(info, "cluster_state:ok")
		}
		if ready {
			return addresses
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("TLS Redis cluster did not converge")
	return nil
}

func TestTLSCluster(t *testing.T) {
	dockerTLSAvailable(t)
	f := newTLSFixture(t, true)
	addresses := startTLSCluster(t, f)
	for _, rue := range []bool{false, true} {
		t.Run(fmt.Sprintf("rueidis=%v", rue), func(t *testing.T) {
			flags := []string{"--oss-cluster", "--tls-groups", "X25519", "--tls-version", "TLSv1.3", "--tls-ciphersuites", "TLS_AES_128_GCM_SHA256", "-n", "96", "-r", "96"}
			if rue {
				flags = append(flags, "-rueidis")
			}
			r, out := cliTLS(t, f, addresses[0], flags, []string{"SET", "integration:__key__", "__data__"}, true)
			if r.Full < 3 || r.Failed != 0 || !strings.Contains(out, "Total Errors 0") {
				t.Fatalf("cluster connections not measured: %+v\n%s", r, out)
			}
			// Check each shard, so successful execution cannot hide seed-only routing.
			for _, address := range addresses {
				admin := adminTLS(t, f, address)
				var size int
				err := admin.Do(context.Background(), radix.Cmd(&size, "DBSIZE"))
				admin.Close()
				if err != nil || size == 0 {
					t.Fatalf("shard %s has no workload writes: size=%d err=%v", address, size, err)
				}
			}
		})
	}
}

func TestTLSPartialReportOnInterruptAndTCPFailure(t *testing.T) {
	dockerTLSAvailable(t)
	f := newTLSFixture(t)
	address := startTLSRedis(t, f, "", "TLSv1.3")
	_, port, _ := net.SplitHostPort(address)
	for _, rue := range []bool{false, true} {
		t.Run(fmt.Sprintf("rueidis=%v", rue), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			path := filepath.Join(t.TempDir(), "interrupted.json")
			args := []string{"--tls", "--cacert", f.ca, "--cert", f.cert, "--key", f.key, "-h", "localhost", "-p", port, "-c", "1", "-n", "100", "-l", "-rps", "20", "--json-out-file", path}
			if rue {
				args = append(args, "-rueidis")
			}
			args = append(args, "GET", "key")
			cmd := benchmarkCommand(ctx, args...)
			var output bytes.Buffer
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			time.Sleep(500 * time.Millisecond)
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatalf("interrupt: %v\n%s", err, output.String())
			}
			if bytes.Count(output.Bytes(), []byte("TLS handshakes:")) != 1 {
				t.Fatalf("missing final report: %s", output.String())
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var report struct{ TLS tlsbench.Report }
			if err := json.Unmarshal(data, &report); err != nil {
				t.Fatal(err)
			}
			if report.TLS.Full == 0 {
				t.Fatalf("missing partial handshakes: %s", data)
			}
		})
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	unused := ln.Addr().String()
	ln.Close()
	for _, flags := range [][]string{nil, {"-rueidis"}} {
		r, _ := cliTLS(t, f, unused, flags, []string{"GET", "key"}, false)
		if r.TCPFailures == 0 || r.Failed != 0 {
			t.Fatalf("TCP failure misclassified: %+v", r)
		}
	}
}

// A real Redis behind Go TLS termination exercises the adapters with both groups
// even when the installed Redis/OpenSSL build cannot restrict its own groups.
func startTLSRedisProxy(t *testing.T, f tlsFixture, group string) string {
	t.Helper()
	image := dockerTLSAvailable(t)
	id := dockerCommand(t, "run", "--rm", "-d", "-p", "127.0.0.1::6379", image, "redis-server", "--protected-mode", "no", "--save", "", "--appendonly", "no")
	t.Cleanup(func() { exec.Command("docker", "rm", "-f", id).Run() })
	backend := dockerCommand(t, "port", id, "6379/tcp")
	deadline := time.Now().Add(10 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		client, err := (radix.Dialer{}).Dial(ctx, "tcp", backend)
		if err == nil {
			var reply string
			err = client.Do(ctx, radix.Cmd(&reply, "PING"))
			client.Close()
			if err == nil && reply == "PONG" {
				cancel()
				break
			}
		}
		cancel()
		if time.Now().After(deadline) {
			t.Fatalf("plaintext Redis proxy backend %s did not become ready: %v", backend, err)
		}
		time.Sleep(100 * time.Millisecond)
	}

	cert, err := tls.LoadX509KeyPair(filepath.Join(f.dir, "server.pem"), filepath.Join(f.dir, "server.key"))
	if err != nil {
		t.Fatal(err)
	}
	ca, err := os.ReadFile(f.ca)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("invalid fixture CA")
	}
	curve := tls.X25519
	if group == "X25519MLKEM768" {
		curve = tls.X25519MLKEM768
	}
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots,
		MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13, CurvePreferences: []tls.CurveID{curve},
	})
	if err != nil {
		t.Fatal(err)
	}
	var active sync.Map
	var workers sync.WaitGroup
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		for {
			front, err := ln.Accept()
			if err != nil {
				return
			}
			active.Store(front, struct{}{})
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer active.Delete(front)
				defer front.Close()
				back, err := net.DialTimeout("tcp", backend, time.Second)
				if err != nil {
					return
				}
				defer back.Close()
				done := make(chan struct{})
				go func() { io.Copy(front, back); front.Close(); close(done) }()
				io.Copy(back, front)
				back.Close()
				front.Close()
				<-done
			}()
		}
	}()
	t.Cleanup(func() {
		ln.Close()
		<-accepted
		active.Range(func(key, _ interface{}) bool { key.(net.Conn).Close(); return true })
		workers.Wait()
	})
	waitRedisTLS(t, f, ln.Addr().String())
	t.Logf("real Redis %s behind Go %s TLS termination restricted to %s", image, runtime.Version(), group)
	return ln.Addr().String()
}

func benchmarkCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "./redis-benchmark-go", args...)
	// go test replaces GOCOVERDIR with its own temporary directory. Match the
	// existing CLI test harness so child-process coverage survives test cleanup.
	cmd.Env = append(os.Environ(), "GOCOVERDIR=.coverdata")
	return cmd
}

func TestTLS12CipherPolicy(t *testing.T) {
	for _, name := range []string{"TLS_RSA_WITH_RC4_128_SHA", "TLS_AES_128_GCM_SHA256", "unknown"} {
		if _, err := parseCiphers(name); err == nil {
			t.Errorf("accepted %q for TLS 1.2", name)
		}
	}
	for _, name := range []string{"TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305", "TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256"} {
		ids, err := parseCiphers(name)
		if err != nil || len(ids) != 1 || ids[0] != tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256 {
			t.Fatalf("%s: %v %v", name, ids, err)
		}
	}
}
