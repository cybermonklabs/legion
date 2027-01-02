# names.sh : the row for a function and a table of one name, at the head and with the breaks M29 and M30
cd $TMPDIR/tester10598/round1/packages/envoy; B=internal/dispatch/store/cmd/baseline
export DISPATCH_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:55671/postgres?sslmode=disable' GOMAXPROCS=3
t() { go test -tags testhooks -count=1 -timeout 15m ./$B -run '^TestTheCutNamesWhatIsLeftOfADeclaredRevokeOnEachKindOfObject$' 2>&1 | grep -aE '^(---|ok|FAIL)|for "revoke|\.go:[0-9]+: |ERROR' | cut -c1-330 | sort -u | head -6; }
cp $B/revokes.go $TMPDIR/tester10598/revokes.keep
echo "== the head"; t
sed -i 's/if kindsWithRights\[grant.Objtype\] != kindsWithRights\[s.DropStmt.RemoveType\] {/if false {/' $B/revokes.go; echo "== M29"; t; cp $TMPDIR/tester10598/revokes.keep $B/revokes.go
sed -i 's/if kindsWithRights\[grant.Objtype\] != kind {/if false \&\& kind == "" {/' $B/revokes.go; echo "== M30"; t; cp $TMPDIR/tester10598/revokes.keep $B/revokes.go
git status --short | grep -v zz_
