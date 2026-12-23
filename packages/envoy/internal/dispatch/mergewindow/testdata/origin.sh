#!/usr/bin/env bash
# Shared immutable commit graph from .github/scripts/priority-conflicts.test.sh, the harness of CI's
# former priority check, which commit 0ba29150f1a6 of main holds.
set -euo pipefail
work=${1:?supply an empty fixture directory}
# The object format of the origin and the fixture: sha1, the default, or sha256, whose commits are
# 64 hex digits.
format=${2:-sha1}
# No GIT_ variable of the caller (a pod's GIT_DIR or GIT_CONFIG_*) reaches a git below, and no
# file under the caller's HOME either: git reads ~/.config/git/attributes and ~/.config/git/ignore
# even with no global configuration.
while IFS= read -r name; do unset "$name"; done < <(compgen -e | grep '^GIT_' || true)
unset XDG_CONFIG_HOME
export HOME="$work/home"
mkdir -p "$HOME"
export GIT_AUTHOR_DATE="2000-01-01T00:00:00Z" GIT_COMMITTER_DATE="2000-01-01T00:00:00Z"
# Under a host git an empty GIT_TEMPLATE_DIR copies no template, since git's own template directory
# is a host path that no test target declares; the declared git (//bazel/tools:git) puts its pinned
# templates, which are runfiles, in its place.
git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_TEMPLATE_DIR='' git -c user.name='CI test' \
    -c user.email=ci-test@example.com -c gc.auto=0 -c maintenance.auto=false "$@"
}

# The origin, at the path the script builds from GITHUB_SERVER_URL and GITHUB_REPOSITORY. A bare
# repository serves only its tips and ignores a filter unless told otherwise; GitHub serves both.
server="$work/server"
origin="$server/o/r.git"
mkdir -p "$server/o"
git_fixture init -q --bare --object-format="$format" "$origin"
git_fixture -C "$origin" config uploadpack.allowFilter true
git_fixture -C "$origin" config uploadpack.allowAnySHA1InWant true
# A push over the file transport starts receive-pack in the origin without the pusher's -c and
# GIT_CONFIG_* settings, so the origin turns off automatic maintenance in its own configuration.
git_fixture -C "$origin" config gc.auto 0
git_fixture -C "$origin" config maintenance.auto false

fixture="$work/fixture"
git_fixture init -q --object-format="$format" -b main "$fixture"

# body <prefix> [<line> <text>]...: nine lines, <prefix>1 to <prefix>9, each line named replaced by
# its text. Two edits with two unchanged lines between them merge cleanly.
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

