# redis-benchmark-go

[![codecov](https://codecov.io/gh/redis-performance/redis-benchmark-go/graph/badge.svg?token=5B3WJTDAWP)](https://codecov.io/gh/redis-performance/redis-benchmark-go)
[![Docker Pulls](https://img.shields.io/docker/pulls/redis/redis-benchmark-go)](https://hub.docker.com/r/redis/redis-benchmark-go)
[![CI](https://github.com/redis-performance/redis-benchmark-go/actions/workflows/build.yml/badge.svg)](https://github.com/redis-performance/redis-benchmark-go/actions/workflows/build.yml)

## Overview

This repo contains code to mimic redis-benchmark capabilities in go. 


## Getting Started

### Download Standalone binaries ( no Golang needed )

If you don't have go on your machine and just want to use the produced binaries you can download the following prebuilt bins:

https://github.com/redis-performance/redis-benchmark-go/releases/latest

Here's how: 

**Linux**

x86
```
wget -c https://github.com/redis-performance/redis-benchmark-go/releases/latest/download/redis-benchmark-go-linux-amd64.tar.gz -O - | tar -xz

# give it a try
./redis-benchmark-go --help
```

arm64
```
wget -c https://github.com/redis-performance/redis-benchmark-go/releases/latest/download/redis-benchmark-go-linux-arm64.tar.gz -O - | tar -xz

# give it a try
./redis-benchmark-go --help
```

**OSX**

x86
```
wget -c https://github.com/redis-performance/redis-benchmark-go/releases/latest/download/redis-benchmark-go-darwin-amd64.tar.gz -O - | tar -xz

# give it a try
./redis-benchmark-go --help
```

arm64
```
wget -c https://github.com/redis-performance/redis-benchmark-go/releases/latest/download/redis-benchmark-go-darwin-arm64.tar.gz -O - | tar -xz

# give it a try
./redis-benchmark-go --help
```

**Windows**
```
wget -c https://github.com/redis-performance/redis-benchmark-go/releases/latest/download/redis-benchmark-go-windows-amd64.tar.gz -O - | tar -xz

# give it a try
./redis-benchmark-go --help
```

### Installation in a Golang env

The easiest way to get and install the benchmark utility with a Go Env is to use
`go get` and then `go install`:
```bash
# Fetch this repo
go get github.com/redis-performance/redis-benchmark-go
cd $GOPATH/src/github.com/redis-performance/redis-benchmark-go
make
```

## Docker

Pre-built Docker images are available on Docker Hub:

```bash
docker pull redis/redis-benchmark-go:latest
docker run --rm redis/redis-benchmark-go --help
```

Images are built for `linux/amd64` and `linux/arm64`.

## Usage of redis-benchmark-go

```
$ redis-benchmark-go --help
Usage of redis-benchmark-go:
  -a string
    	Password for Redis Auth.
  -c uint
    	number of clients. (default 50)
  -d uint
    	Data size of the expanded string __data__ value in bytes. The benchmark will expand the string __data__ inside an argument with a charset with length specified by this parameter. The substitution changes every time a command is executed. (default 3)
  -debug int
    	Client debug level.
  -h string
    	Server hostname. (default "127.0.0.1")
  -l	Loop. Run the tests forever.
  -multi
    	Run each command in multi-exec.
  -n uint
    	Total number of requests (default 10000000)
  -oss-cluster
    	Enable OSS cluster mode.
  -p int
    	Server port. (default 12000)
  -r uint
    	keyspace length. The benchmark will expand the string __key__ inside an argument with a number in the specified range from 0 to keyspacelen-1. The substitution changes every time a command is executed. (default 1000000)
  -random-seed int
    	random seed to be used. (default 12345)
  -resp int
    	redis command response protocol (2 - RESP 2, 3 - RESP 3) (default 2)
  -rps int
    	Max rps. If 0 no limit is applied and the DB is stressed up to maximum.
  -v	Output version and exit
  -wait-replicas int
    	If larger than 0 will wait for the specified number of replicas.
  -wait-replicas-timeout-ms int
    	WAIT timeout when used together with -wait-replicas. (default 1000)
```

## Sample output - Rate limited example. 1000 Keys, 100K commands, @10K RPS

```
$ redis-benchmark-go -r 1000 -n 100000 --rps 10000  hset __key__ f1 __data__
Total clients: 50. Commands per client: 2000 Total commands: 100000
Using random seed: 12345
                 Test time                    Total Commands              Total Errors                      Command Rate           p50 lat. (msec)
                        9s [100.0%]                    100000                       282 [0.3%]                   9930.65                      0.22	
#################################################
Total Duration 9.001 Seconds
Total Errors 282
Throughput summary: 11110 requests per second
Latency summary (msec):
          p50       p95       p99
        0.224     0.676     1.501
```

## Sample output - Rate limited SET + WAIT example. 39M Keys, 500K commands, @5K RPS

```
$ redis-benchmark-go -p 6379 -r 39000000 -n 500000 -wait-replicas 1 -wait-replicas-timeout-ms 500 --rps 5000 SET __key__ __data__
IPs [127.0.0.1]
Total clients: 50. Commands per client: 10000 Total commands: 500000
Using random seed: 12345
                 Test time                    Total Commands              Total Errors                      Command Rate           p50 lat. (msec)
                       99s [100.0%]                    500000                         0 [0.0%]                   2574.08                      0.28      
#################################################
Total Duration 99.000 Seconds
Total Errors 0
Throughput summary: 5051 requests per second
Latency summary (msec):
          avg       p50       p95       p99
        0.377     0.275     0.703     2.459
```

## Sample output - 10M commands

```
$ redis-benchmark-go -p 20000 --debug 1  hset __key__ f1 __data__
  Total clients: 50. Commands per client: 200000 Total commands: 10000000
  Using random seed: 12345
                   Test time                    Total Commands              Total Errors                      Command Rate           p50 lat. (msec)
                         42s [100.0%]                  10000000                         0 [0.0%]                 172737.59                      0.17      
  #################################################
  Total Duration 42.000 Seconds
  Total Errors 0
  Throughput summary: 238094 requests per second
  Latency summary (msec):
            p50       p95       p99
          0.168     0.403     0.528
```


## Sample output - running in loop mode ( Ctrl+c to stop )

```
$ redis-benchmark-go -p 20000 --debug 1 -l  hset __key__ f1 __data__
Running in loop until you hit Ctrl+C
Using random seed: 12345
                 Test time                    Total Commands              Total Errors                      Command Rate           p50 lat. (msec)
^C                     10s [----%]                   2788844                         0 [0.0%]                 254648.64                      0.16       
received Ctrl-c - shutting down

#################################################
Total Duration 10.923 Seconds
Total Errors 0
Throughput summary: 274843 requests per second
Latency summary (msec):
          p50       p95       p99
        0.162     0.372     0.460
```

# Client side Caching benchmark

Client side caching was introduced in [version v1.0.0](https://github.com/redis-performance/redis-benchmark-go/releases/tag/v1.0.0) of this tool and requires the usage of the rueidis vanilla client.
This means that for using CSC you need to use a minimum of 2 extra flags on your benchmark, namely `-rueidis -csc`.

Bellow you can find all flags that control CSC behaviour:

```
  -csc
        Enable client side caching
  -csc-per-client-bytes int
        client side cache size that bind to each TCP connection to a single redis instance (default 134217728)
  -csc-ttl duration
        Client side cache ttl for cached entries (default 1m0s)
  -rueidis
        Use rueidis as the vanilla underlying client.
```

If you take the following benchmark command
```
$ ./redis-benchmark-go -rueidis -csc -n 2 -r 1 -c 1  -p 6379 GET key
```


The above example will send the following command to redis in case of cache miss:

```
//  CLIENT CACHING YES
//  MULTI
//  PTTL k
//  GET k
//  EXEC
```
If the key's TTL on the server is smaller than the client side TTL, the client side TTL will be capped.

On the second command execution for the same client, the command won't be issued to the server as visible bellow on the CSC Hits/sec column.


```
$ ./redis-benchmark-go -rueidis -csc -n 2 -r 1 -c 1  -p 6379 GET key
IPs [127.0.0.1]
Total clients: 1. Commands per client: 2 Total commands: 2
Using random seed: 12345
                 Test time                    Total Commands              Total Errors                      Command Rate              CSC Hits/sec     CSC Invalidations/sec           p50 lat. (msec)
                        0s [100.0%]                         2                         0 [0.0%]                         2                         1                         0                     0.002  
#################################################
Total Duration 0.000 Seconds
Total Errors 0
Throughput summary: 19218 requests per second
                    9609 CSC Hits per second
                    0 CSC Evicts per second
Latency summary (msec):
          avg       p50       p95       p99
        0.379     0.002     0.756     0.756

```

and as visible by the following server side monitoring during the above benchmark.

```
$ redis-cli monitor
OK
1695911011.777347 [0 127.0.0.1:56574] "HELLO" "3"
1695911011.777366 [0 127.0.0.1:56574] "CLIENT" "TRACKING" "ON" "OPTIN"
1695911011.777738 [0 127.0.0.1:56574] "CLIENT" "CACHING" "YES"
1695911011.777748 [0 127.0.0.1:56574] "MULTI"
1695911011.777759 [0 127.0.0.1:56574] "PTTL" "key"
1695911011.777768 [0 127.0.0.1:56574] "GET" "key"
1695911011.777772 [0 127.0.0.1:56574] "EXEC"
```

## CSC invalidations

When a key is modified by some client, or is evicted because it has an associated expire time, 
or evicted because of a maxmemory policy, all the clients with tracking enabled that may have the key cached,
are notified with an invalidation message.

This can represent a large amount of invalidation messages per second going through redis in each second. 
On the sample benchmark bellow, with 50 clients, doing 5% WRITES and 95% READS on a keyspace length of 10000 Keys, 
we've observed more than 50K invalidation messages per second and only 20K CSC Hits per second even on this read-heavy scenario. 

The goal of this CSC measurement capacibility is to precisely help you understand the do's and dont's on CSC and when it's best to use or avoid it. 

```
$ ./redis-benchmark-go -p 6379  -rueidis -r 10000 -csc -cmd "SET __key__ __data__" -cmd-ratio 0.05 -cmd "GET __key__" -cmd-ratio 0.95 --json-out-file results.json
IPs [127.0.0.1]
Total clients: 50. Commands per client: 200000 Total commands: 10000000
Using random seed: 12345
                 Test time                    Total Commands              Total Errors                      Command Rate              CSC Hits/sec     CSC Invalidations/sec           p50 lat. (msec)
                      125s [100.0%]                  10000000                         0 [0.0%]                     25931                      9842                     16777                     0.611  
#################################################
Total Duration 125.002 Seconds
Total Errors 0
Throughput summary: 79999 requests per second
                    20651 CSC Hits per second
                    54272 CSC Evicts per second
Latency summary (msec):
          avg       p50       p95       p99
        0.620     0.611     1.461     2.011
2023/09/28 15:36:13 Saving JSON results file to results.json
```
## TLS 1.3 handshake comparisons

Building requires **Go 1.25 or later**. Both the default Radix client and
`--rueidis` use Go `crypto/tls`. TLS measurements run at physical connection
setup, outside the Redis command timing path. Plaintext runs do not create a TLS
recorder.

| Flag | Meaning |
| --- | --- |
| `--tls` | Enable TLS and handshake reporting, including when no group is specified. |
| `--cacert ca.pem` | Verify the server against this PEM CA bundle; otherwise use system roots. |
| `--cert client.pem --key client.key` | Present a client certificate for mTLS. Both files are required. |
| `--tls-groups X25519` | Require exactly this TLS 1.3 group. Also accepts `X25519MLKEM768`. Lists are rejected to prevent fallback. |
| `--tls-version TLSv1.3` | Set both minimum and maximum protocol versions. `TLSv1.2` is also supported. A group or expected TLS 1.3 suite implies exact TLS 1.3. |
| `--tls-ciphersuites TLS_AES_128_GCM_SHA256` | **Validate** one negotiated TLS 1.3 suite and fail on mismatch. This no longer claims to select TLS 1.3 suites: Go does not expose that control. Enforce the identical suite on the server for a matched comparison. |
| `--tls-ciphers TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256` | Select TLS 1.2 ciphers, as before. Unknown cipher names now fail instead of silently using defaults. |
| `--tls-percentiles 50,95,99,99.9` | Choose handshake latency percentiles, in microseconds. Insufficient samples produce `N/A` in text and `null` in JSON. |

For TLS 1.2, `--tls-ciphers` accepts suites in Go's secure cipher-suite list.
Explicit legacy suites classified as insecure by the toolchain now return an
error during configuration. Omitting the flag retains Go's defaults.

TLS settings require `--tls`. Ordinary TLS without explicit groups or versions
retains Go's default negotiation. `--insecure` remains available for compatibility;
comparisons that claim certificate verification must omit it. Hostnames are retained
for SNI and certificate verification, including when a custom `--nameserver` is
used. Discovered cluster nodes must advertise identities covered by their own
certificates.

### Matched runs against an existing server

Use an existing TLS endpoint whose Redis build supports `tls-groups` and whose
crypto library supports `X25519MLKEM768`. A Redis version number alone does not
establish these capabilities. Check the actual server build, configuration and
negotiated group; older builds may reject `tls-groups` entirely. Keep one classical
certificate (for example ECDSA P-256), exact TLS 1.3, the same AEAD suite, dataset,
client/server hardware, topology and workload fixed. On the server, enforce
`tls-protocols TLSv1.3` and `tls-ciphersuites TLS_AES_128_GCM_SHA256`, and allow both
comparison groups or use otherwise identical single-group endpoints.

These Bash commands use the same endpoint and workload and change only the group:

```bash
HOST=redis.example.test
PORT=6379
COMMON=(--tls --cacert ca.pem --cert client.pem --key client.key
        -h "$HOST" -p "$PORT" --tls-version TLSv1.3
        --tls-ciphersuites TLS_AES_128_GCM_SHA256
        --tls-percentiles 50,95,99,99.9 --random-seed 12345
        -c 50 -n 100000 -r 10000 -d 256 --resp 3)

./redis-benchmark-go "${COMMON[@]}" --tls-groups X25519 \
  --json-out-file classical.json SET 'bench:__key__' __data__
./redis-benchmark-go "${COMMON[@]}" --tls-groups X25519MLKEM768 \
  --json-out-file hybrid.json SET 'bench:__key__' __data__
```

Omit both client certificate flags if the server does not require mTLS. Repeat the
pair with `--rueidis` added to **both** commands to compare the other client. Do not
compare one client's classical result with the other client's hybrid result.
Alternate run order and repeat runs; neither network noise nor dataset/cache state
is controlled by changing the TLS group. The existing per-worker random generators
are time-seeded; `--random-seed` does not guarantee identical command/key streams.
Record the server's `INFO server`, Redis
commit/build, OpenSSL version and active providers, server architecture, certificate
algorithm, TLS configuration, and session policy alongside each result. `INFO server`
does not expose the linked TLS library/provider; inspect the server deployment for
that evidence. The client includes its toolchain, architecture, dependency versions,
workload flags and best-effort `INFO server` from each seed endpoint in JSON. INFO
permission failures are recorded as unavailable and do not abort the workload.

### Workload-specific comparisons

For each scenario below, apply the same changes to **both** commands above:

- **Steady pooled writes:** keep the commands as shown. Command throughput and
  command latency mostly measure reuse of established connections, not handshake
  cost. With 50 clients, high handshake percentiles will often be unavailable.
- **Cold connection bursts:** use `-c 1000 -n 1000`, then repeat complete runs.
  Optionally set `--between-clients-duration 1ms` identically in both runs to spread
  client construction. There is no per-command reconnect flag. Pools can create
  more physical connections than logical benchmark clients; use observed samples.
- **Pipelined writes:** use the default Radix client and add `-P 64`. Pipeline size
  changes command batching, not the number of handshakes per command.
- **Transactions or replication acknowledgement:** add `-multi`, or add
  `--wait-replicas 1 --wait-replicas-timeout-ms 1000` against the same primary/replica
  topology. Compare each workload separately. Radix executes these operations on a
  reserved connection individually, including when `-P` is also supplied.
- **Client-side caching:** use `--rueidis --csc --resp 3 -r 10000` and replace the
  trailing SET command with `--cmd 'SET bench:__key__ __data__' --cmd-ratio 0.05
  --cmd 'GET bench:__key__' --cmd-ratio 0.95`. Keep cache size, TTL, preloaded data and
  optional `--csc-use-multi-exec` identical.
- **OSS Cluster:** add `--oss-cluster` to each run, using the same seed and shard
  layout. Discovery, per-node pools, and replacement connections use the same TLS
  settings and recorder. Every advertised node must be reachable and verifiable.

### Reading the results

Requested group/version/suite are separate from the first observed negotiated
protocol, suite, group and certificate algorithm. Go 1.25 exposes the negotiated
group through `tls.ConnectionState.CurveID`; unavailable values are explicitly
labelled. A single requested group prevents silent classical fallback. Use a
single-group server or independent server/capture evidence when validating a server
build's group support.

Handshake totals count **actual physical handshakes**, including pool expansion,
cluster discovery and replacements. They are not logical reconnect counts. Full,
resumed and failed handshakes are separate counters; TCP failures, suite mismatches,
Redis command errors and command transport errors are reported separately. A suite
mismatch occurs after a successful cryptographic handshake and is counted separately
from handshake failures. Client session caching is disabled, so ordinary runs create
full handshakes. The recorder can distinguish resumed connections if a future client
configuration enables caching.

Handshake timing excludes TCP dial time and Redis authentication/commands. Percentile
samples contain successful handshakes. p99 needs at least 100 observations and p99.9
at least 1,000 **in the population being reported**, including each one-second bucket;
p100 and the exact observed maximum remain useful for small runs. The shared recorder
retains bounded one-second outcome history and reports omitted older outcomes while
keeping lifetime totals. These buckets are printed with the final report, not as a
live per-second stream. The JSON `TLS` object contains the recorder snapshot.

Final reports are written after clients close, including on Ctrl-C or SIGTERM. Terminal
connection or command failures print partial TLS statistics before the fatal message
and write partial JSON when `--json-out-file` is set. Configuration errors rejected
before a recorder exists have no handshake samples. A command error in a batch is
counted as an error outcome for that batch; it is not a count of individual Redis
error replies inside MULTI/EXEC or a pipeline.

### Integration tests

`make test` runs the existing Go test framework, the supplied `internal/tlsbench`
handshake tests, and CLI/client integration tests. The original plaintext suite uses
`REDIS_TEST_HOST=host:port` and optionally `REDIS_TEST_PASSWORD`. It flushes its test
database, so use a disposable Redis instance.

TLS integration tests create per-run ECDSA CA/server/client certificates and disposable
Docker Redis instances on independent ports. They exercise both clients, verified
TLS/mTLS, hostname rejection, TLS 1.2, suite validation, pipelines, MULTI, WAIT, CSC,
a three-node TLS cluster, forced connection replacement, error exits and Ctrl-C.
Docker must be available; set `REDIS_TLS_REQUIRED=1` to make its absence an error.

```bash
# Ordinary TLS paths run against this image by default.
REDIS_TEST_HOST=127.0.0.1:16379 REDIS_TLS_REQUIRED=1 make test

# Build the pinned Redis/OpenSSL fixture used by CI.
docker build --tag benchmark-redis-tls:local \
  --file .github/fixtures/redis-tls.Dockerfile .github/fixtures

# Require native single-group endpoint tests, including mismatches.
REDIS_TEST_HOST=127.0.0.1:16379 REDIS_TLS_REQUIRED=1 \
  REDIS_TLS_IMAGE=benchmark-redis-tls:local \
  REDIS_TLS_REQUIRE_GROUPS=1 make test
```

The default `redis:8.6` image is not assumed to implement `tls-groups`: those specific
endpoint tests report a skip unless a capable image is supplied. Strict mode makes
that missing capability fail. CI builds the pinned fixture in
[.github/fixtures/redis-tls.Dockerfile](.github/fixtures/redis-tls.Dockerfile) and enables
strict mode. Real Redis behind a verified, single-group Go TLS termination endpoint
also runs both groups through the CLI workloads and mismatch checks. Those tests and the
common module's Go TLS tests do not establish native Redis `tls-groups` support. No Redis source changes are required or made by this repository.
