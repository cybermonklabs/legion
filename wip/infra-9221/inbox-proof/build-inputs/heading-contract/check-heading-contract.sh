#!/usr/bin/env bash
set -euo pipefail
: "${LEGION_TEST_PG_DSN:?}"
root=$PWD
out=/work/heading-contract-results
stage=$(mktemp -d "${TMPDIR:?}/w19-heading-contract.XXXXXXXX")
base=fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44
headed=866dedea4a5c5acf97e7c408dbd9d13cd82313c7
fixtures=packages/envoy/internal/dispatch/api/testdata/v1-member-bytes
mkdir -p "$out"
tar -xf /work/in/w19 -C "$stage"
[[ $(git rev-parse HEAD) == "$base" ]]
git update-index --refresh
git diff --exit-code HEAD --
printf 'W19_HEADING_CONTRACT_BASE %s %s\n' "$base" "$(git write-tree)" | tee "$out/verdict"

capture() (
  local mode=$1
  shift
  cd "$root/packages/envoy"
  env DISPATCH_V1_MEMBER_BYTES_CAPTURE_DIR="$out/$mode" "$@" \
    go test ./internal/dispatch/api -run '^TestTheV1AnswersKeepEveryOtherByte$' -count=1 -v 2>&1 | tee "$out/$mode.log"
  grep -q '^--- PASS: TestTheV1AnswersKeepEveryOtherByte ' "$out/$mode.log"
  test -s "$out/$mode/MANIFEST"
)

capture baseline DISPATCH_V1_MEMBER_BYTES_COMPARE_DIR="$root/$fixtures"
GIT_INDEX_FILE="$stage/candidate.index" git read-tree "$base"
GIT_INDEX_FILE="$stage/candidate.index" git apply --cached "$stage/heading-current.patch"
[[ $(GIT_INDEX_FILE="$stage/candidate.index" git write-tree) == "$headed" ]]
git read-tree -m -u "$base" "$headed"
[[ $(git write-tree) == "$headed" ]]
git diff --exit-code --stat
printf 'W19_HEADING_CONTRACT_SOURCE %s\n' "$headed" | tee -a "$out/verdict"
capture heading
python3 "$stage/compare-heading-contract.py" "$out/baseline" "$out/heading" | tee -a "$out/verdict"

for capture in read-inbox.json read-inbox-trees.json read-my-replies.json read-my-replies-trees.json; do
  cp -- "$out/heading/$capture" "$fixtures/$capture"
done
git diff --binary -- "$fixtures" | tee "$out/response-fixtures.patch"
git add -- "$fixtures"
git diff --exit-code --stat
printf 'W19_HEADING_CONTRACT_TREE %s\n' "$(git write-tree)" | tee -a "$out/verdict"
(cd packages/envoy && go test ./internal/dispatch/api -run '^TestTheV1AnswersKeepEveryOtherByte$' -count=1 -v) 2>&1 | tee "$out/checked-fixtures.log"
grep -q '^--- PASS: TestTheV1AnswersKeepEveryOtherByte ' "$out/checked-fixtures.log"
cat "$out/verdict"
