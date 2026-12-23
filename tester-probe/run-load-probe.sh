#!/usr/bin/env bash
# run-load-probe.sh <commit> <pr number> <label>: the tester's throwaway live probe of #12476's load
# route at <commit>, in the scratch clone, then the comparison of the commits it read with git's.
# Reads GitHub only; writes no Dispatch state. The control at 98018bb4 uses run-probe.sh (the
# direct read, as the cap fix alone has no load route).
set -u
C=$1; N=$2; L=$3
D=$TMPDIR/tester-i8661; S=$D/src; O=$D/out; mkdir -p "$O"
info=$(cd / && gh api "repos/cybermonklabs/legion/pulls/$N" --jq '"\(.base.sha) \(.head.sha) \(.commits)"') || exit 2
read -r BASE HEAD COUNT <<< "$info"
echo "PR #$N base=$BASE head=$HEAD commits=$COUNT (GitHub's count; 10000 is its cap)" | tee "$O/$L.pr.txt"
cd "$S" && git -c advice.detachedHead=false checkout -q "$C" || exit 2
git fetch -q --filter=blob:none --no-tags https://github.com/cybermonklabs/legion "refs/pull/$N/head:refs/probe/$N" || exit 2
[ "$(git rev-parse "refs/probe/$N")" = "$HEAD" ] || { echo "fetched head is not $HEAD"; exit 2; }
git cat-file -e "$BASE^{commit}" 2>/dev/null || git fetch -q --filter=blob:none --no-tags https://github.com/cybermonklabs/legion "$BASE" || exit 2
cp "$D/probe/zz_tester_live_load_probe_test.go" packages/envoy/internal/dispatch/delivery/
token=$(cd / && gh auth token) || exit 2
(cd packages/envoy && TESTER_LIVE_PROBE_TOKEN=$token TESTER_LIVE_PROBE_PR=$N TESTER_LIVE_PROBE_BASE=$BASE TESTER_LIVE_PROBE_HEAD=$HEAD TESTER_LIVE_PROBE_OUT=$O/$L GOWORK=off GOMAXPROCS=2 \
  go test -count=1 -v -timeout 15m -run '^TestTesterLiveProbeOfTheLoadRoute$' ./internal/dispatch/delivery/ > "$O/$L.gotest.log" 2>&1; echo "go test exit=$?" >> "$O/$L.gotest.log")
rm -f packages/envoy/internal/dispatch/delivery/zz_tester_live_load_probe_test.go
{
  echo "git merge-base --all $BASE $HEAD: $(git merge-base --all "$BASE" "$HEAD" | tr '\n' ' ')"
  git rev-list "$BASE..$HEAD" | sort > "$O/$L.git.txt"
  echo "git rev-list $BASE..$HEAD: $(wc -l < "$O/$L.git.txt") commits"
  echo "probe's distinct listed shas: $(grep -c . "$O/$L.shas.txt")"
  echo "in git, not read: $(comm -23 "$O/$L.git.txt" "$O/$L.shas.txt" | wc -l); read, not in git: $(comm -13 "$O/$L.git.txt" "$O/$L.shas.txt" | wc -l)"
  echo "sets equal: $(cmp -s "$O/$L.git.txt" "$O/$L.shas.txt" && echo yes || echo no)"
} | tee "$O/$L.git-compare.txt"
grep -E '^\s*PROBE|^(--- |ok|FAIL|go test exit)' "$O/$L.gotest.log" | sed 's/^ *//' | grep -vE 'PROBE compare .*page=[0-9]' | head -60
