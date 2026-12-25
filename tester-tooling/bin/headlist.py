#!/usr/bin/env python3
"""headlist.py HEAD TAG: write lists/TAG-head.txt, one "TAG-<name> HEAD label" line per target the checks run at
HEAD, from wt3's BUILD files (wt3 must stand at HEAD): the store audit's targets, one per row of its targets.bzl (c-switch, c-messages);
c-list's three targets; every go_test, numbered shard and public named part of the three topology packages
(c-rows; infra/topology's also serve c-apply-wait). Targets tagged ci-inner or ci-service-inner are left out
and printed. c-owning's targets come from its query Job and are added by cowning-list.py."""
import re
import subprocess
import sys

H, TAG = sys.argv[1:3]
WT = '/legion/scratch/tmp/tester9444/wt3'
assert subprocess.run(['git', '-C', WT, 'rev-parse', 'HEAD'], capture_output=True, text=True).stdout.strip() == H


def targets(pkg, kinds=('go_test', 'go_test_part', 'go_tagged_test')):
    b = open('%s/packages/envoy/%s/BUILD.bazel' % (WT, pkg)).read()
    out = []
    for m in re.finditer(r'^(\w+)\(\n(.*?)^\)', b, re.S | re.M):
        kind, body = m.group(1), m.group(2)
        if kind not in kinds:
            continue
        name = re.search(r'^\s+name = "([^"]+)"', body, re.M).group(1)
        tags = re.findall(r'"([^"]+)"', (re.search(r'tags = \[(.*?)\]', body, re.S) or [None, ''])[1] if re.search(r'tags = \[(.*?)\]', body, re.S) else '')
        vis = re.search(r'visibility = \[(.*?)\]', body, re.S)
        if kind != 'go_test' and vis and '//visibility:public' not in vis.group(1):
            print('not public, left out:', pkg, kind, name)
            continue
        if any(t in ('ci-inner', 'ci-service-inner') for t in tags):
            print('held tag, left out:', pkg, name, tags)
            continue
        shards = re.search(r'shards = (\d+)', body)
        out.append(name)
        if shards:
            out += ['%s_shard_%d' % (name, k) for k in range(2, int(shards.group(1)) + 1)]
    return ['//packages/envoy/%s:%s' % (pkg, n) for n in out]


ns = {}
exec(open(WT + '/packages/envoy/internal/storeaudit/targets.bzl').read(), ns)
labels = ['//packages/envoy/internal/storeaudit:storeaudit_test' + ('' if n == 0 else '_shard_%d' % (n + 1)) for n in range(len(ns['TESTS']))]
labels += ['//packages/envoy:code_rules_vet', '//packages/envoy/internal/lint/storesites:storesites_test',
           '//packages/envoy/internal/storesites:storesites_test']
for pkg in ('topology', 'internal/topology', 'infra/topology'):
    labels += targets(pkg)
seen, lines = set(), []
for label in labels:
    if label in seen:
        continue
    seen.add(label)
    name = label.replace('//packages/envoy', '').strip('/').replace('/', '-').replace(':', '-')
    mem = ' 16Gi' if label.endswith(':code_rules_vet') else ''
    lines.append('%s-%s %s %s%s' % (TAG, name, H, label, mem))
open('/legion/scratch/tmp/tester9444/lists/%s-head.txt' % TAG, 'w').write('\n'.join(lines) + '\n')
print(len(lines), 'head jobs')
print('\n'.join(l.split()[2] for l in lines if 'storeaudit' not in l))
