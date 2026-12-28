from pathlib import Path, PurePosixPath
import hashlib
import json
import os
import re
import subprocess
import sys
import tarfile
import tempfile
from urllib.parse import urlsplit

archive, expected_digest = sys.argv[1:]
workspace = Path(os.environ["W15_WORKSPACE"])
report = Path(os.environ["W15_EVIDENCE_DIR"])
base = 'cfdf144fb2ec0d0c15740b76f1a38d931b42d2dc'
tracked = PurePosixPath('packages/dispatch/e2e/__recordings__')
with open(archive, 'rb') as artifact:
    assert hashlib.file_digest(artifact, 'sha256').hexdigest() == expected_digest
index = Path(tempfile.mkdtemp(prefix='w15-audit-stubs-index-', dir=workspace)) / 'index'
env = dict(os.environ, GIT_DIR=str(workspace / '.git'), GIT_WORK_TREE=str(workspace),
           GIT_INDEX_FILE=str(index), GIT_NO_LAZY_FETCH='1')

def git(*args, data=None):
    return subprocess.check_output(['git', *args], cwd=workspace, env=env, input=data)

families = re.compile(r'/(?:search|hover-preview|issue-header-layout|layout|nav|project|text-typed-blocks|unknown-directive|status-marks|agent-name|shell)/')
legacy_turns = re.compile(r'/status-marks/every-status-mark-colour-|/agent-name/a-long-agent-name-|/shell/a-route-with-no-margin-')
ordered = set()
paged = set()
for path in git('ls-tree', '-r', '--name-only', base, str(tracked)).decode().splitlines():
    if not path.endswith('.har') or not families.search(path):
        continue
    har = json.loads(git('show', f'{base}:{path}'))
    urls = [urlsplit(entry['request']['url']) for entry in har['log']['entries']]
    relative = str(PurePosixPath(path).relative_to(tracked))
    if any(u.path.endswith('/comments') and u.query.startswith('order=activity&artifact=') for u in urls):
        ordered.add(relative)
    if legacy_turns.search(path):
        assert any(u.path.endswith('/comments') and u.query.startswith('limit=100') for u in urls), path
        assert not any(u.path.endswith('/comments') and u.query.startswith('order=conversation') for u in urls), path
        paged.add(relative)
assert len(ordered) == 11 and len(paged) == 4 and not (ordered & paged)
expected_hars = ordered | paged
expected_files = expected_hars | {p.removesuffix('.har') + '.scene.json' for p in expected_hars}
git('read-tree', base)
with tarfile.open(archive) as tf:
    def contents(member):
        with tf.extractfile(member) as file:
            return file.read()

    exits = dict(line.split('\t') for line in contents('w15/exit.tsv').decode().splitlines())
    for device, size in [('desktop', 13), ('phone', 2)]:
        for phase in ('record', 'after'):
            name = f'{device}-{phase}'
            stats = json.loads(contents(f'w15/{name}.json'))['stats']
            assert exits[name] == '0' and stats['expected'] == size and not any(
                stats[k] for k in ('unexpected', 'flaky', 'skipped')
            ), (name, stats)
        name = f'{device}-before'
        assert exits[name] != '0' and b'answers none of these requests' in contents(f'w15/{name}.log')
    assert contents('w15/trees.tsv').decode().strip() == f'fixed\t{base}'
    found = {name.removeprefix('w15/recordings/'): name for name in tf.getnames()
             if name.startswith('w15/recordings/') and name.endswith(('.har', '.scene.json'))}
    assert set(found) == expected_files, (expected_files - set(found), set(found) - expected_files)
    for relative, member in sorted(found.items()):
        path = tracked / relative
        assert tf.getmember(member).isfile(), member
        git('cat-file', '-e', f'{base}:{path}')
        data = contents(member)
        assert len(data) > 0, member
        digest = git('hash-object', '-w', '--stdin', data=data).decode().strip()
        git('update-index', '--cacheinfo', f'100644,{digest},{path}')

result = git('write-tree').decode().strip()
assert result != base
changed = set(git('diff', '--name-only', base, result).decode().splitlines())
assert changed <= {str(tracked / name) for name in expected_files}, changed
assert {str(tracked / name) for name in expected_hars} <= changed
# Recorded whitespace is data; Git reports only the ordinary changed-path manifest here.
(report / 'IssueThreads-audit-stubs.patch').write_bytes(git('diff', '--full-index', '--binary', base, result))
(report / 'IssueThreads-audit-stubs.tree').write_text(result + '\n')
print(index, result, len(changed), 'changed paths')
