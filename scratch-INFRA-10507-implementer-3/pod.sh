#!/usr/bin/env bash
D=$TMPDIR/ds; W=/legion/workspaces/cybermonklabs/legion/infra-10507.daemon-step; K=$(cat $D/candidate.commit); LOCK=/legion/scratch/tmp/infra-10507-build.lock
G=/legion/repos/github.com/cybermonklabs/legion/.git/worktrees/infra-10507.daemon-step
for i in $(seq 1 200); do grep -q '^local ' $D/save.out 2>/dev/null && break; sleep 5; done
at() { jj -R $W --ignore-working-copy log --no-graph -r '@-' -T commit_id; }
for i in 1 2 3 4 5 6; do
  jj -R $W --ignore-working-copy log --no-graph -r $K -T commit_id > /dev/null 2>&1 || { jj -R $W --ignore-working-copy git fetch --remote origin --branch 'exact:scratch/INFRA-10507-implementer-3' > $D/fetch.out 2>&1; echo "fetch exit $?"; tail -2 $D/fetch.out; }
  jj -R $W new $K > $D/new.out 2>&1; rc=$?
  grep -q stale $D/new.out && jj -R $W workspace update-stale > $D/new.out 2>&1
  echo "new try $i exit $rc @-=$(at)"; tail -2 $D/new.out
  if [ "$(at)" = "$K" ] && jj -R $W st > $D/st.out 2>&1 && grep -q 'no changes' $D/st.out; then echo "working copy stands on $K, clean"; ok=1; break; fi
  head -5 $D/st.out 2>/dev/null; pgrep -f 'jj .*infra-10507.daemon-step' >/dev/null || rm -fv -- $G/HEAD.lock $G/index.lock; sleep 20
done
[ "${ok:-}" = 1 ] || { echo "the working copy does not stand on the commit"; exit 1; }
while IFS=$'\t' read -r _ p; do [ "$(git -C $W rev-parse $K:$p)" = "$(git hash-object $W/$p)" ] || echo "DIFFERS FROM THE COMMIT: $p"; done < $D/files.txt
cd $W/packages/daemon
for i in 1 2 3; do CGO_ENABLED=1 GOMAXPROCS=2 GOMEMLIMIT=700MiB flock $LOCK go build -buildvcs=false -p 1 -o $D/mrc2 ./cmd/migration-rollback-check > $D/build.out 2>&1; rc=$?; echo "build exit $rc"; [ $rc = 0 ] && break; tail -3 $D/build.out; sleep 15; done
[ $rc = 0 ] || exit 1
cd $W
check() { # name previous
  T=$(git merge-tree --write-tree $2 $K | head -1); git merge-tree --write-tree --name-only $2 $K | grep CONFLICT; C=$(git commit-tree $T -p $2 -m "scratch: $1 with the change")
  for i in 1 2 3 4 5 6; do GOMEMLIMIT=250MiB GOGC=40 timeout 1500 $D/mrc2 --static $2 $C > $D/run2-$1.out 2>&1; rc=$?; [ $rc = 137 ] || break; echo "$1 try $i killed"; sleep 20; done
  echo "== $1 $2 exit $rc"; grep -E '^record |^only in|does not accept' $D/run2-$1.out | cut -c1-420; echo "accepted findings: $(grep -c 'accepted by record: SET LOCAL' $D/run2-$1.out)"; grep -nE 'cannot classify|REFUSED|refuse' $D/run2-$1.out | grep -v 20270102031700 | cut -c1-200 | head -5
}
check 60.0.1 1d79fcb85b0988bfa0a3a69488c5960b57178dd3
M=$(git rev-parse origin/main); echo "main $M"; check main $M
check 59.3.0 750766b914174612a2bb9614979a54d2dca9f76d
cd $W/packages/daemon
for p in cmd/legion-store-check cmd/migration-rollback-check internal/platform/pg internal/store internal/record internal/workflow internal/api internal/daemon; do
  for i in 1 2 3; do CGO_ENABLED=1 GOMAXPROCS=2 GOMEMLIMIT=600MiB flock $LOCK go vet -p 1 -tags e2e ./$p/ > $D/vet.out 2>&1; rc=$?; [ $rc = 0 ] && break; grep -qi killed $D/vet.out || break; sleep 15; done
  echo "vet $p exit $rc"; [ $rc = 0 ] || grep -v downloading $D/vet.out | tail -5 | cut -c1-300
done
echo "gofmt: [$(gofmt -l cmd/legion-store-check cmd/migration-rollback-check internal/platform/pg internal/store internal/record internal/workflow internal/api internal/daemon)]"
