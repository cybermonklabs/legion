#!/usr/bin/env python3
"""Runs INFRA-7302's named tests and their negative controls, on a build machine, at the parent of the checked-out commit.

  named_tests.py pristine|controls|both|builds CHECK... [--only LETTER_OR_PATCH,...]

The checked-out commit is the measurement commit: the head under test plus these files. Its parent is the head, which this
program checks out by itself as a second tree, so nothing of the measurement is in the tree that the tests build from.

pristine: `bazel test --config=ci` with the checks' tests named in -test.run, on every shard target of each package's test
binary and on each part target that lists one of them, then the analyzers where the check names them. A test holds when its
own `=== RUN` and `--- PASS` lines stand once in one log of the shard targets, and once in each of its part targets.
controls: the same tests by `go test` at the head, which must pass; then, on a copy of the head for each control, a local
commit of the control's patch, a build and the control's test, which must fail with the assertion that controls.tsv names.
builds: each control's patch applies to the head and builds there; no test runs, so it is no evidence of a control.
Nothing is pushed. Everything lands in /work/out/named-tests; summary.md is the record. Exit 0 when every row holds."""
import collections, concurrent.futures, json, os, pathlib, re, shutil, subprocess, sys, threading, time, urllib.parse, warnings

warnings.simplefilter('ignore', FutureWarning)  # the harness's expressions are POSIX, with [[] for a bracket

HERE = pathlib.Path(__file__).resolve().parent
ROOT = pathlib.Path(subprocess.check_output(['git', 'rev-parse', '--show-toplevel'], cwd=HERE, text=True).strip())
OUT, WORK = pathlib.Path('/work/out/named-tests'), pathlib.Path('/work/tmp/named-tests')
PACKAGES = {'api': ('internal/dispatch/api', 'api_test'), 'store': ('internal/dispatch/store', 'store_test'),
            'pgmigrate': ('internal/pgmigrate', 'pgmigrate_test'), 'access': ('internal/dispatch/access', 'access_test')}
# The api package's part targets, by the test_membership group whose tests each runs.
PARTS = {'long_queue': ['api_long_queue_test'], 'source_guards': ['api_source_guards_test'], 'bm25_ranker': ['api_bm25_ranker_test'],
         'either_ranker': ['api_bm25_ranker_test', 'api_builtin_ranker_test']}
