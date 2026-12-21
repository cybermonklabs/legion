#!/usr/bin/env bash
# history.sh <checkout> <out> [NAME=VALUE]...: writes <out>/facts.json and, where it reads a
# history, <out>/repo, the git repository of the commits the registry check reads
# (tools/moves/registry/history.bzl). NAME is REGISTRY_MODE, REGISTRY_BASE_SHA, REGISTRY_HEAD_SHA,
# CI_COMPARISON_KIND or GITHUB_ACTIONS, with the value Bazel's client environment gives it; a name
# not given is unset. The state it writes, from those values alone:
#   none     CI_COMPARISON_KIND=none, the no-base fact: no git is read;
#   unset    another CI_COMPARISON_KIND, no REGISTRY_MODE on GitHub Actions (a job that runs no
#            test), a local run in a colocated jj workspace whose @- is not git's HEAD (a git
#            command moved HEAD after jj last ran), or a history it cannot read; the reason says
#            which, and where its cause is in the checkout (a git or jj read that failed, a commit
#            or file it lacks and cannot fetch), ends with the command that reads the history again
#            (history.bzl says why);
#   unread   a REGISTRY_MODE other than head and merged-range, or one with no base or head: no git
#            is read, and the test refuses the range as it would without this repository;
#   history  repo holds the commits of the range: in head mode every commit of merge-base..head
#            and merge-base..base, in merged-range mode base..head and the base, and with no mode
#            (a local run) head mode over HEAD (jj's @- in a jj workspace) and origin/main.
# Every boundary commit of that walk that is an ancestor of a merge base (in merged-range mode, of
# the base) brings the commits between it and that commit too, so that a walk the check runs
# after the merge base, such as manifest.ordered's log, stops where it stops in the checkout. The
# boundary commits of the resulting set are included and listed in repo/shallow, and no other:
# git takes a listed commit as having no parents. Each included commit's whole tree is there
# without file bytes, with the files under tools/moves/registry. Only where the range adds a map
# are whole files there: in head mode the merge base's, which the map is checked against
# (check.CheckRegenerates), and in merged-range mode those of each parent of an entry that adds a
# map and of the merge bases of any two of them: every file a git merge-tree of two of its parents
# reads, so that each pull request of a merge of three or more can be held to the map on its own.
#
# Bazel hashes what it writes, so the bytes depend only on the commits: loose objects, a config
# written whole, HEAD naming refs/heads/registry-head (the head), refs/remotes/origin/main (the
# base), a sorted shallow list, and no index, FETCH_HEAD, reflog or path of the checkout. It reads
# the checkout's objects, fetching the files a partial clone lacks in one batch. Where the
# checkout lacks a named commit, it fetches the history of the named commits from the checkout's
# origin, without files, into a scratch repository of its own, which goes when the script ends.
#
# With no mode outside GitHub Actions it prints `watch <path>` for each file whose change moves
# HEAD or origin/main, for history.bzl to watch, and, where it writes unset because a colocated jj
# workspace's @- is not git's HEAD, jj's working-copy file, which jj's next command writes.
#
# Exit codes: 0 done (facts.json gives the state), 2 a usage error.
set -euo pipefail

if [ "$#" -lt 2 ]; then
  echo "usage: history.sh <checkout> <out> [NAME=VALUE]..." >&2
  exit 2
fi
checkout=$1 out=$2
shift 2
declare -A given=()
for argument in "$@"; do
  case $argument in
    REGISTRY_MODE=* | REGISTRY_BASE_SHA=* | REGISTRY_HEAD_SHA=* | CI_COMPARISON_KIND=* | GITHUB_ACTIONS=*)
      given[${argument%%=*}]=${argument#*=}
      ;;
    *)
      echo "history.sh: $argument is not NAME=VALUE for a NAME of REGISTRY_MODE, REGISTRY_BASE_SHA, REGISTRY_HEAD_SHA, CI_COMPARISON_KIND and GITHUB_ACTIONS" >&2
      exit 2
      ;;
  esac
done

# A variable that points git at another store, work tree or index would read another repository,
# and a replace ref would change what a commit holds.
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE GIT_COMMON_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES
export GIT_NO_REPLACE_OBJECTS=1 GIT_TERMINAL_PROMPT=0 LC_ALL=C
mkdir -p "$out"
out=$(cd "$out" && pwd)
work=
scratch=
trap 'rm -rf -- ${work:+"$work"} ${scratch:+"$scratch"}' EXIT

