"""plant.py <workers> <group>...: plants each fault of <group>.py, one at a time, in a worker's own copy of the packages."""
import json, multiprocessing, os, pathlib, re, runpy, shutil, subprocess, sys, time

HERE = pathlib.Path(__file__).resolve().parent
ROOT = pathlib.Path(os.environ['PLANT_ROOT'])
WORK = pathlib.Path(os.environ['PLANT_WORK'])
GUARD = os.environ.get('GUARD', '20000')
PACKAGES = ('contracts', 'envoy-client', 'test-fixtures', 'pi-shared', 'cipher-client', 'envoy/listenerwire')


def copy_of(worker):
    copy = WORK / f'copy-{worker}'
    if not copy.exists():
        copy.mkdir(parents=True)
        for name in ('package.json', 'bunfig.toml', 'bun.lock'):
            if (ROOT / name).exists():
                shutil.copy2(ROOT / name, copy / name)
        (copy / 'node_modules').symlink_to(ROOT / 'node_modules')
        shutil.copytree(ROOT / 'bazel' / 'bun', copy / 'bazel' / 'bun', symlinks=True)
        for package in PACKAGES:
            if (ROOT / 'packages' / package).exists():
                shutil.copytree(ROOT / 'packages' / package, copy / 'packages' / package, symlinks=True)
    return copy / 'packages' / 'envoy-client'


def run(client, test, rows):
    name = test.removeprefix('../')
    file = f'./src/__tests__/{name}.test.ts' if test.startswith('../') else f'./src/__tests__/native-{test}.test.ts'
    env = {k: v for k, v in os.environ.items() if k != 'LEGION_TEST_NATIVE_ROWS'}
    env['TMPDIR'] = str(client.parent.parent / 'tmp')
    pathlib.Path(env['TMPDIR']).mkdir(exist_ok=True)
    command = ['bun', 'test', '--timeout', '45000' if 'retirement unavailable' in rows else GUARD, '--preload', '@legion/test-fixtures/row-deadline', file, '-t', rows]
    try:
        done = subprocess.run(command, cwd=client, env=env, capture_output=True, text=True, errors='replace', timeout=300)
        log = done.stdout + done.stderr
    except subprocess.TimeoutExpired as error:
        log = (error.stdout or b'').decode('utf8', 'replace') + (error.stderr or b'').decode('utf8', 'replace') + '\nRUN TIMEOUT\n'
    count = lambda word: int((re.findall(rf'^ *(\d+) {word}$', log, re.M) or ['0'])[-1])
    failed = re.findall(r'^\(fail\) (.*?)(?: \[[\d.]+m?s\])?$', log, re.M)
    errors = [line for line in log.split('\n') if re.match(r'^\w*[eE]rror:', line)]
    return dict(passed=count('pass'), failed=count('fail'), tests=failed, errors=errors[:3], log=log)


def clean(job):
    test, rows = job
    client = copy_of(multiprocessing.current_process()._identity[0])
    result = run(client, test, rows)
    if result['failed'] or not result['passed']:
        result = run(client, test, rows)
    return job, result


def plant(job):
    group, index, fault = job
    client = copy_of(multiprocessing.current_process()._identity[0])
    originals, started = {}, time.time()
    try:
        for path, old, new in fault['edits']:
            file = (client / 'src/native' / path).resolve()
            text = file.read_text()
            originals.setdefault(file, text)
            if text.count(old) != 1 or old == new:
                return group, index, fault, dict(verdict='NOEDIT', detail=f'{path}: {text.count(old)} matches of {old[:80]!r}')
            file.write_text(text.replace(old, new))
        result = run(client, fault['test'], fault['rows'])
    finally:
        for file, text in originals.items():
            file.write_text(text)
    verdict = 'CAUGHT' if result['failed'] else ('ALIVE' if result['passed'] else 'NORUN')
    return group, index, fault, dict(verdict=verdict, passed=result['passed'], failed=result['failed'], tests=result['tests'], errors=result['errors'], seconds=round(time.time() - started), log=result['log'][-3000:])


def main():
    workers, groups = int(sys.argv[1]), sys.argv[2:]
    jobs = [(g, i, f) for g in groups for i, f in enumerate(runpy.run_path(str(HERE / f'{g}.py'))['FAULTS'])]
    with multiprocessing.Pool(workers) as pool:
        baseline = {}
        for key, result in pool.imap_unordered(clean, sorted({(f['test'], f['rows']) for _, _, f in jobs})):
            baseline[key] = result
            if result['failed'] or not result['passed']:
                print(f"BASELINE {key[0]} | {key[1]} | {result['passed']} pass {result['failed']} fail | {result['tests'][:1]} {result['errors'][:1]} {result['log'][-300:] if not result['passed'] and not result['failed'] else ''}", flush=True)
        good = [job for job in jobs if baseline[(job[2]['test'], job[2]['rows'])]['passed'] and not baseline[(job[2]['test'], job[2]['rows'])]['failed']]
        print(f'BASELINES {len(baseline)} JOBS {len(jobs)} RUNNABLE {len(good)}', flush=True)
        tally = {}
        for group, index, fault, result in pool.imap_unordered(plant, good):
            tally.setdefault(group, {}).setdefault(result['verdict'], 0)
            tally[group][result['verdict']] += 1
            tests = '; '.join(t[-140:] for t in result.get('tests', [])[:1])
            print(f"RESULT {result['verdict']:6} {group}:{index} | {fault['check']} | {fault.get('case', '')} | {fault['named'][:150]} | {result.get('failed', '')}/{result.get('failed', 0) + result.get('passed', 0)} {result.get('detail', '')}{tests} | {' '.join(result.get('errors', [])[:1])[:120]} | {result.get('seconds', '')}s", flush=True)
            if result['verdict'] != 'CAUGHT':
                print('  EDIT ' + json.dumps(fault['edits'])[:700], flush=True)
        for group, counts in tally.items():
            print('TALLY', group, counts, flush=True)


if __name__ == '__main__':
    main()
