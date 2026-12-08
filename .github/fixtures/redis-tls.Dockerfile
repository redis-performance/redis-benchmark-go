# Test fixture with tls-groups and OpenSSL's standardized hybrid group.
FROM golang:1.25-trixie@sha256:2c4c60ef415fbfa5e90300722293bef36c5e63fae17570ce18f580af933dbd73
ARG REDIS_REV=58954a2c900ad7456b1e65365e450a059faee9e4
ARG REDIS_SHA256=1a49de30ab86228c77fa68555ed4421e7b88e40cc27c791e0c2ae7ad74fe1873
RUN set -eu; \
    apt-get update -qq; \
    apt-get install -y --no-install-recommends libssl-dev openssl pkg-config; \
    pkg-config --atleast-version=3.5 openssl; \
    cd /tmp; \
    curl --retry 3 -fsSL "https://codeload.github.com/redis/redis/tar.gz/$REDIS_REV" -o redis.tar.gz; \
    echo "$REDIS_SHA256  redis.tar.gz" | sha256sum --check; \
    tar -xzf redis.tar.gz; \
    make -C "redis-$REDIS_REV" -j2 BUILD_TLS=yes MALLOC=libc OPTIMIZATION=-O2 redis-server; \
    make -C "redis-$REDIS_REV" -j2 BUILD_TLS=yes MALLOC=libc OPTIMIZATION=-O2 redis-cli; \
    cp "redis-$REDIS_REV/src/redis-server" "redis-$REDIS_REV/src/redis-cli" /usr/local/bin; \
    rm -rf "redis-$REDIS_REV" redis.tar.gz
