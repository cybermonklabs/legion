# Runs inside the Job: the links test alone, 30 times at the change and at main in turns, with the race detector, and the plan's time in each run.
set -u
M=ea013dd97fa45b46fcac7b610d68de8ce00c802c; top=$(git rev-parse --show-toplevel); P=./internal/dispatch/refs; R='^TestThousandsOfLinksAreWrittenInSeconds$'
build() { cd "$top/packages/envoy" && go test -c -race -tags testhooks -o "/tmp/$1.test" $P || exit 1; echo "=== built $1 at $(git rev-parse HEAD) $(date +%T)"; }
C=$(git rev-parse HEAD); build change
cd "$top" && git fetch -q --depth 1 https://github.com/cybermonklabs/legion $M && git checkout -qf $M && build main; cd "$top" && git checkout -qf "$C"
for round in 1 2 3 4 5 6; do for head in change main; do
  (cd "$top/packages/envoy/internal/dispatch/refs" && "/tmp/$head.test" -test.count=5 -test.v -test.timeout 10m -test.run "$R") > /tmp/out 2>&1
  echo "=== $head round $round: $(grep -oE 'force_generic_plan \([0-9.]+s\)' /tmp/out | grep -oE '[0-9.]+s' | tr '\n' ' ') failed: $(grep -c -- '--- FAIL: TestThousandsOfLinksAreWrittenInSeconds ' /tmp/out)"; grep -E 'statement timeout|_test.go:[0-9]+:' /tmp/out | cut -c1-260 | sort | uniq -c
done; done
