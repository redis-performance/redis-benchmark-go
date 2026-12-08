package main

import (
	"context"
	"crypto/tls"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	hdrhistogram "github.com/HdrHistogram/hdrhistogram-go"
	"github.com/filipecosta90/redis-benchmark-go/internal/tlsbench"
	radix "github.com/mediocregopher/radix/v4"
	"github.com/redis/rueidis"
	"golang.org/x/time/rate"
)

func benchmarkRoutine(radixClient Client, ruedisClient rueidis.Client, useRuedis, useCSC, enableMultiExec bool, datapointsChan chan datapoint, continueOnError bool, cmdS [][]string, commandsCDF []float32, keyspacelen, datasize, number_samples uint64, loop bool, debug_level int, wg *sync.WaitGroup, keyplace, dataplace []int, readOnly []bool, useLimiter bool, rateLimiter *rate.Limiter, waitReplicas, waitReplicasMs, pipelineSize int, cacheOptions *rueidis.CacheOptions) {

	defer wg.Done()

	// Create per-goroutine random number generator to avoid lock contention
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))

	// Create per-goroutine data cache to avoid mutex contention
	dataCache := make(map[int]string)

	// Pipeline support for radix client only
	if !useRuedis && pipelineSize > 1 {
		// Pipeline mode for radix client
		pipelineCommands := make([][]string, 0, pipelineSize)
		pipelineKeys := make([]string, 0, pipelineSize)

		for i := 0; (uint64(i) < number_samples || loop) && benchmarkContext.Err() == nil; i++ {
			cmdPos := sample(commandsCDF, rng)
			kplace := keyplace[cmdPos]
			dplace := dataplace[cmdPos]
			cmds := cmdS[cmdPos]
			newCmdS, key := keyBuildLogic(kplace, dplace, datasize, keyspacelen, cmds, charset, rng, dataCache)

			// Collect commands for pipeline
			pipelineCommands = append(pipelineCommands, newCmdS)
			pipelineKeys = append(pipelineKeys, key)

			// When we have enough commands or reached the end, send the pipeline
			if len(pipelineCommands) == pipelineSize || (uint64(i+1) >= number_samples && !loop) {
				if useLimiter {
					r := rateLimiter.ReserveN(time.Now(), len(pipelineCommands))
					if !benchmarkDelay(r.Delay()) {
						return
					}
				}
				sendCmdLogicRadixPipeline(radixClient, pipelineCommands, pipelineKeys, enableMultiExec, datapointsChan, continueOnError, debug_level, waitReplicas, waitReplicasMs)

				// Reset pipeline
				pipelineCommands = pipelineCommands[:0]
				pipelineKeys = pipelineKeys[:0]
			}
		}

		// Send any remaining commands in the pipeline
		if len(pipelineCommands) > 0 {
			if useLimiter {
				r := rateLimiter.ReserveN(time.Now(), len(pipelineCommands))
				if !benchmarkDelay(r.Delay()) {
					return
				}
			}
			sendCmdLogicRadixPipeline(radixClient, pipelineCommands, pipelineKeys, enableMultiExec, datapointsChan, continueOnError, debug_level, waitReplicas, waitReplicasMs)
		}
	} else {
		// Original single command mode
		for i := 0; (uint64(i) < number_samples || loop) && benchmarkContext.Err() == nil; i++ {
			cmdPos := sample(commandsCDF, rng)
			kplace := keyplace[cmdPos]
			dplace := dataplace[cmdPos]
			isReadOnly := readOnly[cmdPos]
			cmds := cmdS[cmdPos]
			newCmdS, key := keyBuildLogic(kplace, dplace, datasize, keyspacelen, cmds, charset, rng, dataCache)
			if useLimiter {
				r := rateLimiter.ReserveN(time.Now(), int(1))
				if !benchmarkDelay(r.Delay()) {
					return
				}
			}
			if useRuedis {
				sendCmdLogicRuedis(ruedisClient, newCmdS, enableMultiExec, datapointsChan, continueOnError, debug_level, useCSC, isReadOnly, cacheOptions, waitReplicas, waitReplicasMs)
			} else {
				sendCmdLogicRadix(radixClient, newCmdS, enableMultiExec, key, datapointsChan, continueOnError, debug_level, waitReplicas, waitReplicasMs)
			}
		}
	}
}

