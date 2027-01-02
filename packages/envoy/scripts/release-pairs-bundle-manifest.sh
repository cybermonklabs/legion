#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 << 'EOF'
usage: release-pairs-bundle-manifest.sh <legion-envoy-vX.Y.Z> <commit> <candidate digest>
       < lines of <set> <tab> <case> <tab> bundle <tab> <directions> <tab> <binary>
              or <set> <tab> <case> <tab> source-only <tab> <directions> <tab> <reason>
              or compatible <tab> <legion-envoy-vX.Y.Z> <tab> <commit>

It writes, on the output, the manifest of the release pairs test bundle that release-pairs-bundle.sh
reads: the release and its commit, the candidate input (the release's own published image, by its
index digest), each case of each set, and each older release this driver is compatible with. The
driver is an image of its own, so the manifest does not name it: the run takes the driver's digest
from its caller.

A `bundle` case gives the path of its test binary in the image. A `source-only` case gives the
reason the bundle does not run it: it runs in ordinary source CI and counts as no released-build
coverage. <directions> names the directions a case tests: forward (the previous build serves
first and the candidate steps in), rollback (the candidate serves first and the previous build
serves after it) or forward,rollback. A run of one direction starts only the cases that list it. A
`compatible` line names an older release and its commit: a run refuses a previous build of any
other commit. A line of another shape ends the command with exit 1 and names the line.

release-pairs-bundle-cases.tsv, beside this script, holds the case lines of the Dispatch bundle. The
bundle's build adds the compatible lines of its release.
EOF
  exit 2
}

fail() {
  echo "release-pairs-bundle-manifest: $*" >&2
  exit 1
}

release_pattern='^legion-envoy-v[0-9]+\.[0-9]+\.[0-9]+$'
commit_pattern='^[0-9a-f]{40}$'

(($# == 3)) || usage
tag=$1 commit=$2 candidate=$3
[[ $tag =~ $release_pattern ]] || fail "give a release tag, legion-envoy-v<major>.<minor>.<patch>, not '$tag'"
[[ $commit =~ $commit_pattern ]] || fail "give the release's commit, 40 lower-case hex characters, not '$commit'"
[[ $candidate =~ ^sha256:[0-9a-f]{64}$ ]] || fail "give the candidate digest as sha256:<64 hex>, not '$candidate'"

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
: > "$scratch/cases"
: > "$scratch/compatible"
number=0
while IFS=$'\t' read -r set name kind directions detail || [[ -n ${set-} ]]; do
  number=$((number + 1))
  [[ -n $set ]] || continue
  if [[ $set == compatible ]]; then
    [[ $name =~ $release_pattern ]] || fail "line $number names the release '$name', which is no legion-envoy-v<major>.<minor>.<patch>"
    [[ $kind =~ $commit_pattern && -z $directions && -z $detail ]] || fail "line $number gives $name no commit of 40 lower-case hex alone"
    jq -cn --arg release "$name" --arg commit "$kind" '{release: $release, commit: $commit}' >> "$scratch/compatible"
    continue
  fi
  [[ $set == full || $set == transition ]] || fail "line $number names the set '$set', not full, transition or compatible"
  [[ $name =~ ^Test[A-Za-z0-9_]+$ ]] || fail "line $number names the case '$name', which is no Go test"
  [[ $directions =~ ^(forward|rollback|forward,rollback)$ ]] ||
    fail "line $number gives $name no direction: its fourth column is '$directions', and a case lists forward, rollback or forward,rollback"
  [[ -n $detail ]] || fail "line $number gives $name no binary and no reason"
  case $kind in
    bundle)
      [[ $detail =~ ^[A-Za-z0-9_./-]+$ ]] || fail "line $number gives $name '$detail', which is no path of a test binary"
      field=binary
      ;;
    source-only) field=reason ;;
    *) fail "line $number gives $name the kind '$kind', not bundle or source-only" ;;
  esac
  jq -cn --arg set "$set" --arg case "$name" --arg kind "$kind" --arg directions "$directions" \
    --arg field "$field" --arg detail "$detail" \
    '{set: $set, case: $case, kind: $kind, directions: ($directions | split(",")), ($field): $detail}' >> "$scratch/cases"
done
[[ -s $scratch/cases ]] || fail "the input holds no case, so this bundle would test nothing"
jq -e '[.[] | select(.kind == "bundle")] | length > 0' -s "$scratch/cases" > /dev/null ||
  fail "every case of the input is source-only, so this bundle would run nothing"
[[ -s $scratch/compatible ]] ||
  fail "the input names no compatible older release, so this driver could test no previous build"

jq -s --arg release "$tag" --arg commit "$commit" --arg candidate "$candidate" \
  --slurpfile compatible "$scratch/compatible" '
  {release: $release, commit: $commit,
    inputs: [{role: "candidate", media_type: "image", index_digest: $candidate}],
    compatible: $compatible,
    sets: (reduce .[] as $case ({}; .[$case.set] += [$case | del(.set)]))}' "$scratch/cases"
