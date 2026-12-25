#!/usr/bin/env python3
"""carry.py HEAD OUT [NAME...]: make again, on HEAD, each control whose git merge-tree carry conflicts, by its
rule: start from merge-tree's tree (clean files merged, conflicted ones with markers), then write each
conflicted file from HEAD's version with the control's own edit. Appends "NAME sha" to OUT. Needs
ctl-commits of the clean carries in CLEAN (env, default ctl-commits-<tag>.txt given as OUT) for the
readiness controls, which take topology.go and the Dispatch grant from audit-dispatch-health503-v2's carry."""
import json
import os
import re
import subprocess
import sys
import tempfile

R = '/legion/workspaces/cybermonklabs/legion/infra-9444'
D = '/legion/scratch/tmp/tester9444'
H, OUT = sys.argv[1], sys.argv[2]
NAMES = sys.argv[3:] or ['apply-base-command', 'apply-bound-per-conn', 'audit-no-outbox-event', 'list-copied-msg',
                         'rows-no-presence', 'audit-dl-health503', 'audit-start-waits-newbucket']
index = {l.split()[0]: l.split()[1] for l in open(D + '/ctl-index.txt') if l.strip()}
clean = {l.split()[0]: l.split()[1] for l in open(OUT) if l.strip()}


def git(*args, env=None, input=None):
    r = subprocess.run(['git', '-C', R] + list(args), capture_output=True, text=True, env=env, input=input)
    if r.returncode not in (0, 1):
        raise SystemExit('git %s: %s' % (' '.join(args), r.stderr))
    return r


def show(rev, path):
    return git('show', '%s:%s' % (rev, path)).stdout


def once(text, old, new, path):
    assert text.count(old) == 1, '%s: %d matches of %r' % (path, text.count(old), old[:80])
    return text.replace(old, new)


def json_carry(path, sha):
    """HEAD's register with the sites and stores the control adds (in its own commit against its parent),
    each put in the canonical order's place by its key."""
    head = json.loads(show(H, path))
    after, before = json.loads(show(sha, path)), json.loads(show(sha + '^', path))
    for part, key in (('sites', lambda s: (s['package'], s['function'], s['call'], s.get('ordinal', 0))),
                      ('stores', lambda s: (s['name'],))):
        olds = [json.dumps(x, sort_keys=True) for x in before[part]]
        for item in after[part]:
            if json.dumps(item, sort_keys=True) in olds:
                continue
            same = [i for i, x in enumerate(head[part]) if key(x) == key(item)]
            if same:
                head[part][same[0]] = item
            else:
                at = next((i for i, x in enumerate(head[part]) if key(x) > key(item)), len(head[part]))
                head[part].insert(at, item)
    return json.dumps(head, indent=2, ensure_ascii=False) + '\n'


BASE = git('merge-base', 'origin/main', H).stdout.strip()
v2 = clean.get('audit-dispatch-health503-v2')


def resolve(name, path, sha):
    text = show(H, path)
    if name == 'apply-base-command':
        return show(BASE, path)
    if name == 'apply-bound-per-conn':
        text = once(text, 'bound: *admitWait, end: end, stderr: stderr', 'bound: *admitWait, stderr: stderr', path)
        m = re.search(r'\n(\t+)g\.held = held\n', text)
        ind = m.group(1)
        return text[:m.end()] + '%sif g.end.IsZero() {\n%s\tg.end = g.clock.Now().Add(g.bound)\n%s}\n' % (ind, ind, ind) + text[m.end():]
    if name == 'audit-no-outbox-event':
        return re.sub(r'(\n\t+)driven = append\(driven, "role-routed-outbox: "\+c\.claimRole\([^\n]*\)\)\n',
                      r'\1driven = append(driven, "role-routed-outbox: not driven")\n', text, count=1)
    if name == 'list-copied-msg':
        new = [l for l in show(sha, path).splitlines() if l.startswith('var ErrBucketMissing')][0]
        return re.sub(r'(?m)^var ErrBucketMissing = .*$', lambda _: new, text, count=1)
    if name == 'rows-no-presence':
        return once(text, re.search(r'\n\t\t\{\n\t\t\tStream: presenceStream\(\),\n.*?\n\t\t\},', text, re.S).group(0), '', path)
    if name in ('audit-dl-health503', 'audit-start-waits-newbucket'):
        if path.endswith('sites.json'):
            return json_carry(path, sha)
        if path in ('packages/envoy/topology/topology.go', 'packages/envoy/natsgrant/natsgrant.go'):
            return show(v2, path)
    raise SystemExit('no rule for %s %s' % (name, path))


for name in NAMES:
    sha = index[name]
    r = git('merge-tree', '--write-tree', '--name-only', '--merge-base=' + sha + '^', H, sha)
    lines = r.stdout.splitlines()
    tree, conflicted = lines[0], [l for l in lines[1:lines.index('')]] if '' in lines else lines[1:]
    if name == 'apply-base-command':
        conflicted = ['packages/envoy/infra/topology/command.go']
    with tempfile.TemporaryDirectory() as tmp:
        env = dict(os.environ, GIT_INDEX_FILE=tmp + '/index')
        git('read-tree', tree, env=env)
        for path in conflicted:
            blob = git('hash-object', '-w', '--stdin', input=resolve(name, path, sha)).stdout.strip()
            git('update-index', '--cacheinfo', '100644,%s,%s' % (blob, path), env=env)
        new_tree = git('write-tree', env=env).stdout.strip()
    msg = git('log', '-1', '--format=%B', sha).stdout
    c = git('-c', 'user.name=tester', '-c', 'user.email=tester@invalid', 'commit-tree', new_tree, '-p', H, '-m', msg).stdout.strip()
    stat = git('diff', '--stat', H, c).stdout.strip().splitlines()[-1]
    leftover = git('grep', '-l', '-E', '^(<<<<<<<|>>>>>>>) ', c, '--', 'packages/envoy').stdout.strip()
    print(name, c, stat, 'MARKERS: ' + leftover if leftover else '')
    with open(OUT, 'a') as f:
        f.write('%s %s\n' % (name, c))