func sendCmdLogicRuedis(ruedisClient rueidis.Client, newCmdS []string, enableMultiExec bool, datapointsChan chan datapoint, continueOnError bool, debug_level int, useCSC, isReadOnly bool, cacheOptions *rueidis.CacheOptions, waitReplicas, waitReplicasMs int) {
	ctx := benchmarkContext
	var startT time.Time
	var endT time.Time
	var redisResult rueidis.RedisResult
	cacheHit := false
	var err error
	arbitrary := ruedisClient.B().Arbitrary(newCmdS[0])
	if len(newCmdS) > 1 {
		arbitrary = arbitrary.Keys(newCmdS[1])
		if len(newCmdS) > 2 {
			arbitrary = arbitrary.Args(newCmdS[2:]...)
		}
	}
	if useCSC && isReadOnly {
		if cacheOptions.UseMultiExec && cacheOptions.UseServerPTTL {
			startT = time.Now()
			redisResult = ruedisClient.DoCache(ctx, arbitrary.Cache(), cacheOptions.ClientTTL)
			endT = time.Now()
		} else {
			startT = time.Now()
			redisResult = ruedisClient.DoCacheWithOptions(ctx, arbitrary.Cache(), *cacheOptions)
			endT = time.Now()
		}
	} else if enableMultiExec {
		cmds := make(rueidis.Commands, 0, 3)
		cmds = append(cmds, ruedisClient.B().Multi().Build())
		cmds = append(cmds, arbitrary.Build())
		cmds = append(cmds, ruedisClient.B().Exec().Build())
		startT = time.Now()
		resMulti := ruedisClient.DoMulti(ctx, cmds...)
		endT = time.Now()
		redisResult = resMulti[1]
	} else if waitReplicas > 0 {
		cmds := make(rueidis.Commands, 0, 2)
		cmds = append(cmds, arbitrary.Build())
		cmds = append(cmds, ruedisClient.B().Wait().Numreplicas(int64(waitReplicas)).Timeout(int64(waitReplicasMs)).Build())
		startT = time.Now()
		resMulti := ruedisClient.DoMulti(ctx, cmds...)
		endT = time.Now()
		redisResult = resMulti[0]
	} else {
		startT = time.Now()
		redisResult = ruedisClient.Do(ctx, arbitrary.Build())
		endT = time.Now()
	}
	err = redisResult.Error()
	if rueidis.IsRedisNil(err) {
		err = nil
	}
	cacheHit = redisResult.IsCacheHit()

	if err != nil {
		if benchmarkContext.Err() != nil {
			return
		}
		recordCommandError(err)
		if continueOnError {
			if debug_level > 0 {
				log.Println(fmt.Sprintf("Received an error with the following command(s): %v, error: %v", newCmdS, err))
			}
		} else {
			fatalf("Received an error with the following command(s): %v, error: %v", newCmdS, err)
		}
	}
	duration := endT.Sub(startT)
	select {
	case datapointsChan <- datapoint{err == nil, duration.Microseconds(), cacheHit}:
	case <-benchmarkContext.Done():
	}
}

func sendCmdLogicRadix(conn Client, newCmdS []string, enableMultiExec bool, key string, datapointsChan chan datapoint, continueOnError bool, debug_level int, waitReplicas, waitReplicasMs int) {
	cmd := radix.Cmd(nil, newCmdS[0], newCmdS[1:]...)
	ctx := benchmarkContext
	cacheHit := false
	var err error
	startT := time.Now()
	if enableMultiExec {
		err = conn.Do(ctx, radix.WithConn(key, func(ctx context.Context, c radix.Conn) error {

			// Begin the transaction with a MULTI command
			if err := c.Do(ctx, radix.Cmd(nil, "MULTI")); err != nil {
				return err
			}

			// If any of the calls after the MULTI call error it's important that
			// the transaction is discarded. This isn't strictly necessary if the
			// only possible error is a network error, as the connection would be
			// closed by the client anyway.
			var err error
			defer func() {
				if err != nil {
					// The return from DISCARD doesn't matter. If it's an error then
					// it's a network error and the Conn will be closed by the
					// client.
					c.Do(ctx, radix.Cmd(nil, "DISCARD"))
				}
			}()

			// queue up the transaction's commands
			err = c.Do(ctx, cmd)
			if err != nil {
				return err
			}

			// execute the transaction, capturing the result in a Tuple. We only
			// care about the first element (the result from GET), so we discard the
			// second by setting nil.
			return c.Do(ctx, radix.Cmd(nil, "EXEC"))
		}))
	} else if waitReplicas > 0 {
		// WAIT is connection-scoped and Radix forbids blocking commands in pipelines.
		err = conn.Do(ctx, radix.WithConn(key, func(ctx context.Context, c radix.Conn) error {
			if err := c.Do(ctx, cmd); err != nil {
				return err
			}
			return c.Do(ctx, radix.Cmd(nil, "WAIT", fmt.Sprint(waitReplicas), fmt.Sprint(waitReplicasMs)))
		}))
	} else {
		err = conn.Do(ctx, cmd)
	}
	endT := time.Now()
	if err != nil {
		if benchmarkContext.Err() != nil {
			return
		}
		recordCommandError(err)
		if continueOnError {
			if debug_level > 0 {
				log.Println(fmt.Sprintf("Received an error with the following command(s): %v, error: %v", cmd, err))
			}
		} else {
			fatalf("Received an error with the following command(s): %v, error: %v", cmd, err)
		}
	}
	duration := endT.Sub(startT)
	select {
	case datapointsChan <- datapoint{err == nil, duration.Microseconds(), cacheHit}:
	case <-benchmarkContext.Done():
	}
}

