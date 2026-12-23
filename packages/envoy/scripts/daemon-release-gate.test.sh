#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -eq 1 ] && [ "$1" = --real-npm ]; then
  npm_dir=$(mktemp -d)
  trap 'rm -rf "$npm_dir"' EXIT
  # shellcheck disable=SC2016
  if (cd "$npm_dir" && npm exec --offline --yes=false -c 'printf "%s\n%s\n" "$npm_node_execpath" "$npm_execpath"') \
    >"$npm_dir/paths" 2>"$npm_dir/err"; then
    mapfile -t npm_paths <"$npm_dir/paths"
    if [ -n "${npm_paths[0]:-}" ] && [ -n "${npm_paths[1]:-}" ] && [ -z "${npm_paths[2]+x}" ]; then
      printf '%s\n' "${npm_paths[@]}"
      exit 0
    fi
  fi
  IFS= read -r npm_error <"$npm_dir/err" || true
  printf 'daemon-release-gate.test.sh needs npm and node on PATH: %s\n' "$npm_error" >&2
  exit 1
fi

readonly groups=(versions listeners developer-box-surfaces developer-box-records developer-box short-reads short-reads-clients vm-hub-archive image-clients image-clients-pins vm-hub daemons project-fields)
readonly lib="$(dirname "${BASH_SOURCE[0]}")/lib"

is_group() {
  local name
  for name in "${groups[@]}"; do
    [ "$name" != "$1" ] || return 0
  done
  return 1
}

shopt -s nullglob
for file in "$lib"/daemon-release-gate-cases-*.sh; do
  name=${file##*/daemon-release-gate-cases-}
  if ! is_group "${name%.sh}"; then
    printf 'daemon-release-gate.test.sh: unlisted case file: %s\n' "$file" >&2
    exit 2
  fi
done
for name in "${groups[@]}"; do
  file="$lib/daemon-release-gate-cases-$name.sh"
  if [ ! -f "$file" ]; then
    printf 'daemon-release-gate.test.sh: missing case file: %s\n' "$file" >&2
    exit 2
  fi
done

if [ "$#" -eq 1 ] && [ "$1" = --groups ]; then
  printf '%s\n' "${groups[@]}"
  exit 0
fi
if [ "$#" -ne 1 ] || ! is_group "$1"; then
  {
    printf 'usage: bash scripts/daemon-release-gate.test.sh <group|--groups|--real-npm>; groups: %s\n' "${groups[*]}"
    echo 'Run all: failed=0; for g in $(bash scripts/daemon-release-gate.test.sh --groups); do bash scripts/daemon-release-gate.test.sh "$g" || failed=1; done; [ "$failed" = 0 ]'
  } >&2
  exit 2
fi
readonly group=$1

if [ "$(id -u)" = 0 ]; then
  echo "daemon-release-gate.test.sh: run it as a user other than root: its rows hide a directory with chmod 000, which root reads anyway" >&2
  exit 1
fi

outputs=$(mktemp -d)
readonly outputs
trap 'rm -rf "$outputs"' EXIT

now_ms() {
  local now
  now=$(date +%s%3N)
  [[ $now =~ ^[0-9]+$ ]] || now=$(($(date +%s) * 1000))
  printf '%s\n' "$now"
}

started=$(now_ms)
status=(0 0)
bash "$lib/daemon-release-gate-group.sh" "$group" "$outputs/tally" | tee "$outputs/out" || status=("${PIPESTATUS[@]}")
milliseconds=$(($(now_ms) - started))
[ "${status[1]}" = 0 ] || exit 1
state=${status[0]}

failures=0
tally=$(cat "$outputs/tally" 2>/dev/null || true)
group_cases=$(grep -c '^case: ' "$outputs/out" || true)
group_checks=$(grep -cE '^(PASS|FAIL): ' "$outputs/out" || true)
if [[ ! $tally =~ ^(0|[1-9][0-9]*)$ ]]; then
  printf 'FAIL: the %s group wrote no count of its failed checks; it ended with exit %s\n' "$group" "$state"
  failures=$((failures + 1))
else
  failures=$tally
  expected=1
  [ "$tally" != 0 ] || expected=0
  if [ "$state" != "$expected" ]; then
    printf 'FAIL: the %s group ended with exit %s after %s failed check(s)\n' "$group" "$state" "$tally"
    failures=$((failures + 1))
  fi
fi
if [ "$group_checks" -eq 0 ]; then
  printf 'FAIL: the %s group ran no check\n' "$group"
  failures=$((failures + 1))
fi
printf 'group %s: %s case(s), %s check(s), %s failed, %s.%ss\n' \
  "$group" "$group_cases" "$group_checks" "${tally:-unknown}" "$((milliseconds / 1000))" "$(((milliseconds % 1000) / 100))"

if [ "$failures" -ne 0 ]; then
  printf '%s check(s) failed\n' "$failures"
  exit 1
fi
echo "all checks passed"
