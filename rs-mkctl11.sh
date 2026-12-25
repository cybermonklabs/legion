#!/bin/bash
WS=/legion/scratch/tmp/ws-rs
C=/legion/scratch/tmp/rs-ctl11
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
LIVE=TestABucketRestoreUnderAWriterHoldStopsALiveOwnersCopiesUntilItsHeadsLand
WITNESS=TestAThirdRowPairOfAConfirmedRegistrationIsWrittenAsItsWitness
LOST=TestEverySourceAnUnknownStateKeepsFromAContextIsCountedContextLost
ROUTER=TestARestartBelowTheFirstSequenceRoutesByEachContextsHeadKey

rm -f "$D/start-seeds-from-current-head.patch"

mk start-reads-no-head-key "Control start-reads-no-head-key of f-resolver part (9): a start below ENVOY_NOTIFICATIONS' first
sequence reads no head key, waits for no value to land and sets no context at the first retained
source, so a registration whose record left the stream copies nothing.
It must fail $SET:
  $T -timeout 300s -run '^$SET\$' ./internal/fanout/scan/" \
  $F/scan/partition.go $C/sra.go

mk head-in-force-before-its-record "Control head-in-force-before-its-record of f-resolver part (9): a start below the first sequence
puts a head whose change a retained record names in force from the first retained source, so the
context takes copies before that record.
It must fail $SET:
  $T -timeout 300s -run '^$SET\$' ./internal/fanout/scan/" \
  $F/protocol/heads.go $C/hif.go

mk unknown-until-ignores-its-record "Control unknown-until-ignores-its-record of f-resolver part (9): a start's unknown state takes no
record, the one of its head's change included, so the context stays unknown.
It must fail $LOST, its row of a start's unknown state:
  $T -timeout 300s -run '^$LOST\$' ./internal/fanout/protocol/" \
  $F/protocol/heads.go $C/uir.go

mk unknown-state-not-counted "Control unknown-state-not-counted of fanout-v-eligibility: a source that an unknown state keeps
from a context, of a loss mark, an unknown resolution or a start's unknown state, counts no
context_lost where the core steps it.
It must fail $LOST:
  $T -timeout 300s -run '^$LOST\$' ./internal/fanout/protocol/" \
  $F/protocol/route.go $C/unc.go

mk start-copies-before-landing "Control start-copies-before-landing of f-resolver part (9): a start below the first sequence sets
each context at the first retained source without waiting for the head values it read to land, so
a follow whose record lands later counts as in force from the first retained source, and no start
wait is stored.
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

mk bucket-restore-not-read-after-hold "Control bucket-restore-not-read-after-hold of f-resolver part (9): a live owner reads no epoch of
the bucket's source after a writer hold, so after a restore of the bucket alone it copies before a
value written after the restore has landed.
It must fail $LIVE:
  $T -timeout 300s -run '^$LIVE\$' ./internal/fanout/scan/" \
  $F/scan/partition.go $C/bnr.go

mk witness-not-written "Control witness-not-written of f-resolver part (6): a partition owner that gets the result for a
confirmed registration from the resolver's third or fourth row acts on that pair with no witness
record.
It must fail $WITNESS:
  $T -timeout 300s -run '^$WITNESS\$' ./internal/fanout/scan/" \
  $F/scan/partition.go $C/wnw.go

mk router-view-not-set-at-start "Control router-view-not-set-at-start of f-resolver part (9) on the read-once arm: the router reads
no head key at its start and keeps its view as its checkpoint left it, so a context whose
registration left the stream is routed none of its topic's sources.
It must fail $ROUTER:
  $T -timeout 300s -run '^$ROUTER\$' ./internal/fanout/router/" \
  $F/router/route.go $C/rvn.go
echo "### done"
