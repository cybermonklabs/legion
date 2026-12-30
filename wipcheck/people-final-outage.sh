#!/usr/bin/env bash
# people-final-outage.sh: the case dispatch-outage in its full form of eleven real minutes, both losses side by side, with the evidence kept under /work/follower-evidence
set -uo pipefail
export PYTHONDONTWRITEBYTECODE=1 GOMAXPROCS=8 LEGION_FOLLOWER_RUN_CPUS=8 LEGION_FOLLOWER_RUN_MEMORY=14Gi
out=/work/follower-evidence; mkdir -p "$out"
LEGION_E2E_CASE_RECEIPTS=$out/receipts bash scripts/e2e/login-dispatch-follower.sh --case dispatch-outage --evidence-dir "$out/outage" >"$out/command.log" 2>&1; rc=$?
grep -aE '^FOLLOWER' "$out/command.log" | grep -E '"kind":"(configuration|source|moment|ended)"' | cut -c1-420
python3 - "$out/outage/events.jsonl" <<'PY'
import collections, json, sys
seen = collections.defaultdict(collections.Counter)
for line in open(sys.argv[1]):
    row = json.loads(line)
    if row["kind"] == "login":
        seen[row["loss"], row["who"]][row["moment"], "in" if row["admitted"] else row["reason"]] += 1
for key, counts in sorted(seen.items()):
    print("FINAL_LOGINS", *key, " ".join(f"{moment}:{answer}={n}" for (moment, answer), n in counts.items()))
PY
grep -aE '^( *---|ok|PASS|FAIL|panic|login-dispatch-follower:)' "$out/command.log" | cut -c1-600
cat "$out/outage/summary.json"; echo "FINAL_OUTAGE_COMMIT $(cat "$out/outage/candidate-commit")"; echo "FINAL_OUTAGE_RECEIPT $(cat "$out/receipts" 2>/dev/null)"
printf 'FINAL_OUTAGE_EXIT %d\n' "$rc"; exit "$rc"
