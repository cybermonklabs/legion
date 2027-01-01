set -uo pipefail
root=$PWD; /work/bin/rt-npm-cache bun install --frozen-lockfile > /work/tmp/inst.log 2>&1 || { tail -20 /work/tmp/inst.log; exit 1; }
cd packages/claude-envoy; echo "cpus $(nproc)"
one() { timeout -k 2 55 bun test --parallel=4 --timeout=60000 --preload "$root/spin.ts" --preload @legion/test-fixtures/row-deadline tests/claude-native-roles.test.ts > /work/tmp/h.$1 2>&1; s=$?
  echo "RUN $1 exit $s $(grep -cE '^\(pass\)' /work/tmp/h.$1) pass $(grep -cE '^(SPIN|STUCK)' /work/tmp/h.$1) said"; [ $s = 0 ] || { grep -aE -A60 '^(SPIN|STUCK)' /work/tmp/h.$1 | cut -c1-7000 | head -260; grep -aE '^\((pass|fail)\)' /work/tmp/h.$1 | tail -2; grep -qE '^SPIN' /work/tmp/h.$1 || tail -25 /work/tmp/h.$1 | cut -c1-300; }; }
export -f one; export root
seq 1 "${RUNS:-480}" | timeout 2700 xargs -P "${AT_ONCE:-8}" -I{} bash -c 'one {}'
echo "DONE"
