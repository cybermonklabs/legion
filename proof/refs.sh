set -u
echo "$FILTER" | base64 -d > /tmp/filter.py; rc=0
run() { # name commit regex want
	git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$2" && git checkout -qf "$2" || exit 1
	echo "=== $1 at $(git rev-parse HEAD)"
	(cd packages/envoy && go test -json -count=1 -tags testhooks -timeout 30m -race -run "$3" ./internal/dispatch/refs) > "/tmp/$1.json" 2>&1
	code=$?; echo "=== $1 exit $code"; python3 /tmp/filter.py "/tmp/$1.json"
	if [[ $4 == pass ]]; then [[ $code == 0 ]] || rc=1; else [[ $code != 0 ]] || rc=1; fi
}
run refs-own "$C" '^(TestTheRepairOfStaleExcerptsEndsAtItsLimitAndIsTriedAgain|TestARepairThatGetsHalfOfItsOwnersRepairsThose)$' pass
run refs-control-limit "$NL" '^TestTheRepairOfStaleExcerptsEndsAtItsLimitAndIsTriedAgain$' fail
exit $rc
