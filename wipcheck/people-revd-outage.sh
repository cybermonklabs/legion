#!/usr/bin/env bash
# people-revd-outage.sh short|full|broken: the case dispatch-outage from the uncommitted tree; broken is the short form with the hub's old rule
set -uo pipefail
export PYTHONDONTWRITEBYTECODE=1
form=$1; out=$(mktemp -d); began=$SECONDS; own=()
[ "$form" = full ] || own=(--short)
[ "$form" != broken ] || patch -p1 -s --batch --forward <packages/envoy/internal/cipher/projectaccess/testdata/mutants/nats-people-hub-serves-a-kept-full-alone.patch || exit 9
LEGION_E2E_CASE_RECEIPTS=$out/receipts bash scripts/e2e/login-dispatch-follower.sh --case dispatch-outage "${own[@]}" --evidence-dir "$out/evidence" >"$out/log" 2>&1
status=$?
grep -vE '^\s*$|INFO|WARN|^FOLLOWER|^\{' "$out/log" | cut -c1-500 | tail -40
grep -E '^FOLLOWER' "$out/log" | grep -E '"kind":"(configuration|source|moment|ended)"' | cut -c1-420
python3 - "$out/evidence/events.jsonl" <<'PY'
import collections, json, sys
seen = collections.defaultdict(collections.Counter)
for line in open(sys.argv[1]):
    row = json.loads(line)
    if row["kind"] == "login":
        seen[row["loss"], row["who"]][row["moment"], "in" if row["admitted"] else row["reason"]] += 1
for key, counts in sorted(seen.items()):
    print("REVD_LOGINS", *key, " ".join(f"{moment}:{answer}={n}" for (moment, answer), n in counts.items()))
PY
cat "$out/evidence/summary.json"
printf 'REVD_OUTAGE %s exit %d after %ss with the build, receipt "%s"\n' "$form" "$status" "$((SECONDS - began))" "$(cat "$out/receipts" 2>/dev/null)"
grep -E '^(---|ok|PASS|FAIL|    ---)' "$out/log"
exit "$status"
