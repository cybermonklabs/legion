#!/usr/bin/env bash
set -uo pipefail
. .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"
b() { "$tools/bazel" --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx3g "$@"; }
D=packages/envoy/cmd/dispatch; F=$D/results_rules_attempts_e2e_test.go; L=//packages/envoy/cmd/dispatch:results_rules_attempts_test; bad=0
go -C packages/envoy vet ./cmd/dispatch; printf 'ATTEMPTS_VET_EXIT %d\n' "$?"
cp wipcheck/zz_late_delivery.go.txt $D/zz_late_delivery_test.go
go -C packages/envoy test -count=1 -v -run '^TestZZLateDelivery$' ./cmd/dispatch 2>&1 | grep -aE '^LATE|^(---|ok|FAIL|PASS)|zz_late|\.go:[0-9]+' | cut -c1-300; printf 'ATTEMPTS_LATE_EXIT %d\n' "${PIPESTATUS[0]}"; rm $D/zz_late_delivery_test.go
run() { b test --config=ci --noshow_progress --test_output=errors "$@" $L > out.txt 2>&1; local rc=$?; grep -aE '^//|Executed|results_rules_attempts_e2e_test.go:[0-9]+: for|--- FAIL' out.txt | cut -c1-420 | sort -u | head -12; return $rc; }
run --runs_per_test=3; printf 'ATTEMPTS_REPAIRED_EXIT %d\n' "$?"
cp $F keep.go; python3 - "$F" <<'P'
import sys; p=sys.argv[1]; s=open(p).read(); a='rulesWorkflowRunWebhook(rulesRepo, foldHead, 0, "completed", push))\n'; assert s.count(a)==1
open(p,'w').write(s.replace(a,a+'		post(t, "workflow_run", rulesWorkflowRunWebhook(rulesRepo, foldHead, 0, "completed", attemptsWorkflowRun(folding, 5, attemptsMainFlow, "push", 1, attemptsAt("09:55:00"))))\n'))
P
run; printf 'ATTEMPTS_EXTRA_EXIT %d\n' "$?"
cp keep.go $F; python3 - "$F" <<'P'
import sys; p=sys.argv[1]; s=open(p).read(); a='		post(t, "workflow_run", rulesWorkflowRunWebhook(rulesRepo, foldHead, 0, "completed", push))\n'; assert s.count(a)==1
open(p,'w').write(s.replace(a,''))
P
run; printf 'ATTEMPTS_MISSING_EXIT %d\n' "$?"
cp keep.go $F; rm keep.go; b run --noshow_progress --jobs=6 --spawn_strategy=local //:gazelle > gz.txt 2>&1; printf 'ATTEMPTS_GAZELLE_EXIT %d\n' "$?"; git status --short -- packages | head
