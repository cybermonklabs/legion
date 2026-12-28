from pathlib import Path
import hashlib
import json
import os
import re
import subprocess
import sys
import tarfile


checkout = Path(os.environ["QUOTE_WORKTREE"])
stage, archive = map(Path, sys.argv[1:])
seal = json.loads((stage / 'seal.json').read_text())

with tarfile.open(archive, 'r:*') as result:
    def read(name):
        path = 'w18-quote-final/' + name
        members = [member for member in result.getmembers() if member.name == path]
        if len(members) != 1 or not members[0].isfile():
            raise SystemExit(f'UNKNOWN: expected one ordinary archive member {path}')
        with result.extractfile(members[0]) as stream:
            return stream.read()
    source = read('source.txt').decode()
    generation = read('generated.patch')
    statuses = read('status.txt').decode()

base_pattern = re.search(r'^base=([a-f0-9]{40}) source_tree=([a-f0-9]{40})$', source, re.M)
tested_pattern = re.search(r'^tested_tree=([a-f0-9]{40})$', source, re.M)
if base_pattern is None or tested_pattern is None:
    raise SystemExit('UNKNOWN: the archive did not record the base, source and tested tree IDs')
base, source_tree = base_pattern.groups()
tested_tree, = tested_pattern.groups()
assert base == seal['base'] and source_tree == seal['sealed_source_tree'], source
assert hashlib.sha256(generation).hexdigest() in source.splitlines()[-1].split(), source

index = stage / 'tested.index'
assert not index.exists(), index
local = dict(os.environ, GIT_INDEX_FILE=str(index))

def git(*args, **kwargs):
    return subprocess.check_output(['git', '-C', str(checkout), *args], env=local, **kwargs)

git('read-tree', source_tree)
if generation:
    git('apply', '--cached', '--check', input=generation)
    git('apply', '--cached', input=generation)
actual = git('write-tree').decode().strip()
assert actual == tested_tree, (actual, tested_tree)
git('diff', '--cached', '--check', base)

with (stage / 'tested-tree.json').open('x') as output:
    json.dump({
        'base': base,
        'source_tree': source_tree,
        'tested_tree': tested_tree,
        'generated_patch_sha256': hashlib.sha256(generation).hexdigest(),
        'generated_changes': git('diff', '--name-status', source_tree, tested_tree).decode().splitlines(),
        'archived_status_lines': statuses.splitlines(),
    }, output, indent=2)
    output.write('\n')
print(source, end='')
print(statuses, end='')
