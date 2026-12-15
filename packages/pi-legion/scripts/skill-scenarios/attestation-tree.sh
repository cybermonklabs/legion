#!/usr/bin/env bash
# attestation-tree.sh NAME COMMIT CHECKOUT FEATURES makes NAME, the label tree of owner-cases' arm a
# (owner-cases.ts ARMS): COMMIT with each sentence that FEATURES, the original source head's feature
# record (label-features.ts), lists under attestation.sentences taken out of each prompt part that
# holds it, so that no prompt of a run of arm a holds one. Those sentences are the ones of the
# prompts the label's launch composes for the run's agents, which label-features.ts read them from:
# the owner's, whose parts are owner-cases.ts parts, and, where the record says the label launches a
# sub-owner (subOwners.launch), each sub-owner's, whose parts are go/sub-owner.md and the shared
# parts of its role, so then the parts are every prompt part the label's composer embeds (each
# markdown file under packages/daemon/internal/prompts/roles and prompts/go). scored-job.sh's
# owner_cases_tree runs it for ctl-a.
#
# CHECKOUT is a checkout of COMMIT, the head's label tree, and FEATURES the record of COMMIT. It
# refuses arm a by name where FEATURES is the record of another commit, lists no sentence, lists a
# sentence that no prompt part at COMMIT holds, or one that a part holds more than once. Otherwise
# it writes $SKILL_SCENARIOS_WORK/attestation-sentences/NAME/owner-cases-A.txt, a manifest of one
# `drop` line for each part that holds each sentence, with sentence-<n>.txt beside it, the
# sentence's bytes alone, and makes the tree as every control's tree is made, `rig.sh label-tree
# NAME COMMIT <manifest> <that directory>`, which prints the tree's record. It then fails unless the
# tree differs from COMMIT in those sentences alone: its diff.numstat names the prompt parts that
# hold them and no other file, and each of those parts in the tree is COMMIT's with its sentences
# taken out and nothing else. Last, it prints each sentence it took out, with its file.
#
# SKILL_SCENARIOS_WORK, required, is the rig's work directory (rig.sh's header), which scored-job.sh
# sets: no default of this script's own stands in for rig.sh's, and it refuses by name, writing
# nothing, where the variable is unset. SKILL_SCENARIOS_RIG, when set, is the rig.sh it runs in
# place of this directory's: a test's, whose label tree is made of another repository. Exit 0 with
# the tree made, 1 with the reason, 3 for a COMMIT the checkout lacks (rig.sh label-tree's UNKNOWN).
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
rig=${SKILL_SCENARIOS_RIG:-$here/rig.sh}

fail() {
  echo "skill-scenarios: attestation-tree.sh: $*" >&2
  exit 1
}

[ -n "${SKILL_SCENARIOS_WORK:-}" ] ||
  fail "SKILL_SCENARIOS_WORK is unset: name the rig's work directory, as scored-job.sh does, for the label tree of arm a"
