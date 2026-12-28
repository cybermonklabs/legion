import os
from pathlib import Path
import re
import subprocess

root = Path(os.environ["W19_SOURCE_ROOT"])
work = Path(__file__).resolve().parent
main = 'bcba0cb075ff26b6df2b0906d8777c59999e84fa'
pre_heading = 'd86dd7771e48e424f1b09e20ce007ac1d0de2b37'
heading = '208bdf8ebe4f2bc9640d75caec56384eaa0f75f3'
env = dict(os.environ, GIT_INDEX_FILE=str(work / 'inbox-heading.index'))


def git(*args, input=None):
    return subprocess.check_output(['git', *args], cwd=root, env=env, input=input, text=True).strip()


paths = [
    'packages/dispatch/web/src/components/list/priority.tsx',
    'packages/dispatch/web/src/features/inbox/AskOwnerLink.tsx',
]
for path in paths:
    file = work / Path(path).name
    data = file.read_text()
    assert not re.search(r'^(?:<{7}|={7}|>{7}|\|{7})', data, re.M), path
    oid = git('hash-object', '-w', '--', str(file))
    git('update-index', '--add', '--cacheinfo', f'100644,{oid},{path}')

assert not git('ls-files', '--unmerged')
git('diff', '--cached', '--check', main)
original = set(git('diff', '--name-only', pre_heading, heading).splitlines())
retained = set(git('diff', '--cached', '--name-only', main).splitlines())
assert len(original) == 25 and original == retained, (original - retained, retained - original)
tree = git('write-tree')
message = '''Merge current Inbox navigation into the compact heading

Keep the current navigation, recordings and shared design controls from main. Apply the compact heading changes as a separate delta, retaining the deferred priority tooltip and shared truncation helpers alongside the Retry portal and the full accessible issue link name.

Dispatch: INFRA-6758
'''
commit = git('commit-tree', tree, '-p', heading, '-p', main, input=message)
assert git('show', '-s', '--format=%T', commit) == tree
for ancestor in (heading, main):
    git('merge-base', '--is-ancestor', ancestor, commit)
(work / 'inbox-heading.commit').write_text(commit + '\n')
print(f'Compact heading: {commit}\nTree: {tree}\n{len(retained)} heading paths')
print(git('diff', '--stat', main, commit))
