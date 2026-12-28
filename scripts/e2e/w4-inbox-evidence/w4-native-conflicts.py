import pathlib
import subprocess
import sys

base = 'fef4b2d41155ab8e90fc4c3564760300a3237f17'
main = 'bcba0cb075ff26b6df2b0906d8777c59999e84fa'
joint = 'a06910689d592621cedff9a212d1baf89ce7a0b2'
output = pathlib.Path(sys.argv[1])
output.mkdir(exist_ok=False)
merge = subprocess.run(['git', 'merge-tree', '--write-tree', '--name-only', f'--merge-base={base}', main, joint], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
(output / 'merge-tree.log').write_text(merge.stdout)
if merge.returncode != 1:
    raise SystemExit(f'Expected merge-tree exit 1, got {merge.returncode}')
lines = merge.stdout.splitlines()
tree = lines[0]
paths = lines[1:lines.index('')]
if not paths:
    raise SystemExit('UNKNOWN: git merge-tree reported no conflicted paths')
print(tree)

def show(revision, path):
    result = subprocess.run(['git', 'show', f'{revision}:{path}'], stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    if result.returncode == 0:
        return result.stdout
    if 'does not exist' in result.stderr or 'exists on disk, but not in' in result.stderr:
        return None
    raise SystemExit(result.stderr)

with (output / 'conflicts.tsv').open('w') as table:
    for path in paths:
        recording = '/__recordings__/' in path
        main_file = show(main, path)
        kind = 'retired-recording' if recording and main_file is None else 'recording' if recording else 'source'
        content = show(tree, path)
        count = 0 if content is None else sum(line.startswith('<<<<<<< ') for line in content.splitlines())
        print(kind, count, path, sep='\t', file=table)
        if kind == 'source' and content is not None:
            destination = output / path
            destination.parent.mkdir(parents=True, exist_ok=True)
            destination.write_text(content)
print(f'{len(paths)} conflicted paths; source and recording inventory: {output / "conflicts.tsv"}')
