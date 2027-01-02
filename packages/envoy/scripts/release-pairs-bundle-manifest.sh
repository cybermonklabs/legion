#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 << 'EOF'
usage: release-pairs-bundle-manifest.sh <legion-envoy-vX.Y.Z> <commit> <candidate digest>
       < lines of <set> <tab> <case> <tab> bundle <tab> <binary>
              or <set> <tab> <case> <tab> source-only <tab> <reason>

It writes, on the output, the manifest of the release pairs test bundle that release-pairs-bundle.sh
reads: the release and its commit, the candidate input (the release's own published image, by its
index digest), and each case of each set. The driver is an image of its own, so the manifest does
not name it: the run takes the driver's digest from its caller.

A `bundle` case gives the path of its test binary in the image. A `source-only` case gives the
reason the bundle does not run it: the Legion pair leg runs it from source. A line of another shape
ends the command with exit 1 and names the line.
EOF
  exit 2
}

fail() {
  echo "release-pairs-bundle-manifest: $*" >&2
  exit 1
}

(($# == 3)) || usage
tag=$1 commit=$2 candidate=$3
[[ $tag =~ ^legion-envoy-v[0-9]+\.[0-9]+\.[0-9]+$ ]] ||
  fail "give a release tag, legion-envoy-v<major>.<minor>.<patch>, not '$tag'"
[[ $commit =~ ^[0-9a-f]{40}$ ]] || fail "give the release's commit, 40 lower-case hex characters, not '$commit'"
[[ $candidate =~ ^sha256:[0-9a-f]{64}$ ]] || fail "give the candidate digest as sha256:<64 hex>, not '$candidate'"

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
: > "$scratch/cases"
number=0
while IFS=$'\t' read -r set name kind detail || [[ -n ${set-} ]]; do
  number=$((number + 1))
  [[ -n $set ]] || continue
  [[ $set == full || $set == transition ]] || fail "line $number names the set '$set', not full or transition"
  [[ $name =~ ^Test[A-Za-z0-9_]+$ ]] || fail "line $number names the case '$name', which is no Go test"
  [[ -n $detail ]] || fail "line $number gives $name no binary and no reason"
  case $kind in
    bundle)
      [[ $detail =~ ^[A-Za-z0-9_./-]+$ ]] || fail "line $number gives $name '$detail', which is no path of a test binary"
      field=binary
      ;;
    source-only) field=reason ;;
    *) fail "line $number gives $name the kind '$kind', not bundle or source-only" ;;
  esac
  jq -cn --arg set "$set" --arg case "$name" --arg kind "$kind" --arg field "$field" --arg detail "$detail" \
    '{set: $set, case: $case, kind: $kind, ($field): $detail}' >> "$scratch/cases"
done
[[ -s $scratch/cases ]] || fail "the input holds no case, so this bundle would test nothing"
jq -e '[.[] | select(.kind == "bundle")] | length > 0' -s "$scratch/cases" > /dev/null ||
  fail "every case of the input is source-only, so this bundle would run nothing"

jq -s --arg release "$tag" --arg commit "$commit" --arg candidate "$candidate" '
  {release: $release, commit: $commit,
    inputs: [{role: "candidate", media_type: "image", index_digest: $candidate}],
    sets: (reduce .[] as $case ({}; .[$case.set] += [$case | del(.set)]))}' "$scratch/cases"
