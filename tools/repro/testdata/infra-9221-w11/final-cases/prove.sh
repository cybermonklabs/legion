set -euo pipefail
case "${RT_INPUTS:?}" in
  "${RUNNER_TEMP:?}"/w11-input.*) test -w "$RT_INPUTS" ;;
  *) exit 64 ;;
esac
out=/work/w11-final-cases
mkdir -p "$out"
read -r checkout held_tree final_tree < "$RT_INPUTS/w11-trees.txt"
test "$(git rev-parse HEAD)" = "$checkout"
sha256sum "$RT_INPUTS"/{held-writer.patch,private.patch,w11-trees.txt,prove.sh} | tee "$out/inputs.log"
apply_tree() {
  git apply --cached --binary "$RT_INPUTS/$1"
  test "$(git write-tree)" = "$2"
  git apply --binary "$RT_INPUTS/$1"
  git diff --exit-code
}
run() {
  local phase=$1 status=0
  shift
  "$@" > "$out/$phase.log" 2>&1 || status=$?
  cat "$out/$phase.log"
  printf '%s exit=%d\n' "$phase" "$status" | tee -a "$out/statuses.txt"
  return "$status"
}
web() (
  cd packages/dispatch
  bun run build:contracts && bun run test:web --seed=2318067091 --rerun-each=5 \
    --test-name-pattern '^(Agents row · the Agents page left, then back · stopped|New message is the last control in the phone bar and returns focus on close)$' \
    web/src/features/agents/draft-matrix.agents-row.test.tsx web/src/features/inbox/Inbox.test.tsx
)
apply_tree held-writer.patch "$held_tree"
/work/bin/rt-npm-cache bun install --ignore-scripts --frozen-lockfile 2>&1 | tee "$out/bun-install.log"
run baseline web || :
apply_tree private.patch "$final_tree"
printf 'base_checkout=%s held_writer_tree=%s private_successor_tree=%s\n' "$checkout" "$held_tree" "$final_tree" | tee "$out/source.txt"
run candidate web || :
run workflow go -C packages/daemon test -count=1 -p 6 -v -timeout=10m -run '^TestAReparentReadNamesR1sPathOnlyWhereItIsOpen$' ./internal/workflow
python3 - "$out" <<'PY'
import re, sys
from pathlib import Path
out = Path(sys.argv[1])
name = 'TestAReparentReadNamesR1sPathOnlyWhereItIsOpen'
workflow = (out / 'workflow.log').read_text()
assert f'--- PASS: {name} (' in workflow and '--- SKIP:' not in workflow
assert len(re.findall(r'^    --- PASS: ' + name + '/', workflow, re.M)) == 5
for phase in ('baseline', 'candidate'):
    log = (out / f'{phase}.log').read_text()
    for title in ('Agents row · the Agents page left, then back · stopped', 'New message is the last control in the phone bar and returns focus on close'):
        pattern = r'^\((pass|fail)\) ' + re.escape(title) + r'(?: \[\d+(?:\.\d+)?ms\])?$'
        results = re.findall(pattern, log, re.M)
        if 'fail' in results:
            before_summary = log.split(' tests failed:', 1)[0].split(' test failed:', 1)[0]
            results = re.findall(pattern, before_summary, re.M)
        assert len(results) == 5, (phase, title, results)
        print(f'{phase}: {title}: {results.count("pass")} pass, {results.count("fail")} fail')
PY
