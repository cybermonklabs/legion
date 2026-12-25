#!/usr/bin/env bash
set -uo pipefail
usage='usage: local-mutation.sh <checkout> <candidate> <patch> <output directory> -- <command...>'
(( $# >= 6 )) && [[ $5 == -- ]] || { printf '%s\n' "$usage" >&2; exit 64; }
checkout=$(realpath -e -- "$1") || exit 2
candidate=$2
patch=$(realpath -e -- "$3") || exit 2
mkdir -p -- "$4" || exit 2
out=$(realpath -e -- "$4") || exit 2
shift 5
[[ $candidate =~ ^[0-9a-f]{40}$ ]] || { printf 'candidate must be a full commit\n' >&2; exit 64; }
[[ $(git -C "$checkout" rev-parse HEAD) == "$candidate" ]] && git -C "$checkout" diff --quiet "$candidate" -- ||
  { printf 'candidate checkout must have its pinned HEAD and no tracked edits\n' >&2; exit 2; }
scratch=$(mktemp -d "${TMPDIR:-/tmp}/local-mutation.XXXXXXXX") || exit 2
index=$scratch/index
paths=()
original=()
applied=0
restore_result=""
restore() {
  local status=0 at path
  [[ -z $restore_result ]] || return "$restore_result"
  if ((applied)); then
    for at in "${!paths[@]}"; do
      path=${paths[$at]}
      if [[ ${original[$at]} == yes ]]; then
        mkdir -p -- "$checkout/$(dirname "$path")" && cp -p -- "$scratch/source/$path" "$checkout/$path" || status=2
      else
        rm -f -- "$checkout/$path" || status=2
      fi
    done >"$out/restore.log" 2>&1
    if ((status == 0)); then
      git -C "$checkout" diff --quiet "$candidate" -- || status=2
      [[ $(git -C "$checkout" rev-parse HEAD) == "$candidate" ]] || status=2
    fi
    printf '%s\n' "$status" >"$out/restore.exit"
    ((status != 0)) || applied=0
    restore_result=$status
  fi
  return "$status"
}
cleanup() {
  local status=$? restored
  trap - EXIT
  restore
  restored=$?
  ((status != 0 || restored == 0)) || status=$restored
  if ((restored == 0)); then
    rm -rf -- "$scratch"
  else
    printf 'restoration failed; original files remain in %s/source\n' "$scratch" >&2
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
GIT_INDEX_FILE=$index git -C "$checkout" read-tree "$candidate" &&
  GIT_INDEX_FILE=$index git -C "$checkout" apply --cached "$patch" || exit 2
tree=$(GIT_INDEX_FILE=$index git -C "$checkout" write-tree) || exit 2
mutation=$(git -C "$checkout" -c user.name='Measurement control' -c user.email='measurement-control@example.invalid' \
  commit-tree "$tree" -p "$candidate" -m "Measurement control: $(basename "$patch")") || exit 2
printf '%s\n' "$mutation" >"$out/mutation.commit"
printf '%s\n' "$tree" >"$out/mutation.tree"
git -C "$checkout" cat-file commit "$mutation" >"$out/mutation.commit-object.txt" &&
  git -C "$checkout" diff --binary --full-index "$candidate" "$mutation" >"$out/mutation.diff" &&
  printf '%s\n^%s\n' "$mutation" "$candidate" | git -C "$checkout" pack-objects --stdout --revs >"$out/mutation.pack" || exit 2
mapfile -d '' -t paths < <(git -C "$checkout" diff --name-only -z "$candidate" "$mutation")
((${#paths[@]} > 0)) || { printf 'control changes no path\n' >&2; exit 2; }
for path in "${paths[@]}"; do
  if [[ -f $checkout/$path && ! -L $checkout/$path ]]; then
    original+=(yes)
    mkdir -p -- "$scratch/source/$(dirname "$path")" && cp -p -- "$checkout/$path" "$scratch/source/$path" || exit 2
  elif [[ ! -e $checkout/$path && ! -L $checkout/$path ]]; then
    original+=(no)
  else
    printf 'control path must be a regular file or absent: %s\n' "$path" >&2
    exit 2
  fi
done
printf 'candidate %s\nlocal mutation %s (never pushed; HEAD and refs unchanged)\n' "$candidate" "$mutation"
cat "$out/mutation.diff"
applied=1
git -C "$checkout" apply "$patch" && GIT_INDEX_FILE=$index git -C "$checkout" diff --quiet -- || exit 2
(cd "$checkout" && "$@")
raw=$?
printf '%s\n' "$raw" >"$out/raw.exit"
restore
restored=$?
printf 'mutation raw exit %s; restore exit %s\n' "$raw" "$restored"
((raw == 0)) || exit "$raw"
exit "$restored"
