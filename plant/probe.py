"""probe.py <workers> <runs> <guard ms>: repeats (5, new claim) in <workers> copies at once, with the tree's library and with plant/native-before, and prints what is pending when a wait gives up."""
import concurrent.futures, os, pathlib, re, shutil, subprocess, sys

ROOT, WORK = pathlib.Path(os.environ['PLANT_ROOT']), pathlib.Path(os.environ['PLANT_WORK'])
workers, runs, guard = int(sys.argv[1]), int(sys.argv[2]), sys.argv[3]
OLD = '''          await taken(session, "what the session was sent");
          await requestsAnswered(clock, periods);
        };
        clock.advance(dueMs);'''
NEW = '''          await taken(session, "what the session was sent");
          try {
            await requestsAnswered(clock, periods);
          } catch (error) {
            const show = (v: unknown) => JSON.stringify(v, (_k, x) => (typeof x === "bigint" ? String(x) : x));
            console.log("DBG", owed, "now", clock.now(), "pending", show(clock.pending()));
            console.log("DBG role reads", show(run.reads.requests), "pages", show(run.reads.pages.map((x) => x.answer)));
            for (const verb of ["tail", "catchup", "register", "inherited"]) console.log("DBG", verb, show(service.requestsOf(verb, user).map((x) => [x.body, x.answer])));
            console.log("DBG counters", show(session.counters()));
            console.log("DBG receipts", show(standIn.receipts));
            throw error;
          }
        };
        console.log("DBG before advance", owed, clock.now(), JSON.stringify(clock.pending()));
        clock.advance(dueMs);'''


def copy(name, before):
    c = WORK / name
    (c / 'packages').mkdir(parents=True)
    for n in ('package.json', 'bun.lock'): shutil.copy2(ROOT / n, c / n)
    (c / 'node_modules').symlink_to(ROOT / 'node_modules')
    shutil.copytree(ROOT / 'bazel/bun', c / 'bazel/bun', symlinks=True)
    for p in ('contracts', 'envoy-client', 'test-fixtures', 'pi-shared', 'cipher-client', 'envoy/listenerwire'):
        shutil.copytree(ROOT / 'packages' / p, c / 'packages' / p, symlinks=True)
    if before:
        for f in (ROOT / 'plant/native-before').glob('*.ts'): shutil.copy2(f, c / 'packages/envoy-client/src/native' / f.name)
    t = c / 'packages/envoy-client/src/__tests__/native-roles-retention.test.ts'
    s = t.read_text()
    assert s.count(OLD) == 1
    t.write_text(s.replace(OLD, NEW))
    return c / 'packages/envoy-client'


def work(job):
    index, before = job
    label = 'before' if before else 'today'
    cwd = copy(f'probe-{label}-{index}', before)
    env = {**os.environ, 'TMPDIR': str(WORK / f'tmp-{label}-{index}'), 'LEGION_TEST_NATIVE_ROWS': 'service'}
    os.makedirs(env['TMPDIR'])
    bad = 0
    for i in range(runs):
        r = subprocess.run(['bun', 'test', '--timeout', guard, '--preload', '@legion/test-fixtures/row-deadline', './src/__tests__/native-roles-retention.test.ts', '-t', r'\(5, new claim\)'], cwd=cwd, env=env, capture_output=True, text=True, errors='replace')
        if r.returncode:
            bad += 1
            lines = [l for l in (r.stdout + r.stderr).split('\n') if re.match(r'^(DBG|\(fail\)|\w*[eE]rror:)', l)]
            print(f'FAILED {label} {index}.{i}\n' + '\n'.join('  ' + l[:3500] for l in lines), flush=True)
    return label, bad


tally = {'today': 0, 'before': 0}
with concurrent.futures.ThreadPoolExecutor(workers) as pool:
    for label, bad in pool.map(work, [(i, before) for i in range(workers // 2) for before in (False, True)]):
        tally[label] += bad
print(f'PROBE failures {tally}, each of {workers // 2 * runs} runs of the four rows', flush=True)
