set -euo pipefail
case "${RT_INPUTS:?}" in
  "${RUNNER_TEMP:?}"/w11-input.*) test -w "$RT_INPUTS" ;;
  *) printf 'The worker must stage input in its writable temporary directory\n' >&2; exit 1 ;;
esac
out=/work/w11-web-baseline
mkdir -p "$out"
checkout=710e9549fe167dffc22a7cd1a9e511a89e06555e
held_tree=03295fd428916ef9013a6839b9cccdd0287f2502
test "$(git rev-parse HEAD)" = "$checkout"
sha256sum "$RT_INPUTS/held-writer.patch" | tee "$out/inputs.log"
printf '8e41e157455ea3034e3dd2712fd478083037e038e2fb3db011b35b02540343c9  %s\n' "$RT_INPUTS/held-writer.patch" | sha256sum -c
git apply --cached --binary "$RT_INPUTS/held-writer.patch"
test "$(git write-tree)" = "$held_tree"
git apply --binary "$RT_INPUTS/held-writer.patch"
git diff --exit-code
printf 'base_checkout=%s held_writer_tree=%s\n' "$checkout" "$held_tree" | tee "$out/source.txt"
/work/bin/rt-npm-cache bun install --ignore-scripts --frozen-lockfile 2>&1 | tee "$out/bun-install.log"
cd packages/dispatch
bun run build:contracts 2>&1 | tee "$out/build-contracts.log"
status=0
bun run test:web web/src --path-ignore-patterns web/src/app-sign-out.test.tsx --seed=2318067091 > "$out/web-baseline.log" 2>&1 || status=$?
printf 'web-baseline exit=%s\n' "$status" | tee "$out/status.txt"
python3 - "$out/web-baseline.log" <<'PY'
import pathlib, re, sys
log = pathlib.Path(sys.argv[1]).read_text()
assert 'bun test v1.4.4 (38afee6c8) 4x PARALLEL' in log
assert '--seed=2318067091' in log
assert re.search(r'Ran 16318 tests across 658 files\.', log), 'different population from the successor suite'
for line in log.splitlines():
    if line.startswith('(fail)') or re.search(r'^\s*\d+ (pass|fail)$|^Ran ', line):
        print(line)
PY
exit "$status"
