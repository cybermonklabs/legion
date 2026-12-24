#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../../../.." && pwd)
runner=$root/scripts/e2e/engine-cases.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

cat >"$work/no-mode-legion" <<'EOF'
#!/usr/bin/env bash
[[ $* == 'state --json --config rig/legion.yaml' ]] || exit 2
printf '{"issues":{"RIG-1":{"key":"RIG-1","phase":"admitted"}}}\n'
EOF
cat >"$work/unreachable-legion" <<'EOF'
#!/usr/bin/env bash
printf 'legion state: read http://127.0.0.1:1/legion/v1/state: connection refused\n' >&2
exit 1
EOF
cat >"$work/mode-legion" <<'EOF'
#!/usr/bin/env bash
[[ $* == 'state --json --config rig/legion.yaml' ]] || exit 2
printf 'warning: fixture diagnostic on stderr\n' >&2
printf '{"issues":{"RIG-1":{"key":"RIG-1","mode":"%s","runEpoch":1,"modeEpoch":1}}}\n' "$ENGINE_FIXTURE_MODE"
EOF
chmod 700 "$work/no-mode-legion" "$work/unreachable-legion" "$work/mode-legion"

check() {
  local want_code=$1 want_word=$2 status=0 output
  shift 2
  output=$("$@" 2>"$work/stderr") || status=$?
  if [[ $status != "$want_code" || $output != "$want_word"* ]]; then
    printf 'wanted %s (exit %s) from %s; got exit %s and output:\n%s\nstderr:\n%s\n' \
      "$want_word" "$want_code" "$*" "$status" "$output" "$(<"$work/stderr")" >&2
    return 1
  fi
  printf '%s\n' "$output"
}

probe=(bash "$runner" a2-mode-probe --config rig/legion.yaml --issue RIG-1)
check 3 'UNKNOWN: legion state did not report the mode of RIG-1' "${probe[@]}" --source "$work/no-mode-legion"
check 3 'UNKNOWN: legion state could not be read' "${probe[@]}" --source "$work/unreachable-legion"
check 3 'UNKNOWN: the mode probe needs an issue key' bash "$runner" a2-mode-probe --source "$work/mode-legion"
ENGINE_FIXTURE_MODE=a2 check 3 'UNKNOWN: legion state did not report the mode of RIG-2' \
  bash "$runner" a2-mode-probe --config rig/legion.yaml --issue RIG-2 --source "$work/mode-legion"
ENGINE_FIXTURE_MODE=a1 check 1 'FAIL: RIG-1 has mode a1' "${probe[@]}" --source "$work/mode-legion"
ENGINE_FIXTURE_MODE=a2 check 0 'PASS: RIG-1' "${probe[@]}" --source "$work/mode-legion"

listed=$(bash "$runner" --list)
for name in a2-mode-probe architect-a2 dispatch/engine-contract; do
  grep -qxF "$name" <<<"$listed" || { printf '%s is not listed:\n%s\n' "$name" "$listed" >&2; exit 1; }
done
while IFS= read -r name; do
  [[ -f $root/scripts/e2e/engine-cases/$name.sh ]] || { printf '%s is listed but has no case file\n' "$name" >&2; exit 1; }
done <<<"$listed"
check 2 '' bash "$runner" no-such-case
check 2 '' bash "$runner" dispatch/no-such-case
check 2 '' bash "$runner" ../engine-cases
check 2 '' bash "$runner"

mkdir -p "$work/copy/engine-cases/dispatch"
cp "$runner" "$work/copy/engine-cases.sh"
printf '%s\n' 'printf "daemon %s\n" "$*"' >"$work/copy/engine-cases/one.sh"
printf '%s\n' 'printf "dispatch %s\n" "$*"' >"$work/copy/engine-cases/dispatch/two.sh"
[[ $(bash "$work/copy/engine-cases.sh" --list) == $'one\ndispatch/two' ]] ||
  { printf 'the fixture runner listed:\n%s\n' "$(bash "$work/copy/engine-cases.sh" --list)" >&2; exit 1; }
check 0 'daemon --source x' bash "$work/copy/engine-cases.sh" one --source x
check 0 'dispatch --keep y' bash "$work/copy/engine-cases.sh" dispatch/two --keep y
check 2 '' bash "$work/copy/engine-cases.sh" two
