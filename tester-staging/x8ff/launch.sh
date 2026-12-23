#!/usr/bin/env bash
# Tester throwaway: launch.sh NAME SCRIPT [ARGS...]: one remote run of probe commit x (probes-x8ff.txt)
# running zz-tester-controls/SCRIPT ARGS, summary printed at the end.
set -uo pipefail
name=$1; shift
T=$(cat "$TMPDIR/.tester7548-dir"); cd "$T"
sha=$(awk '$1=="x"{print $2}' probes-x8ff.txt)
./legion-remote-test.sh --ref "$sha" --owner sjawhar --class build-nosandbox-spot --cpus 8 --mem 16Gi --postgres-cpus 2 --postgres-mem 3Gi --postgres-data-disk 30Gi --deadline 3500 --artifacts /work/out --artifacts /work/controls \
  --title "INFRA-7548 tester $name at 8ff55866" --out "$T/x8ff/$name.log" --sh "bash zz-tester-controls/$*" >"$T/x8ff/$name.runner.txt" 2>&1
echo "exit=$?"; tail -2 "$T/x8ff/$name.runner.txt"
grep -oE 'run 2026[0-9]+T[0-9]+Z-[0-9a-f]+-[0-9a-f]+' "$T/x8ff/$name.runner.txt" | head -1
grep -E 'base_server_sha256|BASE_BUILD_FAILED|^RC |CONTROL|^--- (PASS|FAIL|SKIP)|^(ok|FAIL)\s|_test\.go:[0-9]+: ' "$T/x8ff/$name.log" | cut -c1-300 | head -80
