#!/usr/bin/env bash
set -euo pipefail
source "$1/common.sh" "$1"
apply_candidate
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$stage/bazel"
chmod +x "$stage/bazel"
bazel=("$stage/bazel" --output_user_root="$stage/bazel-root")
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
bazel_run() {
  local arm=$1 status=0 logs
  mkdir -p "$out/$arm"
  env -u DISPATCH_TEST_HOOKS -u DISPATCH_E2E_PG_IMAGE -u DISPATCH_E2E_PG_BIN -u PLAYWRIGHT_BROWSERS_PATH \
    CI=true LANG=C.UTF-8 LC_ALL=C.UTF-8 "${bazel[@]}" test --config=ci --jobs=5 --local_resources=cpu=5 \
    --nocache_test_results --nozip_undeclared_test_outputs --test_env=LANG --test_env=LC_ALL --test_output=all \
    //packages/dispatch:e2e_visual > "$out/$arm/results.log" 2>&1 || status=$?
  printf '%s\n' "$status" > "$out/$arm/exit"
  logs=$("${bazel[@]}" info --config=ci bazel-testlogs)/packages/dispatch/e2e_visual
  for report in test.xml test.outputs/playwright-report.json test.outputs/test-results/.last-run.json; do
    if [[ -s "$logs/$report" ]]; then cp "$logs/$report" "$out/$arm/${report##*/}"; fi
  done
  if [[ -d "$logs/test.outputs/test-results" ]]; then
    find "$logs/test.outputs/test-results" -type f -name '*.png' -printf '%P\n' | sort > "$out/$arm/screenshot-diffs.txt"
  fi
  printf 'VISUAL_EXIT %s %s\n' "$arm" "$status"
}

baseline=packages/dispatch/e2e/__screenshots__/visual/inbox-light.png
donor=packages/dispatch/e2e/__screenshots__/visual/inbox-dark.png
if cmp -s "$baseline" "$donor"; then printf 'Negative control images are identical\n' >&2; exit 25; fi
sha256sum "$baseline" "$donor" | tee "$out/negative-inputs.sha256"
cp -p "$baseline" "$stage/inbox-light.original.png"
(
  trap 'cp -p "$stage/inbox-light.original.png" "$baseline"' EXIT
  cp "$donor" "$baseline"
  cmp "$baseline" "$donor"
  bazel_run negative
)
check_candidate_unchanged
bazel_run clean
check_candidate_unchanged
git ls-tree -r --name-only "$candidate" -- packages/dispatch/e2e/__screenshots__/ > "$out/source-baselines.txt"
python3 - "$out" <<'PY' | tee "$out/census.txt"
import json
import pathlib
import re
import sys
out = pathlib.Path(sys.argv[1])
def walk(suites):
    for suite in suites:
        for spec in suite.get('specs', []):
            for test in spec['tests']:
                yield spec['title'], test
        yield from walk(suite.get('suites', []))
def cases(arm):
    report = json.loads((out / arm / 'playwright-report.json').read_text())
    return report['stats'], list(walk(report['suites']))
red_stats, red = cases('negative')
red_inbox = [(title, test) for title, test in red if title == 'inbox matches its baseline in light and dark' and test['projectName'] == 'visual']
assert len(red_inbox) == 1, red_inbox
fault = red_inbox[0][1]['results'][0]
error = '\n'.join(e.get('message', '') for e in fault.get('errors', []))
red_exit = int((out / 'negative' / 'exit').read_text())
red_ok = red_exit != 0 and fault['status'] == 'failed' and 'inbox-light' in error and 'toHaveScreenshot' in error
print('VISUAL_NEGATIVE', red_exit, red_stats, 'inbox-light mismatch detected', red_ok, flush=True)
green_stats, green = cases('clean')
clean_exit = int((out / 'clean' / 'exit').read_text())
print('VISUAL_CLEAN', clean_exit, green_stats, flush=True)
assert red_ok, error
assert clean_exit == 0, 'Clean visual target did not pass'
assert len(green) == green_stats['expected'] == 28, green_stats
assert not any(green_stats[key] for key in ('unexpected', 'skipped', 'flaky')), green_stats
names = []
for title, test in green:
    project = test['projectName']
    result, = test['results']
    assert result['status'] == 'passed', (title, result['status'])
    if project == 'visual':
        route = title.split(' matches its ', 1)[0]
        assert route != title, title
        names.extend(f'visual/{route}-{scheme}.png' for scheme in ('light', 'dark'))
        continue
    assert project == 'visual-phone', (title, project)
    annotations = [entry['description'] for entry in result.get('annotations', test.get('annotations', [])) if entry['type'] == 'touch shot']
    assert len(annotations) == 2, (title, annotations)
    for entry in annotations:
        file, _, detail = entry.partition(': ')
        screens = re.search(r'(\d+) screens of a', detail)
        if screens:
            names.extend(f'visual-phone/{file.removesuffix(".png")}-{number}.png' for number in range(1, int(screens[1]) + 1))
        else:
            assert 'one shot of the whole page' in detail, entry
            names.append(f'visual-phone/{file}')
expected = {path.removeprefix('packages/dispatch/e2e/__screenshots__/') for path in (out / 'source-baselines.txt').read_text().splitlines() if path.endswith('.png')}
assert len(names) == len(set(names)) == len(expected) == 64, (len(names), len(expected))
assert set(names) == expected, (expected - set(names), set(names) - expected)
for name in sorted(names):
    print('VISUAL_BASELINE', name)
print('VISUAL_BASELINES', len([x for x in names if x.startswith('visual/')]), len([x for x in names if x.startswith('visual-phone/')]), len(names))
PY
