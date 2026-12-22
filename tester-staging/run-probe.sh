#!/usr/bin/env bash
# Tester throwaway: run-probe.sh NAME SFX HEAD: runs probe NAME (cmd, d7ctl or fill) of round SFX
# through legion-remote-test.sh and prints its summary lines.
set -uo pipefail
name=$1 S=$2 H=$3
T=$(cat "$TMPDIR/.tester7548-dir"); cd "$T"
sha=$(awk -v n="$name" '$1==n{print $2}' "probes-$S.txt")
./legion-remote-test.sh --ref "$sha" --owner sjawhar --class build-nosandbox-spot --cpus 8 --mem 16Gi --postgres-cpus 2 --postgres-mem 3Gi --postgres-data-disk 20Gi --deadline 2400 --artifacts /work/out \
  --title "INFRA-7548 tester $name at ${H:0:8}" --out "$T/$name-$S.log" --sh "bash zz-tester-controls/run-$name.sh" >"$T/$name-$S.runner.txt" 2>&1
echo "exit=$?"; tail -2 "$T/$name-$S.runner.txt"
grep -oE 'run 2026[0-9]+T[0-9]+Z-[0-9a-f]+-[0-9a-f]+' "$T/$name-$S.runner.txt" | head -1
grep -E 'base_server_sha256|CONTROL|TESTS_RC|FILL_|BASE_BUILD_FAILED|--- (PASS|FAIL|SKIP)|^(ok|FAIL)\s|_test\.go:[0-9]+: ' "$T/$name-$S.log" | cut -c1-300 | head -30
