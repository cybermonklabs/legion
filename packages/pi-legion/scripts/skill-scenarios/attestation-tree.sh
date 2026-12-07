#!/usr/bin/env bash
# attestation-tree.sh NAME COMMIT CHECKOUT FEATURES makes NAME, the label tree of owner-cases' arm a
# (owner-cases.ts ARMS): COMMIT with each sentence that FEATURES, the original source head's feature
# record (label-features.ts), lists under attestation.sentences taken out of the owner's prompt
# parts, the files the label's launch composes the owner's prompt of (owner-cases.ts parts), whose
# composed prompt label-features.ts read those sentences from. scored-job.sh's owner_cases_tree runs
# it for ctl-a.
#
# CHECKOUT is a checkout of COMMIT, the head's label tree, and FEATURES the record of COMMIT. It
# refuses arm a by name where FEATURES is the record of another commit, lists no sentence, or lists
# a sentence that the prompt parts at COMMIT do not hold exactly once, over all of them. Otherwise
# it writes $SKILL_SCENARIOS_WORK/attestation-sentences/NAME/owner-cases-A.txt, a manifest of one
# `drop` line for each sentence, with sentence-<n>.txt beside it, the sentence's bytes alone, and
# makes the tree as every control's tree is made, `rig.sh label-tree NAME COMMIT <manifest> <that
# directory>`, which prints the tree's record. It then fails unless the tree differs from COMMIT in
# those sentences alone: its diff.numstat names the prompt parts that hold them and no other file,
# and each of those parts in the tree is COMMIT's with its sentences taken out and nothing else.
# Last, it prints each sentence it took out, with its file.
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
listed=$(bun "$here/owner-cases.ts" parts) && [ -n "$listed" ] || fail "owner-cases.ts parts failed"
mapfile -t parts <<<"$listed"
dir=$work/attestation-sentences/$name
[ ! -e "$dir" ] || fail "$dir exists; remove it to make the label tree $name again"
mkdir -p "$dir"

# Each sentence, its bytes in sentence-<n>.txt, and the one part that holds it, in `held`.
held=()
for ((n = 1; n <= count; n++)); do
  text=sentence-$n.txt
  jq -j --argjson at "$((n - 1))" '.features.attestation.sentences[$at]' "$features" >"$dir/$text"
  sentence=$(<"$dir/$text")
  [ "$(wc -l <"$dir/$text")" = 0 ] ||
    fail "arm a: sentence $n of the source head's record of $commit spans lines, and a sentence of its composed prompt spans none"
  found=0 holders=()
  for part in "${parts[@]}"; do
    [ -f "$co/$part" ] || continue
    times=$({ LC_ALL=C grep -o -F -- "$sentence" "$co/$part" || true; } | wc -l)
    [ "$times" = 0 ] || {
      found=$((found + times))
      holders+=("$part")
    }
  done
  [ "$found" = 1 ] ||
    fail "arm a: the owner's prompt parts at $commit hold the sentence '$sentence' $found times${holders[*]:+ (${holders[*]})}, and its control takes out a sentence found once"
  held+=("${holders[0]}")
  printf 'drop %s %s\n' "${holders[0]}" "$text" >>"$dir/owner-cases-A.txt"
done
bash "$rig" label-tree "$name" "$commit" "$dir/owner-cases-A.txt" "$dir"

# The tree differs from COMMIT in the parts that hold the sentences alone, and each such part is
# COMMIT's own with its sentences taken out and nothing else.
tree=$work/label-trees/$name/tree
got=$(cut -f3 "$work/label-trees/$name/diff.numstat" | sort -u)
want=$(printf '%s\n' "${held[@]}" | sort -u)
[ "$got" = "$want" ] ||
  fail "arm a: the label tree $name differs from $commit in other files than the prompt parts that hold its sentences ($(paste -sd' ' <<<"$want")): its numstat reads '$(paste -sd' ' "$work/label-trees/$name/diff.numstat" | tr '\t' ' ')'"
while IFS= read -r part; do
  expected=$(git -C "$co" show "$commit:$part" && printf x) || fail "arm a: git show $commit:$part failed"
  expected=${expected%x}
  for ((n = 1; n <= count; n++)); do
    [ "${held[n - 1]}" != "$part" ] || expected=${expected/"$(<"$dir/sentence-$n.txt")"/}
  done
  actual=$(cat -- "$tree/$part" && printf x)
  [ "${actual%x}" = "$expected" ] ||
    fail "arm a: the label tree $name's $part differs from $commit's in more than its sentences that name attestation"
done <<<"$want"
said=''
for ((n = 1; n <= count; n++)); do said+="${said:+ | }${held[n - 1]}: $(<"$dir/sentence-$n.txt")"; done
printf 'the label tree %s differs from %s in the %s sentences that name attestation alone: %s\n' "$name" "$commit" "$count" "$said"
