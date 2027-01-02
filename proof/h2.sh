# Runs inside the Job: h2.sh packages|api
set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0; echo "head $(git rev-parse HEAD)"; grep -m1 'model name' /proc/cpuinfo
cd packages/envoy; D=./internal/dispatch
part() { # name [go test arguments...]
	local name=$1; shift; echo "=== $name $(date +%T)"
	go test -json -count=1 -tags testhooks "$@" > "/tmp/$name.json" 2>&1; code=$?
	echo "=== $name exit $code $(date +%T)"; python3 /tmp/filter.py "/tmp/$name.json"; [[ $code == 0 ]] || rc=1
}
case $1 in
all)
	for p in store refs graphcensus docs; do part $p -timeout 60m $D/$p; done
	part api-reached -timeout 40m -run "^($REACHED|$PARTS)\$" $D/api;;
packages)
	for p in store refs graphcensus docs; do part $p -timeout 60m $D/$p; done;;
api)
	part api-reached -timeout 40m -run "^($REACHED)\$" $D/api
	python3 - <<'PY'
p='internal/dispatch/api/check_states_parts_test.go'; s=open(p).read()
a='	rig.exec(t, `delete from check_states_owed where issue_key = $1`, rig.issue)\n'; b=a.replace('check_states_owed','check_state_pull_scope_owed')
i=s.index('func leaveNothingOwed('); j=s.index(a,i)+len(a)
if b not in s[i:]: s=s[:j]+b+s[j:]
open(p,'w').write(s)
PY
	echo "the settle tests run with the one line of #16226 in leaveNothingOwed"; git diff --stat
	part api-parts -timeout 40m -run "^($PARTS)\$" $D/api
	go vet -tags testhooks $D/api $D/docs $D/store $D/refs $D/graphcensus && echo 'vet passed' || rc=1;;
*) echo "UNKNOWN PART $1"; exit 2;;
esac
exit $rc
