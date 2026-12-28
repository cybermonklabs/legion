import os
from pathlib import Path
import subprocess
import tempfile

repo = Path(os.environ["W19_SOURCE_ROOT"])
proven = 'f46a653a90779f6d1b55bed518cd6747a7a8446e'
published = 'e75c0d86c8a95d2233d7124407c99d0229481768'
base = 'bcba0cb075ff26b6df2b0906d8777c59999e84fa'
path = 'packages/dispatch/e2e/traffic.ts'
removed = (
    b'      // Playwright can hover before clicking. Mark the click before React can start the import.\n',
    b'      // Resource Timing records the request on completion, so wait for the table to render first.\n',
)


def git(*args, data=None, env=None):
    return subprocess.check_output(['git', *args], cwd=repo, input=data, env=env).strip()


before = subprocess.check_output(['git', 'show', f'{proven}:{path}'], cwd=repo)
after = before
for line in removed:
    assert after.count(line) == 1
    after = after.replace(line, b'', 1)
assert [row for row in before.splitlines() if row not in [line.rstrip() for line in removed]] == after.splitlines()
blob = git('hash-object', '-w', '--stdin', data=after).decode()
with tempfile.TemporaryDirectory(prefix='project-comments-', dir=Path(__file__).resolve().parent) as directory:
    env = dict(os.environ, GIT_INDEX_FILE=str(Path(directory) / 'index'))
    git('read-tree', proven, env=env)
    git('update-index', '--cacheinfo', f'100644,{blob},{path}', env=env)
    tree = git('write-tree', env=env).decode()
message = b'''Merge current navigation into the Project lazy-table checks

Check Architecture, Documents and Issues Board after Delivery's retirement.
Record the button's actual click before React handles it. Read the completed
resource timing after the seeded row appears, so Playwright's hover and an
in-flight request cannot stand in for the List click or its table request.

Dispatch: INFRA-9221
'''
revision = git('commit-tree', tree, '-p', published, '-p', base, data=message).decode()
assert git('diff', '--shortstat', proven, revision).decode() == '1 file changed, 2 deletions(-)'
subprocess.run(['git', 'diff', '--check', base, revision], cwd=repo, check=True)
Path(__file__).with_name('project-publication.commit').write_text(revision + '\n')
print(revision, tree)
print(git('diff', '--stat', proven, revision).decode())
