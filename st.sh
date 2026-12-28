set -u; mkdir -p /work/evidence; W=$(mktemp -d); cd packages/envoy; A=internal/dispatch/api; R=internal/dispatch/refs
python3 - "$PWD" "$W" <<'PY'
import json,sys
root,w=sys.argv[1:3]
def make(name,f,pairs):
    t=open(f'{root}/{f}').read()
    for o,n in pairs:
        assert t.count(o)==1,(name,t.count(o)); t=t.replace(o,n)
    p=f'{w}/{name}.go'; open(p,'w').write(t); json.dump({'Replace':{f'{root}/{f}':p}},open(f'{w}/{name}.json','w'))
g='internal/dispatch/refs/graph.go'
make('k05',g,[('+seen+ItemComment.andOwned("c")+readable','+seen+readable')])
make('k03',g,[('+seen+ItemComment.andOwned("c")+readable','+seen+owned+readable'),('''	scopesWith, nodeScope, parentScope := listedCommentScopes(scopes)
''','''	owned := ItemComment.andOwned("c")
	if _, closure := q.(taggedQueryer); closure {
		owned = ""
	}
	scopesWith, nodeScope, parentScope := listedCommentScopes(scopes)
''')])
make('texts','internal/dispatch/refs/target_texts.go',[('clause := item.andOwned("item"); clause != ""','clause := item.andOwned("item"); clause != "" && false')])
PY
RT='^(TestTheReferenceReadsSkipAnOwnerlessComment|TestBlockTextsLeavesOutAnOwnerlessCommentsBlock)$'
echo "ST gofmt [$(gofmt -l internal/dispatch/api | head -n 3)]"
go vet ./$A > /work/evidence/vet.log 2>&1; echo "ST vet api RC=$?"
t() { n=$1; over=$2; go test $over -c -o $W/$n.test ./$A > /work/evidence/$n.build 2>&1 || { echo "ST $n BUILD FAILED"; head -n 10 /work/evidence/$n.build | sed 's/^/ST > /'; return; }; (cd $A && $W/$n.test -test.v -test.timeout 10m -test.run "$RT") > /work/evidence/$n.log 2>&1; rc=$?; echo "ST $n RC=$rc pass=$(grep -acE '^ *--- PASS' /work/evidence/$n.log) fail=$(grep -acE '^ *--- FAIL' /work/evidence/$n.log)"; grep -aE '^ *--- (FAIL|PASS)' /work/evidence/$n.log | sed 's/^/ST /'; [ $rc = 0 ] || grep -aE '_test.go:[0-9]+: ' /work/evidence/$n.log | grep -v storetest: | grep -oE '^ *[a-z_]+_test.go:[0-9]+: .{0,140}|Wrenhollow|Heronsong' | sort | uniq -c | sort -rn | head -n 8 | sed 's/^/ST > /'; }
t whole ""; t k05 "-overlay=$W/k05.json"; t k03 "-overlay=$W/k03.json"; t texts "-overlay=$W/texts.json"
echo "ST end"
