#!/usr/bin/env bash
# small.sh <full sha> <ref>: at the commit past 2fd67368 that restores main's lost test and edits a sentence of THROUGHPUT.md: show the whole difference, check the head out, run internal/dispatch/model's restored test in its own place ten times with -race, the whole small package once, and the restored test against a planted fault.
set -euo pipefail
N=$(cat /legion/scratch/tmp/infra9586-tester-current); cd $N; H=$1 R=$2 S=${1:0:8}; P=2fd673682508ec19d27b0cfdf4b85dfcaa0c8264; D=packages/envoy/internal/dispatch/model
U=$(git --no-optional-locks -C "$LEGION_WORKSPACE" remote get-url origin); git -C clone fetch -q "$U" "+$R:refs/tester/small" +refs/heads/main:refs/tester/main; [ "$(git -C clone rev-parse refs/tester/small)" = "$H" ] || { echo "$R is not $H"; exit 2; }
git -C clone merge-base --is-ancestor $P $H && echo "contains 2fd67368"; echo "tree $(git -C clone rev-parse --short=8 $H^{tree}), merge base with main $(git -C clone merge-base $H refs/tester/main | cut -c1-8)"
git -C clone log --format='%h %an %cI %s' $P..$H | cat; git -C clone diff --stat $P $H | cat; git -C clone diff $P $H | tee diffs/small-$S.diff | cut -c1-260
echo "== main's tests gone or edited"; python3 alltests.py clone fd17fb18f04e077a858550d33d171165f3667a73 $H | head -1
echo "== the restored test against main's text"; f() { git -C clone show $1:$D/delivery_intent_test.go | awk '/^func TestAnIntentPastItsBoundGivesUpWhetherTriedOrNot/{p=1} p{print} p&&/^}/{exit}'; }; diff <(f refs/tester/main) <(f $H) && echo same
[ -z "$(git -C clone2 status --short)" ]; git -C clone2 checkout -q --detach $H; rm -rf mut-small; mkdir -p mut-small
sed 's/return intent\.PastBound$/return intent.PastBound \&\& intent.FirstTriedAt == nil/' clone2/$D/delivery_intent.go > mut-small/delivery_intent.go; ! cmp -s mut-small/delivery_intent.go clone2/$D/delivery_intent.go
printf '{"Replace": {"%s": "%s"}}' $N/clone2/$D/delivery_intent.go $N/mut-small/delivery_intent.go > mut-small/o.json
cat > small-run.sh <<'RUN'
N=$(cat /legion/scratch/tmp/infra9586-tester-current); cd $N/clone2/packages/envoy; export GOWORK=off GOMEMLIMIT=3GiB; git rev-parse HEAD
echo "== restored, 10 times, -race"; GOFLAGS=-p=2 go test -race -count=10 -v -run '^TestAnIntentPastItsBoundGivesUpWhetherTriedOrNot$' ./internal/dispatch/model/ 2>&1 | grep -E '^(--- |ok|FAIL|panic)' | sed -E 's/ \([0-9.]+s\)//' | sort | uniq -c
echo "== the package"; GOFLAGS=-p=2 go test -count=1 -v ./internal/dispatch/model/ 2>&1 | grep -E '^(--- |ok|FAIL|panic)' | sed -E 's/ \([0-9.]+s\)//' | cut -d: -f1 | sort | uniq -c
echo "== planted fault"; GOFLAGS="-p=2 -overlay=$N/mut-small/o.json" go test -count=1 -v -run '^TestAnIntentPastItsBoundGivesUpWhetherTriedOrNot$' ./internal/dispatch/model/ 2>&1 | grep -E '_test\.go|^(--- |ok|FAIL)'
RUN
bash detached.sh $N/small-run.sh $N/small-run-$S.out; cat small-run-$S.out; echo SMALL DONE