# binary [<line> <text>]...: a binary file, a NUL byte and the numbers 1 to 400, a line each, each
# line named replaced by its text.
binary() {
  local script=''
  while [ $# -gt 0 ]; do
    script+="s/^$1\$/$2/;"
    shift 2
  done
  printf 'binary\0'
  seq 1 400 | sed "$script"
}

# put <file> <text>: writes <text> and a newline to <file>, making its directory.
put() {
  mkdir -p "$(dirname "$1")"
  printf '%s\n' "$2" > "$1"
}

# put_binary <file> [<line> <text>]...: writes the binary file `binary` makes to <file>.
put_binary() {
  local file=$1
  shift
  binary "$@" > "$file"
}

# on <parent> <message> <command>...: a commit on <parent> of what <command> does, run in the
# fixture's work tree (put, put_binary, `git_fixture mv` or `git_fixture rm`); prints its sha.
on() {
  local parent=$1 message=$2
  shift 2
  git_fixture -C "$fixture" checkout -q --detach "$parent"
  (cd "$fixture" && "$@") > /dev/null
  git_fixture -C "$fixture" add -A
  git_fixture -C "$fixture" commit -q -m "$message"
  git_fixture -C "$fixture" rev-parse HEAD
}

# merge_of <base> <head>: GitHub's test merge of a pull request's head into its base, the base
# first; prints its sha.
merge_of() {
  git_fixture -C "$fixture" checkout -q --detach "$1"
  git_fixture -C "$fixture" merge -q --no-ff --no-edit "$2" > /dev/null
  git_fixture -C "$fixture" rev-parse HEAD
}

# r.txt's lines are long, so git finds its rename after a merge has added conflict markers to it;
# n.txt's are short, so git finds that one only at the script's looser second try. k.txt starts
# with a line that reads like a conflict marker.
rp=r-a-line-of-the-file-two-sides-rename-long-enough-for-git-to-find-the-rename-
for prefix in s t o q w x y n; do
  body "$prefix" > "$fixture/$prefix.txt"
done
body "$rp" > "$fixture/r.txt"
body k 1 '<<<<<<< fixture' > "$fixture/k.txt"
binary > "$fixture/b.bin"
binary > "$fixture/v.bin"
git_fixture -C "$fixture" add -A
git_fixture -C "$fixture" commit -q -m "the first commit"
root=$(git_fixture -C "$fixture" rev-parse HEAD)
# main's tip: later commits of main that edit t2, which two stale priority pull requests edit too,
# set w5 as one of them, #16, also does, and edit r2, k3, y2, n2 and line 100 of b.bin and v.bin.
main=$(on "$root" "main edits t2" put t.txt "$(body t 2 't2 main')")
main=$(on "$main" "main sets w5 as #16 does" put w.txt "$(body w 5 'w5 shared')")
main=$(on "$main" "main edits r2" put r.txt "$(body "$rp" 2 "${rp}2 main")")
main=$(on "$main" "main edits k3" put k.txt "$(body k 1 '<<<<<<< fixture' 3 'k3 main')")
main=$(on "$main" "main edits y2" put y.txt "$(body y 2 'y2 main')")
main=$(on "$main" "main edits n2" put n.txt "$(body n 2 'n2 main')")
main=$(on "$main" "main edits b" put_binary b.bin 100 main)
main=$(on "$main" "main edits v" put_binary v.bin 100 main)

# The priority pull requests' heads.
p11=$(on "$main" "priority edits s5" put s.txt "$(body s 5 's5 priority')")
# #12 forked before main's t2 and edits t2 and t5: it conflicts with main at t2, lands t5 cleanly.
p12=$(on "$root" "stale priority edits t2 and t5" put t.txt "$(body t 2 't2 stale' 5 't5 stale')")
p14=$(on "$main" "queued priority edits q5" put q.txt "$(body q 5 'q5 queued')")
p15=$(on "$main" "priority adds a directory d" put d/inner.txt "inner")
# #16 forked there too, edits t2, and sets w5 as main does, which merges cleanly with main.
p16=$(on "$root" "stale priority edits t2" put t.txt "$(body t 2 't2 sixteen')")
p16=$(on "$p16" "stale priority sets w5" put w.txt "$(body w 5 'w5 shared')")
# #17 forked there too, renames r.txt to g.txt and edits r2: it conflicts with main at r2 of g.txt.
p17=$(on "$root" "stale priority renames r to g" git_fixture mv r.txt g.txt)
p17=$(on "$p17" "stale priority edits r2" put g.txt "$(body "$rp" 2 "${rp}2 seventeen")")
# #18 forked there too and deletes k.txt, which main edits: a modify/delete conflict.
p18=$(on "$root" "stale priority deletes k" git_fixture rm -q k.txt)
# #19 forked there too and edits line 300 of b.bin, which main edits too: a binary conflict.
p19=$(on "$root" "stale priority edits b" put_binary b.bin 300 nineteen)
# #40 and #50 are stacked on x_one, a branch of the root that a pull request of its own lands: each
# edits x2 on top of x_one's x2. #40 edits y2 too, which main edits: it is stale; #50 is not.
x_one=$(on "$root" "a change #40 and #50 are stacked on edits x2" put x.txt "$(body x 2 'x2 one')")
p40=$(on "$x_one" "stacked priority edits x2" put x.txt "$(body x 2 'x2 two')")
p40=$(on "$p40" "stacked priority edits y2" put y.txt "$(body y 2 'y2 forty')")
p50=$(on "$x_one" "fresh stacked priority edits x2" put x.txt "$(body x 2 'x2 fifty')")
# #41 forked there too, renames v.bin to z.bin and edits its line 300: a binary conflict with main
# at z.bin.
p41=$(on "$root" "stale priority renames v to z" git_fixture mv v.bin z.bin)
p41=$(on "$p41" "stale priority edits z" put_binary z.bin 300 forty-one)
# #60 forked there too, renames the short n.txt to p.txt and edits n2: it conflicts with main at n2
# of p.txt, and its copy of p.txt with conflict markers is too little like n.txt for git's 50%.
p60=$(on "$root" "stale priority renames n to p" git_fixture mv n.txt p.txt)
p60=$(on "$p60" "stale priority edits n2" put p.txt "$(body n 2 'n2 sixty')")

# Pull request #20's heads, one per case, and the run commit of each: its merge into main.
m_conflict=$(merge_of "$main" "$(on "$main" "edit s5" put s.txt "$(body s 5 's5 mine')")")
m_new=$(merge_of "$main" "$(on "$main" "add a file" put new.txt "new")")
m_far=$(merge_of "$main" "$(on "$main" "edit s1" put s.txt "$(body s 1 's1 mine')")")
m_apart=$(merge_of "$main" "$(on "$main" "edit t8" put t.txt "$(body t 2 't2 main' 8 't8 mine')")")
m_inside=$(merge_of "$main" "$(on "$main" "edit t5" put t.txt "$(body t 2 't2 main' 5 't5 mine')")")
m_moved=$(merge_of "$main" "$(on "$main" "take #12's t2, edit t5" put t.txt "$(body t 2 't2 stale' 5 't5 mine')")")
m_shared=$(merge_of "$main" "$(on "$main" "edit w5" put w.txt "$(body w 5 'w5 mine')")")
m_rename=$(merge_of "$main" "$(on "$main" "rename t to u" git_fixture mv t.txt u.txt)")
m_file=$(merge_of "$main" "$(on "$main" "add a file d" put d "a file")")
m_samename=$(merge_of "$main" "$(on "$main" "rename r to g, as #17 does" git_fixture mv r.txt g.txt)")
m_literal=$(merge_of "$main" "$(on "$main" "edit k5" put k.txt "$(body k 1 '<<<<<<< fixture' 3 'k3 main' 5 'k5 mine')")")
m_binary=$(merge_of "$main" "$(on "$main" "rename b to c" git_fixture mv b.bin c.bin)")
m_binedit=$(merge_of "$main" "$(on "$main" "edit b" put_binary b.bin 100 main 200 mine)")
m_binsame=$(merge_of "$main" "$(on "$main" "rename v to z, as #41 does" git_fixture mv v.bin z.bin)")
m_dep=$(merge_of "$main" "$x_one")
m_shortedit=$(merge_of "$main" "$(on "$main" "edit n8" put n.txt "$(body n 2 'n2 main' 8 'n8 mine')")")
m_shortsame=$(merge_of "$main" "$(on "$main" "rename n to p, as #60 does" git_fixture mv n.txt p.txt)")
m_shortinside=$(merge_of "$main" "$(on "$main" "edit n2" put n.txt "$(body n 2 'n2 mine')")")

# Transfer all fixture objects and refs in one push. A push per head starts
# receive-pack and checks connectivity again for each head.
refspecs=()
for sha in "$p11" "$p12" "$p14" "$p15" "$p16" "$p17" "$p18" "$p19" "$p40" "$p41" "$p50" "$p60" \
  "$m_conflict" "$m_new" "$m_far" "$m_apart" "$m_inside" "$m_moved" "$m_shared" "$m_rename" \
  "$m_file" "$m_samename" "$m_literal" "$m_binary" "$m_binedit" "$m_binsame" "$m_dep" \
  "$m_shortedit" "$m_shortsame" "$m_shortinside"; do
  refspecs+=("$sha:refs/fixture/$sha")
done
git_fixture -C "$fixture" push -q "$origin" "${refspecs[@]}"
for name in root main p11 p12 p14 p15 p16 p17 p18 p19 p40 p41 p50 p60 x_one m_conflict m_new m_far m_apart m_inside m_moved m_shared m_rename m_samename m_shortedit m_shortsame m_shortinside m_literal m_binedit m_binary m_binsame m_file m_dep; do
  printf "%s %s\n" "$name" "${!name}"
done
