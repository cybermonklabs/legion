#!/usr/bin/env bash
# remake2.sh <main> <guard head>: the merges behind #12926, #14291 and #11527 on a newer head of #11323.
# Each takes the hand-resolved files from the last tested merge named in last.txt: <name> <pr> <merge>.
set -u; B=$(cd "$(dirname "$0")" && pwd); M=$(git -C $B/trial rev-parse $1); G=$2; cd $B/trial; export GIT_OPTIONAL_LOCKS=0 GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'; export GIT_COMMITTER_NAME=$GIT_AUTHOR_NAME GIT_COMMITTER_EMAIL=$GIT_AUTHOR_EMAIL
: > $B/new2.txt; id() { git rev-parse -q --verify "$1:$2" 2>/dev/null || echo none; }; mt() { git -c merge.renameLimit=20000 merge-tree --write-tree --name-only "$@" 2>/dev/null; }
while read -r name pr last; do
  S=$(bash $B/sim.sh $M $pr:$(git rev-parse pr$pr) 2>&1 | tail -n1); case $S in sim*) echo "$name: $S"; continue;; esac
  g0=$(git rev-parse $last^1); s0=$(git rev-parse $last^2)
  t0=$(mt $g0 $s0 | head -n1); hand=$(git diff --name-only $t0 $last)
  o=$(mt $G $S); t1=$(echo "$o" | head -n1); conf=$(echo "$o" | grep CONFLICT | sed 's/.* in //' | sort -u)
  export GIT_INDEX_FILE=$B/remake2.idx; rm -f $GIT_INDEX_FILE; git read-tree $t1; bad=
  for f in $hand; do
    if [ "$(id $s0 $f)" = "$(id $S $f)" ] && [ "$(id $g0 $f)" = "$(id $G $f)" ]; then blob=$(git rev-parse $last:$f)
    else git show $last:$f > /tmp/r2.last; git show $S:$f > /tmp/r2.new; git show $s0:$f > /tmp/r2.old; if [ "$(id $g0 $f)" = "$(id $G $f)" ] && git merge-file -q /tmp/r2.last /tmp/r2.old /tmp/r2.new; then blob=$(git hash-object -w /tmp/r2.last); echo "$name: $f carried over a changed other side"; else bad="$bad $f"; continue; fi; fi
    git update-index --add --cacheinfo 100644,$blob,$f
  done
  left=$(comm -23 <(echo "$conf" | sed '/^$/d') <(echo "$hand" | sort -u)); tree=$(git write-tree); unset GIT_INDEX_FILE
  if [ -n "$bad$left" ]; then echo "$name: STOP by hand:$bad $(echo $left)"; continue; fi
  c=$(git commit-tree $tree -p $G -p $S -m "Merge main into legion/INFRA-9372, behind #$pr (INFRA-9372)

Omp-Session: 01a294c6-c6e0-7c6f-85e0-1c218c268fd4
Legion-Role: implementer"); echo "$name $pr $c" >> $B/new2.txt; echo "$name: $c hand files: $(echo $hand | sed 's#packages/envoy/internal/dispatch/##g')"
done < $B/last.txt
