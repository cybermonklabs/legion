#!/usr/bin/env bash
# people-s5-wordfix.sh MAIN RUNS: twelve at once and RUNS times, the long-wait part with this tree, which holds the limited-member row there, and then shard 5 with the envoy package of MAIN. The row also logs when each program is back after the note, and a wait that gives up names the state of its connection
set -uo pipefail; main=$1 runs=$2; T=//packages/envoy/cmd/cipherd:cipherd_long_wait_test
git cat-file -e "$main^{commit}" 2>/dev/null || git fetch -q --no-tags --depth=1 origin "$main"
probe() { python3 -I - <<'P'
p = "packages/envoy/cmd/cipherd/member_word_live_test.go"; s = open(p).read()
def r(a, b):
    global s
    assert s.count(a) == 1, (s.count(a), a); s = s.replace(a, b)
r('return "its connection is still the one from before", false', 'return fmt.Sprintf("its connection is still the one from before: status %v, %d reconnects, %d before, last error %v", program.conn.Status(), program.conn.Stats().Reconnects, signedIn[i], program.conn.LastError()), false')
r('import (\n', 'import (\n\t"fmt"\n')
r('\t\t\ts.tellLimited(t, person)\n', '\t\t\tasksBefore, silentBefore := conn.Stats().Reconnects, silentConn.Stats().Reconnects\n\t\t\tnoted := time.Now()\n\t\t\ts.tellLimited(t, person)\n')
r('\t\t\tif in, err := maySend(conn, sendsAsFull); in || err != nil {\n', '\t\t\tt.Logf("S5_BACK asks %s after the note: %d reconnects of it and %d of the silent one since the note", time.Since(noted).Round(10*time.Millisecond), conn.Stats().Reconnects-asksBefore, silentConn.Stats().Reconnects-silentBefore)\n\t\t\tif in, err := maySend(conn, sendsAsFull); in || err != nil {\n')
r('\t\t\trequireBackAsBefore(t, "after the note that its person is limited", programs[1])\n', '\t\t\trequireBackAsBefore(t, "after the note that its person is limited", programs[1])\n\t\t\tt.Logf("S5_BACK silent %s after the note: %d reconnects since the note", time.Since(noted).Round(10*time.Millisecond), silentConn.Stats().Reconnects-silentBefore)\n')
open(p, "w").write(s)
P
gofmt -l packages/envoy/cmd/cipherd/member_word_live_test.go; }
look() {
	local logs=0
	while read -r f; do
		grep -q "PersonWhoBecomesLimited" "$f" || continue
		logs=$((logs + 1)); n=$(echo "$f" | grep -oE "run_[0-9]+" | tail -1)
		echo "S5_WORD $1 $n $(grep -oE -- '--- (PASS|FAIL): TestAPersonWhoBecomesLimited[^ ]* \([0-9.]+s\)' "$f" | tr '\n' ' ') $(grep -oE 'Test duration: [0-9.ms]+' "$f")"
		grep -oE "S5_BACK .*|gave up waiting .*" "$f" | cut -c1-420
		grep -E -- "^--- FAIL" "$f" | grep -v PersonWhoBecomesLimited | cut -c1-200
		if grep -q -- "--- FAIL: TestAPersonWhoBecomesLimited" "$f" && [ ! -e /tmp/whole-$1 ]; then touch /tmp/whole-$1; echo "S5_WHOLE $1 $f"; grep -A100000 "RUN .*PersonWhoBecomesLimited" "$f" | cut -c1-600 | head -1500; echo S5_WHOLE_END; fi
	done < <(find -L /work/tmp/bazel/*/execroot/_main/bazel-out/k8-fastbuild/testlogs/packages/envoy/cmd/cipherd -name test.log -newer /tmp/wordmark 2>/dev/null | sort -V)
	echo "S5_LOGS $1 $logs"
}
for tree in ours main; do
	if [ $tree = main ]; then git rm -rq --cached packages/envoy >/dev/null; rm -rf packages/envoy; git checkout -q "$main" -- packages/envoy; T=//packages/envoy/cmd/cipherd:cipherd_test_shard_5; fi
	echo "S5_TREE $tree: $(git diff --stat "$main" -- packages/envoy | tail -1)"; probe; touch /tmp/wordmark
	bash wipcheck/people-losscipher-bazel.sh "$main" --runs_per_test=$runs --jobs=24 --local_test_jobs=12 --local_resources=cpu=24 --test_arg=-test.v $T >/tmp/word-$tree.log 2>&1
	grep -E '^//|^Executed|_EXIT' /tmp/word-$tree.log | cut -c1-240; look $tree
done
