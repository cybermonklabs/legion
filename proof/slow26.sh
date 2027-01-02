# Runs inside the Job: the two tests that CI's larger run found slow, at the change and at main, each with the race detector, forward and back.
set -u
M=2b3e5a59ec98c88a16718d4e26480affbc9cc3f4; top=$(git rev-parse --show-toplevel); H=$(git rev-parse HEAD); D=./internal/dispatch
L='^TestThousandsOfLinksAreWrittenInSeconds$'; R='^TestAnIssueCloseIsRereadWhileMoreRemovalsThanTheLeastQueueWaitForOneLock$'
grep -m1 'model name' /proc/cpuinfo
build() { cd "$top/packages/envoy" && for p in refs docs; do go test -c -race -tags testhooks -o "/tmp/$1-$p.test" $D/$p || exit 1; done; echo "=== built $1 at $(git rev-parse HEAD) $(date +%T)"; }
run() { # name package times selection
	local out="/tmp/$1-$2.out"; (cd "$top/packages/envoy/internal/dispatch/$2" && "/tmp/$1-$2.test" -test.count="$3" -test.v -test.timeout 25m -test.run "$4") > "$out" 2>&1
	echo "=== $1 $2 x$3 exit $? $(date +%T)"; grep -E '^ *--- (PASS|FAIL): (TestThousandsOfLinks|TestAnIssueCloseIsReread)' "$out"; grep -E '^ *--- FAIL|statement timeout' "$out" | cut -c1-250 | sort | uniq -c | head -8
}
build change; cd "$top" && git fetch -q --depth 1 https://github.com/cybermonklabs/legion $M && git checkout -qf $M && build main
for k in change main main change; do run $k docs 2 "$R"; run $k refs 3 "$L"; done
run change refs 1 .; run main refs 1 .
