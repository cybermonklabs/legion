#!/usr/bin/env python3
"""cb-architecture-notes, in a Job over the head at RT_SECOND_ROOT: its two commands at the head, then its readings of the change.

    commands.py BASE: the head's merge base with main

(1) bazel test --config=ci of subject_order_test and go_vet_linux, and (2) go run ./cmd/architecture-check over the notes, both in a
worktree of the head. Then two controls, each a local commit on the head: (a) an import that the subject order refuses, which
subject_order_test must fail on and name, and (b) the same import under //nolint:depguard, which that test passes. The readings
(readings.py) follow, with their own controls (b) to (f), so (b) holds where the test passes and the readings name its line.
Exit: 0 where both commands pass, the readings name nothing and each control holds, else 1.
"""
import os
import pathlib
import re
import subprocess
import sys

HERE = pathlib.Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / 'checkruns'))
import named_tests as jobs  # noqa: E402

jobs.OUT, jobs.WORK = pathlib.Path('/work/out/architecture'), pathlib.Path('/work/tmp/architecture')
ORDER_TEST, VET = '//packages/envoy/checks/subject-order:subject_order_test', '//packages/envoy:go_vet_linux'
PLANTED = 'packages/envoy/internal/dispatch/asks/infra7302_control.go'
IMPORT = 'package asks\n\nimport _ "github.com/sjawhar/envoy/internal/dispatch/delivery"'
REFUSED = r"internal/dispatch/asks/infra7302_control\.go:\d+:\d+: import '[^']*/internal/dispatch/delivery' is not allowed"


def main(base):
    for directory in (jobs.OUT, jobs.WORK):
        directory.mkdir(parents=True, exist_ok=True)
    repository = os.environ['RT_SECOND_ROOT']
    head = jobs.git('rev-parse', 'HEAD', cwd=repository)
    if subprocess.run(['git', 'cat-file', '-e', f'{base}^{{commit}}'], cwd=repository, capture_output=True).returncode:
        jobs.git('fetch', '-q', '--no-tags', '--depth=1', 'origin', base, cwd=repository)
    tree = jobs.WORK / 'head'
    jobs.git('worktree', 'add', '-q', '--detach', str(tree), head, cwd=repository)
    held = True

    def verdict(what, holds, *lines):
        nonlocal held
        held &= holds
        jobs.say(f'{what}: {"holds" if holds else "DOES NOT HOLD"}')
        for line in lines:
            print('    ' + line[:600], flush=True)

    bazel = jobs.Bazel(tree, head)
    code, seconds = jobs.run(['bash', '-c', '/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts'], jobs.OUT / 'bun.log', tree)
    jobs.say(f'bun install: exit {code} after {seconds} s')

    def bazel_test(name, *labels):
        logs, status = bazel.test(name, list(labels), [])
        return [(label, status.get(label.split(':')[1], 'no status'), logs.get(label.split(':')[1], '')) for label in labels]

    for label, status, log in bazel_test('commands', ORDER_TEST, VET):
        skipped = re.findall(r'(?i)^.*--- SKIP.*$', log, re.M)
        verdict(f'(1) {label} at {head[:10]} is {status}', status == 'PASSED' and not skipped, *(log.strip().splitlines()[-8:] if status != 'PASSED' else skipped))

    argv = ['go', 'run', './cmd/architecture-check', '../../.dispatch/architecture']
    code, seconds = jobs.run(argv, jobs.OUT / 'architecture-check.log', tree / 'packages/envoy')
    said = [line for line in jobs.plain(jobs.OUT / 'architecture-check.log').splitlines() if 'downloading' not in line]
    verdict(f'(2) cd packages/envoy && {" ".join(argv)}: exit {code} after {seconds} s', code == 0, *said[-8:])

    for letter, mute in (('a', ''), ('b', ' //nolint:depguard')):
        (tree / PLANTED).write_text(IMPORT + mute + '\n')
        jobs.git('add', '--', PLANTED, cwd=tree)
        jobs.git('-c', 'user.name=control', '-c', 'user.email=control@example.invalid', 'commit', '-q', '--no-verify', '-m', f'control ({letter})', cwd=tree)
        _, status, log = bazel_test(f'control-{letter}', ORDER_TEST)[0]
        named = [line.strip() for line in log.splitlines() if re.search(REFUSED, line)]
        wanted = (status == 'FAILED' and bool(named)) if letter == 'a' else (status == 'PASSED' and not named)
        verdict(f'control ({letter}), {jobs.git("rev-parse", "HEAD", cwd=tree)[:12]}, `import{IMPORT.split("import")[1]}{mute}` in asks: subject_order_test is {status}',
                wanted, *(named[:3] or (log.strip().splitlines()[-8:] if not wanted else [])))
        jobs.git('reset', '-q', '--hard', head, cwd=tree)
    bazel('shutdown', log=jobs.OUT / 'bazel-shutdown.log')

    read = subprocess.run([sys.executable, '-B', str(HERE / 'readings.py'), repository, base, head, '--controls'], capture_output=True, text=True)
    (jobs.OUT / 'readings.md').write_text(read.stdout + read.stderr)
    print(read.stdout + read.stderr, flush=True)
    verdict(f'the readings of {head[:10]} since {base[:10]}, with controls (b) to (f): exit {read.returncode}', read.returncode == 0)
    print(f'verdict: {"every part holds" if held else "NOT every part holds"}', flush=True)
    return 0 if held else 1


if __name__ == '__main__':
    if len(sys.argv) != 2 or not re.fullmatch(r'[0-9a-f]{40}', sys.argv[1]):
        print(__doc__, file=sys.stderr)
        sys.exit(64)
    sys.exit(main(sys.argv[1]))
