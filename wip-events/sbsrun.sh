export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-${LEGION_TEST_PG_DSN:-}}"
echo "EV db ${DISPATCH_TEST_DATABASE_URL:+given}"
S=$(mktemp -d); cp scratch-sbs/* $S/
git worktree add -q --detach $S/head HEAD; echo "EV worktree head $?"
git worktree add -q --detach $S/base HEAD; echo "EV worktree base $?"
cd $S/base; gunzip -c $S/base.patch.gz | git apply --index; echo "EV base patch $?"
git -c user.name=x -c user.email=x@x -c core.hooksPath=/dev/null commit -q -m base; echo "EV base tree $(git rev-parse HEAD^{tree})"
cd $S/head/packages/envoy && go build -o $S/sbs ./cmd/dispatch-side-by-side; echo "EV build $?"
cd $S; ./sbs --base $S/base --head $S/head --out $S/out --subject $S/subject.json --steps $S/events_side_by_side_test.go > $S/run.txt 2>&1; echo "EV sbs exit $?"
tail -40 $S/run.txt | cut -c1-700 | sed 's/^/EV r /'
ls -la $S/out | sed 's/^/EV l /'
tar -C $S/out --exclude='*.api.test' -cz . | base64 -w 1000 | sed 's/^/OUT /'
echo "EV done"
