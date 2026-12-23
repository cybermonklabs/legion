#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
rig=${SKILL_SCENARIOS_RIG:-$here/rig.sh}

fail() {
  echo "skill-scenarios: roles-line-tree.sh: $*" >&2
  exit 1
}

[ -n "${SKILL_SCENARIOS_WORK:-}" ] ||
  fail "SKILL_SCENARIOS_WORK is unset; set it to the rig's work directory"
work=$(realpath -m -- "$SKILL_SCENARIOS_WORK")

[ $# = 3 ] || fail "usage: roles-line-tree.sh <name> <commit> <checkout>"
name=$1
co=$(cd "$3" && pwd -P) || fail "arm r: no checkout $3"
commit=$(git -C "$co" rev-parse --verify -q "$2^{commit}") || {
  echo "UNKNOWN: $2 not in $co" >&2
  exit 3
}
[ "$(git -C "$co" rev-parse --verify -q HEAD)" = "$commit" ] ||
  fail "arm r: the checkout $co is not at $commit, the commit of its label tree $name"
dir=$work/roles-lines/$name
[ ! -e "$dir" ] || fail "$dir exists; remove it to make the label tree $name again"
mkdir -p "$dir"
calls=$(cd "$co" && go run "$here/label-features.go" -roles-calls "$co" 2>"$dir/calls.log") ||
  fail "arm r: label-features.go -roles-calls failed in $co: $(tail -n 3 "$dir/calls.log" | paste -sd' ')"
count=$(jq length <<<"$calls")
where=$(jq -r 'map("\(.file):\(.line)") | join(", ")' <<<"$calls")
[ "$count" != 0 ] ||
  fail "arm r: the label at $commit holds no line of non-test Go under packages/daemon/internal/daemon that calls DeploymentRolesFragment(, so it has no control ctl-r"
[ "$count" = 1 ] ||
  fail "arm r: the label at $commit holds $count lines of non-test Go under packages/daemon/internal/daemon that call DeploymentRolesFragment( ($where), and its control takes out one"
read -r file line first last < <(jq -r '.[0] | "\(.file) \(.line) \(.first) \(.last)"' <<<"$calls")
[ "$first" = "$last" ] ||
  fail "arm r: the call of DeploymentRolesFragment( at $file:$line is in a statement of lines $first to $last, and its control takes out one line"
sed -n "${line}p" "$co/$file" >"$dir/roles-line.txt"
printf 'drop %s roles-line.txt\n' "$file" >"$dir/owner-cases-R.txt"
bash "$rig" label-tree "$name" "$commit" "$dir/owner-cases-R.txt" "$dir"
got=$(<"$work/label-trees/$name/diff.numstat")
[ "$got" = "0"$'\t'"1"$'\t'"$file" ] ||
  fail "arm r: the label tree $name differs from $commit in more than the line $file:$line: its numstat reads '${got//$'\t'/ }'"
printf 'the label tree %s differs from %s in the line %s:%s alone: %s\n' "$name" "$commit" "$file" "$line" "$(sed 's/^[[:space:]]*//' "$dir/roles-line.txt")"
