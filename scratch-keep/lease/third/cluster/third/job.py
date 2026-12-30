"""Build and play everything that report.md rests on. It needs Go and Python, and nothing outside of this folder.

  python3 job.py [--processors 15] [--minutes 95] [--out results]
  python3 job.py --trial            the same with one answer less, and with ten of the small wrong changes

Each share runs on one processor and takes up to 550 MiB. After --minutes everything that still runs is stopped, and the
summary names it. What goes to the standard output is the summary: the counts, each kind of difference with its shortest
order, each share of the small wrong changes with its last line, and each change that was not seen, with its place.
"""
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time

import variants

ROOT = Path(__file__).parent.resolve()
# How each log says that its step came to its end.
ENDS = ('COMPLETE', 'SHARE', 'PASS', 'ok ')


def counts(n):
    """Of each count of sequences: its name, its settings, and how many shares."""
    return [
        ('answers', ['-answers', n, '-restores'], 8),
        ('unsent', ['-answers', n - 1, '-restores', '-unsent'], 4),
        ('at-once', ['-answers', n - 1, '-restores', '-at-once'], 1),
        ('own-claims', ['-answers', n - 1, '-own-claims'], 1),
    ], [
        ('any-call', ['-answers', n, '-any-call'], 8),
        ('all-kinds', ['-answers', n, '-restores', '-all-answers'], 30),
        # What met in the order that four answers found and three did not (L2), with one answer more.
        ('one-more-like-L2', ['-answers', n + 1, '-restores', '-only-restores', '-needs', 'held,held,done,higher'], 60),
        # The same without the two holds and the higher epoch: each one with a restore and a release that is done.
        ('one-more-with-done', ['-answers', n + 1, '-restores', '-only-restores', '-needs', 'done'], 120),
    ]


class Job:
    def __init__(self, options, scratch):
        self.out, self.logs, self.scratch = options.out.resolve(), options.out.resolve() / 'logs', Path(scratch)
        self.until = time.monotonic() + 60 * options.minutes
        self.rows, self.lock, self.failed = [], threading.Lock(), 0
        self.env = dict(os.environ, GOWORK='off', GOFLAGS=f'-p={options.processors} -buildvcs=false', GOPROXY='off', GOTOOLCHAIN='local')
        os.environ.update(self.env)
        shutil.rmtree(self.out, ignore_errors=True)
        self.logs.mkdir(parents=True)

    def run(self, name, *command, wait=None, processors=1):
        if wait:
            wait.wait()
        begun, log = time.monotonic(), self.logs / f'{name}.log'
        left, how = self.until - begun, None
        with log.open('w') as out:
            if left <= 0:
                how = 'NOT BEGUN'
            else:
                try:
                    code = subprocess.run([str(c) for c in command], cwd=ROOT, env=dict(self.env, GOMAXPROCS=str(processors)), stdout=out, stderr=subprocess.STDOUT, timeout=left).returncode
                except subprocess.TimeoutExpired:
                    how = 'STOPPED, no time left'
        text = log.read_text()
        last = (text.rstrip().rpartition('\n')[2] or '(empty)').strip()
        failures = len(re.findall(r'^\s*--- FAIL', text, re.M))
        if how is None and (code or not last.startswith(ENDS)):
            how = f'FAILED, exit {code}'
        with self.lock:
            self.failed += how is not None
            self.rows.append((name, how or 'ended', failures, round(time.monotonic() - begun), last))
            print(f'{name}: {how or "ended"}, {self.rows[-1][3]} s', file=sys.stderr, flush=True)
        return how is None

    def builds(self):
        binary = self.scratch / 'compare'
        for name, command in {
            'build': ['go', 'build', '-o', binary, './compare'],
            'build-tests': ['go', 'test', '-c', '-o', self.scratch / 'tests', './compare'],
        }.items():
            done = subprocess.run([str(c) for c in command], cwd=ROOT, env=self.env, capture_output=True, text=True)
            if done.returncode:
                raise SystemExit(f'{name}: {done.stdout}{done.stderr}')
        return binary, variants.mutants_driver(self.scratch)


def tables(text):
    return text[text.index('Each cell:'):text.index(' kinds of first difference.')].rpartition('\n')[0].rstrip()


def shows_counts(job, binary, name, shares):
    files = sorted(job.scratch.glob(f'{name}.*.json'))
    print(f'\n# {name}\n')
    if not files:
        job.failed += 1
        print('NOT PLAYED: no share came to its end')
        return
    into = job.out / f'{name}.md'
    done = subprocess.run([binary, '-merge', '-out', into, *files], capture_output=True, text=True)
    if done.returncode:
        job.failed += 1
        print('FAILED:', done.stderr)
        return
    text = into.read_text()
    print(f'{done.stdout}\n{tables(text)}')
    head = text.partition('\n# Which kinds met')[0]
    left = [b for b in head.split('\n\n') if re.match(r"(RESTORE, )?(library's judge|tester's judge|lease part)(?! against)[^\n]*:", b)]
    print(f'\n{len(left)} kinds of difference between the third version and the others.')
    for block in left[:60]:
        print('\n' + block)
    if name != 'answers':
        return
    never = re.findall(r'^- NEVER MET.*', text, re.M)
    print(f'\n{len(never)} pairs of kinds never met, though they could.', *never[:40], sep='\n')


