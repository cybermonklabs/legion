#!/usr/bin/env bash
# usage: scripts/daemon-contract-order.sh [--stamp] [--main <ref>] <rev>
#   --stamp       print the list as one line in the stamp form a build links in as
#                 github.com/cybermonklabs/legion/packages/daemon/internal/api.contractOrder: `v1:`, then
#                 the ids comma-separated (`v1:` alone for a commit of no entry)
#   --main <ref>  the ref whose first-parent line is main (default refs/remotes/origin/main)
#   <rev>         the commit whose entries it prints, one id a line
#   exit: 0 printed, 1 the clone cannot answer (it names why), 2 a usage error
set -euo pipefail
export LC_ALL=C

readonly name=daemon-contract-order.sh
readonly api=packages/daemon/internal/api
readonly entry="^${api}/contract_([0-9]{14})_[a-z0-9]+(-[a-z0-9]+)*[.]go\$"

usage() {
  sed -n '/^# usage: /,/^#   exit: /p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

die() {
  echo "${name}: $*" >&2
  exit 1
}

stamp=false
main=refs/remotes/origin/main
rev=''
while [[ $# -gt 0 ]]; do
  case $1 in
    --stamp) stamp=true ;;
    --main)
      [[ $# -ge 2 ]] || usage
      main=$2
      shift
      ;;
    -*) usage ;;
    *)
      [[ -z $rev ]] || usage
      rev=$1
      ;;
  esac
  shift
done
[[ -n $rev ]] || usage

top=$(git rev-parse --show-toplevel) || die "not in a git checkout"
cd "$top"

head=$(git rev-parse --verify --quiet "${rev}^{commit}") || die "${rev} names no commit of this clone"
tip=$(git rev-parse --verify --quiet "${main}^{commit}") ||
  die "${main} names no commit of this clone: fetch main (git fetch --filter=blob:none origin refs/heads/main:refs/remotes/origin/main), or name main's ref with --main"

work=$(mktemp -d "${TMPDIR:-/tmp}/daemon-contract-order.XXXXXX")
trap 'rm -rf -- "$work"' EXIT

git rev-list "$head" >"$work/held"
git rev-list --first-parent "$tip" >"$work/main"

shallow=$(git rev-parse --git-path shallow)
if [[ -s $shallow ]]; then
  cuts=$(grep -Fx -f "$shallow" "$work/held") || [[ $? == 1 ]]
  for cut in $cuts; do
    git cat-file commit "$cut" >"$work/cut"
    parent=$(sed -n '/^$/q; s/^parent //p' "$work/cut" | sed -n 1p)
    [[ -z $parent ]] ||
      die "this clone lacks commit ${parent}, the parent of ${cut}, which ${rev} holds: it is shallow there. Fetch the history of ${rev} and of main (git fetch --filter=blob:none --unshallow origin ${head} refs/heads/main:refs/remotes/origin/main)"
  done
fi

base=$(grep -m1 -Fx -f "$work/held" "$work/main") ||
  die "${rev} holds no commit of ${main}'s first-parent line"

entries() {
  git ls-tree --name-only "$1" "$api/" | sed -En "s#${entry}#\\1#p" | sort >"$work/ids"
  local twice
  twice=$(uniq -d "$work/ids")
  [[ -z $twice ]] || die "$1 holds two entries of the id $(printf '%s' "$twice" | sed -n 1p)"
  cat "$work/ids"
}

added() {
  git diff-tree --stdin --root -r --no-renames --name-only --diff-filter=A -- "$api/" |
    awk '/^[0-9a-f]+$/ { commit++; next } { print commit, $0 }' |
    sed -En "s#^([0-9]+) ${entry#^}#\\1 \\2#p" | sort -s -k1,1n -k2,2 | cut -d' ' -f2
}

rank() {
  awk '
    FILENAME == ARGV[1] { order[++n] = $1; wanted[$1] = 1; next }
    ($1 in wanted) && !($1 in done) { done[$1] = 1; print $1 }
    END { for (i = 1; i <= n; i++) if (!(order[i] in done)) print order[i] }
  ' "$1" -
}

entries "$head" >"$work/at-rev"
entries "$base" >"$work/at-base"
comm -12 "$work/at-base" "$work/at-rev" >"$work/first"
comm -13 "$work/at-base" "$work/at-rev" >"$work/then"

{
  git rev-list --first-parent --reverse --parents "$base" | awk '{ print (NF > 1 ? $1 " " $2 : $1) }' |
    added | rank "$work/first"
  git rev-list --first-parent --reverse --parents "$head" "^$base" >"$work/line"
  if awk 'NF > 2 { found = 1 } END { exit !found }' "$work/line"; then
    rank "$work/then" </dev/null
  else
    added <"$work/line" | rank "$work/then"
  fi
} >"$work/order"

if [[ $stamp == true ]]; then
  printf 'v1:%s\n' "$(paste -sd, "$work/order")"
else
  cat "$work/order"
fi
