import base64
import json
from pathlib import Path
import sys

root = Path(sys.argv[1])
mouse = 'a margin press opens its comment when marks arrive before release @webkit @firefox'
touch = 'a margin touch opens its comment when marks arrive before release'
keyboard = 'the keyboard opens an anchored margin comment while its mark is unavailable'
asks = 'a margin press opens its comment when asks arrive before release @webkit @firefox'
late_replies = 'a margin press opens its comment when ask replies arrive after the ask'
held = 'a press in the document while a comment link is still landing does not end the hold @webkit @firefox'
placed = 'a desktop document item link shows its far-away card and its quote'
reads = 'the Spec margin reads its thread and replies without downloading unanchored comments'
service = 'a comment a verified service token wrote names its service account in the margin'
cancel = 'margin placement resumes after touch cancellation'
lost = 'margin placement resumes after a mouse release over another frame'
ordinary = 'an anchored margin comment aligns to its mark without a press'


def need(ok, message):
    if not ok:
        sys.exit(message)


def cases(suite):
    yield from suite.get('specs', [])
    for child in suite.get('suites', []):
        yield from cases(child)


def read(name, expected, unexpected, engines):
    report = json.loads((root / f'{name}.json').read_text())
    stats = report['stats']
    need(not report['errors'] and stats['skipped'] == stats['flaky'] == 0 and
         stats['expected'] == expected and stats['unexpected'] == unexpected, f'{name}: wrong status counts {stats}')
    found = {}
    for spec in cases(report):
        for case in spec['tests']:
            project, title = case['projectName'], spec['title']
            key = (project, title)
            file = 'deep-links.e2e.ts' if title in (held, placed) else 'margin.e2e.ts'
            need(Path(spec['file']).name == file and key not in found, f'{name}: wrong file or duplicate row {key}')
            need(len(case['results']) == 1 and case['results'][0]['retry'] == 0, f'{name}: wrong attempt count for {key}')
            result = case['results'][0]
            found[key] = result
    wanted = {(project, title) for project, titles in engines.items() for title in titles}
    need(found and found.keys() == wanted, f'{name}: UNKNOWN wrong population: missing {wanted - found.keys()}, extra {found.keys() - wanted}')
    for key, result in sorted(found.items()):
        print(f'{name}\t{key[0]}\t{result["status"]}\t{result["duration"]} ms\t{key[1]}')
    return found


def attachment(result, name):
    matches = [item for item in result['attachments'] if item['name'] == name]
    need(len(matches) == 1, f'missing or duplicate attachment {name}')
    return json.loads(base64.b64decode(matches[0]['body'], validate=True))


def pointer(data, passed):
    at = data['atRelease']
    need(at['expanded'] == 'false' and data['markY'] - data['point']['y'] > 80 and
         data['pressed'] != data['other'], 'pointer evidence did not witness two cards and late mark')
    needed = (at['threadAtPointer'] == data['pressed']) if passed else (at['threadAtPointer'] != data['pressed'] and abs(at['cardY'] - data['markY']) < 8)
    need(needed, f'wrong pointer geometry: {data}')
    print(f'pointer geometry: x={data["point"]["x"]}, y={data["point"]["y"]}, mark={data["markY"]}, '
          f'card={at["cardY"]}, original target={at["threadAtPointer"] == data["pressed"]}, expanded={at["expanded"]}')


red = read('red', 1, 2, {'chromium': [mouse, touch, keyboard]})
for title, error in [(mouse, 'the first release opens the pressed comment'),
                     (touch, 'the pressed comment remains under the touch as its mark arrives')]:
    result = red['chromium', title]
    need(result['status'] == 'failed' and error in result['error']['message'], f'wrong red assertion for {title}')
    pointer(attachment(result, 'margin pointer sequence'), False)
need(red['chromium', keyboard]['status'] == 'passed', 'missing no-arrival keyboard pass on control')
prior = read('prior-red', 0, 1, {'chromium': [late_replies]})
need(prior['chromium', late_replies]['status'] == 'failed' and
     'the pressed toggle stays under the pointer after ask replies arrive' in
     prior['chromium', late_replies]['error']['message'], 'wrong predecessor failure')
chrome = read('chromium', 12, 0, {'chromium': [mouse, touch, asks, late_replies, keyboard, ordinary, reads, service, held, placed, cancel, lost]})
others = read('other-engines', 6, 0, {project: [mouse, held, asks] for project in ('webkit', 'firefox')})
for (project, title), result in {**chrome, **others}.items():
    need(result['status'] == 'passed', f'{project} {title}: outcome is not passed')
    if title in (mouse, touch):
        pointer(attachment(result, 'margin pointer sequence'), True)
    if title == asks:
        data = attachment(result, 'margin ask sequence')
        at = data['atRelease']
        need(data['stackAfter'] - data['stackBefore'] > 80 and at['expanded'] == 'false' and at['underPointer'],
             f'{project}: asks did not move the stack under a still-held comment')
        print(f'{project} asks: stack {data["stackBefore"]} to {data["stackAfter"]}, card {at["cardY"]} under pointer')
for title, events in [(cancel, ['pointercancel']), (lost, [])]:
    data = attachment(chrome['chromium', title], 'margin press ending')
    need(data['events'] == events, f'wrong terminal events for {title}')
    print(f'{title}: reader-window events {events}')
