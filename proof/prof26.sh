# Runs inside the Job: where the close of 1,032 rooms of one issue spends its time, with and without the race detector, at the change and at main.
set -u
M=ea013dd97fa45b46fcac7b610d68de8ce00c802c; top=$(git rev-parse --show-toplevel); P=./internal/dispatch/docs
R='^TestAnIssueCloseIsRereadWhileMoreRemovalsThanTheLeastQueueWaitForOneLock$'
build() { cd "$top/packages/envoy"; go test -c -tags testhooks -o "/tmp/$1.test" $P && go test -c -race -tags testhooks -o "/tmp/$1-race.test" $P || exit 1; echo "=== built $1 at $(git rev-parse HEAD) $(date +%T)"; }
run() { echo "=== $1"; (cd "$top/packages/envoy/internal/dispatch/docs" && "/tmp/$1.test" -test.count="$2" -test.v -test.timeout 10m -test.cpuprofile "/tmp/$1.cpu" -test.mutexprofile "/tmp/$1.mutex" -test.run "$R") 2>&1 | grep -E '^--- |panic'; }
build change; run change 3; run change-race 1
echo "=== cpu, flat"; go tool pprof -top -nodecount=25 /tmp/change.test /tmp/change.cpu 2>/dev/null | cut -c1-150
echo "=== cpu, cumulative, store and docs"; go tool pprof -top -cum -nodecount=70 /tmp/change.test /tmp/change.cpu 2>/dev/null | grep -E 'dispatch/(store|docs)|Duration|flat' | cut -c1-170
echo "=== race cpu, cumulative"; go tool pprof -top -cum -nodecount=70 /tmp/change-race.test /tmp/change-race.cpu 2>/dev/null | grep -E 'dispatch/(store|docs)|Duration|flat' | cut -c1-170
echo "=== lines of the queue"; go tool pprof -list 'turnQueue\)' /tmp/change.test /tmp/change.cpu 2>/dev/null | awk '$2!="." && $2!=""' | grep -E 'ms|s ' | sort -k2,2hr | head -40 | cut -c1-170
cd "$top" && git fetch -q --depth 1 https://github.com/cybermonklabs/legion $M && git checkout -qf $M && build main; run main 3; run main-race 1
