set -u; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:-}}"; mkdir -p "${TMPDIR:=/tmp}"
BASE=06c9d429e9392412a8d72f51c7752c382983ec01; git cat-file -e $BASE 2>/dev/null || git fetch -q --depth 1 https://github.com/cybermonklabs/legion.git $BASE; B=$(mktemp -d -p $TMPDIR); git archive $BASE | tar -x -C $B
names() { (cd $1/packages/envoy && go test -vet=off -tags testhooks -timeout 280s -count=1 ./internal/dispatch/delivery ./internal/dispatch/legion > $TMPDIR/$2.log 2>&1); grep -E '^ *--- FAIL' $TMPDIR/$2.log | sed -E 's/ \([0-9.]+s\)$//' | sort -u > $TMPDIR/$2; grep -E '^(ok|FAIL)\s|^panic' $TMPDIR/$2.log; }
echo '== change'; names $PWD change
echo '== base'; names $B base
echo '== red on the change alone'; comm -23 $TMPDIR/change $TMPDIR/base
echo '== red on the base alone'; comm -13 $TMPDIR/change $TMPDIR/base
echo "== red on both: $(comm -12 $TMPDIR/change $TMPDIR/base | wc -l)"; comm -12 $TMPDIR/change $TMPDIR/base | grep -v '^ ' | head -60
