#!/usr/bin/env bash
# fullrun.sh HEAD TAG STAGE...: start the tester's full set at HEAD (Verification v26), stage by stage: heads (1 but
# the group Jobs, and 3), audit (the group Jobs), controls (4). No fetch: HEAD must be in the clone.
#  1. Head targets, one --bazel Job each (lists/TAG-head.txt from headlist.py): c-list's three labels, the two period-cap targets, the topology targets (c-rows,
#     c-apply-wait). LABELS_EXTRA (space-separated labels) adds c-messages' fake-clock unit-test targets.
#  2. The store audit's targets in group Jobs of 4 CPUs, one test at a time (auditjob; c-switch, c-messages), and
#     the nine per-merge targets together in one --bazel Job at --cpus 4 (c-list).
#  3. --sh Jobs: c-list's query, cquery and inventory (clist-query.sh); c-owning's listing (cowning-query.py); the
#     topology list at HEAD (c-rows). cowning-pkgs.py and bin/queue-pkgs start c-owning's Jobs from the listing.
#  4. The controls: carried onto HEAD (rebase-ctl.sh, carry.py), mapped (mkctl-targets.py), the git-only checks,
#     one octopus push, then their Jobs and the topology list at the two row-removal controls.
set -u
d=$TMPDIR/tester9444
R=/legion/workspaces/cybermonklabs/legion/infra-9444
H=$1 TAG=$2; shift 2
STAGES=" $* "
stage() { [[ $STAGES == *" $1 "* ]]; }
SLOTS=${RT_SLOTS:-24}
export RT_SLOTS=$SLOTS
cd "$d" || exit 2
B=$(git -C "$R" merge-base origin/main "$H")
echo "HEAD $H BASE $B"
git -C wt3 checkout -q --detach -f "$H" && git -C wt3 clean -qfd || exit 2
groups=$(python3 bin/auditgroups.py "$TAG" "${GROUP:-16}")
sh() { setsid nohup bin/shjob "$@" > /dev/null 2>&1 & }
L='cd packages/envoy && go run ./infra/cmd/envoy-infra topology list --json > /tmp/list.json; rc=$?; cat /tmp/list.json; python3 -c "import json; print(\"NAMES\", [x[\"name\"] for x in json.load(open(\"/tmp/list.json\"))[\"stores\"]])"; exit $rc'
CL="echo $(base64 -w0 bin/clist-query.sh) | base64 -d > /tmp/clist.sh && bash /tmp/clist.sh $B"
if stage heads; then
python3 bin/headlist.py "$H" "$TAG" || exit 2
for l in //packages/envoy/cmd/listener:listener_period_cap_test //packages/envoy/cmd/dispatch:dispatch_period_cap_test //packages/envoy/cmd/listener:listener_missing_store_line_test //packages/envoy/cmd/dispatch:dispatch_missing_stream_line_test ${LABELS_EXTRA:-}; do
  n=$(echo "$l" | sed 's#//packages/envoy/##; s#[/:]#-#g')
  echo "$TAG-$n $H $l" >> "lists/$TAG-head.txt"
done
sh "$TAG-clist" "$H" 16Gi "$CL"
bin/head2.sh "$H" "$B" "$TAG" &
BZ='. .github/scripts/ci-tools.sh && mkdir -p /tmp/bzbin && ci_tools_fetch bazelisk /tmp/bzbin/bazel && chmod +x /tmp/bzbin/bazel && export PATH=/tmp/bzbin:$PATH BAZEL=bazel'
sh "$TAG-cowning-query" "$H" 12Gi "$BZ && echo $(base64 -w0 bin/cowning-query.py) | base64 -d > /tmp/cwq.py && python3 /tmp/cwq.py $B"
sh "$TAG-topology-list" "$H" 8Gi "$L"
setsid nohup bin/ninejob "$TAG-nine" "$H" "lists/$TAG-nine.txt" > /dev/null 2>&1 &
setsid nohup env MAX="$SLOTS" bin/queue "lists/$TAG-head.txt" > "logs/queue-$TAG-head.out" 2>&1 &
fi
if stage audit; then
for g in $groups; do setsid nohup bin/auditjob "$(basename "$g" .txt)" "$H" "$g" > /dev/null 2>&1 & sleep 20; done &
fi
pkill -f 'bin/autoretry.py'
setsid nohup python3 bin/autoretry.py "$TAG" "k$TAG" >> logs/autoretry.out 2>&1 &
if stage controls; then
grep -v -E '^(apply-base-command|scope-holdrecord|list-tag-mgx) ' ctl-names.txt > "ctl-names-$TAG.txt"
bin/rebase-ctl.sh "ctl-names-$TAG.txt" "$H" "ctl-commits-$TAG.txt" | tee "logs/rebase-$TAG.out"
conflicts=$(awk '$1=="CONFLICT"{print $2}' "logs/rebase-$TAG.out")
python3 bin/carry.py "$H" "ctl-commits-$TAG.txt" apply-base-command $conflicts || exit 2
python3 bin/newctl.py "$H" "ctl-commits-$TAG.txt" | tee "logs/newctl-$TAG.out" | grep -E 'STALE|faults?:'
python3 bin/mkctl-targets.py "$H" "k$TAG" "ctl-commits-$TAG.txt" "lists/k$TAG-ctl.txt" | tee "logs/mkctl-$TAG.out" | grep -E 'UNMAPPED|control jobs'
bin/gitchecks.sh "$H" "gitchecks-$TAG" "ctl-commits-$TAG.txt" | tee "logs/gitchecks-$TAG.out" | cut -c1-300
ps=()
while read -r n c; do ps+=(-p "$c"); done < "ctl-commits-$TAG.txt"
o=$(git -C "$R" -c user.name=tester -c user.email=tester@invalid commit-tree "$(git -C "$R" rev-parse "$H^{tree}")" "${ps[@]}" -m "scratch: INFRA-9444 tester controls at $H, one ref holding each (never merge)")
s=$(date +%s)
git -C "$R" push origin "+$o:refs/heads/scratch/INFRA-9444-tester-t$TAG-controls" > "logs/push-$TAG.log" 2>&1
echo "push rc=$? $(( $(date +%s) - s ))s octopus $o of $(( ${#ps[@]} / 2 )) controls"
setsid nohup env MAX="$SLOTS" bin/queue "lists/k$TAG-ctl.txt" > "logs/queue-k$TAG-ctl.out" 2>&1 &
c() { awk -v n="$1" '$1==n{print $2}' "ctl-commits-$TAG.txt"; }
sh "k$TAG-rows-no-mergestate" "$(c rows-no-mergestate)" 8Gi "$L"
sh "k$TAG-rows-no-presence" "$(c rows-no-presence)" 8Gi "$L"
for n in clist-filters clist-compat clist-inventory-moderate clist-inventory-shards; do sh "k$TAG-$n" "$(c $n)" 16Gi "$CL"; done
echo "queued $(date -u +%T)"
fi
