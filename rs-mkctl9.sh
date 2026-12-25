#!/bin/bash
WS=/legion/scratch/tmp/ws-rs
C=/legion/scratch/tmp/rs-ctl9
D=$WS/packages/envoy/internal/fanout/controls
F=packages/envoy/internal/fanout
T="go -C packages/envoy test -tags natslive -count=1"
cd "$WS" || exit 2

diffof() {
  diff -u --label "a/$1" --label "b/$1" "$WS/$1" "$2"
}

mk() {
  local name=$1 header=$2
  shift 2
  {
    printf '%s\n\n' "$header"
    while [ $# -gt 0 ]; do
      diffof "$1" "$2"
      shift 2
    done
  } > "$D/$name.patch"
  git apply --check "$D/$name.patch" && echo "apply-ok $name" || echo "APPLY-FAILS $name"
}

SET=TestARestartBelowTheFirstSequenceSetsEachContextAtTheFirstRetainedSource
LAND=TestAStartBelowTheFirstSequenceCopiesNothingUntilItsHeadValuesLand
BUCKET=TestABucketRestoreReadsEveryHeadKeyBeforeACopy

mk start-reads-no-head-key "Control start-reads-no-head-key of f-resolver part (9): a start below ENVOY_NOTIFICATIONS' first
sequence reads no head key, waits for no value to land and sets no context at the first retained
source, so a registration whose record left the stream copies nothing.
It must fail $SET:
  $T -timeout 300s -run '^$SET\$' ./internal/fanout/scan/" \
  $F/scan/partition.go $C/sra.go

mk start-seeds-from-current-head "Control start-seeds-from-current-head of f-resolver part (9): a start below the first sequence
sets each context at the first retained source to its current head, so a follow whose record the
stream retains copies the sources before that record.
It must fail $SET:
  $T -timeout 300s -run '^$SET\$' ./internal/fanout/scan/" \
  $F/protocol/heads.go $C/ssc.go

mk start-copies-before-landing "Control start-copies-before-landing of f-resolver part (9): a start below the first sequence sets
each context at the first retained source without waiting for the head values it read to land, so
a follow whose record lands later copies the source stored before it, and no start wait is stored.
It must fail $LAND:
  $T -timeout 300s -run '^$LAND\$' ./internal/fanout/scan/" \
  $F/scan/partition.go $C/scl.go

mk start-wait-restarts-at-takeover "Control start-wait-restarts-at-takeover of f-resolver part (9): an owner that recovers a start wait
an earlier owner began counts envoy_fanout_landing_wait_seconds{wait=\"start\"} from its own start.
It must fail $LAND at replica C's first reading of the series:
  $T -timeout 300s -run '^$LAND\$' ./internal/fanout/scan/" \
  $F/scan/partition.go $C/swr.go

mk bucket-restore-reads-no-head-key "Control bucket-restore-reads-no-head-key of f-resolver part (9): after a restore of
envoy_context_records the start reads no head key and copies before a value written after the
restore has landed.
It must fail $BUCKET:
  $T -timeout 300s -run '^$BUCKET\$' ./internal/fanout/scan/" \
  $F/scan/partition.go $C/brr.go
echo "### done"
