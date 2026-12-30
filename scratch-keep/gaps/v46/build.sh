#!/bin/bash
# v46/build.sh OUT OVERLAY : one compile of my own tree, under the shared lock
cd /legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy
flock --close /legion/scratch/tmp/infra9024-compile6.lock env GOFLAGS="-p=2 -buildvcs=false" GOMEMLIMIT=2GiB go test -vet=off -c -overlay "${2:-/legion/scratch/tmp/core62/gaps/one/o.json}" -o "$1" ./nativeclient
