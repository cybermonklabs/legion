import sys
import io
import os
import re
import tarfile
from pathlib import Path

old = Path(sys.argv[1])
new = Path('.git/regenerate-d57.tar.gz')
if new.exists():
    raise FileExistsError(new)

controls = '''
BASE_CONTROL = '] as const satisfies readonly DispatchToolSpec[]'
SPEC = '{name:"dispatch_zz_control",order:650,description:"single-file control",arguments:()=>({}),example:{}}'
TOOLS = 'packages/envoy/internal/dispatch/toolspec'
NEW = TOOLS + '/dispatch_tool_dispatch_zz_control_generated.go'
ASK = TOOLS + '/dispatch_tool_dispatch_ask_generated.go'
WHOAMI = TOOLS + '/dispatch_tool_dispatch_whoami_generated.go'

def command(w, *args, label):
    log = A / (label + '.log')
    with log.open('wb') as f:
        r = sp.run(args, cwd=w, stdout=f, stderr=sp.STDOUT)
    print(label, 'exit', r.returncode, 'sha256', hashlib.sha256(log.read_bytes()).hexdigest(), flush=True)
    return r.returncode, log.read_text(errors='replace')

def npm(w):
    assert command(w, '/work/bin/rt-npm-cache', 'bun', 'install', '--frozen-lockfile', '--ignore-scripts', label='install-' + w.name)[0] == 0

def generate(w, label):
    assert command(w/'packages/contracts', 'bun', 'run', 'gen:go', label=label)[0] == 0

def checkgo(w, label):
    return command(w/'packages/contracts', 'bun', 'run', 'check:go', label=label)

def insertion(w, want):
    f = w/shared
    before = f.read_text()
    assert before.count(BASE_CONTROL) == 1
    f.write_text(before.replace(BASE_CONTROL, '  ' + SPEC + ',\\n' + BASE_CONTROL))
    generate(w, 'insert-' + w.name)
    modified = git(w, 'diff', '--name-only', '--', TOOLS).decode().splitlines()
    untracked = git(w, 'ls-files', '--others', '--exclude-standard', '--', TOOLS).decode().splitlines()
    seen = set(modified + untracked)
    print('INSERT', w.name, sorted(seen), flush=True)
    assert seen == want, (seen, want)
    assert 'dispatch_zz_control' in (w/NEW).read_text()
    assert checkgo(w, 'insertion-check-' + w.name)[0] == 0
    f.write_text(before)
    generate(w, 'restore-' + w.name)
    assert not (w/NEW).exists()

b = tmp/'generator-baseline'
git(src,'worktree','add','-q','--detach',str(b),base)
npm(b)
insertion(b, {ASK, NEW})
assert checkgo(b, 'check-baseline-restored')[0] == 0
f = g/shared
before = f.read_text()
anchor = 'Check which identity and permissions Dispatch sees.'
assert before.count(anchor) == 1
f.write_text(before.replace(anchor, 'CONTROL ' + anchor))
rc, log = checkgo(g, 'stale-tool-source')
assert rc != 0 and 'dispatch_tool_dispatch_whoami_generated.go' in log, log
f.write_text(before)
assert checkgo(g, 'check-generator-restored')[0] == 0
insertion(g, {NEW})
assert checkgo(g, 'check-generator-clean')[0] == 0
assert not git(g, 'diff', '--name-only', '--', TOOLS)

npm(w)
expected_file = A/'main-tool-exports.json'
program = 'import * as api from "@legion/contracts/dispatch-tools"; console.log(JSON.stringify([Object.keys(api).sort(),api.dispatchToolSpecs]))'
for tree in (b, w):
    rc, log = command(tree/'packages/contracts', 'bun', '-e', program, label='read-catalogue-' + tree.name)
    assert rc == 0
    sizes = [len(group) for group in json.loads(log)]
    assert all(sizes), sizes
    print('CATALOGUE', tree.name, sizes, flush=True)
    if tree == b:
        expected_file.write_text(log)
    else:
        assert log == expected_file.read_text(), 'catalogue differs from main'
rc, log = command(w/'packages/contracts', 'bun', 'test', 'src/dispatch-tools.test.ts', label='catalogue-tests')
assert rc == 0 and any(row.endswith(' pass') and not row.strip().startswith('0 ') for row in log.splitlines()), log
'''
# The launcher makes /work/tmp writable by the non-root test user. Check it before extracting the input.
driver = b'''set -euo pipefail
: "${TMPDIR:=/work/tmp}"
test -d "$TMPDIR" && test -w "$TMPDIR"
exec python3 -u "$(dirname "$0")/probe.py"
'''
with tarfile.open(old, 'r:gz') as source, tarfile.open(new, 'w:gz', format=tarfile.PAX_FORMAT) as result:
    for member in source:
        if member.isdir():
            result.addfile(member)
            continue
        if not member.isfile() or Path(member.name).is_absolute() or '..' in Path(member.name).parts:
            raise ValueError(member.name)
        blob = source.extractfile(member).read()
        if member.name == 'driver.sh':
            blob = driver
        elif member.name == 'probe.py':
            original = b'd47049f41ef4d769d762e8f5d24868a91b3c4e59'
            pin = b'fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44'
            assert blob.count(original) == 1
            blob = blob.replace(original, pin) + b'\n' + controls.encode()
        member.size = len(blob)
        result.addfile(member, io.BytesIO(blob))
print(new.resolve())
