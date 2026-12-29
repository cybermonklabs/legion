#!/usr/bin/env bash
set -euo pipefail
export GOMAXPROCS=4 GOMEMLIMIT=5GiB GOFLAGS=-p=2
go -C packages/daemon test ./internal/launcher -vet=off -count=1 -v -timeout=3m -run '^(TestClaudeKeeperFailedSourceSaveCannotRestoreTheOldPrefixAfterARewrite|TestClaudeKeeperAcquisitionMarksAnUnreadableTranscriptIncompleteBeforeRestore)$'
go -C packages/daemon test ./internal/claudelaunch -vet=off -count=1 -v -timeout=1m -run '^TestArgvIsTheStartThatThePluginKnows$'
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
bun packages/contracts/scripts/gen-api.ts
(cd packages/claude-envoy && bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline tests/transcript-sources.test.ts -t "the session that Legion's bridge started is known|a list that a pod's launcher marked is not whole|an equal start syncs an entry that another hook has not made durable yet")
