rm -f zz-loop.sh; cd packages/envoy
t() { go test -count=1 -tags testhooks -timeout 20m ./internal/dispatch/store/messagedrop -run "$1" 2>&1 | grep -vE "storetest: |level=" | cut -c1-300 | tail -20; }
echo "== as it is"; t 'TestADropStopsForAnOlderServer|TestADropGivesItsLocksBack|TestADropStopsAtOne'
echo "== control: no second look"; python3 - <<'PY'
p='internal/dispatch/store/messagedrop/drop.go'
s=open(p).read(); o='''		if err := servesAlone(ctx, tx, d.commit); err != nil {
			return err
		}
'''
assert s.count(o)==1; open(p,'w').write(s.replace(o,''))
PY
t TestADropStopsForAnOlderServer
git checkout -q -- internal/dispatch/store/messagedrop/drop.go
echo "== whole package"; t .
