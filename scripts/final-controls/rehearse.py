#!/usr/bin/env python3
import concurrent.futures
import json
import os
import pathlib
import re
import subprocess
import sys
import time

root, work, out = map(pathlib.Path, sys.argv[1:])
here = pathlib.Path(__file__).resolve().parent
api = root / 'packages/envoy/internal/dispatch/api'
store = root / 'packages/envoy/internal/dispatch/store'
RESULT = re.compile(r'--- (PASS|FAIL|SKIP): (Test\w+) \(([\d.]+)s\)')
FAILURE = re.compile(r'^\s+[a-z0-9_]+(?:_test)?\.go:\d+: .+')
NOISE = re.compile(r'(?:time=|storetest:|clone wait|database.*cloned|request index check|routes were reached|^\s*[A-Z]+ /api/)')
SKIP = set((here / 'skip.txt').read_text().split())
sys.path.insert(0, str(here))
import controls as recipes  # noqa: E402  (it reads CONTROLS_TREE when it is imported)


def names(expression):
    return re.findall(r'Test\w+', expression)


def rows():
    parsed = []
    for line in (out / 'controls.tsv').read_text().splitlines():
        ident, kind, package, tests, message = line.split('\t', 4)
        parsed.append(dict(id=ident, kind=kind, package=package, tests=names(tests), message=message))
    recipe = {c['id']: c for c in recipes.CONTROLS}
    for row in parsed:
        if row['kind'] == 'edit':
            row.update({field: recipe[row['id']][field] for field in ('file', 'old', 'new')})
        if row['id'] == 'c2-history-ignored':
            row['also_api'] = ['TestALimitedMembersOwnSessionIsJudgedOneWay']
    return parsed


BLOCKED = """select format('%s pid %s, %s/%s, for %s s, blocked by %s: %s', a.datname, a.pid, a.state,
    coalesce(a.wait_event_type || ':' || a.wait_event, 'no wait'), round(extract(epoch from clock_timestamp() - a.state_change)),
    pg_blocking_pids(a.pid), left(regexp_replace(a.query, '\\s+', ' ', 'g'), 400))
  from pg_stat_activity a
  where a.backend_type = 'client backend' and a.pid <> pg_backend_pid() and (a.state <> 'idle' or a.pid in
    (select unnest(pg_blocking_pids(b.pid)) from pg_stat_activity b))
  order by a.datname, a.state_change"""


def put(path, name):
    """Stores a file under the run's id, where it can be read while the Job runs."""
    if 'RT_STORE' in os.environ:
        subprocess.run([os.environ['RT_STORE'], 'put', str(path), name], stdout=subprocess.DEVNULL, check=False)


def say(line):
    print(line, flush=True)
    with (out / 'progress.txt').open('a') as progress:
        progress.write(time.strftime('%H:%M:%S ', time.gmtime()) + line + '\n')
    put(out / 'progress.txt', 'progress.txt')


def call(binary, package, test_names, tag, env=None, timeout=900, parallel=8):
    """Runs the tests in one process. One that still runs a minute before its limit leaves the server's busy sessions."""
    log = out / (tag + '.log')
    merged = dict(os.environ)
    merged.update(env or {})
    command = [str(binary), '-test.v', '-test.count=1', '-test.parallel=%d' % parallel,
               '-test.timeout=%ds' % (timeout - 30), '-test.run=^(' + '|'.join(test_names) + ')$']
    started, stopped = time.monotonic(), ''
    with log.open('w') as writer:
        process = subprocess.Popen(command, cwd=api if package == 'api' else store, env=merged, stdout=writer, stderr=subprocess.STDOUT)
        try:
            exit_code = process.wait(timeout=timeout - 60)
        except subprocess.TimeoutExpired:
            with (out / (tag + '.sessions.txt')).open('w') as sessions:
                subprocess.run(['psql', '-X', '-At', '-c', BLOCKED, os.environ['DISPATCH_TEST_DATABASE_URL']], stdout=sessions,
                               stderr=subprocess.STDOUT, timeout=20, check=False)
            put(out / (tag + '.sessions.txt'), tag + '.sessions.txt')
            try:
                exit_code = process.wait(timeout=60)
            except subprocess.TimeoutExpired:
                process.kill()
                exit_code, stopped = process.wait(), 'timeout'
    text = log.read_text(errors='replace')
    results = {name: [verdict, float(seconds)] for verdict, name, seconds in RESULT.findall(text)}
    return dict(log=str(log), text=text, exit=exit_code, stopped=stopped, seconds=round(time.monotonic() - started, 2),
                tests={name: results.get(name, ['NOT RUN', 0]) for name in test_names})


