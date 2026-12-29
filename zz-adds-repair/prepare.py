from pathlib import Path
import difflib
import hashlib
import json
import shutil
import subprocess

pack = Path(__file__).resolve().parent
workspace = Path('/legion/scratch/tmp/et/ws/adds')
production = '8a9a52b2f0fc0abe6c6c142f3fe7961a11ec60b4'
seams = '9884860aaac6a1217b1eb8f901d35ff8d0f3c8b4'
test = 'packages/envoy/internal/dispatch/docs/edit_read_backs_hooks_test.go'
oracle = 'packages/envoy/internal/dispatch/docs/guard_coverage_hooks_test.go'


def source(revision, path):
    return subprocess.check_output(['git', '--no-optional-locks', 'show', f'{revision}:{path}'], cwd=workspace)


def patch(old, new, path):
    if old == new:
        return ''
    first = f'a/{path}' if old else '/dev/null'
    mode = 'new file mode 100644\n' if not old else ''
    return f'diff --git a/{path} b/{path}\n' + mode + ''.join(difflib.unified_diff(
        old.decode().splitlines(keepends=True), new.decode().splitlines(keepends=True),
        fromfile=first, tofile=f'b/{path}'))


paths = [test]
repair = ''
for path in paths:
    data = (workspace / path).read_bytes()
    destination = pack / 'files' / path
    destination.parent.mkdir(parents=True, exist_ok=True)
    destination.write_bytes(data)
    repair += patch(source(production, path), data, path)
(pack / 'repair.patch').write_text(repair)
(pack / 'first-commit.patch').write_text(patch(b'', (workspace / test).read_bytes(), test))
(pack / 'files.txt').write_text(''.join(path + '\n' for path in paths))
(pack / 'base.txt').write_text(production + '\n')
(pack / 'seams.txt').write_text(seams + '\n')
held = (workspace / oracle).read_bytes()
assert held == source(production, oracle), 'the frozen guard oracle differs from the production commit'
(pack / 'oracle.sha256').write_text(hashlib.sha256(held).hexdigest() + '  ' + oracle + '\n')
(pack / 'controls').mkdir(exist_ok=True)
for name in ['4-nothing-is-shared', '6-the-guard-refuses-at-once',
             '7-the-guard-runs-the-operations-again', '8-a-preview-without-its-guard']:
    shutil.copyfile(pack.parent / 'adds-controls' / f'{name}.patch', pack / 'controls' / f'{name}.patch')
manifest = {'production': production, 'seams': seams, 'files': {path: hashlib.sha256((workspace / path).read_bytes()).hexdigest() for path in paths},
            'frozen_oracle': {'path': oracle, 'sha256': hashlib.sha256(held).hexdigest()},
            'earlier_evidence': '/legion/scratch/tmp/legion-remote-test-20261229T113131Z-753a0ceebfb9-450c.log'}
(pack / 'manifest.json').write_text(json.dumps(manifest, indent=2) + '\n')
print('Prepared repair.patch, first-commit.patch, files/, controls/, and source pins.')
