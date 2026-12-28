import json
from pathlib import Path
import re
import sys
from urllib.parse import urlsplit
from zipfile import ZipFile

TITLE = 'a margin press opens its comment when ask replies arrive after the ask'
TEXTS = ('The first reply lists what is ready.', 'The second reply records the review.')


def require(condition, message):
    if not condition:
        raise ValueError(message)


def specs(suite):
    yield from suite.get('specs', ())
    for child in suite.get('suites', ()):
        yield from specs(child)


def read_one_trace(root, arm):
    report = json.loads((root / f'{arm}.json').read_text())
    selected = [spec for spec in specs(report) if spec['title'] == TITLE]
    require(len(selected) == 1 and Path(selected[0]['file']).name == 'margin.e2e.ts',
            f'{arm}: missing unique margin regression')
    test, = selected[0]['tests']
    result, = test['results']
    expected = 'failed' if arm == 'prior-red' else 'passed'
    require(test['projectName'] == 'chromium' and result['status'] == expected and result['retry'] == 0,
            f'{arm}: wrong project, outcome or retry')
    trace, = [Path(item['path']) for item in result['attachments'] if item['name'] == 'trace']
    with ZipFile(root / arm / trace.parent.name / trace.name) as archived:
        events = []
        for member in archived.namelist():
            if re.fullmatch(r'\d+-trace\.trace', member):
                events.extend(json.loads(line) for line in archived.read(member).splitlines())
    require(events, f'{arm}: UNKNOWN no browser trace events')
    return events


def verify(root, arm):
    geometry = json.loads((root / f'{arm}.late-replies-verified.json').read_text())
    ask_id = urlsplit(geometry['reply_read']).path.removeprefix('/api/v1/asks/')
    events = read_one_trace(root, arm)
    calls = [event for event in events if event['type'] == 'before']
    endings = {event['callId']: event for event in events if event['type'] == 'after'}
    down, = [call for call in calls if call.get('method') == 'mouseDown']
    up, = [call for call in calls if call.get('method') == 'mouseUp']
    require(down['startTime'] < up['startTime'], f'{arm}: mouse event order changed')

    def witnessed(expression, selector_contains, expected_number=None):
        def matching(call):
            params = call.get('params', {})
            selector = params.get('selector', '')
            return (call.get('method') == 'expect' and params.get('expression') == expression
                    and all(word in selector for word in selector_contains) and not params['isNot']
                    and (expected_number is None or params.get('expectedNumber') == expected_number))
        found = [call for call in calls if matching(call)]
        require(len(found) == 1, f'{arm}: {expression} for {selector_contains} registered {len(found)} times')
        event, = found
        end = endings[event['callId']]
        require(not end.get('error') and down['startTime'] < event['startTime'] <= end['endTime'] < up['startTime'],
                f'{arm}: {expression} for {selector_contains} did not complete during the press')
        return end['endTime']

    zero = witnessed('to.have.count', (f'thread-{ask_id}', '[data-reply]'), 0)
    two = witnessed('to.have.count', (f'thread-{ask_id}', '[data-reply]'), 2)
    first, second = (witnessed('to.be.visible', (ask_id, text)) for text in TEXTS)
    require(zero < two < first < second, f'{arm}: the reply observations were not in the expected order')
    print(json.dumps({'arm': arm, 'ask_read': geometry['reply_read'], 'down_ms': down['startTime'],
                      'zero_replies_ms': zero, 'two_replies_ms': two, 'visible_replies_ms': [first, second],
                      'up_ms': up['startTime'], 'geometry': geometry}, sort_keys=True))


try:
    proof = Path(sys.argv[1])
    for label in ('prior-red', 'chromium'):
        verify(proof, label)
except (OSError, ValueError, KeyError) as error:
    sys.exit(f'Reply trace check: {error}')