work=$(realpath -m -- "$SKILL_SCENARIOS_WORK")
[ $# = 4 ] || fail "usage: attestation-tree.sh <name> <commit> <checkout> <source features>"
name=$1 features=$4
co=$(cd "$3" && pwd -P) || fail "arm a: no checkout $3"
commit=$(git -C "$co" rev-parse --verify -q "$2^{commit}") || {
  echo "UNKNOWN: $2 not in $co" >&2
  exit 3
}
[ "$(git -C "$co" rev-parse --verify -q HEAD)" = "$commit" ] ||
  fail "arm a: the checkout $co is not at $commit, the commit of its label tree $name"
recorded=$(jq -er '.labelCommit' "$features" 2>/dev/null) ||
  fail "arm a: $features is no feature record of a label: it names no labelCommit"
[ "$recorded" = "$commit" ] ||
  fail "arm a: the feature record $features is the record of $recorded, not of $commit"
count=$(jq -er '.features.attestation.sentences | length' "$features" 2>/dev/null) ||
  fail "arm a: the feature record $features holds no attestation.sentences"
[ "$count" != 0 ] ||
  fail "arm a: the source head's record of $commit lists no sentence of the owner's prompt that names attestation (attestation.sentences), so it has no control ctl-a"
launched=$(jq -r '.features.subOwners.launch | select(has("present")) | .present' "$features" 2>/dev/null) &&
  [[ $launched =~ ^(true|false|null)$ ]] || fail "arm a: the feature record $features names no subOwners.launch"
if [ "$launched" = true ]; then
  listed=$(git -C "$co" ls-files -- 'packages/daemon/internal/prompts/roles/*.md' 'packages/daemon/internal/prompts/go/*.md') &&
    [ -n "$listed" ] || fail "arm a: git ls-files of the prompt parts at $commit failed or listed none"
else
  listed=$(bun "$here/owner-cases.ts" parts) && [ -n "$listed" ] || fail "owner-cases.ts parts failed"
fi
mapfile -t parts <<<"$listed"
present=()
for part in "${parts[@]}"; do [ ! -f "$co/$part" ] || present+=("$co/$part"); done
dir=$work/attestation-sentences/$name
[ ! -e "$dir" ] || fail "$dir exists; remove it to make the label tree $name again"
mkdir -p "$dir"

# Each sentence, its bytes in sentence-<n>.txt, and each part that holds it: one `drop` line for
# each, and in `drops` its part and its sentence's number.
drops=()
for ((n = 1; n <= count; n++)); do
  text=sentence-$n.txt
  jq -j --argjson at "$((n - 1))" '.features.attestation.sentences[$at]' "$features" >"$dir/$text"
  sentence=$(<"$dir/$text")
  [ "$(wc -l <"$dir/$text")" = 0 ] ||
    fail "arm a: sentence $n of the source head's record of $commit spans lines, and a sentence of its composed prompt spans none"
  holders=()
  matches=$({ [ ${#present[@]} = 0 ] || LC_ALL=C grep -o -F -H -- "$sentence" "${present[@]}"; } || true)
  declare -A times=()
  while IFS= read -r match; do
    [ -n "$match" ] || continue
    file=${match%:"$sentence"}
    times["$file"]=$((${times["$file"]:-0} + 1))
  done <<<"$matches"
  for file in "${present[@]}"; do
    occurrences=${times["$file"]:-0}
    part=${file#"$co/"}
    [ "$occurrences" -le 1 ] ||
      fail "arm a: the prompt part $part at $commit holds the sentence '$sentence' $occurrences times, and its control takes out a sentence that each part holds once"
    [ "$occurrences" = 0 ] || holders+=("$part")
  done
  [ ${#holders[@]} -gt 0 ] ||
    fail "arm a: no prompt part at $commit holds the sentence '$sentence', and its control takes out a sentence a part holds"
  for part in "${holders[@]}"; do
    printf 'drop %s %s\n' "$part" "$text" >>"$dir/owner-cases-A.txt"
    drops+=("$n $part")
  done
done
bash "$rig" label-tree "$name" "$commit" "$dir/owner-cases-A.txt" "$dir"

# The tree differs from COMMIT in the parts that hold the sentences alone, and each such part is
# COMMIT's own with its sentences taken out and nothing else.
tree=$work/label-trees/$name/tree
got=$(cut -f3 "$work/label-trees/$name/diff.numstat" | sort -u)
want=$(printf '%s\n' "${drops[@]#* }" | sort -u)
[ "$got" = "$want" ] ||
  fail "arm a: the label tree $name differs from $commit in other files than the prompt parts that hold its sentences ($(paste -sd' ' <<<"$want")): its numstat reads '$(paste -sd' ' "$work/label-trees/$name/diff.numstat" | tr '\t' ' ')'"
while IFS= read -r part; do
  expected=$(git -C "$co" show "$commit:$part" && printf x) || fail "arm a: git show $commit:$part failed"
  expected=${expected%x}
  for drop in "${drops[@]}"; do
    [ "${drop#* }" != "$part" ] || expected=${expected/"$(<"$dir/sentence-${drop%% *}.txt")"/}
  done
  actual=$(cat -- "$tree/$part" && printf x)
  [ "${actual%x}" = "$expected" ] ||
    fail "arm a: the label tree $name's $part differs from $commit's in more than its sentences that name attestation"
done <<<"$want"
said=''
for drop in "${drops[@]}"; do said+="${said:+ | }${drop#* }: $(<"$dir/sentence-${drop%% *}.txt")"; done
printf 'the label tree %s differs from %s in the %s sentences that name attestation alone, in %s places: %s\n' "$name" "$commit" "$count" "${#drops[@]}" "$said"
