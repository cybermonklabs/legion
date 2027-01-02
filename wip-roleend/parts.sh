# parts.sh: builds the three commits from the formatted worktree, prints the ids, pushes nothing
R=/legion/scratch/tmp/impl/roleend; W=$R/wt; B=/legion/scratch/tmp/merger-push.git
P=38659576d845fe61c77ea7c8ac13db75cd2c5996
N='legion-implementer[bot]'; E='343353655+legion-implementer[bot]@users.noreply.github.com'
export GIT_AUTHOR_NAME="$N" GIT_AUTHOR_EMAIL="$E" GIT_COMMITTER_NAME="$N" GIT_COMMITTER_EMAIL="$E"
T=$(mktemp -d -p $R); export GIT_INDEX_FILE=$T/index
git -C $B read-tree $P
put() { h=$(git -C $B hash-object -w --stdin < "$1"); git -C $B update-index --cacheinfo 100644,$h,"$2"; }
commit() { P=$(git -C $B commit-tree $(git -C $B write-tree) -p $P -F $R/msg/$1); echo "$1 $P"; git -C $B diff --stat $P^ $P | cat; }
H=packages/envoy-client/src/host; G=packages/envoy-client/ARCHITECTURE.md
put $R/parts/host.test.f3.ts $H/session-mail-host.test.ts; put $W/$H/session-mail-news.ts $H/session-mail-news.ts; put $R/parts/arch.f3.md $G; commit c3.txt
put $W/$H/session-mail-host.test.ts $H/session-mail-host.test.ts; put $W/$H/session-mail-host.ts $H/session-mail-host.ts; put $R/parts/arch.f31.md $G; commit c1.txt
for f in $H/saved-follows.ts $H/saved-follows.test.ts packages/claude-envoy/tests/harness-two-processes.test.ts packages/claude-envoy/src/envoy-channel-server.ts packages/pi-envoy/extensions/envoy.ts $G; do put $W/$f $f; done; commit c2.txt
unset GIT_INDEX_FILE; rm -f $T/index; rmdir $T; echo "HEAD $P"
