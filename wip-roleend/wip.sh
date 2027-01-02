# wip.sh <message>: snapshot of the changed files and the plays as one commit on scratch/INFRA-9352-parts-wip
R=/legion/scratch/tmp/impl/roleend; W=$R/wt; B=/legion/scratch/tmp/merger-push.git
BASE=38659576d845fe61c77ea7c8ac13db75cd2c5996; BR=refs/heads/scratch/INFRA-9352-parts-wip
N='legion-implementer[bot]'; E='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_AUTHOR_NAME="$N" GIT_AUTHOR_EMAIL="$E" GIT_COMMITTER_NAME="$N" GIT_COMMITTER_EMAIL="$E"
T=$(mktemp -d -p $R); export GIT_INDEX_FILE=$T/index
P=$(git -C $B ls-remote origin $BR | cut -f1); P=${P:-$BASE}
git -C $B read-tree $BASE
put() { h=$(git -C $B hash-object -w --stdin < "$1"); git -C $B update-index --add --cacheinfo 100644,$h,"$2"; }
for f in packages/envoy-client/src/host/{session-mail-host.test.ts,session-mail-host.ts,session-mail-news.ts,saved-follows.ts,saved-follows.test.ts} packages/envoy-client/ARCHITECTURE.md packages/claude-envoy/tests/harness-two-processes.test.ts packages/claude-envoy/src/envoy-channel-server.ts packages/pi-envoy/extensions/envoy.ts; do put $W/$f $f; done
for f in $R/zz-role-end.test.ts $R/zz-start.test.ts $R/{f1rows,f1code,f2rows,f2code,f3rows,f3code,f2mut,mutate,show,cmp,claude-start}.py $R/{wip,parts,fmt,f2run}.sh; do [ -f $f ] && put $f wip-roleend/$(basename $f); done
TREE=$(git -C $B write-tree)
C=$(printf '%s\n\nLegion-Role: implementer\nOmp-Session: 01a2930b-b989-70dd-8c09-660fc34961f5\n' "$1" | git -C $B commit-tree $TREE -p $P)
unset GIT_INDEX_FILE; rm -f $T/index $T/index.lock; rmdir $T
git -C $B push --no-verify origin $C:$BR; echo "push exit $?"; git -C $B ls-remote origin $BR; git -C $B diff --stat $BASE $C | cat
