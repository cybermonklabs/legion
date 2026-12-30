#!/bin/sh
# Builds and plays everything; the whole output is the result. Run it in this folder, laid at packages/envoy/nativeclient/leaseplay.
cd "$(dirname "$0")" || exit 1
export GOWORK=off GOFLAGS=-buildvcs=false
gofmt -w part second-line
exec go run ./run
