#!/usr/bin/env bash
# people-losscipher-fixgo.sh PACKAGES...: people-losscipher-go.sh after a vet with the tags testhooks and multiprocess
set -uo pipefail; export GOMAXPROCS=12
go -C packages/envoy vet -tags 'testhooks multiprocess' ./... >/tmp/v3.log 2>&1; rc=$?; grep -v '^#' /tmp/v3.log | cut -c1-300 | head -40; echo "LOSS_VET_multiprocess_EXIT $rc"
bash wipcheck/people-losscipher-go.sh "$@"
