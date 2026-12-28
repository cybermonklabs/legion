import json
from pathlib import Path
import re
import sys

REMEMBERED_SPEC = 'inbox-remembered-view.e2e.ts'
REMEMBERED = {
    'the Inbox restores its chosen view on reload and navigation until Clear filters',
    'the remembered Inbox view stays with its login in the same browser',
    'leaving a shared Blocked on you view keeps restored filters private to the reader',
    "a bare Inbox with an automatic item restores the other login's saved view",
    'an explicit default Inbox link survives automatic selection and the next login',
    'Clear filters preserves the group and sort displayed by a shared Inbox link',
    'a passive Inbox neighbor does not become the next login\'s explicit item',
    'an explicit show=inbox survives automatic selection and the next login',
}
PERSISTENCE = 'the Inbox restores its chosen view on reload and navigation until Clear filters'
CLEAR = 'the remembered Inbox view stays with its login in the same browser'
KEEP = 'k-keep: the Inbox keeps every field, sort, grouping, view, Mark all read and clear it had, and Clear filters keeps Blocked on you'
DRAWER = 'k-keep: the Inbox drawer keeps every field, sort, grouping, count, view, bulk action, Blocked on you, Clear filters, key and stored choice it had @phone'
BLOCKED = 'k-needs-you: Blocked on you carries what the banner carried, narrows the Inbox to what waits on the reader, and leaves the address under Done and an agent narrowing'
UNASSIGNED = 'clearing the filter lists every question, and the Unassigned filter lists none of them'
WITHDRAWAL = "below 1280 px a question the server withdraws under the focus in its reading view, with no press of the reader's, leaves the focus on the body and scrolls nothing @webkit"


def reports(suites):
    for suite in suites:
        for spec in suite.get('specs', []):
            for test in spec['tests']:
                yield (Path(spec['file']).name, spec['title']), test
        yield from reports(suite.get('suites', []))


def require(condition, error):
    if not condition:
        raise SystemExit(error)


def check(group, path, exit_code):
    report = json.loads(path.read_text())
    rows = list(reports(report['suites']))
    control = group in {'before-feature', 'before-clear'}
    expected_rows = {
        'before-feature': {(REMEMBERED_SPEC, PERSISTENCE)},
        'before-clear': {(REMEMBERED_SPEC, CLEAR)},
        'remembered': {(REMEMBERED_SPEC, name) for name in REMEMBERED},
        'baseline-k-keep': {('table-controls.e2e.ts', KEEP)},
        'navigation': {('table-controls.e2e.ts', name) for name in (KEEP, DRAWER, BLOCKED)}
                      | {('inbox.e2e.ts', UNASSIGNED), ('inbox-reading-pane.e2e.ts', WITHDRAWAL)},
        'widths': {('task65-recovery-widths.e2e.ts', 'the remembered Inbox keeps its open item after a 1279 px reload and a 1280 px split')}
                  | {('task65-recovery-widths.e2e.ts', f'the remembered Inbox keeps page, drawer and accounts separate at {width} px') for width in (390, 1024, 1440)},
    }[group]
    require(exit_code == int(control), f'{group}: unexpected Playwright exit {exit_code}')
    require(not report['errors'], f'{group}: Playwright reported top-level errors')
    require(len(rows) == len(expected_rows) and {key for key, _ in rows} == expected_rows,
            f'{group}: expected exactly {sorted(expected_rows)}, got {[key for key, _ in rows]}')
    stats = report['stats']
    require((stats['expected'], stats['unexpected'], stats['skipped'], stats['flaky']) ==
            (0 if control else len(expected_rows), int(control), 0, 0), f'{group}: unexpected stats {stats}')
    for (_, name), test in rows:
        require(test['projectName'] == 'chromium' and test['expectedStatus'] == 'passed' and
                test['status'] == ('unexpected' if control else 'expected'), f'{name}: wrong project or test status')
        require(len(test['results']) == 1, f'{name}: expected one attempt')
        result = test['results'][0]
        require(result['retry'] == 0 and result['status'] == ('failed' if control else 'passed'),
                f'{name}: unexpected attempt {result["status"]}')
        if not control:
            require(not result['errors'], f'{name}: errors in passing attempt')
            continue
        require(len(result['errors']) == 1, f'{name}: multiple or missing failures')
        error = result['error']
        message = re.sub(r'\x1b\[[0-9;]*m', '', error['message'])
        stack = error['stack']
        trace = [item for item in result['attachments'] if item['name'] == 'trace']
        require(len(trace) == 1 and Path(trace[0]['path']).is_file(), f'{name}: missing real trace file')
        if group == 'before-feature':
            require(re.search(r'inbox-remembered-view\.e2e\.ts:69:\d+', stack) and
                    all(f'-   "{key}": "{wanted}"' in message and f'+   "{key}": null' in message
                        for key, wanted in [('assignee', 'everyone'), ('group', 'project'),
                                            ('sort', 'urgency'), ('urgency', 'high')]),
                    f'{name}: sidebar-return assertion did not witness lost filters')
        else:
            require(re.search(r'inbox-remembered-view\.e2e\.ts:162:\d+\)', stack) and
                    re.search(r'inbox-remembered-view\.e2e\.ts:235:\d+', stack) and
                    'Expected: "/"' in message and 'Received: "/?sort=newest&group=priority"' in message,
                    f'{name}: immediate post-Clear sign-out did not witness leaked defaults')
    print(f'{group}: {len(rows)} exact Chromium row(s), cause-checked control' if control
          else f'{group}: {len(rows)} exact Chromium row(s) passed')


if __name__ == '__main__':
    group, output = sys.argv[1:]
    root = Path(output)
    check(group, root / f'{group}.json', int((root / f'{group}.exit').read_text()))
