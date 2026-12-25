#!/bin/bash
WS=/legion/scratch/tmp/ws-rs
C=$TMPDIR/rs-ctl
D=packages/envoy/internal/fanout/controls
LOCK=/legion/scratch/tmp/impl8633s.xL862g/build.lock
cd "$WS" || exit 2
unset GOFLAGS

mk() {
	name=$1 file=$2
	{ cat; echo; diff -u --label "a/$file" --label "b/$file" "$file" "$C/$name.go"; } > "$D/$name.patch"
	git apply --check "$D/$name.patch" && echo "apply-ok $name"
}
mk raw-cut-override packages/envoy/internal/fanout/protocol/heads.go <<'EOF'
Control raw-cut-override of the resolver's pair (f-resolver part 1): headState keeps its override
from the head's raw registration_seq over the pair the resolver gives, so a context whose birth
pair names a position of a replaced identity takes no copy between its resolved pair and that raw
position, and no copy names it.
It must fail TestEligibilityCopyStampsAndRebuildUseTheResolversPair:
  go -C packages/envoy test -tags natslive -count=1 -timeout 120s -run '^TestEligibilityCopyStampsAndRebuildUseTheResolversPair$' ./internal/fanout/protocol/
EOF
mk new-pair-marker-ignored packages/envoy/internal/fanout/protocol/route.go <<'EOF'
Control new-pair-marker-ignored of the marker at a new pair (f-resolver part 6): a head whose
resolution moves its registration's pair moves the context's cut and appends no registration
marker at the new pair, so a library never learns the context starts there.
It must fail TestAMarkerAtANewPairStartsTheContextAtThatPair:
  go -C packages/envoy test -tags natslive -count=1 -timeout 120s -run '^TestAMarkerAtANewPairStartsTheContextAtThatPair$' ./internal/fanout/protocol/
EOF
mk marker-on-lost-head packages/envoy/internal/fanout/protocol/route.go <<'EOF'
Control marker-on-lost-head of the context_unknown marker (f-resolver part 4): a head that carries
lost owes a context_unknown marker in each mailbox of its session, as an unknown resolution does,
though the loss mark's own report already tells the library of the loss.
It must fail TestALostHeadStoresNoMarker:
  go -C packages/envoy test -tags natslive -count=1 -timeout 120s -run '^TestALostHeadStoresNoMarker$' ./internal/fanout/protocol/
EOF
mk context-unknown-copy-id-per-attempt packages/envoy/internal/fanout/protocol/route.go <<'EOF'
Control context-unknown-copy-id-per-attempt of the context_unknown marker (f-resolver part 4): each
decision of a loss derives its loss identity with a nonce of its own, so the markers' copy ids are
not derived from the loss alone, and an owner that decides the loss's head again after a lost
acknowledgement stores a second marker set for the same loss.
It must fail TestAnUnknownContextStoresOneContextUnknownMarkerInEachMailboxForEachLoss:
  go -C packages/envoy test -tags natslive -count=1 -timeout 300s -run '^TestAnUnknownContextStoresOneContextUnknownMarkerInEachMailboxForEachLoss$' ./internal/fanout/store/
EOF
mk restore-marks-applied-only packages/envoy/internal/fanout/store/recovery.go <<'EOF'
Control restore-marks-applied-only of stream_replaced on a restored identity (f-resolver part 5):
the stream_replaced marker of a replaced identity of ENVOY_NOTIFICATIONS goes only into the
contexts the partition had applied as registered, so a context whose head key holds a
registration, a follow, an unfollow, a retirement or a loss mark the partition never applied gets
none.
It must fail TestARestoredIdentityMarksEveryContextWhoseHeadHoldsARecord:
  go -C packages/envoy test -tags natslive -count=1 -timeout 300s -run '^TestARestoredIdentityMarksEveryContextWhoseHeadHoldsARecord$' ./internal/fanout/store/
EOF

echo "### gofmt -w then -l"
gofmt -w packages/envoy/internal/fanout/store/heads.go packages/envoy/internal/fanout/store/recovery.go
gofmt -l packages/envoy/internal/fanout/protocol packages/envoy/internal/fanout/store packages/envoy/internal/fanout/scan packages/envoy/internal/fanout/fanouttest
echo "### vet scan"
flock -o -w 3600 $LOCK go -C packages/envoy vet -tags natslive ./internal/fanout/scan/ 2>&1 | tail -20
echo "vet scan exit ${PIPESTATUS[0]}"
echo "### vet protocol store fanouttest"
flock -o -w 3600 $LOCK go -C packages/envoy vet -tags natslive ./internal/fanout/protocol/ ./internal/fanout/store/ ./internal/fanout/fanouttest/ 2>&1 | tail -20
echo "vet rest exit ${PIPESTATUS[0]}"
echo "### commit and push in the background"
jj -R "$WS" commit -m 'wip(ResolverRest): parts (4), (1) and (5) rebuilt with controls and BUILD entries' 2>&1 | tail -2
setsid nohup bash -c 'timeout 1800 jj -R /legion/scratch/tmp/ws-rs git push --remote origin --change @- > $TMPDIR/rs-push2.log 2>&1; echo $? >> $TMPDIR/rs-push2.log' </dev/null >/dev/null 2>&1 &
echo "### done"
