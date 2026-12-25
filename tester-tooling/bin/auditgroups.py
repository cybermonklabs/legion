#!/usr/bin/env python3
"""auditgroups.py TAG [SIZE]: from wt3's targets.bzl (the store audit's targets, one test each), write
lists/TAG-audit-<n>.txt with SIZE labels each (default 16), and lists/TAG-nine.txt with the per-merge targets
(ci and runs). Prints the group files."""
import sys
tag, size = sys.argv[1], int(sys.argv[2]) if len(sys.argv) > 2 else 16
d = '/legion/scratch/tmp/tester9444'
ns = {}
exec(open(d + '/wt3/packages/envoy/internal/storeaudit/targets.bzl').read(), ns)
label = lambda n: '//packages/envoy/internal/storeaudit:storeaudit_test' + ('' if n == 0 else '_shard_%d' % (n + 1))
labels = [label(n) for n in range(len(ns['TESTS']))]
groups = -(-len(labels) // size)
for g in range(groups):
    path = '%s/lists/%s-audit-%d.txt' % (d, tag, g + 1)
    open(path, 'w').write('\n'.join(labels[g::groups]) + '\n')
    print(path)
nine = [label(n) for n, t in enumerate(ns['TESTS']) if t[1] and t[2]]
open('%s/lists/%s-nine.txt' % (d, tag), 'w').write('\n'.join(nine) + '\n')
print('targets', len(labels), 'per-merge', len(nine), file=sys.stderr)