# json <text>: text as a JSON string.
json() {
  local text=$1 escaped='' char i
  for ((i = 0; i < ${#text}; i++)); do
    char=${text:i:1}
    case $char in
      '"') escaped+='\"' ;;
      \\) escaped+="\\\\" ;;
      [[:cntrl:]])
        printf -v char '\\u%04x' "'$char"
        escaped+=$char
        ;;
      *) escaped+=$char ;;
    esac
  done
  printf '"%s"' "$escaped"
}

mode=null base='' head=''
# finish <state> <reason>: writes facts.json and exits 0. Any state but history leaves no
# repository.
finish() {
  [ "$1" = history ] || rm -rf -- "$out/repo"
  printf '{\n  "state": %s,\n  "reason": %s,\n  "mode": %s,\n  "base": %s,\n  "head": %s\n}\n' \
    "$(json "$1")" "$(json "$2")" "$mode" "$(json "$base")" "$(json "$head")" > "$out/facts.json"
  exit 0
}

# refetch: what reads the history again once the cause of an unset in the checkout is fixed, which
# changes no input of the fetch (history.bzl).
refetch="once that is fixed, \`bazel fetch --force --repo=@registry_history\` reads the history again"
# checkout_unset <reason>: finish unset, the reason followed by refetch.
checkout_unset() { finish unset "$1; $refetch"; }

# error: the first line git or jj wrote to standard error in the last read, then refetch.
error() { printf '%s; %s' "$(head -n 1 "$work/stderr" 2> /dev/null || true)" "$refetch"; }

if [ -n "${given[CI_COMPARISON_KIND]+set}" ]; then
  [ "${given[CI_COMPARISON_KIND]}" != none ] ||
    finish none ""
  finish unset "CI_COMPARISON_KIND is \"${given[CI_COMPARISON_KIND]}\": a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND"
fi
local_run=
if [ -n "${given[REGISTRY_MODE]+set}" ]; then
  mode=$(json "${given[REGISTRY_MODE]}")
  base=${given[REGISTRY_BASE_SHA]:-} head=${given[REGISTRY_HEAD_SHA]:-}
  case ${given[REGISTRY_MODE]} in
    head | merged-range) ;;
    *) finish unread "the check refuses this mode before it reads any history" ;;
  esac
  [ -n "$base" ] && [ -n "$head" ] ||
    finish unread "the check refuses a range with no base or no head before it reads any history"
  for name in REGISTRY_BASE_SHA REGISTRY_HEAD_SHA; do
    [[ ${given[$name]} =~ ^[0-9a-f]{40}$ ]] ||
      finish unset "$name is ${given[$name]}, which is not a full commit id: the history is keyed by the commits a run names, and a key on a ref name would not follow the ref"
  done
elif [ "${given[GITHUB_ACTIONS]:-}" = true ]; then
  finish unset "REGISTRY_MODE is unset on GitHub Actions: a job that runs this test names its mode and range (.github/scripts/ci-leg.sh), and a job that runs none, such as the targets job's bazel-diff or the repository-cache fill, reads no history"
else
  local_run=1
fi

