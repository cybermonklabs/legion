#!/usr/bin/env bash
set -euo pipefail
export GOMAXPROCS=4 GOMEMLIMIT=5GiB GOFLAGS=-p=2
go -C packages/daemon test ./internal/launcher -vet=off -count=1 -v -timeout=3m -run '^(TestClaudeKeeperFailedSourceSaveCannotRestoreTheOldPrefixAfterARewrite|TestClaudeKeeperAcquisitionMarksAnUnreadableLocalFileIncompleteBeforeRestore)$'
