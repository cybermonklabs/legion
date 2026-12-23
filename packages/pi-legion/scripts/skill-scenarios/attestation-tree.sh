#!/usr/bin/env bash
# the owner's, whose parts are owner-cases.ts parts. For a historical label that launches a
# task sub-owner (subOwners.launch), include every Markdown part under that label's
# packages/daemon/internal/prompts/roles and prompts/go. `rig.sh profile ctl-a
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
rig=${SKILL_SCENARIOS_RIG:-$here/rig.sh}

fail() {
  echo "skill-scenarios: attestation-tree.sh: $*" >&2
  exit 1
}

[ -n "${SKILL_SCENARIOS_WORK:-}" ] ||
  fail "SKILL_SCENARIOS_WORK is unset: name the rig's work directory for the label tree of arm a"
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
