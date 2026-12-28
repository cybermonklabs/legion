import io
import json
from pathlib import PurePosixPath
import re
import sys
import tarfile
import zipfile

TITLE = "an issue thread's expanded Inbox header can change its issue priority @phone"
STALE_OPTION_WRITES = ((1440, 1),)
REPAIRED_OPTION_WRITES = ((1440, 1), (1024, 2), (390, 3))


def need(condition, message):
    if not condition:
        raise ValueError(message)


def specs(suites):
    for suite in suites:
        yield from suite.get('specs', [])
        yield from specs(suite.get('suites', []))


def named_case(report, title):
    matches = [spec for spec in specs(report['suites']) if spec['title'] == title]
    need(len(matches) == 1, f'expected one case {title!r}, got {len(matches)}')
    tests = matches[0]['tests']
    need(len(tests) == 1 and len(tests[0]['results']) == 1, f'retry or duplicate: {title!r}')
    return tests[0]['results'][0]


def trace_events(receipt, result):
    attachments = [item for item in result['attachments'] if item['name'] == 'trace']
    need(len(attachments) == 1, 'expected one trace attachment')
    path = PurePosixPath(attachments[0]['path'])
    need(path.parts[:2] == ('/', 'work'), str(path))
    archive_trace = receipt.extractfile(str(PurePosixPath(*path.parts[2:]))).read()
    with zipfile.ZipFile(io.BytesIO(archive_trace)) as trace:
        return [
            json.loads(line)
            for name in trace.namelist()
            if name.endswith('.trace')
            for line in trace.read(name).splitlines()
        ]


def option_picks(events):
    width = 0
    seen = []
    after = {
        entry['callId']: entry
        for entry in events
        if entry.get('type') == 'after' and 'callId' in entry
    }
    entries = sorted(
        (entry for entry in events if entry.get('type') == 'before' and 'startTime' in entry),
        key=lambda entry: entry['startTime'],
    )
    for entry in entries:
        args = entry.get('params', {})
        if entry.get('method') == 'setViewportSize':
            width = args['viewportSize']['width']
        selector = args.get('selector', '')
        if entry.get('method') != 'click' or args.get('trial') or 'Priority of CORE-1' not in selector:
            continue
        choice = re.search(r'internal:role=option\[name="P([123])"s\]', selector)
        if choice is None:
            continue
        completion = after.get(entry['callId'])
        need(completion is not None and not completion.get('error'), f'unfinished priority click at {width}')
        seen.append((width, int(choice[1])))
    return tuple(seen)


def check_outcome(report, passed, failed):
    stats = report['stats']
    need((stats['expected'], stats['unexpected'], stats['skipped'], stats['flaky']) == (passed, failed, 0, 0), str(stats))


def need_picks(got, expected):
    need(got == expected and bool(got), f'expected actual clicks {expected}, found {got}')


def must_fail(check, *args):
    try:
        check(*args)
    except ValueError:
        return
    raise AssertionError(f'invalid control passed: {check.__name__}')


for bogus in ((), REPAIRED_OPTION_WRITES[:-1], REPAIRED_OPTION_WRITES + (REPAIRED_OPTION_WRITES[-1],)):
    must_fail(need_picks, bogus, REPAIRED_OPTION_WRITES)
print('Empty, missing-width and duplicate-click audit controls rejected')

file, root = sys.argv[1:3]
with tarfile.open(file) as receipt:
    def report(arm):
        return json.load(receipt.extractfile(f'{root}/{arm}.json'))

    if 'control' in sys.argv[3:]:
        before = report('control')
        check_outcome(before, 0, 1)
        failed = named_case(before, TITLE)
        message = failed['error']['message']
        need(failed['status'] == 'failed' and 'visible issue heading at 1024 px' in message, message)
        need('element(s) not found' in message, message)
        need_picks(option_picks(trace_events(receipt, failed)), STALE_OPTION_WRITES)
        print('Control clicked P1 at 1440 px and failed on the absent 1024 px heading')

    for arm, count in [('chromium', 11), ('iphone', 3)]:
        current = report(arm)
        check_outcome(current, count, 0)
        result = named_case(current, TITLE)
        need(result['status'] == 'passed' and result['retry'] == 0, str(result['status']))
        picks = option_picks(trace_events(receipt, result))
        need_picks(picks, REPAIRED_OPTION_WRITES)
        print(f'{arm} {count}/{count}, actual priority option clicks {picks}')

    if 'shared' in sys.argv[3:]:
        unknown = []
        for arm, title in (
            ('shared-copy', 'ask cards show urgency accents and copy their session ID, title, and tmux target'),
            ('shared-focus', 'Un-snooze hands the focus on once its write lands'),
            ('shared-tag', 'Inbox drawer thread cards draw the priority tag and the relative ages @phone'),
        ):
            try:
                current = report(arm)
                result = named_case(current, title)
                status = result['status']
                need(status in ('passed', 'failed', 'timedOut'), status)
                check_outcome(current, int(status == 'passed'), int(status != 'passed'))
                message = result.get('error', {}).get('message', '').splitlines()
                print(f'{arm}: {status} {message[0] if message else ""}')
            except (KeyError, ValueError) as error:
                print(f'{arm}: UNKNOWN {error}')
                unknown.append(arm)
        need(not unknown, f'unverified shared-reader cases: {unknown}')