# The groups that BUILD.bazel leaves out of the shard targets: their tests run on their part target alone.
PART_ONLY = {'long_queue'}
ANALYZERS = {'cb-keyword-upkeep': ['//packages/envoy:code_rules_vet', '//packages/envoy/internal/lint/searchlabel:searchlabel_test']}
CPUS = int(os.environ.get('GOMAXPROCS') or os.cpu_count())
WORKERS = int(os.environ.get('CONTROL_WORKERS') or max(1, CPUS // 4))
said = threading.Lock()


def say(*words):
    with said:
        print(time.strftime('%H:%M:%S', time.gmtime()), *words, flush=True)


def run(argv, log, cwd, env=None):
    log.parent.mkdir(parents=True, exist_ok=True)
    began = time.monotonic()
    with log.open('wb') as f:
        process = subprocess.Popen([str(a) for a in argv], cwd=cwd, stdout=f, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL, env={**os.environ, **(env or {})})
        while True:
            try:
                return process.wait(timeout=180), round(time.monotonic() - began)
            except subprocess.TimeoutExpired:
                lines = plain(log).rstrip().splitlines()
                say(f'{log.relative_to(OUT)} still runs after {round(time.monotonic() - began)} s: {lines[-1].strip()[:200] if lines else "no line yet"}')


def git(*argv, cwd=ROOT):
    return subprocess.run(['git', *argv], cwd=cwd, check=True, capture_output=True, text=True).stdout.strip()


def table(name, columns, checks):
    rows = []
    for line in (HERE / name).read_text().splitlines():
        if line and not line.startswith('#'):
            fields = line.split('\t')
            assert len(fields) == columns, f'{name}: want {columns} columns: {line}'
            if fields[0] in checks:
                rows.append(fields)
    return rows


def plain(path):
    return path.read_text(errors='replace').replace('\x16', '').replace('\r', '') if path.is_file() else ''


def results(text):
    """Each test's own lines: {name: {'run': n, 'end': [(PASS|FAIL|SKIP, line)], 'said': [line]}}."""
    found = collections.defaultdict(lambda: {'run': 0, 'end': [], 'said': []})
    current = None
    for line in text.splitlines():
        if m := re.match(r'=== (RUN|CONT|NAME|PAUSE)\s+(\S+)', line):
            current = m[2]
            found[current]['run'] += m[1] == 'RUN'
        elif m := re.match(r'\s*--- (PASS|FAIL|SKIP): (\S+) \(', line):
            found[m[2]]['end'].append((m[1], line.strip()))
        elif current:
            found[current]['said'].append(line)
    return found


def pattern(tests):
    return '^(' + '|'.join(tests) + ')$'


class Bazel:
    def __init__(self, tree, head):
        self.tree, self.head = tree, head
        tools = WORK / 'bin'
        tools.mkdir(parents=True, exist_ok=True)
        script = ('set -e; export CI_TOOLS_MANIFEST=$PWD/.github/ci-tools.yaml; source .github/scripts/ci-tools.sh; v=$(ci_tools_field bazel version); d=$(ci_tools_digest bazel); '
                  '[[ $(tr -d "[:space:]" <.bazelversion) == "$v" ]]; ci_tools_fetch bazel "$1/bazel"; chmod 755 "$1/bazel"; "$1/bazel" --version')
        code, _ = run(['bash', '-c', script, '_', tools], OUT / 'bazel-install.log', tree)
        assert code == 0, plain(OUT / 'bazel-install.log')[-2000:]
        self.bazel = tools / 'bazel'

    def __call__(self, *argv, log):
        return run([self.bazel, f'--output_user_root={WORK}/bazel-root', *argv], log, self.tree)

    def targets(self, package):
        where, binary = PACKAGES[package]
        log = OUT / 'queries' / f'{package}.txt'
        code, _ = self('query', '--noshow_progress', f"attr(name, '^{binary}(_shard_[0-9]+)?$', //packages/envoy/{where}:all)", log=log)
        labels = [line for line in plain(log).splitlines() if line.startswith('//')]
        assert code == 0 and labels, plain(log)[-2000:]
        return sorted(labels, key=lambda label: (len(label), label))

    def test(self, name, labels, tests):
        """One bazel test. Answers {target: log text} and {target: status}."""
        out = OUT / 'bazel' / name
        out.mkdir(parents=True, exist_ok=True)
        memory = int(pathlib.Path('/sys/fs/cgroup/memory.max').read_text()) // 2**20 * 3 // 4 if pathlib.Path('/sys/fs/cgroup/memory.max').exists() and pathlib.Path('/sys/fs/cgroup/memory.max').read_text().strip().isdigit() else 36864
        argv = ['test', '--config=ci', '--nocache_test_results', '--keep_going', f'--build_metadata=COMMIT_SHA={self.head}', '--nozip_undeclared_test_outputs',
                f'--jobs={CPUS}', f'--local_resources=cpu={CPUS}', f'--local_resources=memory={memory}', f'--build_event_json_file={out}/bep.json',
                '--nobuild_event_json_file_path_conversion', *([f'--test_arg=-test.run={pattern(tests)}'] if tests else []), *labels]
        (out / 'command.txt').write_text(' '.join(['bazel', *argv]) + '\n')
        code, seconds = self(*argv, log=out / 'bazel.log')
        logs, status = {}, {}
        for line in (out / 'bep.json').read_text().splitlines() if (out / 'bep.json').exists() else []:
            event = json.loads(line)
            if summary := event.get('id', {}).get('testSummary'):
                status[summary['label'].split(':')[1]] = event.get('testSummary', {}).get('overallStatus', 'MISSING')
            for item in event.get('testResult', {}).get('testActionOutput', []):
                if item.get('name') == 'test.log':
                    target = event['id']['testResult']['label'].split(':')[1]
                    source = pathlib.Path(urllib.parse.unquote(urllib.parse.urlparse(item['uri']).path))
                    (out / target).mkdir(exist_ok=True)
                    shutil.copy2(source, out / target / 'test.log')
                    logs[target] = plain(out / target / 'test.log')
        say(f'bazel test {name}: exit {code} after {seconds} s; {len(labels)} targets, {len(logs)} logs; {dict(collections.Counter(status.values()))}')
        if not logs:
            say(plain(out / 'bazel.log')[-3000:])
        return logs, status


def membership(tree, test):
    where = tree / 'packages/envoy/internal/dispatch/api'
    if (where / 'no_database_tests' / test).exists():
        return ['no_database']
    return sorted(p.parent.name for p in where.glob(f'test_membership/*/{test}'))


def pristine(tree, head, names, checks, report):
    bazel = Bazel(tree, head)
    code, seconds = run(['bash', '-c', '/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts'], OUT / 'bun.log', tree)
    say(f'bun install: exit {code} after {seconds} s')
    held = True
    report.append('\n## The tests at the head, by Bazel\n')
    for package in PACKAGES:
        tests = list(dict.fromkeys(row[2] for row in names if row[1] == package))
        if not tests:
            continue
        groups = {test: membership(tree, test) if package == 'api' else [] for test in tests}
        unknown = {test: g for test, g in groups.items() if set(g) - set(PARTS)}
        assert not unknown, f'part targets that this program does not know: {unknown}'
        labels = bazel.targets(package)
        logs, status = bazel.test(package, labels, [t for t in tests if not set(groups[t]) & PART_ONLY])
        parts = collections.defaultdict(list)
        for test, g in groups.items():
            for part in dict.fromkeys(p for group in g for p in PARTS[group]):
                parts[part].append(test)
        part_logs = {}
        for part, listed in parts.items():
            got, part_status = bazel.test(part, [f'//packages/envoy/{PACKAGES[package][0]}:{part}'], listed)
            part_logs.update(got)
            status.update(part_status)
        parsed = {target: results(text) for target, text in {**logs, **part_logs}.items()}
        report.append(f'\n### {package}: {len(labels)} shard targets of {labels[0]}\n\n`{plain(OUT / "bazel" / package / "command.txt").split(" //")[0]} ...`\n')
        report.append('| Check | Part | Test | Target | Its own RUN | Its own result | Skipped cases | Holds |\n| --- | --- | --- | --- | --- | --- | --- | --- |')
        for check, _, test, part in (row for row in names if row[1] == package):
            wanted = [] if set(groups[test]) & PART_ONLY else [t for t in logs if test in parsed[t] and (parsed[t][test]['run'] or parsed[t][test]['end'])]
            ok = bool(set(groups[test]) & PART_ONLY) or len(wanted) == 1
            for target in [*wanted, *[p for g in groups[test] for p in PARTS[g]]] or ['none']:
                own = parsed.get(target, {}).get(test, {'run': 0, 'end': []})
                skips = sum(1 for name, r in parsed.get(target, {}).items() if name.split('/')[0] == test and any(e[0] == 'SKIP' for e in r['end']))
                holds = ok and own['run'] == 1 and [e[0] for e in own['end']] == ['PASS'] and skips == 0
                held &= holds
                report.append(f'| {check} | {part} | `{test}` | `{target}` ({status.get(target, "no status")}) | {own["run"]} | `{"; ".join(e[1] for e in own["end"]) or "none"}` | {skips} | {"yes" if holds else "NO"} |')
        for target, state in sorted(status.items()):
            named = [t for t in tests if t in parsed.get(target, {}) and parsed[target][t]['run']]
            if state != 'PASSED' and (named or 'holds no test of' not in logs.get(target, part_logs.get(target, ''))):
                held = False
                text = logs.get(target, part_logs.get(target, ''))
                first = [line.strip()[:300] for line in text.splitlines() if re.search(r'--- FAIL|_test\.go:\d+: |panic:|case cap|database_skips', line) and 'cloned from' not in line][:6]
                report.append(f'\n**{target} is {state}** with {len(named)} of the named tests: ' + ' / '.join(first))
        empty = [t for t, s in status.items() if s != 'PASSED' and 'holds no test of' in logs.get(t, '')]
        report.append(f'\n{len(empty)} shard targets hold none of the named tests, and their skips check fails them for that alone.')
    for check in checks:
        labels = ANALYZERS.get(check)
        if not labels:
            continue
        logs, status = bazel.test(f'analyzers-{check}', labels, [])
        report.append(f'\n### {check}: the analyzers\n\n| Target | Status |\n| --- | --- |')
        for label in labels:
            state = status.get(label.split(':')[1], 'no status')
            held &= state == 'PASSED'
            report.append(f'| `{label}` | {state} |')
    bazel('shutdown', log=OUT / 'bazel-shutdown.log')
    return held


def go_binary(tree, package, out, log):
    return run(['go', 'test', '-c', '-vet=off', '-o', out, f'./{PACKAGES[package][0]}'], log, tree / 'packages/envoy', {'GOFLAGS': f'-p={max(2, CPUS // WORKERS)}', 'GOMAXPROCS': str(max(2, CPUS // WORKERS))})


def go_test(tree, package, binary, tests, log, timeout='20m'):
    return run([binary, f'-test.run={pattern(tests)}', '-test.v', '-test.count=1', f'-test.timeout={timeout}'], log, tree / 'packages/envoy' / PACKAGES[package][0])


def controls(head, names, rows, report, builds=False):
    trees = [WORK / f'tree-{n}' for n in range(WORKERS)]
    for tree in trees:
        git('worktree', 'add', '-q', '--detach', str(tree), head)
    report.append('\n## The controls\n\nEach control is a local commit on the head, never pushed; the same tests pass in the same way at the head first.\n')
    held, free, base = True, collections.deque(trees), {}
    # The head first: every package's binary, then the tests that the controls name.
    for package in dict.fromkeys(row[3] for row in rows):
        tests = list(dict.fromkeys(row[4] for row in rows if row[3] == package))
        code, seconds = go_binary(trees[0], package, WORK / f'head-{package}.test', OUT / 'go' / f'head-{package}-build.log')
        say(f'go test -c {package} at the head: exit {code} after {seconds} s')
        assert code == 0, plain(OUT / 'go' / f'head-{package}-build.log')[-3000:]
        if builds:
            continue
        log = OUT / 'go' / f'head-{package}.log'
        code, seconds = go_test(trees[0], package, WORK / f'head-{package}.test', tests, log, '40m')
        base[package] = results(plain(log))
        say(f'go test {package} at the head: exit {code} after {seconds} s, {len(tests)} tests')
        for test in tests:
            own = base[package].get(test, {'run': 0, 'end': []})
            passed = own['run'] == 1 and [e[0] for e in own['end']] == ['PASS']
            held &= passed
            report.append(f'- at the head, `{test}`: `{"; ".join(e[1] for e in own["end"]) or "no result"}`' + ('' if passed else ' **does not hold**'))
    witnesses = [line.split('\t') for line in (HERE / 'rows.tsv').read_text().splitlines() if line]
    by_patch = collections.OrderedDict()
    for row in rows:
        by_patch.setdefault((row[2], row[3]), []).append(row)

    def control(key):
        patch, package = key
        mine, stem = by_patch[key], patch.replace('/', '-').removesuffix('.patch') + '-' + package
        out, tree = OUT / 'controls' / stem, free.popleft()
        out.mkdir(parents=True, exist_ok=True)
        answers = []
        try:
            git('reset', '-q', '--hard', head, cwd=tree)
            shutil.copy2(HERE / 'patches' / patch, out / 'mutation.patch')
            applied = subprocess.run(['git', 'apply', '--index', str(out / 'mutation.patch')], cwd=tree, capture_output=True, text=True)
            if applied.returncode:
                return [(row, '', '', 'NO: its patch does not apply: ' + applied.stderr.strip()[:300], []) for row in mine]
            git('-c', 'user.name=Measurement control', '-c', 'user.email=measurement-control@example.invalid', 'commit', '-q', '--no-verify', '-m', f'Measurement control: {patch}', cwd=tree)
            commit = git('rev-parse', 'HEAD', cwd=tree)
            (out / 'mutation.commit').write_text(commit + '\n')
            code, seconds = go_binary(tree, package, out / 'mutated.test', out / 'build.log')
            if code:
                return [(row, commit, '', 'NO: it does not build: ' + plain(out / 'build.log')[:300], []) for row in mine]
            if builds:
                return [(row, commit, 'not run', 'yes', []) for row in mine]
            code, ran = go_test(tree, package, out / 'mutated.test', list(dict.fromkeys(row[4] for row in mine)), out / 'test.log')
            text = plain(out / 'test.log')
            parsed = results(text)
            for row in mine:
                test, wanted = row[4], re.compile(row[5])
                own = parsed.get(test, {'end': []})
                failed = [e[1] for e in own['end'] if e[0] == 'FAIL']
                # A panic at the server's start is printed with no test's frame, so a control of the start reads the whole log.
                lines = text.splitlines() if 'panic' in row[5] else [l for name, r in parsed.items() if name.split('/')[0] == test for l in r['said']]
                shown = [line.strip()[:420] for line in lines if wanted.search(line)]
                verdict = 'yes' if code and failed and shown else 'NO'
                if code and failed and not shown:
                    verdict = 'NO: it fails, and not on the assertion named; first: ' + ' / '.join(l.strip()[:300] for l in lines if re.search(r'_test\.go:\d+: ', l) and 'cloned from' not in l)[:900]
                elif not code:
                    verdict = 'NO: the test passes under it'
                for _, selector, count, expression in (w for w in witnesses if w[0] == patch and w[1].split('/')[0] == test):
                    named = [n for n, r in base[package].items() if re.fullmatch(selector.rstrip('$'), n) and [e[0] for e in r['end']] == ['PASS']]
                    caught = [n for n in named if any(e[0] == 'FAIL' for e in parsed.get(n, {'end': []})['end']) and any(re.search(expression, l) for l in parsed[n]['said'])]
                    if len(named) != int(count) or caught != named:
                        verdict = f'NO: of the {count} cases {selector}, {len(named)} pass at the head and {len(caught)} fail under it as named'
                answers.append((row, commit, failed[0] if failed else 'no FAIL line', verdict, shown[:3]))
            say(f'control {patch}: build {seconds} s, test {ran} s, exit {code}: ' + '; '.join(a[3][:160] for a in answers))
            return answers
        except Exception as error:
            return [(row, '', '', f'NO: {type(error).__name__}: {error}', []) for row in mine]
        finally:
            (out / 'mutated.test').unlink(missing_ok=True)
            free.append(tree)

    report.append('\n| Check | Control | Patch | Local commit | Test | Its own result | Fails as named |\n| --- | --- | --- | --- | --- | --- | --- |')
    said_lines = []
    with concurrent.futures.ThreadPoolExecutor(WORKERS) as pool:
        for answers in pool.map(control, by_patch):
            for row, commit, line, verdict, shown in answers:
                held &= verdict == 'yes'
                report.append(f'| {row[0]} | {row[1]} | `{row[2]}` | `{commit[:12]}` | `{row[4]}` | `{line}` | {verdict} |')
                said_lines += [f'\n{row[0]} ({row[1]}), `{row[4]}`:', *[f'\n    {s}' for s in shown]] if shown else []
    if not builds:
        report += ['\n### The failing assertions', *said_lines]
    return held


def main():
    argv = sys.argv[1:]
    only = argv.pop(argv.index('--only') + 1).split(',') if '--only' in argv else []
    argv = [a for a in argv if a != '--only']
    mode, checks = argv[0], argv[1:]
    assert mode in ('pristine', 'controls', 'both', 'builds') and checks, __doc__
    OUT.mkdir(parents=True, exist_ok=True)
    WORK.mkdir(parents=True, exist_ok=True)
    measure = git('rev-parse', 'HEAD')
    head = re.search(r'^parent ([0-9a-f]{40})$', git('cat-file', 'commit', 'HEAD'), re.M)[1]
    if subprocess.run(['git', 'cat-file', '-e', f'{head}^{{commit}}'], cwd=ROOT, capture_output=True).returncode:
        git('fetch', '-q', '--no-tags', '--depth=1', 'origin', head)
    names = table('tests.tsv', 4, checks)
    rows = [row for row in table('controls.tsv', 6, checks) if not only or row[1] in only or row[2] in only]
    named = {(row[1], row[2]) for row in names}
    missing = [row for row in rows if (row[3], row[4]) not in named]
    assert names and not missing and {row[0] for row in names} == set(checks), f'controls of tests that no check names: {missing}; checks {checks}'
    tree = WORK / 'head'
    git('worktree', 'add', '-q', '--detach', str(tree), head)
    report = [f'# INFRA-7302: {", ".join(checks)}\n\nMeasurement commit `{measure}`; its parent is the head under test, `{head}`.']
    for package, (where, _) in PACKAGES.items():
        for test in dict.fromkeys(row[2] for row in names if row[1] == package):
            found = [f for f in (tree / 'packages/envoy' / where).glob('*_test.go') if f'\nfunc {test}(t *testing.T)' in f.read_text()]
            assert len(found) == 1, f'{test}: declared in {len(found)} files of {where} at {head}'
    held = True
    began = time.monotonic()
    try:
        if mode in ('pristine', 'both'):
            held &= pristine(tree, head, names, checks, report)
        if mode != 'pristine' and rows:
            held &= controls(head, names, rows, report, mode == 'builds')
    except AssertionError as error:
        held = False
        report.append(f'\n**Stopped:** {error}')
    clean = git('status', '--porcelain', '--untracked-files=no', cwd=tree) == '' and git('rev-parse', 'HEAD', cwd=tree) == head
    report.append(f'\nThe head\'s tree is unchanged after the run: {clean}. Time: {round(time.monotonic() - began)} s.\n\n**Verdict: {"every row holds" if held and clean else "NOT every row holds"}.**')
    (OUT / 'summary.md').write_text('\n'.join(report) + '\n')
    print('SUMMARY-BEGIN\n' + '\n'.join(report) + '\nSUMMARY-END', flush=True)
    sys.exit(0 if held and clean else 1)


if __name__ == '__main__':
    main()
