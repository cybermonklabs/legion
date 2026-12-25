#!/usr/bin/env bash
# collect-inputs.sh [path...] | --check: copies files the tools read from the issue's scratch tree
# (INPUTS_SOURCE, default /legion/scratch/tmp/i7290, the path relative to it) into inputs/<path>, so
# that a commit of this directory runs the frozen set with nothing else of that tree; with no path,
# every path inputs/SOURCES names, again. inputs/SOURCES keeps one line a file, "<path> <sha256 of the
# source when collected> <sha256 of the copy>". The two differ for make-clag.sh, whose one scratch
# path, the legion-remote-test.sh it runs, is made the copy beside it in inputs/, for
# fill-jobs/cloudlog.sh, whose copy fails on a page that Cloud Logging refuses, for
# step1-m9/csame.re, whose copy leaves out a test that main deleted, for
# step1-m9/kept-nv/combined-job.sh, whose copy selects the 123 c-kept cases and rejects missing passes, for
# step2-m9/page/cpagefz.sh, whose copy runs the awaited-save inventory and takes JUDGES and an idle
# time in seconds, as its source does not, so collecting any again drops those, and for
# freeze/shaped/jobs/corpus.sh,
# step2-m9/write-lag/clag/clag-body.sh and step2-m9/write-lag/v13/count-jobs/run-cwrite*.sh, whose
# copies' waits count only the block index the block-index loop can drain, so collecting them again
# drops that.
# An input with a committed source of record (record below, a blob of REPO_GIT) must be that file
# byte for byte: a source that is not stops the run before anything is copied. --check copies
# nothing and holds the inputs/ copies of those inputs to their records.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
src=${INPUTS_SOURCE:-/legion/scratch/tmp/i7290}
repo=${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}
list=$here/inputs/SOURCES
declare -A record=(
  [step2-m9/page/analyze_v29.py]=c9b36f21501f929282531b23bdf58931f00e9b29:measure/c-page/analyze_v29.py
  [step1-m9/gate-record.py]=886985ed09a43f1e7eb6687097589b39a703c658:packages/envoy/loadtest/frozen/step1/gate-record.py
  [step1-m9/shard-of.py]=886985ed09a43f1e7eb6687097589b39a703c658:packages/envoy/loadtest/frozen/step1/shard-of.py
)
# of_record <file> <path>: fails, with both sha256s, where <path> has a record that <file> is not.
of_record() {
  local want got
  [ -n "${record[$2]:-}" ] || return 0
  if ! /usr/bin/git --git-dir="$repo" cat-file -e "${record[$2]}" 2> /dev/null; then
    echo "collect-inputs.sh: $2's source of record ${record[$2]} is not in $repo" >&2
    return 1
  fi
  want=$(/usr/bin/git --git-dir="$repo" cat-file blob "${record[$2]}" | sha256sum | cut -c1-64)
  got=$(sha256sum < "$1" | cut -c1-64)
  [ "$got" = "$want" ] || { echo "collect-inputs.sh: $1 (sha256 $got) is not $2's source of record ${record[$2]} (sha256 $want)" >&2; return 1; }
}
if [ "${1:-}" = --check ]; then
  bad=0
  for p in "${!record[@]}"; do of_record "$here/inputs/$p" "$p" || bad=1; done
  exit "$bad"
fi
declare -A line=()
if [ -f "$list" ]; then
  while read -r p rest; do line[$p]="$p $rest"; done < "$list"
fi
paths=("$@")
[ "${#paths[@]}" -gt 0 ] || paths=("${!line[@]}")
[ "${#paths[@]}" -gt 0 ] || { echo "collect-inputs.sh: no path given and no $list" >&2; exit 1; }
for p in "${paths[@]}"; do
  case $p in /* | *..*) echo "collect-inputs.sh: $p is not a path inside $src" >&2; exit 1 ;; esac
  [ -f "$src/$p" ] || { echo "collect-inputs.sh: no file $src/$p" >&2; exit 1; }
  of_record "$src/$p" "$p" || exit 1
done
for p in "${paths[@]}"; do
  mkdir -p "$here/inputs/$(dirname "$p")"
  cp -p "$src/$p" "$here/inputs/$p.tmp"
  if [ "$p" = step2-m9/write-lag/clag/make-clag.sh ]; then
    sed -i 's|^/legion/scratch/tmp/i7290/legion-remote-test.sh |"$here/../../../legion-remote-test.sh" |' "$here/inputs/$p.tmp"
  fi
  if grep -n '/legion/scratch/tmp/i7290' "$here/inputs/$p.tmp" >&2; then
    rm -f "$here/inputs/$p.tmp"
    echo "collect-inputs.sh: the copy of $p still names the scratch tree (lines above)" >&2
    exit 1
  fi
  mv "$here/inputs/$p.tmp" "$here/inputs/$p"
  line[$p]="$p $(sha256sum < "$src/$p" | cut -c1-64) $(sha256sum < "$here/inputs/$p" | cut -c1-64)"
  echo "collected $p"
done
printf '%s\n' "${line[@]}" | sort > "$list.tmp"
mv "$list.tmp" "$list"
