#!/usr/bin/env bash
# A private index records the mutation without moving the candidate checkout's HEAD or any ref.
set -uo pipefail
usage='usage: release-before-k.sh <head checkout> <head commit> <base commit> <base build> <output directory>'
[[ $# == 5 ]] || { printf '%s\n' "$usage" >&2; exit 64; }
head=$1
candidate=$2
base=$3
build=$4
out=$5
here=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit 2
patch=$here/../cb-hidden-rows/k-counts-in-head-code.patch
[[ $candidate =~ ^[0-9a-f]{40}$ && $base =~ ^[0-9a-f]{40}$ ]] || { printf 'malformed commit pins\n' >&2; exit 64; }
report=$out/cb-hidden-rows
mkdir -p "$report" || exit 2
scratch=$(mktemp -d "${TMPDIR:-/tmp}/release-before-k.XXXXXX") || exit 2
index=$scratch/index
paths=()
applied=0
restore_patch() {
  local rc=0
  if ((applied)); then
    for path in "${paths[@]}"; do
      if [[ -e $scratch/source/$path ]]; then cp -p -- "$scratch/source/$path" "$head/$path" || rc=2; else rm -f -- "$head/$path" || rc=2; fi
    done >"$out/release-before-k-restore.log" 2>&1
    if ((rc == 0)); then
      applied=0
      git -C "$head" diff --quiet "$candidate" -- || rc=2
    fi
    printf '%s\n' "$rc" >"$out/release-before-k-restore.exit"
  fi
  return "$rc"
}
cleanup() {
  local rc=$? restored
  trap - EXIT
  restore_patch
  restored=$?
  ((rc != 0 || restored == 0)) || rc=$restored
  if ((restored == 0)); then
    rm -rf -- "$scratch"
  else
    printf 'restoration failed; original files remain at %s/source\n' "$scratch" >&2
  fi
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
[[ $(git -C "$head" rev-parse HEAD) == "$candidate" ]] && git -C "$head" diff --quiet "$candidate" -- ||
  { printf 'the candidate checkout must have the pinned HEAD and no tracked edits\n' >&2; exit 2; }
GIT_INDEX_FILE=$index git -C "$head" read-tree "$candidate" &&
  GIT_INDEX_FILE=$index git -C "$head" apply --cached "$patch" || exit 2
tree=$(GIT_INDEX_FILE=$index git -C "$head" write-tree) || exit 2
mutation=$(git -C "$head" -c user.name='Measurement control' -c user.email='measurement-control@example.invalid' \
  commit-tree "$tree" -p "$candidate" -m 'Keep search word counts only for head writers') || exit 2
[[ $mutation =~ ^[0-9a-f]{40}$ ]] || exit 2
printf '%s\n' "$mutation" >"$report/release-before-k-mutation.commit"
git -C "$head" cat-file commit "$mutation" >"$report/release-before-k-mutation.commit-object.txt" &&
  printf '%s\n^%s\n' "$mutation" "$candidate" | git -C "$head" pack-objects --stdout --revs >"$report/release-before-k-mutation.pack" &&
  git -C "$head" diff --binary --full-index "$candidate" "$mutation" >"$report/release-before-k-mutation.diff" || exit 2
printf 'candidate %s\nbase %s\nlocal mutation commit %s (not pushed; no ref moved)\n' "$candidate" "$base" "$mutation"
mapfile -t paths < <(git -C "$head" diff --name-only "$candidate" "$mutation")
for path in "${paths[@]}"; do
  [[ -e $head/$path ]] || continue # the patch adds it, so its restoration removes it
  mkdir -p -- "$scratch/source/$(dirname "$path")" &&
    cp -p -- "$head/$path" "$scratch/source/$path" || exit 2
done
cat "$report/release-before-k-mutation.diff"
applied=1
git -C "$head" apply "$patch" || exit 2
GIT_INDEX_FILE=$index git -C "$head" diff --quiet "$mutation" -- "${paths[@]}" || exit 2
(cd "$head/packages/envoy" && DISPATCH_PREVIOUS_BUILD=$build MEASURE_BASE_COMMIT=$base DISPATCH_CURRENT_COMMIT=$mutation \
  go test -tags twobuild -count=1 -v -timeout=30m -run '^TestMeasureTheReleaseBeforeOnTheHeadSchema$' ./cmd/dispatch) \
  >"$out/release-before-k-raw.log" 2>&1
raw=$?
printf '%s\n' "$raw" >"$out/release-before-k-raw.exit"
restore_patch
restored=$?
grep -ho 'RELEASE_BEFORE_MEASUREMENT {.*' "$out/release-before-k-raw.log" |
  sed 's/^RELEASE_BEFORE_MEASUREMENT //' >"$report/release-before-k.jsonl"
python3 "$here/release-before-verdict.py" --mode k --head "$mutation" --base "$base" --raw-exit "$raw" \
  --verdict "$report/release-before-k-verdict.json" "$report/release-before-k.jsonl"
verdict=$?
printf '%s\n' "$verdict" >"$out/release-before-k-verdict.exit"
printf 'release-before k: raw measurement exit %s; restoration exit %s; control verdict exit %s\n' "$raw" "$restored" "$verdict"
((raw == 0)) || exit "$raw"
((restored == 0)) || exit "$restored"
exit "$verdict"
