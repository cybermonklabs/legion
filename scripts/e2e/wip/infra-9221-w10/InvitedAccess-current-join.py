import hashlib
import os
from pathlib import Path
import subprocess
import sys
import tempfile


folder = Path(__file__).parent
repo = Path(os.environ['W10_CHECKOUT'])
base = '9b79388431f8951b42a87f7a585f4ce8e85188b9'
reader = 'f2be48733b4501da3a1104e9fb513640be69f132'
invitation_current = sys.argv[1:] == ['--invitation-current']
if invitation_current:
    base = '0877b5197195f111da3adfa9670a4656215b43cb'
    patch = Path(__file__).with_name('invited-01-source.patch')
    digest = 'a1a624d3ddef22136859232ff9defa9aacb2e6e3c426aef05dc0c71f3f0f9fef'
else:
    patch = folder / 'InvitedAccess-reader-compatibility.patch'
    digest = '00a827dc1d83e4b73fa1ce40b79dc91aa03432cb7f770e4cd941def955a6e4f0'
assert hashlib.sha256(patch.read_bytes()).hexdigest() == digest
work = Path(tempfile.mkdtemp(prefix='w10-current-access-', dir=repo / '.git'))
env = dict(os.environ, GIT_NO_LAZY_FETCH='1', GIT_INDEX_FILE=str(work / 'index'),
           GIT_ALTERNATE_OBJECT_DIRECTORIES=os.environ['W10_GIT_ALTERNATE_OBJECTS'])
original = (repo / '.git' / 'index').read_bytes()


def run(*args, data=None, check=True):
    return subprocess.run(['git', *args], cwd=repo, env=env, input=data, capture_output=True, check=check)


def git(*args, data=None):
    return run(*args, data=data).stdout


print('CURRENT_ACCESS_INDEX', work, flush=True)
recover_only = sys.argv[1:] == ['--common-objects']
assert recover_only or invitation_current or len(sys.argv) == 1
revisions = [base] if not recover_only else [reader, git('merge-base', base, reader).decode().strip()]
objects = set()
for revision in revisions:
    listed = git('ls-tree', '-rz', revision).split(b'\0')
    assert listed[-1] == b'' and len(listed) > 30_000
    objects.update(e.split(b'\t', 1)[0].split()[2] for e in listed[:-1] if b' blob ' in e.split(b'\t', 1)[0])
blobs = sorted(objects)
request = b'\n'.join([b'0' * 40, *blobs]) + b'\n'
rows = git('cat-file', '--batch-check', data=request).splitlines()
assert len(rows) == len(blobs) + 1 and rows[0] == b'0' * 40 + b' missing'
missing = [row.split()[0] for row in rows[1:] if row.endswith(b' missing')]
print('BASE_OBJECTS', *revisions, len(blobs), 'missing', len(missing), flush=True)
if missing:
    git('fetch', '--no-tags', '--no-write-fetch-head', '--no-auto-gc', '--recurse-submodules=no', '--stdin',
        'https://github.com/cybermonklabs/legion.git', data=b'\n'.join(missing) + b'\n')
    recovered = git('cat-file', '--batch-check', data=b'\n'.join(missing) + b'\n').splitlines()
    assert len(recovered) == len(missing) and all(b' blob ' in row for row in recovered)
if recover_only:
    print('MERGE_BASE_OBJECTS_RECOVERED', len(missing), flush=True)
    raise SystemExit(0)

git('read-tree', base)
assert git('write-tree').strip() == git('rev-parse', base + '^{tree}').strip()
paths = (
    'packages/envoy/internal/dispatch/api/route_api_v2_projects+get.go',
    'packages/envoy/internal/dispatch/api/route_api_v1_projects+get.go',
    'packages/envoy/internal/dispatch/api/sight.go',
    'packages/envoy/internal/dispatch/api/v2_projects.go',
    'packages/envoy/internal/dispatch/store/request_pool.go',
    'packages/envoy/internal/dispatch/store/migrations/20261225193705_content_policy_projects.up.sql',
)
for path in paths:
    current = run('rev-parse', '--verify', f'{base}:{path}', check=False)
    former = run('rev-parse', '--verify', f'{reader}:{path}', check=False)
    print('SOURCE', path, current.stdout.decode().strip() if current.returncode == 0 else 'absent',
          'same' if current.stdout and current.stdout == former.stdout else 'differs', flush=True)
manual_build = ['--exclude=packages/envoy/internal/dispatch/app/BUILD.bazel'] if invitation_current else []
result = run('apply', '--cached', '--3way', '--binary', *manual_build, str(patch), check=False)
(work / 'apply.log').write_bytes(result.stdout + result.stderr)
print('APPLY_EXIT', result.returncode)
conflicts = git('ls-files', '-u')
(work / 'unmerged.tsv').write_bytes(conflicts)
print(conflicts.decode(), end='')
assert (repo / '.git' / 'index').read_bytes() == original
if result.returncode == 0:
    print('JOINED_CURRENT_TREE', git('write-tree').decode().strip())
elif not conflicts:
    raise SystemExit('The patch did not reach a three-way merge. Read apply.log.')
