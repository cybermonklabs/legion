import base64
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
from urllib.parse import parse_qs, urlsplit
from xml.etree import ElementTree

HERE = Path(__file__).resolve().parent
ROOT = Path(os.environ['W17_REPO'])
BASE = 'c79f2488ff48d575321f69686e5c37c912b968bc'
PREIMAGE = '5eb65b7d2a7569ac79a482d5caf46e3c24ea3dba'
FOLDER = Path('stub/issue-header-layout')
HAR = FOLDER / 'every-issue-tab-lies-inside-the-tab-list-and-the-viewport-and-opens-its-panel-at-360-and-1280-px.har'
RECORDING = Path('packages/dispatch/e2e/__recordings__') / HAR
NATIVE_CASE = 'every issue tab lies inside the tab list and the viewport, and opens its panel, at 360 and 1280 px'


def matches(entry):
    url = urlsplit(entry['request']['url'])
    return (
        entry['request']['method'] == 'GET'
        and url.path == '/api/v2/issues/CORE-1/tree'
        and parse_qs(url.query) == {'branch': ['CORE-1'], 'kind': ['issue']}
    )


def checked_git(*args, **kwargs):
    return subprocess.check_output(['git', *args], cwd=ROOT, **kwargs)


def preserves(old, new, entry):
    expected = json.loads(json.dumps(old))
    expected['log']['entries'].append(entry)
    return new == expected


archive_file, digest = sys.argv[1:]
with Path(archive_file).open('rb') as stream:
    assert hashlib.file_digest(stream, 'sha256').hexdigest() == digest
with tarfile.open(archive_file) as archive:
    names = {member.name for member in archive.getmembers() if member.isfile()}
    prefix = 'w17-replay57-record/'

    def take(path):
        member = prefix + str(path)
        assert member in names, f'missing receipt member {member}'
        return archive.extractfile(member).read()

    candidate = take('candidate.patch')
    assert take('source.txt').decode().splitlines() == [BASE, PREIMAGE, hashlib.sha256(candidate).hexdigest()]
    assert candidate == checked_git('diff', '--binary', BASE, PREIMAGE)
    assert take('record/exit').strip() == b'0'
    record = ElementTree.fromstring(take('record/test.xml'))
    exact = [row for row in record.iter('testcase') if NATIVE_CASE in row.get('name', '')]
    assert len(exact) == 1 and not any(child.tag in {'failure', 'error', 'skipped'} for child in exact[0])
    live = json.loads(take(Path('fresh') / HAR))['log']['entries']
    assert live, 'real recorder saw no traffic'
    successes = [entry for entry in live if matches(entry) and entry['response']['status'] == 200]
    added = json.loads(take('tree-entry.json'))
    assert successes and added == successes[0], 'patch reply is absent from the real HTTP 200 traffic'
    content = added['response']['content']
    raw = content['text']
    body = json.loads(base64.b64decode(raw) if content.get('encoding') == 'base64' else raw)
    assert isinstance(body.get('nodes'), list), body
    patch = take('recorded-route.patch')
    expected_tree = take('recorded-tree.txt').decode().strip()

    old = json.loads(checked_git('show', f'{PREIMAGE}:{RECORDING}'))
    entries = old['log']['entries']
    assert len(entries) == 129 and not any(matches(entry) for entry in entries)
    assert not preserves(old, old, added), 'omission control was missed'
    with tempfile.TemporaryDirectory(prefix='w17-verify-replay-index-') as tmp:
        env = {**os.environ, 'GIT_INDEX_FILE': str(Path(tmp) / 'index')}
        checked_git('read-tree', PREIMAGE, env=env)
        checked_git('apply', '--cached', '-', env=env, input=patch)
        changed = checked_git('diff', '--cached', '--name-only', '-z', PREIMAGE, env=env)
        assert changed == str(RECORDING).encode() + b'\0', changed
        rebuilt = checked_git('write-tree', env=env).decode().strip()
        assert rebuilt == expected_tree, (rebuilt, expected_tree)
        new = json.loads(checked_git('show', f'{rebuilt}:{RECORDING}'))
        assert preserves(old, new, added), 'at least one original HAR value also changed'
        new['log']['entries'][0] = new['log']['entries'][1]
        assert not preserves(old, new, added), 'same-count substitution control was missed'
        checked_git('diff', '--cached', '--check', PREIMAGE, env=env)
    with (HERE / f'W17-recorded-route-{rebuilt[:8]}.patch').open('xb') as handle:
        handle.write(patch)
    print(f'Real record passed the header case. {len(live)} entries, {len(successes)} matching HTTP 200 tree responses, {len(body["nodes"])} nodes.')
    print(f'Preserved all {len(entries)} original entries and appended precisely one response. Exact tree {rebuilt}.')
    prefix_green = f'{prefix}green/'
    if prefix_green + 'test.xml' in names:
        green = list(ElementTree.fromstring(take('green/test.xml')).iter('testcase'))
        outcomes = [row for row in green if any(child.tag in {'failure', 'error', 'skipped'} for child in row)]
        headers = [row for row in green if NATIVE_CASE in row.get('name', '')]
        print(f'Shard 3004 terminal code {take("green/exit").decode().strip()}. {len(green)} native cases, {len(outcomes)} failed/skipped, {len(headers)} exact header cases.')
        print('Non-passing cases:', [row.get('name') for row in outcomes])
    else:
        print('Shard 3004 replay/native results are UNKNOWN. No green/test.xml in the terminal archive.')
    if prefix + 'additional-bep.json' in names:
        for line in take('additional-bep.json').splitlines():
            event = json.loads(line)
            if 'testSummary' in event:
                print(event['id']['testSummary']['label'], event['testSummary']['overallStatus'])
    else:
        print('Additional test results are UNKNOWN. No additional-bep.json in the terminal archive.')
