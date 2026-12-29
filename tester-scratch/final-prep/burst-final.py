import json
import os
from pathlib import Path
import re
import subprocess
import time

root = Path(os.environ['RT_ROOT'])
proof = Path('/work/tester-proof')
proof.mkdir(parents=True, exist_ok=True)
head = subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=root, text=True).strip()
(proof / 'head').write_text(head + '\n')
package = root / 'packages/envoy'
base = 'TestACommitOfManyEventsInOneLaneReachesTheBusWithinASecond'
wakes = 'TestACommitOfManyEventsThatEachWakeAParentReachesTheBusWithinASecond'
copies = 'TestACommitOfManyEventsThatEachCopyASessionReachesTheBusWithinASecond'
env = dict(os.environ, GOWORK='off', CGO_ENABLED='1', DISPATCH_TEST_LAZY_TEMPLATES='1', GOMEMLIMIT='10GiB', TEST_TMPDIR='/dev/shm/nats')
for key in ('ENVOY_TEST_BINARIES', 'DISPATCH_CURRENT_COMMIT', 'GOFLAGS'):
    env.pop(key, None)
Path(env['TEST_TMPDIR']).mkdir(parents=True, exist_ok=True)
if not env.get('DISPATCH_TEST_DATABASE_URL'):
    raise SystemExit('no isolated PostgreSQL URL')


def overlay(name, filename, old, replacement):
    source = package / 'internal/dispatch/outbox' / filename
    original = source.read_text()
    if original.count(old) != 1:
        raise SystemExit(f'{name}: mutation anchor count is {original.count(old)}, want 1')
    directory = proof / name
    directory.mkdir()
    changed = directory / filename
    changed.write_text(original.replace(old, replacement))
    mapping = directory / 'overlay.json'
    mapping.write_text(json.dumps({'Replace': {str(source): str(changed)}}))
    return mapping


window = overlay('window-one', 'lane_window_fixture_test.go', 'box.deps.LaneWindow = 200', 'box.deps.LaneWindow = 1')
owner = overlay('owner-only', 'lane_batch.go', 'window int) []*chainSend {\n\tend := c.next\n', 'window int) []*chainSend {\n\tif c.sends[c.next].dest.key() != ownerTopicKey {\n\t\treturn nil\n\t}\n\tend := c.next\n')
results = []
for name, names, mutation in [('positive', [base, wakes, copies], None), ('window-one', [base], window), ('owner-only', [wakes, copies], owner)]:
    selected = '^(' + '|'.join(names) + ')$'
    current = dict(env)
    if mutation:
        current['GOFLAGS'] = '-overlay=' + str(mutation)
    command = ['go', 'test', '-race', '-count=1', '-json', '-timeout=900s', '-ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1', '-run', selected, './internal/dispatch/outbox']
    started = time.monotonic()
    with (proof / (name + '.jsonl')).open('w') as stdout, (proof / (name + '.stderr')).open('w') as stderr:
        status = subprocess.run(command, cwd=package, env=current, stdout=stdout, stderr=stderr).returncode
    events = []
    for line in (proof / (name + '.jsonl')).read_text().splitlines():
        try:
            events.append(json.loads(line))
        except ValueError:
            pass
    terminal = {event['Test']: event['Action'] for event in events if event.get('Test') and event.get('Action') in ('pass', 'fail', 'skip')}
    text = ''.join(event.get('Output', '') for event in events)
    missing = sorted(set(names) - set(terminal))
    skipped = sorted(test for test, action in terminal.items() if action == 'skip')
    failed = sorted(test for test, action in terminal.items() if action == 'fail')
    bound_failures = [line.strip() for line in text.splitlines() if re.search(r'T\(200\)(?:-T\(50\))? = .*want (?:at most 1s|less than 750ms)', line)]
    ok = not missing and not skipped and 'DATA RACE' not in text and 'panic: test timed out' not in text
    if mutation:
        ok = ok and status != 0 and all(terminal.get(test) == 'fail' for test in names) and len(bound_failures) >= len(names)
    else:
        ok = ok and status == 0 and not failed and all(terminal.get(test) == 'pass' for test in names)
    result = dict(label=name,head=head,status=status,seconds=round(time.monotonic()-started,3),ok=ok,missing=missing,skipped=skipped,failed=failed,bound_failures=bound_failures,command=command)
    results.append(result)
    (proof / 'summary.json').write_text(json.dumps(results, indent=2))
    print(json.dumps(result), flush=True)
    for line in text.splitlines():
        if 'T(' in line or 'round trips to ' in line:
            print(line, flush=True)
print('BURST DONE bad=' + str(sum(not result['ok'] for result in results)), flush=True)
raise SystemExit(0 if all(result['ok'] for result in results) else 1)
