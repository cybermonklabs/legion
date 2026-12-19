# Replays open heads across scratch file_split maps of apicode's codes.go and conditions.go with
# legion-carry. Runs from the repository root of a checkout at the carry-glob head (HEAD). Inputs in
# /tmp/in: codes.table, conditions.table, replay-list.txt ("<number> <head> <branch> <base>").
set -uo pipefail
root=$(pwd)
git config user.name legion-hubs && git config user.email legion-hubs@users.noreply.github.com
git fetch -q --filter=blob:none --unshallow origin '+refs/heads/main:refs/remotes/origin/main' 2>/dev/null ||
  git fetch -q --filter=blob:none origin '+refs/heads/main:refs/remotes/origin/main'
glob=$(git rev-parse HEAD)
echo "carry-glob head $glob, main $(git rev-parse origin/main)"
src=$(mktemp -d) && git worktree add -q --detach "$src" "$glob"
mkdir -p "$TMPDIR/bin"
GOWORK=off GOTOOLCHAIN=local go -C "$src/tools" mod download || exit 1
GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go -C "$src/tools" build -o "$TMPDIR/bin/legion-carry" ./moves/cmd/legion-carry || exit 1
git worktree remove --force "$src"
export PATH="$TMPDIR/bin:$PATH"
dir=packages/envoy/internal/dispatch/api/apicode
mkmap() { # id file glob table
  local id=$1 file=$2 glob=$3 table=$4 reg=tools/moves/registry/$1
  mkdir -p "$reg"
  cp tools/moves/gosplit/split.go tools/moves/gosplit/join.go "$reg/"
  cp "/tmp/in/$table" "$reg/table"
  cat > "$reg/manifest.json" <<JSON
{"id": "$id", "kind": "file_split", "sources": ["$dir/$file"], "destinations": ["$dir/$glob"],
 "splitter": ["go", "run", "split.go", "-local", "github.com/sjawhar/envoy", "table", "$dir/$file"],
 "joiner": ["go", "run", "join.go", "-local", "github.com/sjawhar/envoy", "table", "$dir/$file"],
 "reads": ["$dir/$file"], "writes": ["$dir/$file", "$dir/$glob"]}
JSON
  git add "$reg" && git commit -q -m "scratch map $id" || return 1
  legion-carry apply "$id" || return 1
  git add -A "$dir" && git commit -q -m "apply $id" || return 1
}
mkmap 20261219160000-scratch-codes codes.go '*_codes.go' codes.table || { echo "MAP FAILED codes"; exit 1; }
mkmap 20261219160100-scratch-conditions conditions.go '*_conditions.go' conditions.table || { echo "MAP FAILED conditions"; exit 1; }
target=$(git rev-parse HEAD)
echo "scratch target $target"
git ls-files "$dir" | sed 's/^/  /'
(cd packages/envoy && go build ./internal/dispatch/api/apicode/ && go vet ./internal/dispatch/api/apicode/); echo "apicode build+vet at target exit $?"
one() { # n sha ref base
  local n=$1 ref=$3 out x before after new s w h
  git rev-parse -q --verify "refs/pr/$n" >/dev/null || { echo "PR $n NOT-FETCHED"; return; }
  h=$(git rev-parse "refs/pr/$n")
  before=$(git merge-tree --write-tree --name-only "$glob" "$h" 2>/dev/null | sed -n '2,$p' | sed '/^$/,$d' | sort)
  w=$(mktemp -d); flock /tmp/wt.lock git worktree add -q --detach "$w" "$h"
  out=$(legion-carry -C "$w" --no-commit "$target" 2>&1); x=$?
  after=$(printf '%s\n' "$out" | sed -n '/^legion-carry: CONFLICT:/,/^Next:/p' | sed -n 's/^  //p' | sort)
  norm() { sed -E "s#^($dir)/([a-z_]+_)?(codes|conditions)\.go\$#\1/<\3>#"; }
  new=$(comm -13 <(printf '%s\n' "$before" | norm | sort -u) <(printf '%s\n' "$after" | norm | sort -u) | grep . | tr '\n' ' ')
  case $x in
    0) s=CARRIED ;;
    2) if [ -n "$new" ]; then s=BROKEN; else s=SAME-CONFLICTS; fi ;;
    *) s="REFUSED-$x" ;;
  esac
  echo "PR $n $ref head=$h status=$s new=[$new] carry=[$(printf '%s' "$after" | tr '\n' ' ')] before=[$(printf '%s' "$before" | tr '\n' ' ')]"
  case $s in REFUSED-*) printf '%s\n' "$out" | tail -6 | sed 's/^/    /' ;; esac
  flock /tmp/wt.lock git worktree remove --force "$w"
}
export -f one; export glob target dir
awk '{print "+refs/pull/" $1 "/head:refs/pr/" $1}' /tmp/in/replay-list.txt | xargs -n 100 git fetch -q --filter=blob:none origin || echo "some fetches failed"
mkdir -p /tmp/res
while read -r n sha ref base; do [ -n "$n" ] && echo "$n $sha $ref $base"; done < /tmp/in/replay-list.txt |
  xargs -P 4 -L 1 bash -c 'one "$0" "$@" > /tmp/res/$0.txt 2>&1'
cat /tmp/res/*.txt
for s in CARRIED SAME-CONFLICTS BROKEN REFUSED NOT-FETCHED; do printf '%s %s\n' "$s" "$(cat /tmp/res/*.txt | grep -c "status=$s\|PR [0-9]* $s")"; done
