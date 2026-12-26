#!/usr/bin/env bash
set -euo pipefail
work=${1:?supply an empty fixture directory}
format=${2:-sha1}
# No GIT_ variable of the caller (a pod's GIT_DIR or GIT_CONFIG_*) reaches a git below, and no
# file under the caller's HOME either: git reads ~/.config/git/attributes and ~/.config/git/ignore
# even with no global configuration.
while IFS= read -r name; do unset "$name"; done < <(compgen -e | grep '^GIT_' || true)
unset XDG_CONFIG_HOME
export HOME="$work/home"
mkdir -p "$HOME"
git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c gc.auto=0 -c maintenance.auto=false "$@"
}

server="$work/server"
origin="$server/o/r.git"
mkdir -p "$server/o"
git_fixture init -q --template= --bare --object-format="$format" "$origin"
git_fixture -C "$origin" config uploadpack.allowFilter true
git_fixture -C "$origin" config uploadpack.allowAnySHA1InWant true
git_fixture -C "$origin" config gc.auto 0
git_fixture -C "$origin" config maintenance.auto false

body() {
  local prefix=$1 i lines=()
  shift
  for i in 1 2 3 4 5 6 7 8 9; do
    lines[i]="$prefix$i"
  done
  while [ $# -gt 0 ]; do
    lines[$1]=$2
    shift 2
  done
  printf '%s\n' "${lines[@]}"
}

binary() {
  local i lines=()
  for ((i = 1; i <= 400; i++)); do
    lines[i]=$i
  done
  while [ $# -gt 0 ]; do
    lines[$1]=$2
    shift 2
  done
  printf 'binary\0'
  printf '%s\n' "${lines[@]}"
}

stream="$work/import.stream"
marks=0
names=()

put() {
  printf 'M 100644 inline %s\ndata <<END\n' "$1"
  "${@:2}"
  printf 'END\n'
}

move() { printf 'R %s %s\n' "$1" "$2"; }

remove() { printf 'D %s\n' "$1"; }

commit() {
  marks=$((marks + 1))
  names+=("$1")
  printf -v "$1" ':%d' "$marks"
  printf 'commit refs/pending\nmark :%d\n' "$marks"
  printf '%s CI test <ci-test@example.com> 946684800 +0000\n' author committer
  printf 'data <<END\n%s\nEND\n' "$2"
}

on() {
  commit "$1" "$3"
  printf 'from %s\n' "$2"
  "${@:4}"
}

# The detached-HEAD merge message names its second parent's object ID, so merges are imported after
# their heads. Each head changes one file main left alone; replaying that change gives the merge tree.
merge_of() {
  commit "$1" "Merge commit '$2' into HEAD"
  printf 'from %s\nmerge %s\n' "$main" "$2"
  "${@:3}"
}

import() {
  local id sha name shas=()
  printf 'reset refs/pending\n\n' >> "$stream"
  git_fixture -C "$origin" fast-import --quiet --export-marks="$work/import.marks" < "$stream"
  while read -r id sha; do
    shas[${id#:}]=$sha
  done < "$work/import.marks"
  for name in "${names[@]}"; do
    id=${!name}
    case $id in
      :*) printf -v "$name" '%s' "${shas[${id#:}]}" ;;
    esac
  done
  names=()
}

cases() {
  "$1" m_conflict "edit s5" put s.txt body s 5 's5 mine'
  "$1" m_new "add a file" put new.txt echo new
  "$1" m_far "edit s1" put s.txt body s 1 's1 mine'
  "$1" m_apart "edit t8" put t.txt body t 2 't2 main' 8 't8 mine'
  "$1" m_inside "edit t5" put t.txt body t 2 't2 main' 5 't5 mine'
  "$1" m_moved "take #12's t2, edit t5" put t.txt body t 2 't2 stale' 5 't5 mine'
  "$1" m_shared "edit w5" put w.txt body w 5 'w5 mine'
  "$1" m_rename "rename t to u" move t.txt u.txt
  "$1" m_file "add a file d" put d echo 'a file'
  "$1" m_samename "rename r to g, as #17 does" move r.txt g.txt
  "$1" m_literal "edit k5" put k.txt body k 1 '<<<<<<< fixture' 3 'k3 main' 5 'k5 mine'
  "$1" m_binary "rename b to c" move b.bin c.bin
  "$1" m_binedit "edit b" put b.bin binary 100 main 200 mine
  "$1" m_binsame "rename v to z, as #41 does" move v.bin z.bin
  "$1" m_shortedit "edit n8" put n.txt body n 2 'n2 main' 8 'n8 mine'
  "$1" m_shortsame "rename n to p, as #60 does" move n.txt p.txt
  "$1" m_shortinside "edit n2" put n.txt body n 2 'n2 mine'
}
case_head() { on "${1}_head" "$main" "${@:2}"; }
case_merge() {
  local head=${1}_head
  merge_of "$1" "${!head}" "${@:3}"
}

# r.txt's lines are long, so git finds its rename after a merge has added conflict markers to it;
# n.txt's are short, so git finds that one only at the script's looser second try. k.txt starts
# with a line that reads like a conflict marker.
rp=r-a-line-of-the-file-two-sides-rename-long-enough-for-git-to-find-the-rename-
{
  commit root "the first commit"
  for prefix in s t o q w x y n; do
    put "$prefix.txt" body "$prefix"
  done
  put r.txt body "$rp"
  put k.txt body k 1 '<<<<<<< fixture'
  put b.bin binary
  put v.bin binary
  on main "$root" "main edits t2" put t.txt body t 2 't2 main'
  on main "$main" "main sets w5 as #16 does" put w.txt body w 5 'w5 shared'
  on main "$main" "main edits r2" put r.txt body "$rp" 2 "${rp}2 main"
  on main "$main" "main edits k3" put k.txt body k 1 '<<<<<<< fixture' 3 'k3 main'
  on main "$main" "main edits y2" put y.txt body y 2 'y2 main'
  on main "$main" "main edits n2" put n.txt body n 2 'n2 main'
  on main "$main" "main edits b" put b.bin binary 100 main
  on main "$main" "main edits v" put v.bin binary 100 main

  on p11 "$main" "priority edits s5" put s.txt body s 5 's5 priority'
  on p12 "$root" "stale priority edits t2 and t5" put t.txt body t 2 't2 stale' 5 't5 stale'
  on p14 "$main" "queued priority edits q5" put q.txt body q 5 'q5 queued'
  on p15 "$main" "priority adds a directory d" put d/inner.txt echo inner
  on p16 "$root" "stale priority edits t2" put t.txt body t 2 't2 sixteen'
  on p16 "$p16" "stale priority sets w5" put w.txt body w 5 'w5 shared'
  on p17 "$root" "stale priority renames r to g" move r.txt g.txt
  on p17 "$p17" "stale priority edits r2" put g.txt body "$rp" 2 "${rp}2 seventeen"
  on p18 "$root" "stale priority deletes k" remove k.txt
  on p19 "$root" "stale priority edits b" put b.bin binary 300 nineteen
  on x_one "$root" "a change #40 and #50 are stacked on edits x2" put x.txt body x 2 'x2 one'
  on p40 "$x_one" "stacked priority edits x2" put x.txt body x 2 'x2 two'
  on p40 "$p40" "stacked priority edits y2" put y.txt body y 2 'y2 forty'
  on p50 "$x_one" "fresh stacked priority edits x2" put x.txt body x 2 'x2 fifty'
  on p41 "$root" "stale priority renames v to z" move v.bin z.bin
  on p41 "$p41" "stale priority edits z" put z.bin binary 300 forty-one
  on p60 "$root" "stale priority renames n to p" move n.txt p.txt
  on p60 "$p60" "stale priority edits n2" put p.txt body n 2 'n2 sixty'

  cases case_head
} > "$stream"
import

{
  cases case_merge
  merge_of m_dep "$x_one" put x.txt body x 2 'x2 one'
} > "$stream"
import

for sha in "$p11" "$p12" "$p14" "$p15" "$p16" "$p17" "$p18" "$p19" "$p40" "$p41" "$p50" "$p60" \
  "$m_conflict" "$m_new" "$m_far" "$m_apart" "$m_inside" "$m_moved" "$m_shared" "$m_rename" \
  "$m_file" "$m_samename" "$m_literal" "$m_binary" "$m_binedit" "$m_binsame" "$m_dep" \
  "$m_shortedit" "$m_shortsame" "$m_shortinside"; do
  printf 'create refs/fixture/%s %s\n' "$sha" "$sha"
done | git_fixture -C "$origin" update-ref --stdin
for name in root main p11 p12 p14 p15 p16 p17 p18 p19 p40 p41 p50 p60 x_one m_conflict m_new m_far m_apart m_inside m_moved m_shared m_rename m_samename m_shortedit m_shortsame m_shortinside m_literal m_binedit m_binary m_binsame m_file m_dep; do
  printf "%s %s\n" "$name" "${!name}"
done
