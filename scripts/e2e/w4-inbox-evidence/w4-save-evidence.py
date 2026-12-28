import hashlib
import os
import pathlib
import shutil
import sys

private = pathlib.Path(os.environ['W4_PRIVATE_GIT_DIR'])
work = pathlib.Path(os.environ['W4_SCRATCH_DIR'])
destination = pathlib.Path(os.environ['W4_EVIDENCE_DIR'])

def digest(path):
    with path.open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()

def copy(source, name):
    target = destination / name
    target.parent.mkdir(parents=True, exist_ok=True)
    if not target.exists():
        shutil.copy2(source, target)
    value = digest(source)
    if digest(target) != value:
        raise SystemExit(f'The evidence copy differs from {source}: {target}')
    return value, name

receipts = []
for source in sorted(private.glob('w4-*')):
    if source.is_file():
        receipts.append(copy(source, str(pathlib.Path('drivers') / source.name)))
for name in ('navigation.patch', 'original-warning.tar.gz', 'priority/priority-test.patch',
             'native-composition/conflicts.tsv', 'native-composition/merge-tree.log'):
    receipts.append(copy(work / name, name))
for run in sys.argv[1:]:
    folder = work / run
    for name in ('run.log', 'artifacts.tar.gz', 'pins.tsv', 'managed-by.txt'):
        receipts.append(copy(folder / name, str(pathlib.Path(run) / name)))
    for name in ('navigation.patch', 'driver.sha256', 'project.stub.e2e.ts'):
        if (folder / name).is_file():
            receipts.append(copy(folder / name, str(pathlib.Path(run) / name)))
if not receipts:
    raise SystemExit('UNKNOWN: no evidence files found')
for value, name in sorted(set(receipts)):
    print(f'{value}  {name}')