work=$(mktemp -d "$out/.work.XXXXXX")
# The checkout's git store, as the check finds it (gitx.Open): a jj workspace's when jj answers
# for the checkout and git's toplevel, if any, holds it, else git's.
top='' gitdir='' jjroot='' store='' colocated=''
if lines=$(git -C "$checkout" rev-parse --show-toplevel --absolute-git-dir 2> /dev/null); then
  top=${lines%%$'\n'*} gitdir=${lines#*$'\n'}
fi
jjroot=$(cd "$checkout" && jj --ignore-working-copy root 2> /dev/null) || jjroot=
if [ -n "$jjroot" ] && { [ -z "$top" ] || [[ $(cd "$jjroot" && pwd -P)/ == "$(cd "$top" && pwd -P)"/* ]]; }; then
  if [ -n "$top" ] && [[ $(cd "$top" && pwd -P)/ == "$(cd "$jjroot" && pwd -P)"/* ]]; then
    store=$gitdir colocated=1
  else
    store=$(jj --ignore-working-copy -R "$jjroot" git root 2> "$work/stderr") ||
      finish unset "the checkout is a jj workspace whose git store jj does not name: $(error)"
  fi
else
  jjroot=
  [ -n "$gitdir" ] ||
    checkout_unset "the checkout is no git checkout or jj workspace, and the history is read from its objects"
  store=$gitdir
fi
src=(git -C "$checkout" --git-dir="$store")
format=$("${src[@]}" rev-parse --show-object-format 2> "$work/stderr") ||
  finish unset "cannot read the format of the checkout's objects: $(error)"
[ "$format" = sha1 ] ||
  checkout_unset "the checkout's objects are not SHA-1 objects, and the repository this writes is a SHA-1 one"

if [ -n "$local_run" ]; then
  if [ -n "$gitdir" ]; then
    paths=$(git -C "$checkout" rev-parse --path-format=absolute --git-common-dir --git-path HEAD 2> "$work/stderr") ||
      finish unset "cannot read where the checkout keeps HEAD and its refs: $(error)"
    common=${paths%%$'\n'*}
    echo "watch ${paths#*$'\n'}"
    echo "watch $common/packed-refs"
    echo "watch $common/refs/remotes/origin/main"
    status=0
    branch=$(git -C "$checkout" symbolic-ref -q HEAD 2> "$work/stderr") || status=$?
    case $status in
      0) echo "watch $common/$branch" ;;
      1) ;;
      *) finish unset "cannot read the branch HEAD names: $(error)" ;;
    esac
  fi
  if [ -n "$jjroot" ]; then
    head=$(jj --ignore-working-copy -R "$jjroot" log --no-graph -r @- -T 'commit_id ++ "\n"' 2> "$work/stderr") ||
      finish unset "cannot read @-, the head of the jj workspace: $(error)"
    [[ $head =~ ^[0-9a-f]{40}$ ]] ||
      checkout_unset "@-, the head of the jj workspace, is not one commit: $(printf '%s' "$head" | paste -sd ' ')"
    if [ -n "$colocated" ]; then
      githead=$("${src[@]}" rev-parse --verify --end-of-options 'HEAD^{commit}' 2> "$work/stderr") ||
        finish unset "cannot read HEAD, git's head of the colocated jj workspace: $(error)"
      if [ "$githead" != "$head" ]; then
        # jj takes git's HEAD as @- at its next command, which writes this file even where it
        # leaves HEAD as git left it.
        echo "watch $(cd "$jjroot" && pwd -P)/.jj/working_copy/checkout"
        finish unset "git's HEAD is $githead and jj's @- is $head: a git command moved HEAD after jj last ran, and jj takes it as @- at its next command; run a jj command, such as \`jj status\`, then run the test again"
      fi
    fi
  else
    head=$("${src[@]}" rev-parse --verify --end-of-options 'HEAD^{commit}' 2> "$work/stderr") ||
      finish unset "cannot read HEAD, the head of the checkout: $(error)"
  fi
  base=$("${src[@]}" rev-parse --verify --end-of-options 'origin/main^{commit}' 2> "$work/stderr") ||
    finish unset "cannot read origin/main, the branch a local run checks against (\`git fetch origin main\` makes it): $(error)"
fi

named=("$head" "$base")
missing=()
for commit in "${named[@]}"; do
  GIT_NO_LAZY_FETCH=1 "${src[@]}" cat-file -e "$commit^{commit}" 2> /dev/null || missing+=("$commit")
done
if [ "${#missing[@]}" -gt 0 ]; then
  origin=$("${src[@]}" remote get-url origin 2> /dev/null) ||
    checkout_unset "the checkout lacks ${missing[*]} and names no origin to fetch it from"
  scratch=$(mktemp -d "$out/.fetch.XXXXXX")
  { git init -q --bare "$scratch" && git --git-dir="$scratch" remote add origin "$origin"; } 2> "$work/stderr" ||
    finish unset "cannot make the scratch repository the fetch writes into: $(error)"
  # From the checkout's directory, so an origin that is a relative path names what it names there.
  src=(git -C "$checkout" --git-dir="$scratch")
  "${src[@]}" fetch -q --no-tags --no-write-fetch-head --filter=blob:none origin "${named[@]}" 2> "$work/stderr" ||
    finish unset "the checkout lacks ${missing[*]}, and the fetch of the range from $origin failed: $(error)"
  for commit in "${named[@]}"; do
    "${src[@]}" cat-file -e "$commit^{commit}" 2> /dev/null ||
      checkout_unset "the fetch of $commit from $origin did not bring it"
  done
fi

status=0
bases=$("${src[@]}" merge-base --all "$head" "$base" 2> "$work/stderr") || status=$?
if [ "$status" -ne 0 ] && { [ "$status" -ne 1 ] || [ -n "$bases" ]; }; then
  finish unset "cannot read the merge bases of $head and $base: $(error)"
fi
[ -n "$bases" ] ||
  checkout_unset "$head and $base share no history: they have no merge base"

if [ "${given[REGISTRY_MODE]:-}" = merged-range ]; then
  ends=("$base") tips=("$head")
else
  mapfile -t ends <<< "$bases"
  tips=("$head" "$base")
fi
"${src[@]}" rev-list --boundary "${tips[@]}" --not "${ends[@]}" > "$work/walk" 2> "$work/stderr" ||
  finish unset "cannot walk the commits of the range: $(error)"
if [ "${given[REGISTRY_MODE]:-}" = merged-range ]; then
  printf '%s\n' "$base" >> "$work/walk"
fi
grep -v '^-' "$work/walk" > "$work/set" || true
sed -n 's/^-//p' "$work/walk" | sort -u > "$work/boundary"
while read -r boundary; do
  for end in "${ends[@]}"; do
    status=0
    "${src[@]}" merge-base --is-ancestor "$boundary" "$end" 2> "$work/stderr" || status=$?
    case $status in
      0)
        "${src[@]}" rev-list "$end" --not "$boundary" >> "$work/set" 2> "$work/stderr" ||
          finish unset "cannot walk the commits from $boundary to $end: $(error)"
        ;;
      1) ;;
      *) finish unset "cannot read whether $boundary is an ancestor of $end: $(error)" ;;
    esac
  done
done < "$work/boundary"
sort -u -o "$work/set" "$work/set"

# The parents of the set outside it, every named commit outside it, and every commit of the set
# that the checkout's own shallow list cuts, whose parents rev-list does not print.
: > "$work/shallow"
if [ -s "$work/set" ]; then
  "${src[@]}" rev-list --no-walk --parents --stdin < "$work/set" > "$work/parents" 2> "$work/stderr" ||
    finish unset "cannot read the parents of the range's commits: $(error)"
  tr ' ' '\n' < "$work/parents" | sort -u | comm -23 - "$work/set" >> "$work/shallow"
fi
printf '%s\n' "$head" "$base" "${ends[@]}" | sort -u | comm -23 - "$work/set" >> "$work/shallow"
cut_file=$("${src[@]}" rev-parse --path-format=absolute --git-path shallow 2> "$work/stderr") ||
  finish unset "cannot read where the checkout keeps its shallow list: $(error)"
if [ -f "$cut_file" ]; then
  sort -u "$cut_file" | comm -12 - "$work/set" >> "$work/shallow"
fi
sort -u -o "$work/shallow" "$work/shallow"
sort -u "$work/set" "$work/shallow" > "$work/commits"

# whole <tree-ish>: adds every file of tree-ish's tree.
whole() {
  "${src[@]}" ls-tree -r --format='%(objecttype) %(objectname)' "$1" > "$work/listing" 2> "$work/stderr" ||
    finish unset "cannot list the files of $1: $(error)"
  sed -n 's/^blob //p' "$work/listing" >> "$work/blobs"
}
# mergeable <commit>...: adds every file of each commit and of the merge bases of any two of them,
# and so on down where two have more than one merge base, which git merge-tree merges first.
mergeable() {
  local -a commits=("$@") bases
  local i j listed status
  for ((i = 0; i < ${#commits[@]}; i++)); do
    whole "${commits[i]}"
    for ((j = i + 1; j < ${#commits[@]}; j++)); do
      status=0
      listed=$("${src[@]}" merge-base --all "${commits[i]}" "${commits[j]}" 2> "$work/stderr") || status=$?
      if [ "$status" -ne 0 ] && { [ "$status" -ne 1 ] || [ -n "$listed" ]; }; then
        finish unset "cannot read the merge bases of ${commits[i]} and ${commits[j]}: $(error)"
      fi
      [ -n "$listed" ] || continue
      mapfile -t bases <<< "$listed"
      mergeable "${bases[@]}"
    done
  done
}
# maps <commit> <file>: the directories of commit's registry, sorted, into file.
maps() {
  "${src[@]}" ls-tree -d --name-only "$1" -- "$registry/" > "$2" 2> "$work/stderr" ||
    finish unset "cannot list the registry's directories at $1: $(error)"
  sort -o "$2" "$2"
}
# adds_map <commit> <parent>: whether commit's registry holds a directory parent's does not.
adds_map() {
  maps "$1" "$work/maps"
  maps "$2" "$work/parent-maps"
  [ -n "$(comm -23 "$work/maps" "$work/parent-maps")" ]
}

# Every commit, every tree of its whole tree, and the registry's files at each commit.
"${src[@]}" rev-list --objects --no-walk --filter=blob:none --stdin < "$work/commits" > "$work/trees" 2> "$work/stderr" ||
  finish unset "cannot list the trees of the range's commits: $(error)"
cut -d ' ' -f 1 "$work/trees" > "$work/objects"
registry=tools/moves/registry
sed "s|\$|:$registry|" "$work/commits" |
  "${src[@]}" cat-file --batch-check='%(objecttype) %(objectname)' > "$work/registries" 2> "$work/stderr" ||
  finish unset "cannot read the registry's tree at each commit of the range: $(error)"
sed -n 's/^tree //p' "$work/registries" | sort -u > "$work/registry-trees"
while read -r tree; do
  whole "$tree"
done < "$work/registry-trees"
if [ "${given[REGISTRY_MODE]:-}" = merged-range ]; then
  "${src[@]}" rev-list --first-parent --full-history --reverse "$base..$head" -- "$registry" > "$work/changes" 2> "$work/stderr" ||
    finish unset "cannot list the first-parent commits of $base..$head that change the registry: $(error)"
  while read -r commit; do
    parent=$("${src[@]}" rev-parse --verify "$commit^1" 2> "$work/stderr") ||
      finish unset "cannot read the first parent of $commit: $(error)"
    if adds_map "$commit" "$parent"; then
      listed=$("${src[@]}" rev-parse "$commit^@" 2> "$work/stderr") ||
        finish unset "cannot read the parents of $commit: $(error)"
      mapfile -t parents <<< "$listed"
      mergeable "${parents[@]}"
    fi
  done < "$work/changes"
elif [ "${#ends[@]}" -eq 1 ] && adds_map "$head" "${ends[0]}"; then
  whole "${ends[0]}"
fi
touch "$work/blobs"
sort -u -o "$work/blobs" "$work/blobs"

GIT_NO_LAZY_FETCH=1 "${src[@]}" cat-file --batch-check='%(objectname) %(objecttype)' < "$work/blobs" > "$work/held" 2> "$work/stderr" ||
  finish unset "cannot read which files of the range the checkout holds: $(error)"
sed -n 's/ missing$//p' "$work/held" > "$work/lacks"
if [ -s "$work/lacks" ]; then
  # A partial clone names its promisor remote in extensions.partialClone or, as git 2.47's
  # `clone --filter` writes it, in remote.<name>.promisor.
  remote=$("${src[@]}" config --get extensions.partialClone) ||
    remote=$("${src[@]}" config --type=bool --get-regexp '^remote\..*\.promisor$' | sed -n 's/^remote\.\(.*\)\.promisor true$/\1/p' | head -n 1) ||
    remote=
  [ -n "$remote" ] ||
    checkout_unset "the checkout lacks $(wc -l < "$work/lacks") files of the range, such as $(head -n 1 "$work/lacks"), and is no partial clone to fetch them from"
  "${src[@]}" -c fetch.negotiationAlgorithm=noop fetch -q --no-tags --no-write-fetch-head --recurse-submodules=no \
    --filter=blob:none --stdin "$remote" < "$work/lacks" 2> "$work/stderr" ||
    finish unset "the fetch of $(wc -l < "$work/lacks") files of the range from $remote failed: $(error)"
fi
cat "$work/blobs" >> "$work/objects"

mkdir "$work/template"
GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git init -q --bare --template="$work/template" "$out/repo" 2> "$work/stderr" ||
  finish unset "cannot make the repository: $(error)"
# The pack only carries the objects to unpack-objects, which writes each one loose, so it is made
# with no delta search and no compression.
GIT_NO_LAZY_FETCH=1 "${src[@]}" -c pack.compression=0 pack-objects -q --window=0 --stdout < "$work/objects" 2> "$work/stderr" |
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git --git-dir="$out/repo" unpack-objects -q ||
  finish unset "cannot copy the range's objects: $(error)"
printf '[core]\n\trepositoryformatversion = 0\n\tbare = false\n\tlogallrefupdates = false\n' > "$out/repo/config"
printf 'ref: refs/heads/registry-head\n' > "$out/repo/HEAD"
mkdir -p "$out/repo/refs/heads" "$out/repo/refs/remotes/origin"
printf '%s\n' "$head" > "$out/repo/refs/heads/registry-head"
printf '%s\n' "$base" > "$out/repo/refs/remotes/origin/main"
if [ -s "$work/shallow" ]; then
  cp "$work/shallow" "$out/repo/shallow"
fi
find "$out/repo" -type d -empty -delete
finish history ""