def limit(test_names):
    """Four times what the slowest of the tests took without a control, and at least four minutes."""
    return int(max(240, 120 + 4 * max(baseline[name][1] for name in test_names)))


def report(row):
    say('RESULT\t' + '\t'.join((row['id'], row['status'], '%.2f' % row['seconds'],
                               json.dumps(row['tests'], separators=(',', ':')), row['wanted'])))


def failures(result):
    everything = result['text'].splitlines()
    lines = [line for line in everything if line.startswith(('panic:', 'fatal error:'))][:3]
    take = False
    for line in everything:
        start = FAILURE.match(line)
        if start:
            take = not NOISE.search(line)
        if take and (start or line.startswith('        ')):
            lines.append(line)
        if len(lines) == 40:
            break
    return lines or everything[-30:]


def sql(id):
    path = out / (id + '.sql')
    command = [sys.executable, str(here / 'controls.py'), 'sql', id]
    with path.open('w') as destination:
        completed = subprocess.run(command, cwd=root, text=True, stdout=destination, stderr=subprocess.PIPE)
    return path if completed.returncode == 0 else (path, completed.stderr)


def compare(row, results):
    found = {name: value for result in results for name, value in result['tests'].items()}
    applied = all('apply the control:' not in result['text'] and 'connect for the control:' not in result['text'] for result in results)
    unapplied = not applied or any(result['stopped'] == 'control was not applied' for result in results)
    normal = ' '.join(' '.join(line for result in results for line in failures(result)).split())
    wanted = [' '.join(part.split()) for part in re.split(r'…|\.\.\.|;', row['message']) if len(' '.join(part.split())) >= 8]
    shared = '%d/%d expected phrases' % (sum(part in normal for part in wanted), len(wanted))
    if unapplied:
        status = 'NOT_APPLIED'
    elif any(result['stopped'] or value[0] == 'NOT RUN' for result in results for value in result['tests'].values()):
        status = 'BROKE_OFF'
    elif all(value[0] == 'FAIL' for value in found.values()):
        status = 'CAUGHT'
    elif any(value[0] == 'FAIL' for value in found.values()):
        status = 'PARTLY_CAUGHT'
    else:
        status = 'NOT_CAUGHT'
    return dict(id=row['id'], kind=row['kind'], status=status, tests=found, expected=row['message'], wanted=shared,
                seconds=round(sum(r['seconds'] for r in results), 2), logs=[r['log'] for r in results],
                failures=[failures(r) for r in results])


def one(row):
    env = {'DISPATCH_CONTROL': row['id']}
    if row['kind'] in ('sql', 'fn'):
        path = sql(row['id'])
        if isinstance(path, tuple):
            result = dict(log=str(path[0]), text=path[1], exit=1, stopped='control was not applied', seconds=0,
                          tests={name: ['NOT RUN', 0] for name in row['tests']})
            return compare(row, [result])
        env['DISPATCH_CONTROL_SQL'] = str(path)
    current = call(work / (row['package'] + '.test'), row['package'], row['tests'], row['id'], env,
                   timeout=limit(row['tests']), parallel=4)
    results = [current]
    if row.get('also_api'):
        results.append(call(work / 'api.test', 'api', row['also_api'], row['id'] + '-api', env,
                            timeout=limit(row['also_api']), parallel=4))
    return compare(row, results)