def shows_changes(job, names):
    print('\n# Every small wrong change in the lease part\n\n| Share | Its last line |\n| --- | --- |')
    functions, unseen, whole = {}, [], [0, 0, 0]
    rows = {row[0]: row for row in job.rows}
    for name in names:
        text = (job.logs / f'{name}.log').read_text()
        text = text.partition('\n# Not seen\n')[0]
        print(f'| {name} | {rows[name][4]}{"" if rows[name][1] == "ended" else " **" + rows[name][1] + "**"} |')
        for number, function, place, seen, how in re.findall(r'^(\d+)\. (\w+), (.*)\n    (NOT SEEN|Seen with [^:]*): (.*)', text, re.M):
            whole[0] += 1
            whole[1 if seen != 'NOT SEEN' else 2] += 1
            functions.setdefault(function, {}).setdefault(seen, []).append(number)
            if seen == 'NOT SEEN':
                unseen.append((re.sub(r'^in the part.*', 'it changes something that is not compared', how.partition('. RIGHT')[0]), f'{number}. {function}, {place}\n    {how}'))
    print(f'\n**{whole[0]} changes played, {whole[1]} seen, {whole[2]} not seen.**\n')
    stages = sorted({s for f in functions.values() for s in f}, key=lambda s: (s == 'NOT SEEN', s))
    print(f'| Function | {" | ".join(stages)} |\n| --- |{" ---: |" * len(stages)}')
    for function, how in functions.items():
        print(f'| `{function}` | {" | ".join(str(len(how.get(s, []))) for s in stages)} |')
    for why in sorted({why for why, _ in unseen}):
        these = [text for w, text in unseen if w == why]
        print(f'\n## Not seen, {len(these)}: {why}\n')
        print('\n'.join(these))


def main():
    options = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    options.add_argument('--processors', type=int, default=os.cpu_count())
    options.add_argument('--minutes', type=float, default=95)
    options.add_argument('--out', type=Path, default=ROOT / 'results')
    options.add_argument('--trial', action='store_true')
    options = options.parse_args()
    with tempfile.TemporaryDirectory() as scratch:
        job = Job(options, scratch)
        binary, changed = job.builds()
        base, has_base = job.scratch / 'unchanged.json', threading.Event()
        total = int(re.search(r'(\d+) wrong changes', subprocess.run([changed, '-mutants', '-count'], capture_output=True, text=True, check=True).stdout)[1])
        starts, size = range(1, total + 1, 10), 10
        if options.trial:
            starts, size = [total * 3 // 4, total * 4 // 5], 5  # both in lease_judge.go, which decides who has the role
        first, then = counts(3 if options.trial else 4)
        changes = [f'changes-{a:04}-{min(a + size - 1, total):04}' for a in starts]

        def makes_base():
            try:
                job.run('changes-base', changed, '-mutants', '-base', base, '-from', 0)
            finally:
                has_base.set()

        with ThreadPoolExecutor(options.processors) as pool:
            def plays(all_counts):
                for name, flags, shares in all_counts:
                    for i in range(shares):
                        pool.submit(job.run, f'{name}-{i:02}', binary, *flags, '-share', f'{i}/{shares}', '-save', job.scratch / f'{name}.{i:03}.json')
            pool.submit(makes_base)
            pool.submit(job.run, 'tests', job.scratch / 'tests', '-test.short', '-test.v')
            pool.submit(job.run, 'frozen-tests', 'go', 'test', '-count=1', 'holder.go', 'holder_test.go')
            pool.submit(job.run, 'planted', sys.executable, ROOT / 'variants.py', 'planted')
            plays(first)
            for a, name in zip(starts, changes):
                pool.submit(job.run, name, changed, '-mutants', '-base', base, '-from', a, '-to', min(a + size - 1, total), wait=has_base)
            plays(then)
            if not options.trial:
                pool.submit(job.run, 'tests-with-three-answers', job.scratch / 'tests', '-test.v', '-test.timeout', '0', '-test.run', 'TestTheSearchPlaysWhatAServiceCanGive')
        print(f'# The files\n\n{re.search(chr(34) + "(.*)" + chr(34), (ROOT / "compare/state.go").read_text())[1]}')
        for name, _, shares in first + then:
            shows_counts(job, binary, name, shares)
        planted = (job.logs / 'planted.log').read_text()
        print(f'\n# Three wrong changes in each of the three\n\n{planted.strip()}')
        shows_changes(job, changes)
        print('\n# Each step\n\n| Step | How it ended | Failures | Seconds | The last line of its log |\n| --- | --- | ---: | ---: | --- |')
        for row in sorted(job.rows):
            print('| ' + ' | '.join(str(x)[:170] for x in row) + ' |')
        failures = sum(row[2] for row in job.rows)
        print(f'\nTHIRD_DONE steps={len(job.rows)} not_ended={job.failed} test_failures={failures}')
        raise SystemExit(1 if job.failed or failures else 0)


if __name__ == '__main__':
    main()
