import os
from pathlib import Path
import subprocess

root = Path(os.environ["W19_SOURCE_ROOT"])
work = Path(__file__).resolve().parent
main = 'bcba0cb075ff26b6df2b0906d8777c59999e84fa'
project = 'e75c0d86c8a95d2233d7124407c99d0229481768'
env = dict(os.environ, GIT_INDEX_FILE=str(work / 'project-current.index'))


def git(*args, input=None):
    return subprocess.check_output(['git', *args], cwd=root, env=env, input=input, text=True).strip()


traffic = 'packages/dispatch/e2e/traffic.ts'
architecture = 'packages/dispatch/e2e/architecture.e2e.ts'
old = git('show', f':{traffic}').splitlines()
new = (work / 'traffic.ts').read_text().splitlines()
code = lambda lines: [line for line in lines if not line.lstrip().startswith(('//', '/**'))]
assert code(old) == code(new), 'Unexpected source change while tightening comments'
blob = git('hash-object', '-w', '--', str(work / 'traffic.ts'))
git('update-index', '--add', '--cacheinfo', f'100644,{blob},{traffic}')
git('diff', '--cached', '--check', main)
assert set(git('diff', '--cached', '--name-only', main).splitlines()) == {architecture, traffic}
tree = git('write-tree')
message = '''Merge main into the Project lazy-table checks after Delivery removal

Keep the surviving Architecture, Documents and Issues Board cases. Wait for a real List click before checking the completed request timing and the seeded issue row. Keep the current navigation, Delivery retirement and previous-release compatibility checks from main.

Dispatch: INFRA-6758
'''
commit = git('commit-tree', tree, '-p', project, '-p', main, input=message)
assert git('show', '-s', '--format=%T', commit) == tree
for ancestor in (project, main):
    git('merge-base', '--is-ancestor', ancestor, commit)
(work / 'project-current.commit').write_text(commit + '\n')
(work / 'project-current.tree').write_text(tree + '\n')
git('diff', '--no-ext-diff', '--binary', '--output=' + str(work / 'project-current.patch'), main, commit)
print(f'Project-only head: {commit}\nTree: {tree}')
print(git('diff', '--stat', main, commit))
