#!/bin/bash
# red.sh PATTERN : compiles my tree as it stands and plays the named cases
cd /legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy
flock --close /legion/scratch/tmp/infra9024-compile6.lock env GOFLAGS="-p=2 -buildvcs=false" GOMEMLIMIT=2GiB go test -vet=off -c -gcflags=-e -o /legion/scratch/tmp/core62/gaps/v46/red.test ./nativeclient || { echo "build failed"; exit 1; }
cd nativeclient; ulimit -v 5000000; timeout 60 /legion/scratch/tmp/core62/gaps/v46/red.test -test.run "$1" -test.v 2>&1 | grep -v '^===' | cut -c1-260; echo "red over"
