# syntax=docker/dockerfile:1

# ================================
# Get Git commit SHA
# ================================
FROM alpine:3.20 AS git-info
RUN apk add --no-cache git
WORKDIR /repo
COPY .git/ .git/
# In a git worktree the context's .git is a pointer file into a gitdir
# outside the build context, so HEAD cannot be resolved; stamp "unknown"
# there instead of failing the build. CI builds from a full clone and
# still stamps the real SHA.
RUN git rev-parse HEAD > /git-commit.txt 2>/dev/null || echo unknown > /git-commit.txt

# ================================
# Build tippecanoe (for mbtiles combine/tile-join in admin)
# ================================
FROM alpine:3.20 AS tippecanoe-build

RUN apk add --no-cache build-base sqlite-dev sqlite-static zlib-dev zlib-static git bash

RUN git clone --depth 1 -b 1.36.0 https://github.com/mapbox/tippecanoe.git \
    && cd tippecanoe \
    && make -j$(nproc) LDFLAGS="-static -static-libgcc -static-libstdc++" \
    && make install \
    && mkdir -p /tippecanoe-out \
    && cp /usr/local/bin/tippecanoe* /usr/local/bin/tile-join /tippecanoe-out/ \
    && strip /tippecanoe-out/*

# ================================
# Build fontnik / build-glyphs (for font processing in admin)
# ================================
FROM debian:bookworm-slim AS fontnik-build
RUN apt-get update && apt-get install -y --no-install-recommends \
    build-essential python3 git ca-certificates curl zlib1g-dev \
    && rm -rf /var/lib/apt/lists/*
RUN curl -fsSL https://deb.nodesource.com/setup_20.x | bash - \
    && apt-get install -y nodejs \
    && rm -rf /var/lib/apt/lists/*
RUN if [ "$(dpkg --print-architecture)" = "arm64" ]; then \
    git clone --depth 1 -b fix-build-errors-node14 https://github.com/lenisko/node-fontnik.git /fontnik \
    && cd /fontnik \
    && mkdir .toolchain \
    && CC=gcc CXX=g++ CXXFLAGS="-Wno-error=maybe-uninitialized" \
       npm install --build-from-source --foreground-scripts; \
    else \
    mkdir -p /fontnik && cd /fontnik && npm install fontnik@0.7.4; \
    fi
# The arm64 from-source build leaves its toolchain, sources and dev
# dependencies behind (~270 MB, mostly mason_packages and aws-sdk). The
# addon build-glyphs loads is lib/binding/fontnik.node; build/ only holds
# an intermediate copy. On amd64 none of these paths exist.
RUN rm -rf \
        /fontnik/.git \
        /fontnik/.mason \
        /fontnik/.toolchain \
        /fontnik/mason_packages \
        /fontnik/build \
        /fontnik/src \
        /fontnik/test \
        /fontnik/bench \
        /fontnik/scripts \
        /fontnik/cloudformation \
        /fontnik/fonts \
        /fontnik/proto \
        /fontnik/package-lock.json \
        /fontnik/binding.gyp \
        /fontnik/common.gypi \
        /fontnik/local.env \
        /fontnik/node_modules/aws-sdk \
        /fontnik/node_modules/benchmark \
        /fontnik/node_modules/.cache \
    && find /fontnik/node_modules -type f \( -name "*.md" -o -name "*.ts" -o -name "*.map" -o -name "LICENSE*" -o -name "README*" -o -name "CHANGELOG*" \) -delete \
    && find /fontnik/node_modules -type d \( -name "test" -o -name "tests" -o -name "docs" -o -name "example" -o -name "examples" \) -exec rm -rf {} + 2>/dev/null || true
# The runtime takes its node from here so build-glyphs runs on the same
# Node ABI the addon was built against. node needs only libc, libstdc++
# and libgcc_s, which the runtime base provides at newer versions.
RUN cp /usr/bin/node /node-stripped && strip /node-stripped

# ================================
# Build Go binary
#
# The renderer is Linux-only by file suffix (gopool_linux.go), so a Linux
# build always includes it — there is no build tag to forget. The binding
# and the native library both come from the module proxy: the release's
# preset module (maplibre.org/maplibre-native-ffi/go-native/linux-gnu-*,
# imported in native_linux.go) carries maplibre-native-c as a static
# archive, so the binary links it in and there is no shared library to
# fetch, pin or ship.
#
# glibc-based golang:1.26, not alpine: the linux-gnu preset is built
# against glibc, and cgo must link against a compatible libc.
#
# No explicit --platform: buildx defaults to TARGETPLATFORM, which is
# what we want. CGO cross-compilation needs a per-arch toolchain we
# don't currently install, so under multi-arch builds QEMU runs the
# Go compile natively in each target arch.
# ================================
FROM golang:1.26 AS rampardos-build
ENV DEBIAN_FRONTEND=noninteractive
WORKDIR /src
COPY --from=git-info /git-commit.txt /git-commit.txt
COPY rampardos/go.mod rampardos/go.sum ./
# The binding and the preset that links the C library must come from the
# same release, or the program panics at startup naming both versions.
# Fail the build instead.
RUN set -eu; \
    want="$(go list -m -f '{{.Version}}' maplibre.org/maplibre-native-ffi)"; \
    for p in linux-gnu-x64 linux-gnu-arm64; do \
      got="$(go list -m -f '{{.Version}}' maplibre.org/maplibre-native-ffi/go-native/$p)"; \
      if [ "$want" != "$got" ]; then \
        echo "binding is $want but preset $p is $got" >&2; \
        echo "run: cd rampardos && go get maplibre.org/maplibre-native-ffi/go-native/$p@$want" >&2; \
        exit 1; \
      fi; \
    done; \
    echo "binding and presets at $want"
RUN go mod download
COPY rampardos/ ./
RUN GIT_COMMIT=$(cat /git-commit.txt) && \
    CGO_ENABLED=1 \
    go build -trimpath -tags nodynamic \
    -ldflags="-s -w -X github.com/lenisko/rampardos/internal/version.gitCommitFromLdflags=${GIT_COMMIT}" \
    -o /out/rampardos ./cmd/server

# ================================
# Test stage — vet + unit tests with the native library linked.
#
# Built as its own target so CI can run it without producing an image, and
# based on rampardos-build so it inherits the source and the module cache,
# making it a cheap layer on top of a cache hit.
#
# This is the only place the renderer tests can run: the renderer is
# Linux-only, so `go test ./...` on a developer Mac silently skips the
# whole package.
# ================================
FROM rampardos-build AS rampardos-test
RUN CGO_ENABLED=1 go vet ./...
RUN CGO_ENABLED=1 go test -count=1 -race ./...

# ================================
# Final runtime image
# ================================
# The runtime glibc must cover the symbol versions the Go binary picks up
# from rampardos-build (golang:1.26, Debian trixie, glibc 2.41); with the
# static maplibre-native-c linked in it references nothing newer than
# GLIBC_2.35. Ubuntu 24.04 ships glibc 2.39.
FROM --platform=$TARGETPLATFORM ubuntu:24.04 AS runtime
WORKDIR /app

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
    ca-certificates \
    # The binary links only libc, libm and libgcc_s; maplibre-native-c
    # is statically linked and dlopens libEGL.so.1 at runtime. Mesa's EGL
    # with the llvmpipe software DRI driver renders fully headless. GL
    # entry points come through EGL, so no libGLESv2/libGL is needed.
    # SQLite is compiled into both the Go driver and the C library, and
    # build-glyphs needs only libc/libstdc++, so no image, network or
    # database libraries are installed.
    libegl1 libegl-mesa0 libgl1-mesa-dri \
 && rm -rf /var/lib/apt/lists/*

# Tippecanoe binaries (tile-join for mbtiles operations)
COPY --from=tippecanoe-build /tippecanoe-out/ /usr/local/bin/

# Fontnik (build-glyphs for font processing), with the node it was built
# against — build-glyphs is the only Node consumer left in the image.
COPY --from=fontnik-build /node-stripped /usr/bin/node
COPY --from=fontnik-build /fontnik /app/fontnik
RUN if [ -x /app/fontnik/bin/build-glyphs ]; then \
      ln -s /app/fontnik/bin/build-glyphs /usr/local/bin/build-glyphs; \
    else \
      ln -s /app/fontnik/node_modules/.bin/build-glyphs /usr/local/bin/build-glyphs; \
    fi

# Go binary
COPY --from=rampardos-build /out/rampardos /app/rampardos

# Create directories
RUN mkdir -p Cache/Tile Cache/Static Cache/StaticMulti Cache/Marker Cache/Regeneratable \
    TileServer/Fonts TileServer/Styles TileServer/Datasets Templates Markers

# Software rasterisation via Mesa llvmpipe — there is no GPU on the host.
ENV LIBGL_ALWAYS_SOFTWARE=1
ENV MESA_GL_VERSION_OVERRIDE=3.3
# No display server: the library's GPU device opens Mesa's
# surfaceless EGL platform itself, so neither Xvfb, DISPLAY nor
# EGL_PLATFORM is needed.
# Every renderer thread (mbgl's, llvmpipe's, ~100 in all) allocates
# through glibc malloc. Two arenas held RSS flat under worker churn but
# made renders contend on malloc even one at a time: p50 ~11% and p99
# ~15% slower than 64 on an 8-vCPU bench. The churn growth that cap was
# added for (~10 MB per retired worker at 64) is handled instead by a
# malloc_trim after each worker teardown (releaseNativeMemory). 64 is
# glibc's own default on 8 cores; the fixed value bounds larger hosts.
ENV MALLOC_ARENA_MAX=64
# The Go-side counterpart. With GOGC=100 the heap grows to ~2x the live
# set before collecting, and freed spans return to the OS only slowly. A
# soft limit makes the GC collect and scavenge as the heap nears it. Keep
# it comfortably above COMPOSITE_IMAGE_CACHE_MB plus TILE_IMAGE_CACHE_MB
# and the count-bounded marker image cache, or the GC runs continuously.
# Override per deployment; see #34.
ENV GOMEMLIMIT=1GiB
EXPOSE 9000

ENTRYPOINT ["/app/rampardos"]
