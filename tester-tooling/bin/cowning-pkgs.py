#!/usr/bin/env python3
"""cowning-pkgs.py (filter its rows to the PACKAGES line: the query expands subpackages) QUERY_LOG HEAD TAG: from c-owning's query Job log (cowning-query.py's RUN lines), write
lists/TAG-pkgs.txt, one "TAG-<package> HEAD MEM LABEL..." line per Bazel package holding every listed target of it,
less those tagged manual or ci-excluded (Verification v21), and print what is left out and each listed target that
ci's filters drop (not small), for the pull request body."""
import re
import sys
log, head, tag = sys.argv[1:4]
pk, out, dropped = {}, [], []
for line in open(log, errors='replace'):
    m = re.match(r'(RUN|LEFT) (//\S+) (.*)', line)
    if not m:
        continue
    kind, label, rest = m.groups()
    tags = (re.search(r'tags=(\S*)', rest) or [None, ''])[1].split(',')
    if kind == 'LEFT' or 'manual' in tags or 'ci-excluded' in tags:
        out.append(label)
        continue
    pk.setdefault(label.split(':')[0], []).append(label)
    if 'size=small' not in rest:
        dropped.append(label)
with open('/legion/scratch/tmp/tester9444/lists/%s-pkgs.txt' % tag, 'w') as f:
    for p, labels in sorted(pk.items()):
        name = p.replace('//packages/envoy', '').strip('/').replace('/', '-') or 'envoy'
        f.write('%s-pkg-%s %s %s %s\n' % (tag, name, head, '32Gi' if len(labels) > 8 else '16Gi', ' '.join(labels)))
print('packages', len(pk), 'targets', sum(map(len, pk.values())))
for p, l in sorted(pk.items(), key=lambda x: -len(x[1])):
    print('  %4d %s' % (len(l), p))
print('LEFT-OUT', len(out)); print('CI-FILTER-DROPS', len(dropped))
