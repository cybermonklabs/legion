import sys
import copy
import hashlib
import io
import tarfile
from pathlib import Path

OLD = Path(sys.argv[1])
NEW = Path('.git/recut-route-text-registry-d57.tar.gz')
if NEW.exists():
    raise FileExistsError(NEW)

body = b'''
import hashlib
import json
import os
import subprocess
import tempfile
from pathlib import Path

BASE = '9cfd531a9788ef5fe31202c9890291a51169d6d4'
API = Path('packages/envoy/internal/dispatch/api')
SHARED = API / 'routes_table.go'
MAP = Path('tools/moves/registry/20261225053049-dispatch-route-text')
ROOT = Path.cwd()
INPUT = Path(__file__).parent
OUTPUT = Path('/work/route-output')
WORK = Path(tempfile.mkdtemp(dir='/work/tmp'))
UTC = dict(GIT_AUTHOR_NAME='Route text verification', GIT_AUTHOR_EMAIL='verification@example.invalid', GIT_COMMITTER_NAME='Route text verification', GIT_COMMITTER_EMAIL='verification@example.invalid')


def git(*args, **kw):
    return subprocess.run(['git', *args], check=True, stdout=subprocess.PIPE, **kw).stdout


def command(tag, *args, cwd=ROOT, input=None, env=None, status=0):
    proc = subprocess.run(args, cwd=cwd, input=input, env=env, capture_output=True)
    log = OUTPUT / (tag + '.log')
    combined = proc.stdout + proc.stderr
    log.write_bytes(combined)
    digest = hashlib.sha256(combined).hexdigest()
    print(tag, 'exit', proc.returncode, 'bytes', len(combined), 'sha256', digest, flush=True)
    good = proc.returncode == status if status is not None else proc.returncode != 0
    if not good:
        print(combined.decode(errors='replace'), flush=True)
        raise RuntimeError(tag)
    return proc.stdout, combined


assert git('rev-parse', 'HEAD').decode().strip() == BASE
assert not git('status', '--porcelain=v1')
source = (ROOT / SHARED).read_bytes()
git('apply', '--index', str(INPUT / 'map.diff'))
(ROOT / MAP / 'table').write_bytes((INPUT / 'table').read_bytes())
manifest = json.loads((ROOT / MAP / 'manifest.json').read_bytes())
stream, _ = command('split', *manifest['splitter'], cwd=ROOT / MAP, input=source)
entries = stream.split(b'\\0')
assert entries.pop() == b'' and len(entries) == 14
parts = []
for raw, chunk in zip(entries[::2], entries[1::2]):
    path = Path(raw.decode())
    assert path not in parts and path.parent == API and (path.name.startswith('route_text_') or path == SHARED)
    parts.append(path)
    (ROOT / path).write_bytes(chunk)
assert parts[-1] == SHARED and len(parts) == 7
joined, _ = command('join', *manifest['joiner'], cwd=ROOT / MAP, input=stream)
assert joined.split(b'\\0', 1)[0] == source, 'rejoined source differs'
print('JOIN', len(source), hashlib.sha256(source).hexdigest(), flush=True)

search = ROOT / API / 'route_text_search.go'
body = search.read_bytes()
anchor = b'by BM25, or, where the database'
assert body.count(anchor) == 1

git('add', '--', str(MAP), *(str(path) for path in parts))
fixed = git('write-tree').decode().strip()
commit = git('commit-tree', fixed, '-p', BASE, '-m', 'Verify a private route-text projection after module composition', env={**os.environ, **UTC}).decode().strip()
search.write_bytes(body.replace(anchor, b'CONTROL ' + anchor))
git('add', '--', str(search.relative_to(ROOT)))
mutant = git('commit-tree', git('write-tree').decode().strip(), '-p', BASE, '-m', 'Add deliberate route description change', env={**os.environ, **UTC}).decode().strip()
search.write_bytes(body)
git('add', '--', str(search.relative_to(ROOT)))
assert git('write-tree').decode().strip() == fixed
(OUTPUT / '13792-after-10759.patch').write_bytes(git('diff', '--binary', '--full-index', BASE, commit))
(OUTPUT / 'binding.json').write_text(json.dumps({'base': BASE, 'commit': commit, 'tree': fixed, 'parts': [str(path) for path in parts]}, indent=2) + '\\n')
for label, head, exit_status in [('move-control', mutant, None), ('move-clean', commit, 0)]:
    checkout = WORK / label
    git('worktree', 'add', '--quiet', '--detach', str(checkout), head)
    assert git('-C', str(checkout), 'rev-parse', 'HEAD').decode().strip() == head
    args = {**os.environ, 'REGISTRY_BASE_SHA': BASE, 'REGISTRY_HEAD_SHA': head, 'REGISTRY_MODE': 'head'}
    _, log = command(label, 'go', '-C', 'tools', 'test', '-count=1', '-v', './moves/registry', '-run', '^TestRegistryMoves$', cwd=checkout, env=args, status=exit_status)
    if exit_status is None:
        assert b'the head differs from what the map makes of the merge base' in log, log
    else:
        assert ('checked registry maps [20261225053049-dispatch-route-text] at ' + commit).encode() in log, log
'''

rename = {
    'writeScope':'WriteScope', 'scopeProject':'ScopeProject', 'scopeSession':'ScopeSession',
    'scopeDeployment':'ScopeDeployment', 'scopeProjectInBody':'ScopeProjectInBody', 'scopeNoWrite':'ScopeNoWrite',
    'idRoute':'IDRoute', 'idRoute.resolves':'resolves', 'routeScopeSet':'Scopes', 'scopeRule':'ScopeRule',
    'noScopeRule':'NoScopeRule', 'controllerRule':'ControllerRule', 'scopeRule.String':'ScopeRule.String',
}
removed = {'routeRegistry', 'declareRoute', 'rowRegistry', 'declareRow', 'WriteRouteIndex'}
new_before_rows = ['registeredDecl', 'registeredRow', 'routeRegistries.sortedDeclarations', 'server.registeredRows']
with tarfile.open(OLD, 'r:gz') as source:
    data = source.extractfile('rt.table').read().decode()
    patch = source.extractfile('13792-map.diff').read()
lines = []
for line in data.splitlines():
    if line.startswith('- '):
        name = line[2:]
        if name in removed:
            continue
        if name == 'server.routeRows':
            lines += ['- ' + declaration for declaration in new_before_rows]
        line = '- ' + rename.get(name, name)
    lines.append(line)
table = ('\n'.join(lines) + '\n').encode()
with tarfile.open(NEW, 'w:gz') as archive:
    for name, blob in [('recut.py', body), ('table', table), ('map.diff', patch)]:
        entry = tarfile.TarInfo(name)
        entry.size = len(blob)
        archive.addfile(entry, io.BytesIO(blob))
print(hashlib.sha256(NEW.read_bytes()).hexdigest(), NEW)
