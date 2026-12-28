#!/usr/bin/env bash
# run.sh: TestOnlyServingsLiveFramesReachASession with the session's writes held for a second, three
# times for each of main and head. Then the no-pattern part's layout imports catch-up's live subjects, which
# its refusal must notice: without the second flush it passes, with it it fails.
P=$(cd "$(dirname "$0")" && pwd); C=$(cd "$P/../packages/envoy/infra/core" && pwd); cd "$C/.." || exit 2
rc=0; T='^TestOnlyServingsLiveFramesReachASession$'
overlay() { printf '{"Replace":{"%s":"%s","%s":"%s"}}' "$C/layout_first_hold_live_test.go" "$P/$1.go.txt" "$C/live_rig_test.go" "$P/held_rig.go.txt" > "$P/$1.json"; }
run() { # NAME WANT COUNT
	for n in $(seq "$3"); do
		(cd core && "$P/$1.test" -test.run "$T" -test.timeout 90s -test.v) > "$P/$1.$n.log" 2>&1; r=$?
		echo "## $1 round $n rc=$r want=$2"; grep -E '^ *--- |Error Trace|Error:|Messages|timeout' "$P/$1.$n.log" | head -12
		[ "$r" = "$2" ] || rc=1
	done
}
for side in main head first_flush_crossing head_crossing; do overlay $side; go test -c -overlay "$P/$side.json" -o "$P/$side.test" ./core || exit 2; done
echo "## compiled"
run main 1 3; run head 0 3; run first_flush_crossing 0 1; run head_crossing 1 1
exit $rc
