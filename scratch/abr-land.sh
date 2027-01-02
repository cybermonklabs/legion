#!/usr/bin/env bash
# abr-land.sh <solved join> <keep ref> [push|dry <number> <branch>]: carries a solved join over to the newest main, compares, and pushes.
# The join's first parent stays the first parent. What main gained since the join's own main parent is merged into the solved tree,
# so only a conflict with that stops it. MAIN=<commit> takes that commit in place of a fetch. LANDED=<commit> must be in main.
# dry checks the branch and pushes with --dry-run.
# PARENT=<commit> is the first parent instead: the pushed join itself, once the branch holds it.
# It pushes only where the change itself is the same as in the solved join, and never by force.
set -euo pipefail
C=/legion/scratch/tmp/clones/presence-write; N=/legion/scratch/tmp/impl-9354/n15; export GIT_TERMINAL_PROMPT=0
J=${1:?}; K=${2:?}; DO=${3:-}; g="/opt/legion/bin/git -c gc.auto=0 -c maintenance.auto=false"; cd $C
J=$($g rev-parse "$J^{commit}"); A=$($g rev-parse "${PARENT:-$J^1}^{commit}"); B=$($g rev-parse "$J^2"); t() { date -u +%H:%M:%S; }
if [ -n "${MAIN:-}" ]; then M=$($g rev-parse "$MAIN^{commit}"); else
  $g fetch -q --no-tags --no-write-fetch-head --refmap= origin +refs/heads/main:refs/keep/absence-main; M=$($g rev-parse refs/keep/absence-main); fi
echo "$(t) main $M"
if [ -n "${LANDED:-}" ] && ! $g merge-base --is-ancestor "$LANDED" "$M"; then echo "main does not hold $LANDED: stopped"; exit 2; fi
$g merge-base --is-ancestor "$B" "$M" || echo "note: this main does not hold the solved join's own main parent $B"
W=$(mktemp -d /legion/scratch/tmp/abr-land.XXXXXX); trap 'rm -r "$W"' EXIT
if $g merge-tree --write-tree --name-only --no-messages --merge-base="$B" "$J" "$M" > "$W/mt"; then T=$(head -1 "$W/mt"); else
  T=$(head -1 "$W/mt"); tail -n +2 "$W/mt" | sed '/^$/d' > "$W/files"; : > "$W/open"; export GIT_INDEX_FILE=$W/index; $g read-tree "$T"
  while IFS= read -r f; do case $f in
    packages/contracts/schemas/*.json)
      if $g show "$B:$f" > "$W/b" && $g show "$J:$f" > "$W/o" && $g show "$M:$f" > "$W/t" && python3 -I $N/abr-json-merge.py "$W/b" "$W/o" "$W/t" "$W/m"; then
        $g update-index --cacheinfo "100644,$($g hash-object -w "$W/m"),$f"; echo "merged by sentence: $f"; else echo "$f" >> "$W/open"; fi;;
    *) echo "$f" >> "$W/open";; esac; done < "$W/files"
  if [ -s "$W/open" ]; then echo "NEW CONFLICTS, nothing committed or pushed; the merged tree with its markers is $T:"; cat "$W/open"; exit 3; fi
  T=$($g write-tree); unset GIT_INDEX_FILE
fi
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
if [ -n "${MSG:-}" ]; then cp "$MSG" "$W/msg"; else $g log -1 --format=%B "$J" > "$W/msg"; fi
H=$($g commit-tree "$T" -p "$A" -p "$M" -F "$W/msg"); $g update-ref "$K" "$H"; echo "$(t) HEAD $H at $K"
bash $N/abr-compare.sh "$B" "$J" "$M" "$H" > "$W/cmp" || true; head -1 "$W/cmp"
S=$($g diff --name-only "$B" "$M" -- packages/contracts/schemas | wc -l); echo "API files that main changed since: $S$([ "$S" = 0 ] || echo ' (the openapi check must run on this head)')"
if [ "$(wc -l < "$W/cmp")" != 1 ]; then echo "THE CHANGE ITSELF DIFFERS, nothing pushed:"; tail -n +2 "$W/cmp" | head -80; exit 4; fi
echo "$(t) the change itself is the same, line for line"
[ "$DO" = push ] || [ "$DO" = dry ] || { echo "not pushed: no order"; exit 0; }
NR=${4:?}; BR=${5:?}; OLD=$($g ls-remote origin "refs/heads/$BR" | cut -f1)
[ -n "$OLD" ] && $g merge-base --is-ancestor "$OLD" "$H" || { echo "the branch's head ${OLD:-none} is not in this join: nothing pushed"; exit 5; }
[ "$DO" = push ] || { $g push --dry-run --porcelain origin "$H:refs/heads/$BR"; echo "$(t) dry run over the head $OLD: nothing pushed"; exit 0; }
$g push origin "$H:refs/heads/$BR"; echo "$(t) pushed $H to $BR"
mkdir -p /tmp/nogit; cd /tmp/nogit; gh pr view "$NR" -R cybermonklabs/legion --json changedFiles,reviewDecision,headRefOid,mergeable
echo "own files: $($g -C $C diff --name-only "$M" "$H" | wc -l)"
