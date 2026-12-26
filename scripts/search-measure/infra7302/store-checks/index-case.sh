#!/usr/bin/env bash
set -uo pipefail
[[ $# == 4 && $1 =~ ^(positive|b|c)$ ]] || { printf 'usage: index-case.sh <positive|b|c> <base commit> <base build> <output>\n' >&2; exit 64; }
mode=$1 base=$2 base_build=$3 case_out=$4
source "$(dirname "${BASH_SOURCE[0]}")/common.sh" || exit 2
tree=${RT_SECOND_ROOT:?the runner names the head checkout}
mkdir -p "$case_out" || exit 2
expected=$head
if [[ $mode != positive ]]; then
  expected=$(<"$case_out/../../mutations/index-$mode/mutation.commit")
  git -C "$tree" diff --quiet "$expected" -- || exit 2
else
  git -C "$tree" diff --quiet "$head" -- || exit 2
fi
[[ $expected =~ ^[0-9a-f]{40}$ ]] || exit 2
placed=()
cleanup() {
  local code=$? path
  trap - EXIT
  for path in "${placed[@]}"; do rm -f -- "$path" || code=2; done
  exit "$code"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
for pair in \
  "$here/../two-build/testdata/infra7302_twobuild_measure_test.go:infra7302_twobuild_measure_test.go" \
  "$here/index_measure_test.go.txt:infra7302_store_checks_index_measure_test.go"; do
  source_file=${pair%:*} destination=$tree/packages/envoy/cmd/dispatch/${pair##*:}
  [[ ! -e $destination ]] || { printf 'measurement destination already exists: %s\n' "$destination" >&2; exit 2; }
  cp "$source_file" "$destination" || exit 2
  placed+=("$destination")
done
sha256sum "${placed[@]}" >"$case_out/measurement-sources.sha256" || exit 2
export GOFLAGS=-p=2 GOMAXPROCS=2
command=(go test -tags twobuild -count=1 -v -timeout=30m -run '^TestMeasureStoreChecksWordIndexAcrossARollback$' ./cmd/dispatch)
printf '%q ' env "DISPATCH_PREVIOUS_BUILD=$base_build" "MEASURE_BASE_COMMIT=$base" "DISPATCH_CURRENT_COMMIT=$expected" "${command[@]}" >"$case_out/command.txt"
printf '\n' >>"$case_out/command.txt"
(cd "$tree/packages/envoy" && DISPATCH_PREVIOUS_BUILD=$base_build MEASURE_BASE_COMMIT=$base DISPATCH_CURRENT_COMMIT=$expected "${command[@]}") \
  >"$case_out/raw.log" 2>&1
raw=$?
printf '%s\n' "$raw" >"$case_out/raw.exit"
python3 "$here/evidence.py" index-verdict "$case_out" "$mode" "$expected" "$base" >"$case_out/verdict.log" 2>&1
printf '%s\n' "$?" >"$case_out/verdict.exit"
exit "$raw"
