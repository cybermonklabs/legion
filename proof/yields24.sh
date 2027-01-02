# Runs inside the Job: the test of a step that gives its locks back, at the change and at main, alone and beside its neighbours.
set -u
T=TestAStepThatGivesItsLocksBackLetsEachWaitingWriteGoFirst; P=./internal/dispatch/store
M=65532ff19fe49e5c794f238bd8c5996eea9bdd86; top=$(git rev-parse --show-toplevel); H=$(git rev-parse HEAD)
build() { (cd "$top/packages/envoy" && go test -c -tags testhooks -o "/tmp/$1.test" $P) || exit 1; }
count() { # name, selection, parallel, times
	local out="/tmp/$1-$3.out" bin="/tmp/${1%%-*}.test"
	(cd "$top/packages/envoy/internal/dispatch/store" && "$bin" -test.count="$4" -test.parallel="$3" -test.v -test.timeout 20m -test.run "$2") > "$out" 2>&1
	echo "=== $1 parallel $3: exit $? $(date +%T): pass $(grep -c "^--- PASS: $T " "$out") fail $(grep -c "^--- FAIL: $T " "$out")"
	grep -E 'background_test\.go:[0-9]+: write [0-9]+: the step took' "$out" | sort | uniq -c | head -12
	grep -E '^ *--- FAIL' "$out" | sed 's/ (.*//' | sort | uniq -c | head -12
}
build change; echo "change $H"
count change-alone "^$T\$" 8 40
count change-beside '^(TestAStep.*|TestTheLast.*|TestABackground.*)$' 8 6
count change-beside '^(TestAStep.*|TestTheLast.*|TestABackground.*)$' 16 6
cd "$top" && git fetch -q --depth 1 https://github.com/cybermonklabs/legion $M && git checkout -qf $M && build main && echo "main $(git rev-parse HEAD)"
count main-alone "^$T\$" 8 40
count main-beside '^(TestAStep.*|TestTheLast.*|TestABackground.*)$' 8 6
count main-beside '^(TestAStep.*|TestTheLast.*|TestABackground.*)$' 16 6
