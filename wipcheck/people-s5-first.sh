#!/bin/bash
# The build of the proxy, and then the requests package whole.
cd packages/envoy || exit 1
go build ./internal/cipher/proxy/ ; echo "BUILD_EXIT $?"
go vet ./internal/cipher/requests/ ; echo "VET_EXIT $?"
cd ../..
bash wipcheck/people-losscipher-fixgo.sh ./internal/cipher/requests/
