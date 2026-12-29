set -u; ROOT=$PWD; mkdir -p "${TMPDIR:=/tmp}"; BASE=6149ead92b
f() { tr -d '\026' | grep -aE '^ *--- FAIL|^(ok|FAIL|panic)|_test.go:[0-9]+: ' | grep -avE 'relations=|project_outbox_rows=|building the' | cut -c1-400 | sort | uniq -c | sort -rn | head -14; }
P=$(git log -1 --format=%P); git cat-file -e $P 2>/dev/null || git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git $P; B=$(mktemp -d -p $TMPDIR); git archive $P | tar -x -C $B && echo "== base unpacked $P"
for w in h1 base; do D=$ROOT; [ $w = base ] && D=$B
 echo "== $w: the native-child row, 20 times"; (cd $D/packages/daemon && go test -vet=off -count=20 -timeout 400s -v -run '^TestANativeChildTodoOlderThanItsHoldingStopDoesNotResume$' ./internal/daemon 2>&1 | f)
 echo "== $w: that row beside its shard's others, 4 times"; (cd $D/packages/daemon && go test -vet=off -count=4 -timeout 500s -v -run 'TestANativeChild|TestAnEventReads|TestTheDaemonSaysWhen|TestAMergedIssuesClose|TestPodUpdateAsks|TestGatedSteps|TestTheArchitectThatOwns|Listing|Reconcile' ./internal/daemon 2>&1 | f)
 echo "== $w: the outbox index test, 6 times"; (cd $D/packages/daemon && go test -vet=off -count=6 -timeout 400s -v -run '^TestOutboxProjectReadsUseTheProjectIndex$' ./internal/record 2>&1 | f)
done; rm -rf $B
