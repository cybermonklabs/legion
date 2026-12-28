set -u; mkdir -p /work/evidence; W=$(mktemp -d); cd packages/envoy; D=internal/dispatch; A=$D/api; L=cmd/listener
names() { grep -hoE '^func Test\w+' "$@" 2>/dev/null | sed 's/func //' | sort -u | paste -sd'|'; }
echo "SF gofmt [$(gofmt -l internal cmd | head -n 5)]"
( for v in "" e2e multiprocess twobuild; do go vet -tags "$v" ./... > "/work/evidence/vet-$v.log" 2>&1; echo "SF vet [$v] RC=$?"; grep -E '\.go:[0-9]+:[0-9]+' "/work/evidence/vet-$v.log" | head -n 12 | sed 's/^/SF > /'; done ) & v=$!
one() { n=$1; d=$2; re=$3; b=$W/$(echo $d | tr / _).test; [ -x $b ] || go test -c -o $b ./$d > /work/evidence/$n.build 2>&1 || { echo "SF $n BUILD FAILED"; head -n 15 /work/evidence/$n.build | sed 's/^/SF > /'; return; }; (cd $d && $b -test.v -test.timeout 30m -test.run "$re") > /work/evidence/$n.log 2>&1; rc=$?; echo "SF $n RC=$rc pass=$(grep -acE '^--- PASS' /work/evidence/$n.log) fail=$(grep -acE '^--- FAIL' /work/evidence/$n.log) skip=$(grep -acE '^--- SKIP' /work/evidence/$n.log) slowest: $(grep -aoE '^--- (PASS|FAIL): \w+ \([0-9.]+s\)' /work/evidence/$n.log | sed -E 's/^--- \w+: (\w+) \(([0-9.]+)s\)/\2 \1/' | sort -rn | head -n 3 | tr '\n' ' ')"; grep -aE '^ *--- FAIL' /work/evidence/$n.log | head -n 25 | sed 's/^/SF /'; [ $rc = 0 ] || grep -aE '_test.go:[0-9]+: |panic:' /work/evidence/$n.log | grep -v storetest: | head -n 16 | cut -c1-420 | sed 's/^/SF > /'; }
one refs $D/refs .
one guard $A "^($(names $A/ownerless_comment_*_test.go $A/message_replay_release1_test.go $A/release1_*_test.go $A/post_delete_later_release_test.go))\$"
one reference $A "^($(names $A/references_*test.go $A/reference_*test.go $A/item_blocks_test.go $A/artifact_items_test.go))\$"
one census $A "^($(names $A/issue_key_census_test.go $A/issue_key_window_test.go $A/issue_p0_scope_test.go $A/transaction_rule_test.go))\$"
one model $D/model .
one outbox $D/outbox .
one relay $A "^($(names $A/relay_intent*_test.go $A/message_queue_publish_test.go $A/comment_deliver*_test.go $A/comment_mentions_test.go $A/delivery_intents_*_test.go $A/delivery_sweep*_test.go $A/delivery_queued_test.go $A/stopped_agent_delivery_test.go $A/status_change*_test.go))\$"
one listener $L "^($(names $L/role_late_forward_retry_test.go $L/role_keep_frames_test.go $L/dispatch_kept_role_test.go $L/edge_dispatch_payload_test.go $L/private_frames_test.go $L/dispatch_kept_second_mention_test.go $L/handed_direct_message_test.go $L/copy_scope_test.go $L/private_access_test.go $L/origin_readers_agree_test.go))\$"
one contracts internal/contracts .
one events $D/events .
one sessionanswers $D/sessionanswers .
one frameprojects internal/frameprojects .
one roleframe internal/roleframe .
for p in asof graphstore routes deliveryaudit; do one $p $D/$p .; done
one retry cmd/dispatch "^TestARetryOfAMentionGoesOutInItsOwnMode\$"
wait $v
bash scripts/code-rules-vet.sh > /work/evidence/rules.log 2>&1; echo "SF rules RC=$?"
echo "SF end"
