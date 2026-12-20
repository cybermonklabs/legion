#!/usr/bin/env python3
"""Run the round-five generator matrix and retain each batch's complete output.

The base and candidate use measurement copies made before this command. Changed
seeds are replayed at the candidate with its answer in one frame and with every
carry off. Accounting rows use each seed's own delivery, with the marker.
"""
import argparse
import concurrent.futures
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import time

parser = argparse.ArgumentParser()
parser.add_argument('--root', type=Path, default=Path.cwd())
parser.add_argument('--base', type=Path, required=True)
parser.add_argument('--out', type=Path, required=True)
parser.add_argument('--parallel', type=int, default=8)
parser.add_argument('--smoke', action='store_true')
args = parser.parse_args()
args.root = args.root.resolve()
args.base = args.base.resolve()
args.out.mkdir(parents=True, exist_ok=True)

PATTERNS = {
    'saw': r'generated: Alice sees Bob.s hard breaks.*seed [0-9]+$',
    'breaks': r'generated: Bob deletes letters and inserts or deletes hard breaks beside a stale Tab seed [0-9]+$',
    'others': r'generated: other writers type beside.*seed [0-9]+$',
}
LIMITS = {'saw': 120, 'breaks': 1150, 'others': 1500}
PREFIX = {'breaks': 'STRUCTURAL_CARRY_BREAK', 'others': 'STRUCTURAL_CARRY'}
FIELDS = ('reads', 'looks', 'server', 'failures', 'verdict', 'worse', 'cases', 'comebacks')


def jobs_for(tree, root, marker, before, drop):
    common = {
        'MEASURE_MARKER': marker,
        'MEASURE_MODE_BEFORE': str(before),
        'MEASURE_MODE_DROP': str(drop),
        'MEASURE_LIVE': '1',
    }
    for gen in PATTERNS:
        for start in range(1, (10 if args.smoke else LIMITS[gen]) + 1,
                           290 if gen == 'breaks' else 150 if gen == 'others' else 120):
            env = dict(common)
            if gen in PREFIX:
                end = min(start + (289 if gen == 'breaks' else 149), LIMITS[gen])
                if args.smoke:
                    end = 10
                env[PREFIX[gen] + '_SEEDS_FROM'] = str(start)
                env[PREFIX[gen] + '_SEEDS'] = str(end)
            pattern = PATTERNS[gen]
            if gen == 'saw' and args.smoke:
                pattern = pattern.replace('[0-9]+$', '([1-9]|10)$')
            name = f'{tree}-{marker}-b{before}d{drop}-{gen}-{start}'
            yield name, root, gen, pattern, env


def run(job):
    name, root, generator, pattern, env = job
    started = time.monotonic()
    logfile = args.out / f'{name}.log'
    command = ['bun', 'test', '--timeout', '47000', '--preload',
               '@legion/test-fixtures/row-deadline',
               'tests/gen-measure.test.ts', '-t', pattern]
    with logfile.open('w') as output:
        try:
            result = subprocess.run(command, cwd=root / 'packages/proof-editor',
                                    env={**os.environ, **env}, stdout=output,
                                    stderr=subprocess.STDOUT, timeout=1500)
            code = result.returncode
        except subprocess.TimeoutExpired:
            code = 124
    measures = {}
    with logfile.open(errors='replace') as stream:
        for line in stream:
            if not line.startswith('MEASURE '):
                continue
            _, kind, seed, data = line.rstrip('\n').split(' ', 3)
            if kind != generator:
                raise ValueError(f'{name}: expected {generator}, got {kind}')
            parsed = json.loads(data)
            parsed.pop('shape', None)
            measures[int(seed)] = parsed
    with (args.out / f'{name}.measure').open('w') as stream:
        for seed, data in sorted(measures.items()):
            stream.write(f'MEASURE {generator} {seed} {json.dumps(data)}\n')
    summary = {
        'name': name, 'exit': code, 'seconds': round(time.monotonic() - started, 3),
        'measured': len(measures), 'command': command, 'env': env,
    }
    (args.out / f'{name}.json').write_text(json.dumps(summary, indent=2) + '\n')
    print(json.dumps(summary), flush=True)
    if code not in (0, 1) or not measures:
        raise RuntimeError(f'{name}: incomplete batch, exit {code}, {len(measures)} seeds; {logfile}')
    return name, generator, measures


def batches(jobs):
    results = []
    with concurrent.futures.ThreadPoolExecutor(max_workers=args.parallel) as pool:
        futures = [pool.submit(run, job) for job in jobs]
        for future in concurrent.futures.as_completed(futures):
            results.append(future.result())
    return results


def merge(destination, measures, name):
    for seed, value in measures.items():
        if seed in destination and destination[seed] != value:
            raise ValueError(f'{name}: inconsistent duplicate seed {seed}')
        destination[seed] = value


def signature(value):
    return {key: value.get(key) for key in FIELDS}


def reads(value):
    return {key: value[key] for key in ('reads', 'looks', 'server') if key in value}


matrix = []
for tree, root in (('base', args.base), ('new', args.root)):
    for marker in ('on', 'off'):
        for before in range(3):
            for drop in range(2):
                matrix.extend(jobs_for(tree, root, marker, before, drop))