def run_edit(row):
    if row['id'] == 'c6-architecture':
        architecture = work / 'architecture-check'
        built = subprocess.run(['go', 'build', '-o', str(architecture), './cmd/architecture-check'], cwd=root / 'packages/envoy',
                               text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        clean = subprocess.run([str(architecture), '.dispatch/architecture'], cwd=root, text=True,
                               stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        file = root / row['file']
        original = file.read_bytes()
        try:
            changed = original.replace(row['old'].encode(), row['new'].encode())
            applied = original.count(row['old'].encode()) == 1
            if applied:
                file.write_bytes(changed)
            failed = subprocess.run([str(architecture), '.dispatch/architecture'], cwd=root, text=True,
                                    stdout=subprocess.PIPE, stderr=subprocess.STDOUT) if applied and built.returncode == 0 and clean.returncode == 0 else None
        finally:
            file.write_bytes(original)
        status = 'NOT_APPLIED' if not applied or built.returncode or clean.returncode else 'CAUGHT' if failed.returncode else 'NOT_CAUGHT'
        message = (failed.stdout if failed else '') + (clean.stdout if clean.returncode else '') + (built.stdout if built.returncode else '')
        return dict(id=row['id'], kind=row['kind'], status=status, tests={'architecture_notes': ['FAIL' if status == 'CAUGHT' else 'PASS', 0]},
                    expected=row['message'], wanted=('1/1 expected phrases' if row['message'].split(' ', 1)[-1] in message else '0/1 expected phrases'), seconds=0,
                    logs=[], failures=[message.splitlines()[:30]])
    if row['id'] == 'c6-part-left-out':
        overlay = work / 'part-overlay'
        made = subprocess.run([sys.executable, str(here / 'controls.py'), 'overlay', str(overlay), row['id']],
                              text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        binary = work / 'part.test'
        built = subprocess.run(['go', 'test', '-c', '-vet=off', '-overlay=' + str(overlay / 'overlay.json'),
                                '-o', str(binary), './internal/dispatch/api'], cwd=root / 'packages/envoy',
                               text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT) if made.returncode == 0 else None
        if made.returncode or built.returncode:
            result = dict(log='', text=made.stdout + (built.stdout if built else ''), stopped='control was not applied', exit=1, seconds=0,
                          tests={name: ['NOT RUN', 0] for name in row['tests']})
        else:
            result = call(binary, 'api', row['tests'], row['id'], timeout=limit(row['tests']), parallel=4)
        return compare(row, [result])
    if row['id'] == 'c3-ledger-leaks':
        file = root / row['file']
        original = file.read_bytes()
        try:
            applied = original.count(row['old'].encode()) == 1
            if applied:
                file.write_bytes(original.replace(row['old'].encode(), row['new'].encode()))
                result = call(work / 'api.test', 'api', row['tests'], row['id'], timeout=limit(row['tests']), parallel=4)
            else:
                result = dict(log='', text='the edit place is not unique', stopped='control was not applied', exit=1,
                              seconds=0, tests={name: ['NOT RUN', 0] for name in row['tests']})
        finally:
            file.write_bytes(original)
        return compare(row, [result])
    return dict(id=row['id'], kind=row['kind'], status='NOT_APPLIED', tests={}, expected=row['message'], wanted='0', seconds=0,
                logs=[], failures=[['No edit recipe for this control']])


controls = rows()
selected = [row for row in controls if row['id'] not in SKIP]
skipped = [row['id'] for row in controls if row['id'] in SKIP]
say('REHEARSAL controls=%d selected=%d skipped=%s' % (len(controls), len(selected), ','.join(skipped) or 'none'))
baseline, broken = {}, {}
for package in ('store', 'api'):
    package_tests = {name for row in selected if row['package'] == package and row['kind'] != 'edit' for name in row['tests']}
    package_tests |= {name for row in selected if package == 'api' for name in row.get('also_api', [])}
    package_tests |= {name for row in selected if package == 'api' and row['kind'] == 'edit' and row['id'] != 'c6-architecture' for name in row['tests']}
    if not package_tests:
        continue
    binary = work / (package + '.test')
    together = call(binary, package, sorted(package_tests), 'baseline-' + package)
    put(out / ('baseline-' + package + '.log'), 'baseline-' + package + '.log')
    baseline.update(together['tests'])
    say('REHEARSAL without a control: %s, %d tests in %.0f s' % (package, len(package_tests), together['seconds']))
    again = sorted(name for name, value in together['tests'].items() if value[0] != 'PASS')
    with concurrent.futures.ThreadPoolExecutor(max_workers=3) as workers:
        for name, alone in zip(again, workers.map(lambda name: call(binary, package, [name], 'baseline-alone-' + name, timeout=360, parallel=2), again)):
            baseline[name] = alone['tests'][name]
            if baseline[name][0] != 'PASS':
                broken[name] = failures(alone)
                put(alone['log'], 'baseline-alone-' + name + '.log')
for name, (verdict, seconds) in sorted(baseline.items()):
    print('BASELINE\t%s\t%s\t%.2f' % (name, verdict, seconds), flush=True)
say('REHEARSAL without a control: %d of %d tests pass%s' % (len(baseline) - len(broken), len(baseline), ''.join('; not ' + name for name in sorted(broken))))

results = []
for row in selected:
    if row['kind'] == 'edit':
        continue
    names_required = row['tests'] + row.get('also_api', [])
    missing = [name for name in names_required if baseline.get(name, ['NOT RUN'])[0] != 'PASS']
    if missing:
        result = dict(id=row['id'], kind=row['kind'], status='BASELINE_FAILED', tests={name: baseline.get(name, ['NOT RUN', 0]) for name in names_required},
                      expected=row['message'], wanted='', seconds=0, logs=[], failures=[broken.get(name, ['no result']) for name in missing])
    elif row['package'] == 'store':
        result = one(row)
    else:
        result = None
    if result:
        results.append(result)
        report(result)
pool = [row for row in selected if row['kind'] != 'edit' and row['package'] == 'api' and row['id'] not in {result['id'] for result in results}]
with concurrent.futures.ThreadPoolExecutor(max_workers=3) as workers:
    futures = {workers.submit(one, row): row for row in pool}
    for future in concurrent.futures.as_completed(futures):
        result = future.result()
        results.append(result)
        report(result)
for row in [r for r in selected if r['kind'] == 'edit']:
    missing = [name for name in row['tests'] if baseline.get(name, ['NOT RUN'])[0] != 'PASS'] if row['id'] != 'c6-architecture' else []
    if missing:
        result = dict(id=row['id'], kind=row['kind'], status='BASELINE_FAILED', tests={name: baseline.get(name, ['NOT RUN', 0]) for name in row['tests']},
                      expected=row['message'], wanted='', seconds=0, logs=[], failures=[broken.get(name, ['no result']) for name in missing])
    else:
        result = run_edit(row)
    results.append(result)
    report(result)
order = {row['id']: i for i, row in enumerate(selected)}
results.sort(key=lambda result: order[result['id']])
(out / 'results.json').write_text(json.dumps(dict(skipped=skipped, baseline=baseline, results=results), indent=2) + '\n')
put(out / 'results.json', 'results.json')
say('REHEARSAL summary ' + ', '.join('%s=%d' % (status, sum(r['status'] == status for r in results)) for status in
                                    ('CAUGHT', 'PARTLY_CAUGHT', 'NOT_CAUGHT', 'BROKE_OFF', 'NOT_APPLIED', 'BASELINE_FAILED')))
for result in results:
    print('DETAIL\t%s\t%s\t%s\twant=%s' % (result['id'], result['status'], result['wanted'], result['expected']), flush=True)
    for block in result['failures']:
        for line in block[:14 if result['status'] == 'CAUGHT' else 40]:
            print('DETAIL\t%s\t%s' % (result['id'], line[:900]), flush=True)
sys.exit(any(result['status'] != 'CAUGHT' for result in results))
