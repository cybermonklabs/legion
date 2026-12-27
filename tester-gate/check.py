#!/usr/bin/env python3
"""check.py <log>... : classify each row that driver.sh ran and compare it with the expectations.

Expectations come from every expected*.tsv beside this file (id, expected, class at an earlier head,
note, bound); a later file's row replaces an earlier one of the same id, in name order. Classes:
survived (exit 0), caught at an assertion (a test failed at a file:line), caught at a panic,
build-failed, timeout (exit 124), patch-refused. A baseline that does not pass makes every row of
its list undecided. Prints one line per row that differs from its expectation, then the counts.
"""
import collections, glob, os, re, sys

here = os.path.dirname(os.path.abspath(__file__))
expected = {}
for path in sorted(glob.glob(os.path.join(here, 'expected*.tsv'))):
    for line in open(path):
        if line.startswith('#') or not line.strip():
            continue
        f = line.rstrip('\n').split('\t')
        expected[f[0]] = f[1] if len(f) > 1 else ''

def classify(out, code):
    if code == 0:
        return 'survived'
    if code == 124:
        return 'timeout'
    if '[build failed]' in out or re.search(r'^# \S+\n.*\.go:\d+:\d+: ', out, re.M):
        return 'build-failed'
    if re.search(r'^panic: ', out, re.M):
        return 'caught at a panic'
    if re.search(r'_test\.go:\d+:', out) or re.search(r'\(fail\) ', out) or re.search(r'\.test\.ts:\d+', out):
        return 'caught at an assertion'
    return f'failed (exit {code}, no assertion line)'

rows, baselines_bad = {}, []
for log in sys.argv[1:]:
    text = open(log, errors='replace').read()
    for m in re.finditer(r'^==== BEGIN (\S+).*?\n(.*?)^==== END \1$', text, re.S | re.M):
        rid, body = m.group(1), m.group(2)
        if re.search(r'^driver: \S+ patch-refused$', body, re.M):
            cls = 'patch-refused'
        else:
            e = re.search(r'^driver: \S+ exit (\d+) after (\d+)s$', body, re.M)
            cls = classify(body, int(e.group(1))) if e else 'no result'
        if rid.startswith('baseline-'):
            if cls != 'survived':
                baselines_bad.append((rid, cls))
            continue
        rows[rid] = cls

# map rows to their baseline: driver numbers baselines over `cut -f2-6 | sort -u` of its list (C sort)
bad_ids = {b for b, _ in baselines_bad}
undecided = set()
for b in bad_ids:
    m = re.match(r'baseline-(.+)-(\d+)$', b)
    lst = os.path.join(here, m.group(1) + '.tsv')
    if not os.path.exists(lst):
        continue
    lines = [l.rstrip('\n').split('\t') for l in open(lst) if l.strip() and not l.startswith('#')]
    keys = sorted({'\t'.join(f[1:6]) for f in lines}, key=lambda k: k.encode())
    key = keys[int(m.group(2)) - 1]
    undecided |= {f[0] for f in lines if '\t'.join(f[1:6]) == key}
counts = collections.Counter()
for rid in sorted(undecided & set(rows)):
    print(f'{rid}\tundecided (baseline fails)\t{rows[rid]}')
    counts['undecided'] += 1
for rid, cls in sorted(rows.items()):
    if rid in undecided:
        continue
    want = expected.get(rid, '(no expectation)')
    ok = (want == cls or want.startswith('as at') or want.startswith('any')
          or (want == 'expected' and cls.startswith('caught'))
          or (want.startswith('pass') and cls == 'survived'))
    counts['match' if ok else 'differs'] += 1
    if not ok:
        print(f'{rid}\twant {want}\tgot {cls}')
for rid, cls in baselines_bad:
    print(f'BASELINE {rid} {cls}: its rows decide nothing')
print(dict(counts), f'rows {len(rows)}', f'bad baselines {len(baselines_bad)}')