func sendCmdLogicRadixPipeline(conn Client, cmdsList [][]string, keys []string, enableMultiExec bool, datapointsChan chan datapoint, continueOnError bool, debug_level int, waitReplicas, waitReplicasMs int) {
	ctx := benchmarkContext
	cacheHit := false
	var err error
	startT := time.Now()

	if enableMultiExec || waitReplicas > 0 {
		// Transactions and WAIT need a reserved connection for each operation.
		for i, newCmdS := range cmdsList {
			key := keys[i]
			sendCmdLogicRadix(conn, newCmdS, enableMultiExec, key, datapointsChan, continueOnError, debug_level, waitReplicas, waitReplicasMs)
		}
		return
	}

	// Create pipeline
	p := radix.NewPipeline()

	// Add all commands to pipeline
	for _, newCmdS := range cmdsList {
		cmd := radix.Cmd(nil, newCmdS[0], newCmdS[1:]...)
		p.Append(cmd)
	}

	// Execute pipeline
	err = conn.Do(ctx, p)
	endT := time.Now()

	if err != nil {
		if benchmarkContext.Err() != nil {
			return
		}
		recordCommandError(err)
		if continueOnError {
			if debug_level > 0 {
				log.Println(fmt.Sprintf("Received an error with the following pipeline commands: %v, error: %v", cmdsList, err))
			}
		} else {
			fatalf("Received an error with the following pipeline commands: %v, error: %v", cmdsList, err)
		}
	}

	// Calculate duration and send datapoints for each command in the pipeline
	duration := endT.Sub(startT)
	//avgDurationPerCmd := duration.Microseconds() / int64(len(cmdsList))

	for range cmdsList {
		select {
		case datapointsChan <- datapoint{err == nil, duration.Microseconds(), cacheHit}:
		case <-benchmarkContext.Done():
		}
	}
}

func onInvalidations(messages []rueidis.RedisMessage) {
	if messages != nil {
		cscInvalidationMutex.Lock()
		for range messages {
			totalCachedInvalidations++
		}
		cscInvalidationMutex.Unlock()
	}

}

// parseCiphers parses a comma-separated list of cipher names and returns their IDs
func parseCiphers(cipherList string) ([]uint16, error) {
	if cipherList == "" {
		return nil, nil
	}

	// Map of cipher names to their IDs (TLS 1.2 and below)
	cipherMap := map[string]uint16{
		"TLS_RSA_WITH_RC4_128_SHA":                tls.TLS_RSA_WITH_RC4_128_SHA,
		"TLS_RSA_WITH_3DES_EDE_CBC_SHA":           tls.TLS_RSA_WITH_3DES_EDE_CBC_SHA,
		"TLS_RSA_WITH_AES_128_CBC_SHA":            tls.TLS_RSA_WITH_AES_128_CBC_SHA,
		"TLS_RSA_WITH_AES_256_CBC_SHA":            tls.TLS_RSA_WITH_AES_256_CBC_SHA,
		"TLS_RSA_WITH_AES_128_CBC_SHA256":         tls.TLS_RSA_WITH_AES_128_CBC_SHA256,
		"TLS_RSA_WITH_AES_128_GCM_SHA256":         tls.TLS_RSA_WITH_AES_128_GCM_SHA256,
		"TLS_RSA_WITH_AES_256_GCM_SHA384":         tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
		"TLS_ECDHE_ECDSA_WITH_RC4_128_SHA":        tls.TLS_ECDHE_ECDSA_WITH_RC4_128_SHA,
		"TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA":    tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA,
		"TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA":    tls.TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA,
		"TLS_ECDHE_RSA_WITH_RC4_128_SHA":          tls.TLS_ECDHE_RSA_WITH_RC4_128_SHA,
		"TLS_ECDHE_RSA_WITH_3DES_EDE_CBC_SHA":     tls.TLS_ECDHE_RSA_WITH_3DES_EDE_CBC_SHA,
		"TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA":      tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA,
		"TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA":      tls.TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA,
		"TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA256": tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA256,
		"TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA256":   tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA256,
		"TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256":   tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
		"TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256": tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
		"TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384":   tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
		"TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384": tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
		"TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305":    tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
		"TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305":  tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256,
	}

	names := strings.Split(cipherList, ",")
	var ciphers []uint16

	for _, name := range names {
		name = strings.TrimSpace(name)
		if id, ok := cipherMap[name]; ok {
			ciphers = append(ciphers, id)
		} else {
			return nil, fmt.Errorf("unknown TLS 1.2 cipher: %s", name)
		}
	}

	return ciphers, nil
}

