#!/usr/bin/env bash
# sync-committed.sh <committed dir>: makes the committed copy of the frozen tools (a workspace's
# packages/envoy/loadtest/frozen) the live tools of this directory, then compares the two and exits
# 1 on any difference, so that a commit of it cannot lag the tools that ran.
# The tools are every *.sh, *.py, *.c, *.conf and *.patch file, stub/bin/, and inputs/ whole; never
# runs/, quotas/, limits-scripts*/ (render/climits.sh's cache) or controls/work/, nor any output beside
# the tools (*.out, *.log, *.txt but in inputs/). Before it copies, it checks inputs/: each file that
# inputs/SOURCES names has the sha256 SOURCES gives its copy, and where its source is on this pod,
# the source still has the sha256 it had when collect-inputs.sh copied it (a changed source stops
# the sync: run collect-inputs.sh <path> to take the change, or restore the source), and each input
# with a committed source of record is that file (collect-inputs.sh --check).
# External runner/table bytes must be absent from inputs/. No external bundle is needed for sync.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
dest=$(cd "${1:?usage: sync-committed.sh <committed dir>}" && pwd)
[ "$dest" != "$here" ] || { echo "sync-committed.sh: <committed dir> is this directory" >&2; exit 1; }
src=${INPUTS_SOURCE:-/legion/scratch/tmp/i7290}
tools() {
  (cd "$1" && find . \( -path ./runs -o -path ./quotas -o -path ./controls/work -o -name 'limits-scripts*' \) -prune -o -type f \
    \( -path './inputs/*' -o -path './stub/bin/*' -o -name '*.sh' -o -name '*.py' -o -name '*.c' -o -name '*.conf' -o -name '*.patch' \) -print |
    sed 's|^\./||' | LC_ALL=C sort)
}
bad=0
while read -r p was copy; do
  case ${p##*/} in
    legion-remote-test.sh | pkgcache-env.json)
      echo "SYNC inputs/$p: external runtime input must not be in SOURCES"
      bad=1
      continue
      ;;
  esac
  [ -f "$here/inputs/$p" ] || { echo "SYNC inputs/$p: missing"; bad=1; continue; }
  [ "$(sha256sum < "$here/inputs/$p" | cut -c1-64)" = "$copy" ] || { echo "SYNC inputs/$p: not the copy SOURCES names"; bad=1; }
  if [ -f "$src/$p" ] && [ "$(sha256sum < "$src/$p" | cut -c1-64)" != "$was" ]; then
    echo "SYNC inputs/$p: its source $src/$p changed since it was collected"
    bad=1
  fi
done < "$here/inputs/SOURCES"
[ "$(tools "$here" | grep '^inputs/' | grep -vx 'inputs/SOURCES' | sed 's|^inputs/||')" = "$(awk '{ print $1 }' "$here/inputs/SOURCES" | LC_ALL=C sort)" ] ||
  { echo "SYNC inputs/ holds other files than SOURCES names"; bad=1; }
bash "$here/collect-inputs.sh" --check || { echo "SYNC inputs/: an input is not its source of record"; bad=1; }
[ "$bad" = 0 ] || { echo "sync-committed.sh: inputs/ is not as collected; nothing copied" >&2; exit 1; }

tools "$here" > "$dest/.live-tools"
while read -r f; do
  grep -qxF "$f" "$dest/.live-tools" || { rm -f "$dest/$f"; echo "removed $f"; }
done < <(cd "$dest" && find . -type f ! -name .live-tools | sed 's|^\./||' | LC_ALL=C sort)
while read -r f; do
  if ! cmp -s "$here/$f" "$dest/$f" || [ "$(stat -c %a "$here/$f")" != "$(stat -c %a "$dest/$f")" ]; then
    mkdir -p "$dest/$(dirname "$f")"
    cp -p "$here/$f" "$dest/$f"
    echo "copied $f"
  fi
done < "$dest/.live-tools"
rm -f "$dest/.live-tools"
find "$dest" -type d -empty -delete

if [ "$(tools "$here")" != "$(cd "$dest" && find . -type f | sed 's|^\./||' | LC_ALL=C sort)" ]; then
  echo "SYNC the committed files are not the live tools:"
  diff <(tools "$here") <(cd "$dest" && find . -type f | sed 's|^\./||' | LC_ALL=C sort) | grep '^[<>]'
  exit 1
fi
while read -r f; do
  cmp -s "$here/$f" "$dest/$f" || { echo "SYNC $f differs"; bad=1; }
  [ "$(stat -c %a "$here/$f")" = "$(stat -c %a "$dest/$f")" ] || { echo "SYNC $f: mode $(stat -c %a "$dest/$f"), live $(stat -c %a "$here/$f")"; bad=1; }
done < <(tools "$here")
[ "$bad" = 0 ] || exit 1
echo "sync-committed.sh: $dest holds the $(tools "$here" | wc -l) live tool files, byte for byte"
