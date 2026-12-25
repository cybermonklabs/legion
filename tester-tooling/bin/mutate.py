#!/usr/bin/env python3
"""mutate.py HEAD OUT NAME|PATH|OLD|NEW...: for each mutation, a scratch commit on HEAD whose file PATH (under
packages/envoy) has its one occurrence of OLD replaced by NEW (\\n in OLD and NEW is a newline). Appends
"NAME sha" to OUT. Refuses an OLD that occurs other than once."""
import os
import subprocess
import sys
import tempfile

R = '/legion/workspaces/cybermonklabs/legion/infra-9444'
H, OUT = sys.argv[1], sys.argv[2]


def git(*args, env=None, input=None):
    return subprocess.run(['git', '-C', R] + list(args), capture_output=True, text=True, env=env, input=input,
                          check=True).stdout.strip()


for spec in sys.argv[3:]:
    name, path, old, new = spec.split('|', 3)
    path = 'packages/envoy/' + path
    old, new = [x.replace('\\n', '\n').replace('\\t', '\t') for x in (old, new)]
    text = git('show', '%s:%s' % (H, path)) + '\n'
    assert text.count(old) == 1, '%s: %d matches' % (name, text.count(old))
    blob = git('hash-object', '-w', '--stdin', input=text.replace(old, new))
    with tempfile.TemporaryDirectory() as tmp:
        env = dict(os.environ, GIT_INDEX_FILE=tmp + '/index')
        git('read-tree', H, env=env)
        git('update-index', '--cacheinfo', '100644,%s,%s' % (blob, path), env=env)
        tree = git('write-tree', env=env)
    c = git('-c', 'user.name=tester', '-c', 'user.email=tester@invalid', 'commit-tree', tree, '-p', H, '-m',
            'scratch: tester mutation %s (INFRA-9444, never merge)' % name)
    print(name, c)
    with open(OUT, 'a') as f:
        f.write('%s %s\n' % (name, c))