func main() {
	benchmarkContext, stopBenchmark = signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopBenchmark()
	host := flag.String("h", "127.0.0.1", "Server hostname.")
	port := flag.Int("p", 12000, "Server port.")
	rps := flag.Int64("rps", 0, "Max rps. If 0 no limit is applied and the DB is stressed up to maximum.")
	rpsburst := flag.Int64("rps-burst", 0, "Max rps burst. If 0 the allowed burst will be the ammount of clients.")
	username := flag.String("u", "", "Username for Redis Auth.")
	password := flag.String("a", "", "Password for Redis Auth.")
	enableTls := flag.Bool("tls", false, "Establish a secure TLS connection.")
	// --insecure so that this is compatible with the redis-benchmark and redis-cli options
	tlsSkipCertCheck := flag.Bool("insecure", false, "Allow insecure TLS connection by skipping cert validation.")
	tlsCiphers := flag.String("tls-ciphers", "", "Sets the list of preferred ciphers (TLSv1.2 and below)")
	tlsCiphersuites := flag.String("tls-ciphersuites", "", "Expected negotiated TLS 1.3 suite (one name); fails on mismatch, does not select the suite")
	tlsGroups := flag.String("tls-groups", "", "Require one TLS 1.3 key exchange group: X25519 or X25519MLKEM768")
	tlsVersion := flag.String("tls-version", "", "Require an exact TLS version: TLSv1.2 or TLSv1.3")
	tlsPercentiles := flag.String("tls-percentiles", "50,95,99", "TLS handshake percentiles; tails with insufficient samples are unavailable")
	tlsCA := flag.String("cacert", "", "CA certificate PEM file for verified TLS (default: system roots)")
	tlsCert := flag.String("cert", "", "Client certificate PEM file for mutual TLS")
	tlsKey := flag.String("key", "", "Client private key PEM file for mutual TLS")
	jsonOutFile := flag.String("json-out-file", "", "Results file. If empty will not save.")
	seed := flag.Int64("random-seed", 12345, "random seed to be used.")
	clients := flag.Uint64("c", 50, "number of clients.")
	keyspacelen := flag.Uint64("r", 1000000, "keyspace length. The benchmark will expand the string __key__ inside an argument with a number in the specified range from 0 to keyspacelen-1. The substitution changes every time a command is executed.")
	datasize := flag.Uint64("d", 3, "Data size of the expanded string __data__ value in bytes. The benchmark will expand the string __data__ inside an argument with a charset with length specified by this parameter. The substitution changes every time a command is executed.")
	numberRequests := flag.Uint64("n", 10000000, "Total number of requests")
	debug := flag.Int("debug", 0, "Client debug level.")
	multi := flag.Bool("multi", false, "Run each command in multi-exec.")
	waitReplicas := flag.Int("wait-replicas", 0, "If larger than 0 will wait for the specified number of replicas.")
	waitReplicasMs := flag.Int("wait-replicas-timeout-ms", 1000, "WAIT timeout when used together with -wait-replicas.")
	clusterMode := flag.Bool("oss-cluster", false, "Enable OSS cluster mode.")
	loop := flag.Bool("l", false, "Loop. Run the tests forever.")
	betweenClientsDelay := flag.Duration("between-clients-duration", time.Millisecond*0, "Between each client creation, wait this time.")
	version := flag.Bool("v", false, "Output version and exit")
	verbose := flag.Bool("verbose", false, "Output verbose info")
	useRuedis := flag.Bool("rueidis", false, "Use rueidis as the vanilla underlying client.")
	cscEnabled := flag.Bool("csc", false, "Enable client side caching")
	// TODO: add this feature to check locking overhead
	// cscDisableTrackInvalidations := flag.Bool("csc-disable-track-invalidations", false, "Disable CSC tracking")
	cscUseMultiExec := flag.Bool("csc-use-multi-exec", false, "Use CSC wrapped in MULTI/EXEC")
	// TODO: add this feature
	// cscUseServerPTTL := flag.Bool("csc-use-server-pttl", false, "Use CSC wrapped in with PTTL expiration info")
	cscDuration := flag.Duration("csc-ttl", time.Minute, "Client side cache ttl for cached entries")
	clientKeepAlive := flag.Duration("client-keepalive", time.Minute, "Client keepalive")
	cscSizeBytes := flag.Int("csc-per-client-bytes", rueidis.DefaultCacheBytes, "client side cache size that bind to each TCP connection to a single redis instance")
	continueonerror := flag.Bool("continue-on-error", false, "Output verbose info")
	resp := flag.String("resp", "", "redis command response protocol (2 - RESP 2, 3 - RESP 3). If empty will not enforce it.")
	nameserver := flag.String("nameserver", "", "the IP address of the DNS name server. The IP address can be an IPv4 or an IPv6 address. If empty will use the default host namserver.")
	pipelineSize := flag.Int("P", 1, "Pipeline <numreq> requests. Default 1 (no pipeline).")
	flag.Var(&benchmarkCommands, "cmd", "Specify a query to send in quotes. Each command that you specify is run with its ratio. For example:-cmd=\"SET __key__ __value__\" -cmd-ratio=1")
	flag.Var(&benchmarkCommandsRatios, "cmd-ratio", "The query ratio vs other queries used in the same benchmark. Each command that you specify is run with its ratio. For example: -cmd=\"SET __key__ __value__\" -cmd-ratio=0.8 -cmd=\"GET __key__\"  -cmd-ratio=0.2")

	flag.Parse()
	*useRuedis = *useRuedis || *cscEnabled
	totalQueries := len(benchmarkCommands)
	if totalQueries == 0 {
		totalQueries = 1
		benchmarkCommands = make([]string, totalQueries)
	}
	cmds := make([][]string, totalQueries)
	cmdRates := make([]float64, totalQueries)
	cmdKeyplaceHolderPos := make([]int, totalQueries)
	cmdDataplaceHolderPos := make([]int, totalQueries)
	cmdReadOnly := make([]bool, totalQueries)
	git_sha := toolGitSHA1()
	git_dirty_str := ""
	if toolGitDirty() {
		git_dirty_str = "-dirty"
	}
	if *version {
		fmt.Fprintf(os.Stdout, "redis-benchmark-go (git_sha1:%s%s)\n", git_sha, git_dirty_str)
		os.Exit(0)
	}

	args := flag.Args()
	cdf := []float32{1.0}
	if len(args) > 0 {
		if len(args) < 2 {
			fatalf("You need to specify a command after the flag command arguments. The commands requires a minimum size of 2 ( command name and key )")
		}
		cmds[0] = args
		cmdRates[0] = 1

	} else {
		if *verbose {
			fmt.Println("checking for -cmd args")
		}
		_, cdf = prepareCommandsDistribution(benchmarkCommands, cmds, cmdRates)
	}

	for i := 0; i < len(cmds); i++ {
		cmdKeyplaceHolderPos[i], cmdDataplaceHolderPos[i] = getplaceholderpos(cmds[i], *verbose)
		cmdAllCaps := strings.ToUpper(cmds[i][0])
		_, isReadOnly := readOnlyCommands[cmdAllCaps]
		cmdReadOnly[i] = isReadOnly
	}

	var requestRate = Inf
	var requestBurst = int(*rps)
	useRateLimiter := false
	if *rps != 0 {
		requestRate = rate.Limit(*rps)
		useRateLimiter = true
		if *rpsburst != 0 {
			requestBurst = int(*rpsburst)
		}
	}

	var rateLimiter = rate.NewLimiter(requestRate, requestBurst)

	samplesPerClient := *numberRequests / *clients
	client_update_tick := 1
	latencies = hdrhistogram.New(1, 90000000, 3)
	latenciesTick = hdrhistogram.New(1, 90000000, 3)
	opts := radix.Dialer{}
	if *password != "" {
		opts.AuthPass = *password
	}
	if *username != "" {
		opts.AuthUser = *username
	}
	alwaysRESP2 := false
	if *resp == "2" {
		opts.Protocol = "2"
		alwaysRESP2 = true
	} else if *resp == "3" {
		opts.Protocol = "3"
		alwaysRESP2 = false
	}
	var transport *benchmarkTLS
	if !*enableTls {
		flag.Visit(func(f *flag.Flag) {
			if strings.HasPrefix(f.Name, "tls-") || f.Name == "cacert" || f.Name == "cert" || f.Name == "key" || f.Name == "insecure" {
				fatalf("--%s requires --tls", f.Name)
			}
		})
	} else {
		var err error
		transport, err = newBenchmarkTLS(*tlsCA, *tlsCert, *tlsKey, *tlsSkipCertCheck, *tlsCiphers,
			tlsbench.Options{Groups: *tlsGroups, Version: *tlsVersion, ExpectedSuite: *tlsCiphersuites, Percentiles: *tlsPercentiles})
		if err != nil {
			fatalf("TLS configuration: %v", err)
		}
		runReport = &benchmarkReport{recorder: transport.recorder, output: *jsonOutFile,
			workload: map[string]interface{}{
				"host": *host, "port": *port, "clients": *clients, "requests": *numberRequests,
				"keyspace": *keyspacelen, "data_bytes": *datasize, "rps": *rps, "rps_burst": *rpsburst,
				"pipeline": *pipelineSize, "multi": *multi, "wait_replicas": *waitReplicas,
				"wait_timeout_ms": *waitReplicasMs, "cluster": *clusterMode, "rueidis": *useRuedis || *cscEnabled,
				"csc": *cscEnabled, "csc_ttl": cscDuration.String(), "csc_bytes": *cscSizeBytes,
				"csc_multi": *cscUseMultiExec, "resp": *resp, "random_seed": *seed,
				"commands": cmds, "command_ratios": cmdRates, "loop": *loop,
				"between_clients": betweenClientsDelay.String(), "keepalive": clientKeepAlive.String(),
				"insecure": *tlsSkipCertCheck, "tls12_ciphers": *tlsCiphers,
			}}
		opts.NetDialer = transport
	}

	var resolver *net.Resolver
	ips := make([]net.IP, 0)
	if *nameserver != "" {
		fmt.Printf("Using %s to resolve hostname %s\n", *nameserver, *host)
		r := &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
				d := net.Dialer{
					Timeout: time.Millisecond * time.Duration(10000),
				}
				return d.DialContext(ctx, network, *nameserver)
			},
		}
		resolver = r
		ips, _ = r.LookupIP(context.Background(), "ip", *host)
	} else {
		ips, _ = net.LookupIP(*host)
	}
	if len(ips) < 1 {
		fatalf("Failed to resolve %s to any IP", *host)
	}

	if transport != nil {
		transport.dialer.Resolver = resolver
	}
	fmt.Printf("IPs %v\n", ips)

	var closeClients []func()
	// a WaitGroup for the goroutines to tell us they've stopped
	wg := sync.WaitGroup{}
	if !*loop {
		fmt.Printf("Total clients: %d. Commands per client: %d Total commands: %d\n", *clients, samplesPerClient, *numberRequests)
	} else {
		fmt.Printf("Running in loop until you hit Ctrl+C\n")
	}
	fmt.Printf("Using random seed: %d\n", *seed)
	rand.Seed(*seed)
	mainRng := rand.New(rand.NewSource(*seed))
	var cluster *radix.Cluster
	var radixStandalone radix.Client
	var ruedisClient rueidis.Client
	var err error = nil
	datapointsChan := make(chan datapoint, *numberRequests)

	// For radix client with pipelining, create shared connection pools
	var sharedRadixPools = make(map[string]radix.Client)

	for clientId := 1; uint64(clientId) <= *clients; clientId++ {
		wg.Add(1)
		connectionStr := net.JoinHostPort(ips[mainRng.Int63n(int64(len(ips)))].String(), fmt.Sprint(*port))
		if transport != nil {
			// Keep the hostname for certificate verification and dialer address fallback.
			connectionStr = net.JoinHostPort(*host, fmt.Sprint(*port))
		}
		if *verbose {
			fmt.Printf("Using connection string %s for client %d\n", connectionStr, clientId)
		}
		cmd := make([]string, len(args))
		copy(cmd, args)
		if *cscEnabled || *useRuedis {
			var invalidationFunction func([]rueidis.RedisMessage) = nil
			if *cscEnabled {
				invalidationFunction = onInvalidations
			}
			clientOptions := rueidis.ClientOption{
				InitAddress:         []string{connectionStr},
				Username:            *username,
				Password:            *password,
				AlwaysPipelining:    false,
				AlwaysRESP2:         alwaysRESP2,
				DisableCache:        !*cscEnabled,
				BlockingPoolSize:    0,
				PipelineMultiplex:   -1,
				RingScaleEachConn:   1,
				ReadBufferEachConn:  1024,
				WriteBufferEachConn: 1024,
				CacheSizeEachConn:   *cscSizeBytes,
				OnInvalidations:     invalidationFunction,
				ForceSingleClient:   !*clusterMode,
			}
			clientOptions.Dialer.KeepAlive = *clientKeepAlive

			if transport != nil {
				clientOptions.Dialer.Resolver = resolver
				transport.configureRueidis(&clientOptions)
			}

			ruedisClient, err = rueidis.NewClient(clientOptions)
			if err == nil {
				closeClients = append(closeClients, ruedisClient.Close)
			}
			cacheOptions := rueidis.CacheOptions{UseMultiExec: *cscUseMultiExec, UseServerPTTL: *cscUseMultiExec, ClientTTL: *cscDuration}

			if err != nil {
				recordSetupError(err)
				fatalf("Error creating rueidis client: %v", err)
			}
			if runReport != nil {
				runReport.observeServer(connectionStr, func() (string, error) {
					return ruedisClient.Do(benchmarkContext, ruedisClient.B().Info().Section("server").Build()).ToString()
				})
			}
			go benchmarkRoutine(radixStandalone, ruedisClient, *useRuedis, *cscEnabled, *multi, datapointsChan, *continueonerror, cmds, cdf, *keyspacelen, *datasize, samplesPerClient, *loop, int(*debug), &wg, cmdKeyplaceHolderPos, cmdDataplaceHolderPos, cmdReadOnly, useRateLimiter, rateLimiter, *waitReplicas, *waitReplicasMs, *pipelineSize, &cacheOptions)
		} else {
			// legacy radix code with shared connection pools for better pipeline performance
			if *clusterMode {
				cluster = getOSSClusterConn(connectionStr, opts, 1)
				client := cluster
				closeClients = append(closeClients, func() { client.Close() })
				observeRadixServer(connectionStr, cluster)
				go benchmarkRoutine(cluster, ruedisClient, *useRuedis, *cscEnabled, *multi, datapointsChan, *continueonerror, cmds, cdf, *keyspacelen, *datasize, samplesPerClient, *loop, int(*debug), &wg, cmdKeyplaceHolderPos, cmdDataplaceHolderPos, cmdReadOnly, useRateLimiter, rateLimiter, *waitReplicas, *waitReplicasMs, *pipelineSize, nil)
			} else {
				// Use shared connection pool for better pipeline performance
				if sharedRadixPools[connectionStr] == nil {
					// Calculate optimal pool size based on pipeline size and clients
					poolSize := int(*clients)
					pool := getStandaloneConn(connectionStr, opts, uint64(poolSize))
					sharedRadixPools[connectionStr] = pool
					closeClients = append(closeClients, func() { pool.Close() })
				}
				radixStandalone = sharedRadixPools[connectionStr]
				observeRadixServer(connectionStr, radixStandalone)
				go benchmarkRoutine(radixStandalone, ruedisClient, *useRuedis, *cscEnabled, *multi, datapointsChan, *continueonerror, cmds, cdf, *keyspacelen, *datasize, samplesPerClient, *loop, int(*debug), &wg, cmdKeyplaceHolderPos, cmdDataplaceHolderPos, cmdReadOnly, useRateLimiter, rateLimiter, *waitReplicas, *waitReplicasMs, *pipelineSize, nil)
			}
		}

		// delay the creation for each additional client
		if !benchmarkDelay(*betweenClientsDelay) {
			break
		}
	}

	tick := time.NewTicker(time.Duration(client_update_tick) * time.Second)
	_, startT, endT, duration, _, _, _, messageRateTs, cacheRateTs, cacheInvalidationsTs, percentilesTs := updateCLI(tick, *numberRequests, *loop, datapointsChan, int(*clients))
	messageRate := float64(totalCommands) / float64(duration.Seconds())
	CSCHitRate := float64(totalCached) / float64(duration.Seconds())
	CSCInvalidationRate := float64(totalCachedInvalidations) / float64(duration.Seconds())
	avgMs := float64(latencies.Mean()) / 1000.0
	p50IngestionMs := float64(latencies.ValueAtQuantile(50.0)) / 1000.0
	p95IngestionMs := float64(latencies.ValueAtQuantile(95.0)) / 1000.0
	p99IngestionMs := float64(latencies.ValueAtQuantile(99.0)) / 1000.0

	fmt.Printf("\n")
	fmt.Printf("#################################################\n")
	fmt.Printf("Total Duration %.3f Seconds\n", duration.Seconds())
	fmt.Printf("Total Errors %d\n", totalErrors)
	fmt.Printf("Throughput summary: %.0f requests per second\n", messageRate)
	fmt.Printf("                    %.0f CSC Hits per second\n", CSCHitRate)
	fmt.Printf("                    %.0f CSC Evicts per second\n", CSCInvalidationRate)
	fmt.Printf("Latency summary (msec):\n")
	fmt.Printf("    %9s %9s %9s %9s\n", "avg", "p50", "p95", "p99")
	fmt.Printf("    %9.3f %9.3f %9.3f %9.3f\n", avgMs, p50IngestionMs, p95IngestionMs, p99IngestionMs)

	stopBenchmark()
	wg.Wait()
	for _, closeClient := range closeClients {
		closeClient()
	}
	tick.Stop()
	testResult := NewTestResult("", uint(*clients), uint64(*rps)).SetUsedRandomSeed(*seed)
	testResult.FillDurationInfo(startT, endT, duration)
	testResult.OverallClientLatencies = percentilesTs
	testResult.OverallCommandRate = messageRateTs
	testResult.OverallCSCHitRate = cacheRateTs
	testResult.OverallCSCInvalidationRate = cacheInvalidationsTs
	_, overallLatencies := generateLatenciesMap(latencies, duration)
	testResult.Totals = overallLatencies
	if runReport != nil {
		runReport.finish(testResult, "")
	} else {
		saveJsonResult(testResult, *jsonOutFile)
	}

}

