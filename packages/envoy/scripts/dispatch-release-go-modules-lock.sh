#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
root=$(cd -- "$here/../../.." && pwd)
lock=$root/packages/envoy/scripts/dispatch-release-go-modules.lock
remote=${DISPATCH_RELEASE_REMOTE:-https://github.com/cybermonklabs/legion.git}

if [ "$#" -eq 0 ]; then
  echo "usage: dispatch-release-go-modules-lock.sh <release commit>...: writes $lock for those commits" >&2
  exit 2
fi
for commit in "$@"; do
  [[ $commit =~ ^[0-9a-f]{40}$ ]] || {
    echo "dispatch-release-go-modules-lock: $commit is not a full commit of 40 lower-case hex" >&2
    exit 2
  }
done
go=$(go env GOROOT)/bin/go
[ -x "$go" ] || {
  echo "dispatch-release-go-modules-lock: no go at $go (go env GOROOT)" >&2
  exit 1
}

base=${DISPATCH_RELEASE_LOCK_WORK:-/dev/shm}
[ -d "$base" ] && [ -w "$base" ] || base=${TMPDIR:-/tmp}
work=$(mktemp -d "$base/dispatch-release-go-modules-lock.XXXXXX")
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/tmp" "$work/trees"

git init -q --bare "$work/repo"
git -C "$work/repo" fetch -q --depth=1 "$remote" "$@"
for commit in "$@"; do
  git -C "$work/repo" ls-tree -r --name-only "$commit" |
    awk '$0 ~ "(^|/)go[.](mod|sum|work|work[.]sum)$" && $0 !~ "(^|/)node_modules/"' > "$work/files"
  while IFS= read -r path; do
    mkdir -p "$work/trees/$commit/$(dirname -- "$path")"
    git -C "$work/repo" cat-file blob "$commit:$path" > "$work/trees/$commit/$path"
  done < "$work/files"
done

env -i PATH=/usr/bin:/bin LC_ALL=C TMPDIR="$work/tmp" ${GOCACHE:+GOCACHE="$GOCACHE"} \
  bash "$root/bazel/go/module-proxy.sh" "$go" "$root/bazel/tools/go-module-pinned.sh" "$work/trees" "$work/goproxy" \
  dispatch-release-go-modules-lock releases

{
  printf 'commit %s\n' "$@" | LC_ALL=C sort -u
  (cd "$work/goproxy" && find . -type f \( -name '*.zip' -o -name '*.mod' \) -print0 | LC_ALL=C sort -z | xargs -0 -r sha256sum) |
    awk '{ sub("^[.]/", "", $2); print "file " $1 " " $2 }'
} > "$work/lock"
mv -f -- "$work/lock" "$lock"
echo "dispatch-release-go-modules-lock: wrote $(grep -c '^file ' "$lock") files of $# commits to $lock" >&2
