import pathlib
import subprocess

work = pathlib.Path('${W4_SCRATCH_DIR:?}/page-first')
work.mkdir(exist_ok=False)
main = 'bcba0cb075ff26b6df2b0906d8777c59999e84fa'
page = '90e0b4e3764e119dfc6019a0a4a2afd9796a7b50'
base = 'fef4b2d41155ab8e90fc4c3564760300a3237f17'
merge = subprocess.run(['git', 'merge-tree', '--write-tree', '--name-only', f'--merge-base={base}', main, page], text=True, stdout=subprocess.PIPE)
if merge.returncode != 1:
    raise SystemExit(f'unexpected merge exit {merge.returncode}')
lines = merge.stdout.splitlines()
tree, *paths = lines[:lines.index('')]
if not paths:
    raise SystemExit('UNKNOWN: the merge output enumerated no conflicts')
(work / 'merge.log').write_text(merge.stdout)
(work / 'merge.tree').write_text(tree + '\n')
with (work / 'conflicts.tsv').open('w') as inventory:
    for path in paths:
        if '/__recordings__/' in path:
            exists = subprocess.run(['git', 'cat-file', '-e', f'{main}:{path}'], capture_output=True).returncode == 0
            print('recording' if exists else 'retired', path, sep='\t', file=inventory)
            continue
        source = subprocess.check_output(['git', 'show', f'{tree}:{path}'], text=True)
        destination = work / path
        destination.parent.mkdir(parents=True, exist_ok=True)
        destination.write_text(source)
        print('source', path, sep='\t', file=inventory)
print(f'{tree}: {len(paths)} paths')
