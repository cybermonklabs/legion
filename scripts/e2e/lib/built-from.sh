#!/usr/bin/env bash
set -euo pipefail

root=${1:?usage: built-from.sh <root> [<binary>...]}
shift

if command -v jj >/dev/null && jj -R "$root" root >/dev/null 2>&1; then
  vcs=jj
  changed=$(jj -R "$root" log -r @ --no-graph -T 'if(empty, "", "yes")')
  parents=$(jj -R "$root" log -r @ --no-graph -T 'parents.map(|p| p.commit_id()).join(" ")')
  echo "source: $(jj -R "$root" log -r @ --no-graph -T 'commit_id')${changed:+ (working copy has changes)} on ${parents// / and }"
  if [ -n "$changed" ]; then
    echo "working-copy changes, sha256 $(jj -R "$root" diff --git | sha256sum | cut -d' ' -f1):"
    jj -R "$root" diff --stat | sed 's/^/  /'
  fi
else
  vcs=git
  parents=$(git -C "$root" rev-parse HEAD)
  echo "source: $parents"
  if [ -n "$(git -C "$root" status --porcelain)" ]; then
    index=$(mktemp)
    trap 'rm -f "$index"' EXIT
    cp -- "$(git -C "$root" rev-parse --path-format=absolute --git-path index)" "$index"
    GIT_INDEX_FILE=$index git -C "$root" add --intent-to-add --all
    echo "working-tree changes, sha256 $(GIT_INDEX_FILE=$index git -C "$root" diff HEAD | sha256sum | cut -d' ' -f1):"
    GIT_INDEX_FILE=$index git -C "$root" diff HEAD --stat | sed 's/^/  /'
  fi
fi
refuse() {
  echo "built-from: $*" >&2
  exit 1
}
for binary in "$@"; do
  info=$(go version -m "$binary" 2>&1) || refuse "$binary carries no Go build information: $info"
  revision=$(awk '$2 ~ /^vcs\.revision=/ { sub(/^vcs\.revision=/, "", $2); print $2 }' <<<"$info")
  modified=$(awk '$2 ~ /^vcs\.modified=/ { sub(/^vcs\.modified=/, "", $2); print $2 }' <<<"$info")
  [ -n "$revision" ] && [ -n "$modified" ] || refuse "$binary carries no vcs stamp (built with -buildvcs=false, or outside a checkout)"
  case " $parents " in *" $revision "*) ;; *) refuse "$binary was built from $revision, not from the source's $parents" ;; esac
  if [ "$vcs" = jj ]; then
    differs=$([ -n "$(jj -R "$root" diff --from "$revision" --to @ --name-only)" ] && echo true || echo false)
  else
    differs=$([ -n "$(git -C "$root" status --porcelain)" ] && echo true || echo false)
  fi
  [ "$modified" = "$differs" ] || refuse "$binary's stamp says vcs.modified=$modified at build time, and the tree now differs from $revision: $differs"
  echo "$(basename "$binary"): sha256 $(sha256sum "$binary" | cut -d' ' -f1), stamped $revision modified=$modified"
done
