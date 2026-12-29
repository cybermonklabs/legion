#!/usr/bin/env bash
set -euo pipefail

readonly source_commit=ff289a0f9790a8856b5b90ffbf60ec49c61e0db9
readonly pmdoc=packages/envoy/internal/dispatch/pmdoc
payload=$(cd "$(dirname "$0")" && pwd)
root=$(git rev-parse --show-toplevel)
readonly payload root

usage() {
  printf 'usage: OUT=<artifact-directory> bash %s\n' "$0"
  printf 'Run only in the parent-owned remote proof environment with pinned Bun dependencies installed.\n'
}
if (($# != 0)); then
  usage >&2
  exit 2
fi
(cd "$root" && sha256sum --check "$payload/inputs.sha256")

mkdir -p "${OUT:-/work/out}"
out=$(mktemp -d "${OUT:-/work/out}/history-count-control.XXXXXX")
readonly out
printf 'ARTIFACTS %s\n' "$out"
python3 "$payload/control.py" prepare "$root" "$payload" "$out"

(
  cd "$root/packages/envoy"
  go test -c -vet=off -p=1 -tags testhooks -overlay="$out/head-overlay.json" -o "$out/head.test" ./internal/dispatch/pmdoc
  go test -c -vet=off -p=1 -tags testhooks -overlay="$out/no-marker-walk-overlay.json" -o "$out/no-marker-walk.test" ./internal/dispatch/pmdoc
)

write_input() {
  local binary=$1 name=$2 from=${3:-}
  (
    cd "$root/$pmdoc"
    HISTORY_COUNT_CONTROL_OUT="$out/$name.json" \
      HISTORY_COUNT_CONTROL_COMMIT="$source_commit:control:$name" \
      HISTORY_COUNT_CONTROL_FROM="$from" \
      "$out/$binary.test" -test.run '^TestHistoryCountControlWrites$' -test.count=1 -test.timeout=1m -test.v
  )
}
write_input head base
write_input head unchanged "$out/base.json"
write_input no-marker-walk no-marker-walk "$out/base.json"
python3 "$payload/control.py" assert-inputs "$out/base.json" "$out/unchanged.json" "$out/no-marker-walk.json"

judge() {
  local name=$1
  shift
  judge_rc=0
  (
    cd "$root/$pmdoc"
    bun run gen/comment-trials.ts --workers 1 "$@"
  ) >"$out/$name.log" 2>&1 || judge_rc=$?
  cat "$out/$name.log"
  printf 'JUDGE %s exit=%s\n' "$name" "$judge_rc"
}
inside_row() {
  awk '$0 == "a typed word stands inside the server\047s new text" {getline; print; exit}' "$1"
}

judge unchanged "$out/base.json" "$out/unchanged.json"
if ((judge_rc != 0)) || [[ $(inside_row "$out/unchanged.log") != '  base 0, head 0, at most 0: kept' ]]; then
  printf 'CONTROL head-unchanged: expected exit 0 and inside row 0/0\n' >&2
  exit 1
fi
printf 'CONTROL head-unchanged: exit 0, inside row 0/0\n'

judge no-marker-walk "$out/base.json" "$out/no-marker-walk.json"
if ((judge_rc != 1)) || ! inside_row "$out/no-marker-walk.log" | grep -Eq '^  base 0, head [1-9][0-9]*, at most 0: MISSED$'; then
  printf 'CONTROL no-marker-walk: expected exit 1 and a positive head inside count\n' >&2
  exit 1
fi
printf 'CONTROL no-marker-walk: exit 1, positive head inside count\n'
seed=$(awk '$0 == "a typed word stands inside the server\047s new text" {inside = 1; next} inside && /^  worse [0-9]+:/ {print $3; exit}' "$out/no-marker-walk.log")
if [[ ! $seed =~ ^[0-9]+$ ]]; then
  printf 'CONTROL no-marker-walk: no inside-row worse seed was reported\n' >&2
  exit 1
fi
printf '%s\n' "$seed" >"$out/inside-seed.txt"

judge unchanged-seed "$out/base.json" "$out/unchanged.json" "$seed"
if ((judge_rc != 0)) || [[ $(inside_row "$out/unchanged-seed.log") != '  base 0, head 0' ]] || ! grep -Fqx 'no result: 1 of 6000 trials ran, so no limit is judged' "$out/unchanged-seed.log"; then
  printf 'CONTROL unchanged diagnostic: expected inside row 0/0 and no acceptance verdict\n' >&2
  exit 1
fi
judge no-marker-walk-seed "$out/base.json" "$out/no-marker-walk.json" "$seed"
if ((judge_rc != 0)) || [[ $(inside_row "$out/no-marker-walk-seed.log") != '  base 0, head 1' ]] || ! grep -Fqx 'no result: 1 of 6000 trials ran, so no limit is judged' "$out/no-marker-walk-seed.log"; then
  printf 'CONTROL mutant diagnostic: expected inside row 0/1 and no acceptance verdict\n' >&2
  exit 1
fi
printf 'DIAGNOSTIC seed=%s: unchanged inside 0/0, no-marker-walk inside 0/1; no limit judged\n' "$seed"

judge same-commit "$out/base.json" "$out/base.json" "$seed"
if ((judge_rc != 2)) || ! grep -Fq 'both files name the commit' "$out/same-commit.log"; then
  printf 'CONTROL same-commit: expected input refusal with exit 2\n' >&2
  exit 1
fi
printf 'CONTROL same-commit: exit 2 before trials\n'
printf 'CONTROLS done: focused inside counting proved; seed=%s; artifacts=%s\n' "$seed" "$out"