func updateCLI(tick *time.Ticker, message_limit uint64, loop bool, datapointsChan chan datapoint, totalClients int) (bool, time.Time, time.Time, time.Duration, uint64, uint64, uint64, []float64, []float64, []float64, []map[string]float64) {
	var currentErr uint64 = 0
	var currentCount uint64 = 0
	var currentCachedCount uint64 = 0
	start := time.Now()
	prevTime := time.Now()
	prevMessageCount := uint64(0)
	prevMessageCached := uint64(0)
	previousCachedInvalidations := uint64(0)
	messageRateTs := []float64{}
	cacheRateTs := []float64{}
	cacheInvalidationsTs := []float64{}
	percentilesTs := []map[string]float64{}
	var dp datapoint
	fmt.Printf("%26s %7s %25s %25s %7s %25s %25s %25s %25s\n", "Test time", " ", "Total Commands", "Total Errors", "", "Command Rate", "CSC Hits/sec", "CSC Invalidations/sec", "p50 lat. (msec)")
	for {
		select {
		case dp = <-datapointsChan:
			{
				latencies.RecordValue(dp.duration_ms)
				latenciesTick.RecordValue(dp.duration_ms)
				if !dp.success {
					currentErr++
				}
				if dp.cachedEntry {
					currentCachedCount++
				}
				currentCount++
			}
		case <-tick.C:
			{
				totalCommands += currentCount
				totalCached += currentCachedCount
				totalErrors += currentErr
				currentErr = 0
				currentCount = 0
				currentCachedCount = 0
				now := time.Now()
				took := now.Sub(prevTime)
				messageRate := float64(totalCommands-prevMessageCount) / float64(took.Seconds())
				InvalidationMessageRate := float64(totalCachedInvalidations-previousCachedInvalidations) / float64(took.Seconds())
				CacheHitRate := float64(totalCached-prevMessageCached) / float64(took.Seconds())
				completionPercentStr := "[----%]"
				if !loop {
					completionPercent := float64(totalCommands) / float64(message_limit) * 100.0
					completionPercentStr = fmt.Sprintf("[%3.1f%%]", completionPercent)
				}
				errorPercent := float64(totalErrors) / float64(totalCommands) * 100.0
				p50 := float64(latencies.ValueAtQuantile(50.0)) / 1000.0

				if prevMessageCount == 0 && totalCommands != 0 {
					start = time.Now()
				}
				if totalCommands != 0 {
					messageRateTs = append(messageRateTs, messageRate)
					cacheRateTs = append(cacheRateTs, CacheHitRate)
					cacheInvalidationsTs = append(cacheInvalidationsTs, InvalidationMessageRate)
					_, perTickLatencies := generateLatenciesMap(latenciesTick, took)
					percentilesTs = append(percentilesTs, perTickLatencies)
					latenciesTick.Reset()
				}

				prevMessageCount = totalCommands
				prevMessageCached = totalCached
				previousCachedInvalidations = totalCachedInvalidations
				prevTime = now

				fmt.Printf("%25.0fs %s %25d %25d [%3.1f%%] %25.0f %25.0f %25.0f %25.3f\t", time.Since(start).Seconds(), completionPercentStr, totalCommands, totalErrors, errorPercent, messageRate, CacheHitRate, InvalidationMessageRate, p50)
				fmt.Printf("\r")
				//w.Flush()
				if message_limit > 0 && totalCommands >= uint64(message_limit) && !loop {
					end := time.Now()
					return true, start, end, time.Since(start), totalCommands, totalCached, totalErrors, messageRateTs, cacheRateTs, cacheInvalidationsTs, percentilesTs
				}

				break
			}

		case <-benchmarkContext.Done():
			totalCommands += currentCount
			totalCached += currentCachedCount
			totalErrors += currentErr
			fmt.Println("\nreceived Ctrl-c - shutting down")
			end := time.Now()
			return true, start, end, time.Since(start), totalCommands, totalCached, totalErrors, messageRateTs, cacheRateTs, cacheInvalidationsTs, percentilesTs
		}
	}
}
