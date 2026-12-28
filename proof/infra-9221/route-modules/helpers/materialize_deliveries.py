import hashlib
import json
import os
import subprocess
import tarfile
import tempfile
from pathlib import Path

ROOT = Path.cwd()
STATE = ROOT / '.git'
SOURCE = 'fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44'
MAIN = '9cfd531a9788ef5fe31202c9890291a51169d6d4'
ARCHIVE = STATE / 'regenerate-d57-results.tar.gz'
DIGEST = '000da86de9e88a6d8b911d0134c80ee761baa85ae31fc959437560e7f1b83fd8'
TOOLS = 'packages/envoy/internal/dispatch/toolspec/'
SUBJECTS = {
    '13791': ('90cc34a7103ba54529b8c5006b96a19634a7c30b', 'c84c7a2a9b7ff859b477469656195f89e5aed4141fdfa693b0dbd1ad9fbce054', {TOOLS + f'dispatch_tool_dispatch_{name}_generated.go' for name in ('comment', 'issue_update', 'read')}),
    '14237': ('e093def7594304306f0e9001cf2291721d32f425', '3facd4cf03e7a67f295bd9cf47ff3790d213864b3b838bdf04497ba98885873b', {'packages/contracts/src/dispatch-tools.ts'}),
}


def git(*arguments, expect=(0,), **kwargs):
    p = subprocess.run(['git', *arguments], check=False, capture_output=True, **kwargs)
    if p.returncode not in expect:
        raise SystemExit(f'git {arguments} returned {p.returncode}: {p.stderr.decode(errors="replace")}')
    return p.stdout


def shape(a, b):
    return set(git('diff', '--name-only', '--no-renames', a, b).decode().splitlines())


assert hashlib.sha256(ARCHIVE.read_bytes()).hexdigest() == DIGEST
assert not git('status', '--porcelain=v1')
with tempfile.TemporaryDirectory(dir=STATE, prefix='proof-index-') as folder, tarfile.open(ARCHIVE, 'r:gz') as evidence:
    for name in ('stale-tool-source', 'insertion-check-generator', 'catalogue-tests'):
        log = evidence.extractfile('route-output/' + name + '.log').read().decode()
        print(name, *([row for row in log.splitlines() if 'stale' in row or ' pass' in row or ' fail' in row]), sep='\n')
    out = {}
    cases = {}
    for number, (head, digest, expected) in SUBJECTS.items():
        patch = evidence.extractfile(f'route-output/{number}.patch').read()
        assert hashlib.sha256(patch).hexdigest() == digest
        env = {**os.environ, 'GIT_INDEX_FILE': str(Path(folder) / f'{number}.index')}
        git('read-tree', MAIN, env=env)
        git('apply', '--cached', '--check', input=patch, env=env)
        git('apply', '--cached', input=patch, env=env)
        tree = git('write-tree', env=env).decode().strip()
        names = shape(MAIN, tree)
        assert names and not names.intersection(shape(SOURCE, MAIN)), 'the generated postimage overlaps the base change'
        comparison, *conflicts = git('merge-tree', '--write-tree', '--name-only', '--no-messages', head, MAIN, expect=(1,)).decode().splitlines()
        assert set(conflicts) == expected, (number, conflicts)
        resolution = shape(comparison, tree)
        unconflicted = sorted(resolution.difference(expected))
        details = {path: git('diff', '--stat', comparison, tree, '--', path).decode() for path in unconflicted}
        print(f'{number}: tree {tree}, {len(names)} changed paths, {len(conflicts)} conflicts, {len(unconflicted)} differences outside conflict paths')
        for path in unconflicted:
            print(path, details[path].strip())
        cases[number] = (head, tree, unconflicted)
        out[number] = {'input_sha256': digest, 'base': MAIN, 'worker_base': SOURCE, 'branch_head': head, 'candidate_tree': tree, 'automatic_merge_tree': comparison, 'conflicts': conflicts, 'changed_paths': sorted(names), 'differences_outside_conflicts': details}
    (STATE / 'delivery-tree-comparison.json').write_text(json.dumps(out, indent=2) + '\n')
