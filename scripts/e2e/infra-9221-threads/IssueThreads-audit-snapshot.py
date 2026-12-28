from pathlib import Path
import os
import subprocess
import tempfile

workspace = Path(os.environ["W15_WORKSPACE"])
report = Path(os.environ["W15_EVIDENCE_DIR"])
base = '5b6c3c03e18c761f6c4e76db5d6b3f9765ba820b'
shared = '0fa3b18050b1199c3abb74728908f4188643a37a'
web = 'packages/dispatch/web/src/features/'
threads = web + 'issue-page/threads/'
tests = [
    'packages/dispatch/e2e/issue-threads-actions.e2e.ts',
    *(threads + name for name in (
        'ThreadsView.addresses.test.tsx', 'ThreadsView.live.test.tsx', 'threads-view-fixture.tsx',
    )),
]
production = [
    web + 'conversation/HandoffFields.tsx',
    web + 'issue-page/page-words-threads.ts',
    *(threads + name for name in (
        'RecordCommentActions.tsx', 'ThreadHandoffs.tsx', 'ThreadList.tsx', 'ThreadRecord.tsx',
    )),
]
run = Path(tempfile.mkdtemp(prefix='w15-audit-index-', dir=workspace))

def git(*args, index):
    env = dict(os.environ, GIT_DIR=str(workspace / '.git'), GIT_WORK_TREE=str(workspace),
               GIT_INDEX_FILE=str(run / index), GIT_NO_LAZY_FETCH='1')
    return subprocess.check_output(['git', *args], cwd=workspace, env=env)

def snapshot(name, previous, files):
    git('read-tree', previous, index=name)
    git('add', '--', *files, index=name)
    tree = git('write-tree', index=name).decode().strip()
    git('diff', '--check', previous, tree, index=name)
    patch = git('diff', '--full-index', '--binary', previous, tree, index=name)
    (report / f'IssueThreads-audit-{name}.patch').write_bytes(patch)
    return tree

old = snapshot('tests', base, tests)
new = snapshot('repairs', old, production)
git('diff', '--exit-code', base, new, '--', 'packages/envoy', index='repairs')
git('diff', '--check', shared, new, index='repairs')
(report / 'IssueThreads-audit-final.patch').write_bytes(
    git('diff', '--full-index', '--binary', shared, new, index='repairs')
)
(report / 'IssueThreads-audit-trees.tsv').write_text(f'base\t{base}\ncontrol\t{old}\nfixed\t{new}\n')
print(f'{run}\n{base}\n{old}\n{new}')
print(git('diff', '--stat', base, new, index='repairs').decode())