results = batches(matrix)
indexed = {}
for name, gen, measured in results:
    match = re.match(r'(base|new)-(on|off)-(b[0-2]d[01])-', name)
    tree, marker, mode = match.groups()
    merge(indexed.setdefault((tree, marker, mode, gen), {}), measured, name)

moved = []
summary = []
for marker in ('on', 'off'):
    for before in range(3):
        for drop in range(2):
            mode = f'b{before}d{drop}'
            for gen in PATTERNS:
                old = indexed[('base', marker, mode, gen)]
                new = indexed[('new', marker, mode, gen)]
                expected = set(range(1, (10 if args.smoke else LIMITS[gen]) + 1))
                if gen == 'breaks' and not args.smoke:
                    expected.update((6864, 7490))
                for label, values in (('base', old), ('new', new)):
                    missing = sorted(expected - values.keys())
                    if missing:
                        raise RuntimeError(f'{label} {marker} {mode} {gen}: missing {missing}')
                if old.keys() != new.keys():
                    raise RuntimeError(f'{marker} {mode} {gen}: base/candidate seed sets differ')
                changed = sorted(s for s in new if signature(old[s]) != signature(new[s]))
                worse = sorted(s for s in new if any(str(w).startswith('(1)') for w in new[s].get('worse', [])))
                entry = {'marker': marker, 'mode': mode, 'generator': gen,
                         'seeds': len(new), 'moved': changed, 'worse_1': worse}
                summary.append(entry)
                print('MATRIX ' + json.dumps(entry), flush=True)
                for seed in changed:
                    moved.append({'marker': marker, 'mode': mode, 'generator': gen,
                                  'seed': seed, 'base': old[seed], 'new': new[seed]})

(args.out / 'matrix-summary.json').write_text(json.dumps(summary, indent=2) + '\n')
(args.out / 'moved.json').write_text(json.dumps(moved, indent=2) + '\n')

replays = []
groups = {}
for entry in moved:
    key = tuple(entry[k] for k in ('marker', 'mode', 'generator'))
    groups.setdefault(key, set()).add(entry['seed'])
for (marker, mode, gen), seeds in groups.items():
    common = {'MEASURE_MARKER': marker, 'MEASURE_MODE_BEFORE': mode[1],
              'MEASURE_MODE_DROP': mode[3], 'MEASURE_LIVE': '1'}
    ordered = sorted(seeds)
    for first in range(0, len(ordered), 100):
        selected = ordered[first:first + 100]
        pattern = PATTERNS[gen].replace('[0-9]+$', '(' + '|'.join(map(str, selected)) + ')$')
        env = dict(common)
        if gen in PREFIX:
            env[PREFIX[gen] + '_SEEDS_FROM'] = '1'
            env[PREFIX[gen] + '_SEEDS'] = str(max(selected))
        for play, extra in (('one', {'MEASURE_ANSWER': 'one'}), ('main', {'MEASURE_MAIN': '1'})):
            name = f'replay-{marker}-{mode}-{gen}-{first}-{play}'
            replays.append((name, args.root, gen, pattern, {**env, **extra}))
replayed = {}
for name, _, rows in batches(replays):
    match = re.fullmatch(r'replay-(on|off)-(b[0-2]d[01])-(saw|breaks|others)-[0-9]+-(one|main)', name)
    marker, mode, gen, play = match.groups()
    merge(replayed.setdefault((marker, mode, gen, play), {}), rows, name)
for entry in moved:
    marker, mode, gen, seed = (entry[k] for k in ('marker', 'mode', 'generator', 'seed'))
    entry['one'] = replayed[(marker, mode, gen, 'one')][seed]
    entry['main'] = replayed[(marker, mode, gen, 'main')][seed]
    print('MOVED ' + json.dumps({
        'marker': marker, 'mode': mode, 'generator': gen, 'seed': seed,
        **{play: reads(entry[play]) for play in ('base', 'new', 'one', 'main')},
        'verdict': entry['new'].get('verdict'), 'worse': entry['new'].get('worse'),
    }), flush=True)
(args.out / 'moved-with-comparisons.json').write_text(json.dumps(moved, indent=2) + '\n')

account_jobs = []
for start in range(1, (10 if args.smoke else 1500) + 1, 150):
    end = min(start + 149, 10 if args.smoke else 1500)
    account_jobs.append((f'p2-own-account-others-{start}', args.root, 'others',
                         PATTERNS['others'], {'MEASURE_ACCOUNT': '1', 'MEASURE_LIVE': '1',
                         'STRUCTURAL_CARRY_SEEDS_FROM': str(start), 'STRUCTURAL_CARRY_SEEDS': str(end)}))
saw_pattern = PATTERNS['saw']
if args.smoke:
    saw_pattern = saw_pattern.replace('[0-9]+$', '([1-9]|10)$')
account_jobs.append(('p3-saw-account-1', args.root, 'saw', saw_pattern, {'MEASURE_SAW_ACCOUNT': '1'}))
batches(account_jobs)
subprocess.run([sys.executable, str(args.root / 'sweep/compare-r5.py'), str(args.out)], check=True)
print('ROUND5_SWEEP_COMPLETE', flush=True)
