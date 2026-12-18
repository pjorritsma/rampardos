#!/bin/bash
# rtest.sh <image-tag> [go test args...]: build the test stage, then run
# go test in it with Mesa installed (the renderer needs EGL at runtime).
# Pass -tags renderer_integration for the integration tests.
# Exits with go test's status.
set -e
tag=$1; shift
cd "$(dirname "$0")/.."
# Not -q: it prints only the image id, so a failed build left just
# "ERROR: failed to build" with none of the log that says why. The
# build log goes to stderr, so stdout is still quiet on success.
docker build --target rampardos-test -t "$tag" . >/dev/null
# Quote each argument for the inner shell, so a -run regex with spaces
# stays one argument. sed, unlike grep -v, exits 0 when it filters every
# line, so pipefail reports go test's status alone.
args=$(printf ' %q' "$@")
docker run --rm "$tag" bash -o pipefail -c "apt-get update -qq >/dev/null && apt-get install -y -qq --no-install-recommends libegl1 libegl-mesa0 libgl1-mesa-dri sqlite3 >/dev/null 2>&1 && CGO_ENABLED=1 go test -count=1${args} 2>&1 | sed '/^time=/d'"
