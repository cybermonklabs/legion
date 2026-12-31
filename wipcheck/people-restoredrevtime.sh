#!/usr/bin/env bash
# people-restoredrevtime.sh BASE ROUNDS: the exact failing line under the new fault, then the test of BASE and the extended one in turn, with where each run waited longest
set -uo pipefail
export GOMAXPROCS=8 PYTHONDONTWRITEBYTECODE=1
base=$1 rounds=$2 bad=0 root=$PWD
fault=packages/envoy/internal/login/people/testdata/mutants/nats-people-older-revision-is-no-loss.patch
files=(packages/envoy/cmd/cipherd/dispatch_cuts_live_test.go packages/envoy/cmd/cipherd/dispatch_loss_live_test.go)
report() { printf 'REVTIME_%s_EXIT %d\n' "$1" "$2"; [ "$2" = 0 ] || bad=1; }
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --depth=1 origin "$base"; report BASE $?

git apply "$fault"; report PLANTED $?
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 10m -run '^TestOneLostProjectGetsNewAuthority$' ./cmd/cipherd/ >/tmp/revtime-fault.log 2>&1; rc=$?
echo "REVTIME_FAULT_TEST_EXIT $rc (1 is wanted)"; [ "$rc" = 1 ] || bad=1
grep -E 'was cut [0-9]|timed out|^ *--- |^(ok|FAIL|panic)|others-stay|_test\.go:[0-9]+: .*(admitted|refused)' /tmp/revtime-fault.log | cut -c1-300
git apply -R "$fault"; report REMOVED $?

go -C packages/envoy test -tags testhooks -c -o /tmp/extended.test ./cmd/cipherd/; report BUILD_extended $?
git show "$base:${files[0]}" >/tmp/base0.go && git show "$base:${files[1]}" >/tmp/base1.go
cp "${files[0]}" /tmp/ours0.go; cp "${files[1]}" /tmp/ours1.go
cp /tmp/base0.go "${files[0]}"; cp /tmp/base1.go "${files[1]}"
go -C packages/envoy test -tags testhooks -c -o /tmp/base.test ./cmd/cipherd/; report BUILD_base $?
cp /tmp/ours0.go "${files[0]}"; cp /tmp/ours1.go "${files[1]}"
git diff --quiet -- "${files[@]}"; report RESTORED $?

cat >/tmp/gaps.py <<'X'
import datetime, json, sys
name, path = sys.argv[1:]
seen, end = [], None
for line in open(path):
    try:
        event = json.loads(line)
    except ValueError:
        continue
    at = datetime.datetime.fromisoformat(event["Time"][:26].rstrip("Z").ljust(26, "0") if "." in event["Time"] else event["Time"][:19])
    if event["Action"] in ("pass", "fail") and event.get("Test"):
        end = (event["Action"], event["Elapsed"])
    if event["Action"] == "output" and event["Output"].strip():
        seen.append((at, event["Output"].strip()))
gaps = sorted(((b[0] - a[0]).total_seconds(), a[1][:110], b[1][:110]) for a, b in zip(seen, seen[1:]))[::-1][:4]
print(f"REVTIME {name} {end}")
if end and (end[0] == "fail" or end[1] > 22):
    for seconds, before, after in gaps:
        print(f"REVTIME_GAP {name} {seconds:.1f}s after <{before}> before <{after}>")
X
for i in $(seq "$rounds"); do
  for which in base extended; do
    (cd packages/envoy/cmd/cipherd && go tool test2json -t /tmp/$which.test -test.v=test2json -test.count=1 -test.timeout 5m -test.run '^TestOneLostProjectGetsNewAuthority$') >/tmp/revtime-$which-$i.json 2>&1
    python3 -I /tmp/gaps.py "$which-$i" /tmp/revtime-$which-$i.json; grep -q '"Action":"fail"' /tmp/revtime-$which-$i.json && { bad=1; grep -oE '"Output":".*(timed out|_test\.go:[0-9]+: ).*' /tmp/revtime-$which-$i.json | tail -4 | cut -c1-400; }
  done
done
cd "$root"
printf 'REVTIME_ALL_EXIT %d\n' "$bad"
exit "$bad"
