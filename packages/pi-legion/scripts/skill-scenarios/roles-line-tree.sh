#!/usr/bin/env bash
# roles-line-tree.sh NAME COMMIT CHECKOUT makes NAME, the label tree of owner-cases' arm r
# (owner-cases.ts ARMS): COMMIT with exactly one line taken out, the line of its daemon's non-test
# Go that calls DeploymentRolesFragment( and so puts the deployment's roles into the owner's launch
# (not the function's declaration). scored-job.sh's owner_cases_tree runs it for ctl-r.
#
# CHECKOUT is a checkout of COMMIT, the head's label tree, whose calls label-features.go
# -roles-calls reads with go/ast, so a declaration, a comment or a string that names the function
# is no call. It refuses arm r by name where the label holds no such call, more than one, or one
# whose statement spans more than its line. Otherwise it writes
# $SKILL_SCENARIOS_WORK/roles-lines/NAME/owner-cases-R.txt, a manifest of one `drop` line, with
# roles-line.txt beside it, the line with its newline, and makes the tree as every control's tree
# is made, `rig.sh label-tree NAME COMMIT <manifest> <that directory>`, which prints the tree's
# record. It then fails unless the tree differs from COMMIT in that line alone (its diff.numstat
# `0 1 <file>`), and prints the line it took out.
#
# SKILL_SCENARIOS_WORK, required, is the rig's work directory (rig.sh's header), which
# scored-job.sh always sets: the script refuses by that name where it is unset, rather than repeat
# rig.sh's default, which would agree only while both defaults agree. SKILL_SCENARIOS_RIG, when
# set, is the rig.sh it runs in place of this directory's: a test's, whose label tree is made of
# another repository. Exit 0 with the tree made, 1 with the reason, 3 for a COMMIT the checkout
# lacks (rig.sh label-tree's UNKNOWN).
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
rig=${SKILL_SCENARIOS_RIG:-$here/rig.sh}

fail() {
  echo "skill-scenarios: roles-line-tree.sh: $*" >&2
  exit 1
}

[ -n "${SKILL_SCENARIOS_WORK:-}" ] ||
  fail "SKILL_SCENARIOS_WORK is unset; it names the rig's work directory, which scored-job.sh sets"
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
# This check is enough: the drop takes out the bytes of roles-line.txt, which label_tree_text
# (rig.sh) requires to occur exactly once in the file, and the line at $file:$line is one
# occurrence of them. So where the numstat reads one line taken out of that file, none added and
# no other file changed, the line taken out is that line, and a read of the removed line could
# not fail after it.
got=$(<"$work/label-trees/$name/diff.numstat")
[ "$got" = "0"$'\t'"1"$'\t'"$file" ] ||
  fail "arm r: the label tree $name differs from $commit in more than the line $file:$line: its numstat reads '${got//$'\t'/ }'"
printf 'the label tree %s differs from %s in the line %s:%s alone: %s\n' "$name" "$commit" "$file" "$line" "$(sed 's/^[[:space:]]*//' "$dir/roles-line.txt")"
