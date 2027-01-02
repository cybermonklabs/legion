#!/usr/bin/env bash
set -euo pipefail
unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
start=$1 main=$2 out=$3
squash=a46aed79ad4e09a4ad11f328c1339b6fee611295
before=1414f2546a029e3000d9d030c61822f4838af5d7
mkdir -p "$out"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
trailers=$'\n\nLegion-Role: implementer\nOmp-Session: 01a2afd6-344d-70c1-98d7-9dd0e9d7af92\n'
git merge-base --is-ancestor "$squash" "$main"

join() {
  local ours=$1 theirs=$2 subject=$3 name=$4 code=0 tree
  git merge-tree --write-tree --name-only "$ours" "$theirs" >"$out/$name.out" || code=$?
  [ "$code" -le 1 ] || { echo "$name: merge-tree failed with $code" >&2; exit 2; }
  tree=$(head -1 "$out/$name.out")
  if [ "$code" = 1 ]; then
    sed -n '2,/^$/p' "$out/$name.out" | sed '/^$/d' >"$out/$name.files"
    echo "$name conflicts in:" >&2
    cat "$out/$name.files" >&2
    while read -r file; do
      mkdir -p "$out/$name/$(dirname "$file")"
      if [ -f "$out/$name.solved/$file" ]; then
        export GIT_INDEX_FILE="$out/$name.index"
        rm -f "$GIT_INDEX_FILE"
        git read-tree "$tree"
        git update-index --add --cacheinfo "100644,$(git hash-object -w "$out/$name.solved/$file"),$file"
        tree=$(git write-tree)
        unset GIT_INDEX_FILE
      else
        git show "$tree:$file" >"$out/$name/$file"
        echo "$file is not solved: put it at $out/$name.solved/$file" >&2
        unsolved=1
      fi
    done <"$out/$name.files"
    [ -z "${unsolved:-}" ] || exit 1
  fi
  git commit-tree "$tree" -p "$ours" -p "$theirs" -m "$subject$trailers"
}

one=$(join "$start" "$before" 'Merge main as it stood before #22411 into the settings for programs' before)
echo "before the squash: $one"
two=$(git commit-tree "$one^{tree}" -p "$one" -p "$squash" -m "Record #22411's squash, whose change this branch already holds$trailers")
echo "the squash: $two"
three=$(join "$two" "$main" 'Merge main into the settings for programs' main)
echo "main: $three"
printf '%s\n' "$three" >"$out/head"
