#!/bin/bash
# judge.sh : compiles the tree's tests as they stand into judge.test and plays the mailbox's search from each start on the unbroken code
cd /legion/scratch/tmp/infra9024-r12.Vz7asB/box/packages/envoy
flock --close /legion/scratch/tmp/infra9024-compile6.lock env GOFLAGS="-p=2 -buildvcs=false" GOMEMLIMIT=2GiB go test -vet=off -c -gcflags=-e -overlay /legion/scratch/tmp/core62/gaps/v46/one/o.json -o /legion/scratch/tmp/core62/gaps/v46/judge.test ./nativeclient; echo "compiled $?"
cd /legion/scratch/tmp/core62/gaps/v46; python3 starts.py $PWD/judge.test -; echo done
