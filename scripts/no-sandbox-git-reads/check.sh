#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
exec "${LEGION_TEST_PYTHON:-python3}" -IS - "$root" "$@" <<'PY'
import argparse
from collections import Counter
from functools import partial
import multiprocessing
import os
from pathlib import Path
import re
import stat
import subprocess
import sys
import tempfile

SCOPES = ('packages', 'docs', 'deploy', 'scripts', '.github')
TOOL = r'''(?:"(?:[^"\n]*/)?(?:git|jj)"|'(?:[^'\n]*/)?(?:git|jj)'|`(?:[^`\n]*/)?(?:git|jj)`|(?:\w+\.)?(?:git|jj)(?:Bin(?:ary)?|Executable|Program|Path))'''
CONTEXT = r'(?:[^(),]|\([^()]*\))+'
GO = re.compile(r'\b(?:exec\.Command\s*\(|exec\.CommandContext\s*\(\s*' + CONTEXT + r',)\s*' + TOOL + r'(?=\s*[,\)])')
TS = re.compile(r'\b(?:Bun\.)?spawn(?:Sync)?\s*\(\s*')
TS_EXECUTABLE = re.compile(r'\[?\s*' + TOOL + r'(?=\s*[,\])])')
TS_CMD_PROPERTY = re.compile(r'''\s*(?:cmd|"cmd"|'cmd')\s*:\s*''')
TOKENS = re.compile(r'''"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|`[^`]*`|[\[\](){},]''', re.DOTALL)
OPEN_TOKENS = {'(': ')', '[': ']', '{': '}'}
RETIRED_TERMS = (
    'issue_bundle', 'idle_release_declines', 'workspace_no_reader_observations',
    'workspace_release_confirmations', 'workspace-work', 'workspace-work-result', 'read-unpushed',
    'read-unpushed-result', 'confirm_pod_release', 'confirm-pod-release', 'pod-release-confirmation',
    'pod-release-records', 'OriginTips', 'ReadWork', 'ReadAllWork', 'ReadReleaseWork', 'merged_heads',
    'a-pod-no-reader-can-read', 'workspace-kept', 'workspace-taken', 'workspace-no-reader',
    'podReleaseRecords', 'WorkspaceWorkReader', 'PodWorkspaceReader', 'deleted_clean', 'deleted_unread',
    'deleted_lost', 'deleted_read_refused', 'workspace-read',
)
RETIRED = re.compile(r'(?<![\w-])(?:' + '|'.join(RETIRED_TERMS) + r'|quietKept\w*)(?![\w-])')
RETIRED_PREFIXES = tuple(term.encode() for term in (*RETIRED_TERMS, 'quietKept'))
SCANNER = 'scripts/no-sandbox-git-reads/'
PLUGIN_PREFIXES = ('packages/pi-', 'packages/claude-envoy/', 'packages/envoy-client/')
DAEMON_PREFIXES = ('packages/daemon/', 'packages/envoy/cmd/listener/')


def git_files(root):
    result = subprocess.run(
        ['git', 'ls-files', '--cached', '--others', '--exclude-standard', '--deduplicate', '-z', '--', *SCOPES],
        cwd=root, check=True, stdout=subprocess.PIPE,
    )
    return (os.fsdecode(name) for name in result.stdout.split(b'\0') if name)


def raise_walk_error(error):
    raise error


def runfiles(root):
    for scope in SCOPES:
        for directory, subdirectories, names in os.walk(root / scope, onerror=raise_walk_error):
            relative = os.path.relpath(directory, root)
            for name in names:
                yield f'{relative}/{name}'
            for name in subdirectories:
                if os.path.islink(os.path.join(directory, name)):
                    yield f'{relative}/{name}'


def read_source(path, name, from_runfiles):
    info = path.lstat()
    if stat.S_ISLNK(info.st_mode):
        target = path.readlink()
        if from_runfiles and target.as_posix().endswith('/' + name):
            path = path.parent / target
            info = path.lstat()
        if stat.S_ISLNK(info.st_mode):
            return os.fsencode(path.readlink())
    if not stat.S_ISREG(info.st_mode):
        raise ValueError(f'not a readable regular file: {path}')
    if info.st_size <= 8192:
        return path.read_bytes()
    with path.open('rb') as source:
        prefix = source.read(8192)
        if b'\0' in prefix:
            return prefix
        return prefix + source.read()


def delimited_tokens(source, start):
    pending = []
    for token in TOKENS.finditer(source, start):
        value = token[0]
        if value in OPEN_TOKENS:
            pending.append(OPEN_TOKENS[value])
        elif value in (')', ']', '}'):
            if not pending or pending.pop() != value:
                break
        yield token, len(pending)
        if not pending:
            break


def git_spawn(source, match):
    start = match.end()
    if source[start:start + 1] != '{':
        return TS_EXECUTABLE.match(source, start) is not None
    for token, depth in delimited_tokens(source, start):
        if depth == 1 and token[0] in ('{', ','):
            command = TS_CMD_PROPERTY.match(source, token.end())
            if command and TS_EXECUTABLE.match(source, command.end()):
                return True
    return False


def command_text(source, match):
    start = source.find('(', match.start(), match.end())
    for token, depth in delimited_tokens(source, start):
        if depth == 0:
            return source[match.start():token.end()]
    return source[match.start():match.end()]


def inspect_file(name, *, root, from_runfiles):
    path = root / name
    try:
        data = read_source(path, name, from_runfiles)
    except FileNotFoundError:
        if from_runfiles:
            raise
        return None, []
    matches = []
    if RETIRED.search(name):
        matches.append((name, 0, 'retired path'))
    if b'\0' in data:
        return None, matches
    scope = name.partition('/')[0]
    patterns = []
    if any(prefix in data for prefix in RETIRED_PREFIXES):
        patterns.append(RETIRED)
    if name.startswith(DAEMON_PREFIXES) and name.endswith('.go') and b'exec.Command' in data:
        patterns.append(GO)
    if name.startswith(PLUGIN_PREFIXES) and name.endswith(('.ts', '.tsx', '.js', '.mjs', '.cjs')):
        if b'spawn' in data and (b'git' in data or b'jj' in data):
            patterns.append(TS)
    if patterns:
        source = data.decode('utf-8', errors='surrogateescape')
        for pattern in patterns:
            for match in pattern.finditer(source):
                if pattern is TS and not git_spawn(source, match):
                    continue
                line = source.count('\n', 0, match.start()) + 1
                witness = match[0] if pattern is RETIRED else command_text(source, match)
                matches.append((name, line, ' '.join(witness.split())))
    return scope, matches


def collect_findings(results):
    examined = Counter()
    seen = []
    for scope, matches in results:
        if scope:
            examined[scope] += 1
        seen.extend(matches)
    missing = set(SCOPES) - examined.keys()
    if missing:
        raise ValueError(f'no text files in {", ".join(sorted(missing))}')
    return examined, sorted(seen)


def hits(root, from_runfiles, workers):
    files = runfiles(root) if from_runfiles else git_files(root)
    files = (name for name in files if not name.startswith(SCANNER))
    inspect = partial(inspect_file, root=root, from_runfiles=from_runfiles)
    if workers == 1:
        return collect_findings(map(inspect, files))
    with multiprocessing.get_context('fork').Pool(workers) as pool:
        return collect_findings(pool.imap_unordered(inspect, files, chunksize=128))


def read_allowlist(path):
    allowed = {}
    for n, line in enumerate(path.read_text().splitlines(), 1):
        if not line.strip() or line.startswith('#'):
            continue
        columns = line.split('\t')
        if len(columns) != 3 or not all(columns):
            raise ValueError(f'{path}:{n}: expected path, match and reason separated by tabs')
        key = tuple(columns[:2])
        if key in allowed:
            raise ValueError(f'{path}:{n}: duplicate exception for {key}')
        allowed[key] = columns[2]
    return allowed


def scan(root, allowed, from_runfiles, report=print, *, workers=1):
    examined, matches = hits(root, from_runfiles, workers)
    unexpected = 0
    used = set()
    for path, line, match in matches:
        key = (path, match) if (path, match) in allowed else (path, '*')
        reason = allowed.get(key)
        if reason is None:
            unexpected += 1
        else:
            used.add(key)
        location = f'{path}:{line}' if line else path
        report(f'{"allowed" if reason else "unexpected"}\t{location}\t{match}\t{reason or ""}')
    stale = allowed.keys() - used
    for path, match in sorted(stale):
        report(f'stale\t{path}\t{match}\t{allowed[path, match]}')
    report(f'{sum(examined.values())} text files across {len(examined)} roots; '
           f'{len(matches)} matches, {unexpected} not allowed, {len(stale)} unused allow rows')
    return int(bool(unexpected or stale))


def self_test(from_runfiles):
    clean = 'packages/daemon/internal/daemon/provision.go'
    plugin = 'packages/pi-shared/src/provision.ts'
    plugin_call = 'Bun.spawn(["git", "clone", url], {cwd: fixtureDir})'
    allowed = {
        (clean, 'exec.Command("git", "clone", url, dir)'): 'provision a new worktree',
        (plugin, plugin_call): 'provision the plugin test fixture',
    }
    cases = (
        ('daemon Git status read', {
            'packages/daemon/internal/daemon/inspect.go': '\nexec.Command("git", "status")\n',
        }),
        ('daemon record', {
            'packages/daemon/internal/record/bundle.go': 'const issueBundle = "issue_bundle"\n',
        }),
        ('old CLI and guide', {
            'packages/daemon/cmd/legion/commands.go': 'Use: "confirm-pod-release"\n',
            'docs/kubernetes/a-pod-no-reader-can-read.md': '# Removed guide\n',
        }),
        ('multiline Go and plugin launches', {
            'packages/envoy/cmd/listener/start.go': '\nexec.CommandContext(testContext(t),\n\t"/bin/jj", "status")\n',
            'packages/pi-shared/src/read.ts': "Bun.spawnSync({\n  cmd: ['/bin/git', 'status']\n});\n",
        }),
        ('object-style plugin launch with cmd after cwd', {
            'packages/pi-shared/src/read.ts': "Bun.spawnSync({cwd: dir, cmd: ['git', 'status']});\n",
        }),
    )
    with tempfile.TemporaryDirectory(prefix='no-sandbox-git-reads-') as scratch:
        root = Path(scratch)
        if not from_runfiles:
            subprocess.run(['git', 'init', '-q', '--template=', str(root)], check=True)
        for scope in SCOPES:
            (root / scope).mkdir()
            (root / scope / 'control.txt').write_text('A file in the scan domain.\n')
        provision = root / clean
        provision.parent.mkdir(parents=True)
        provision.write_text('cmd := exec.Command("git", "clone", url, dir)\n')
        plugin_source = root / plugin
        plugin_source.parent.mkdir(parents=True)
        plugin_source.write_text(plugin_call + '\n')
        observed = []
        if scan(root, allowed, from_runfiles, observed.append) or not any(
            s.startswith(f'allowed\t{clean}:1\t') for s in observed
        ):
            raise ValueError('the supported provisioning command was not enumerated and allowed')
        changed_call = plugin_call.replace('fixtureDir', 'workerDir')
        plugin_source.write_text(changed_call + '\n')
        observed.clear()
        if scan(root, allowed, from_runfiles, observed.append) != 1 or not any(
            s.startswith(f'unexpected\t{plugin}:1\t{changed_call}\t') for s in observed
        ):
            raise ValueError('changing the plugin working directory reused the original exception')
        print(f'caught changed Bun spawn options: {plugin}')
        plugin_source.write_text(plugin_call + '\n')
        for name, files in cases:
            for path, content in files.items():
                p = root / path
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_text(content)
            observed.clear()
            failed = scan(root, allowed, from_runfiles, observed.append)
            paths = {line.split('\t')[1].split(':')[0] for line in observed if line.startswith('unexpected\t')}
            if failed != 1 or paths != files.keys():
                raise ValueError(f'{name}: unexpected paths {sorted(paths)}, expected {sorted(files)}')
            print(f'caught {name}: {", ".join(sorted(paths))}')
            for path in files:
                (root / path).unlink()
        alias = root / 'docs/control-link.md'
        if from_runfiles:
            staged = root / 'declared' / alias.relative_to(root)
            staged.parent.mkdir(parents=True)
            staged.symlink_to('workspace-read.md')
            alias.symlink_to(staged)
        else:
            alias.symlink_to('workspace-read.md')
        observed.clear()
        if scan(root, allowed, from_runfiles, observed.append) != 1 or not any(
            s.startswith('unexpected\tdocs/control-link.md:1\tworkspace-read\t') for s in observed
        ):
            raise ValueError('the old operation in a link target was not found')
        print('caught the retired link target: docs/control-link.md')
        alias.unlink()
        if scan(root, allowed, from_runfiles, observed.append):
            raise ValueError('the known working tree stopped passing after the controls')
        observed.clear()
        expired = (clean, 'exec.Command("git", "status")')
        if scan(root, {**allowed, expired: 'an obsolete exception'}, from_runfiles, observed.append) != 1 or not any(
            s.startswith(f'stale\t{clean}\t{expired[1]}\t') for s in observed
        ):
            raise ValueError('an unused allow row did not fail the scan')
        print('caught an unused allow row')
    return 0


parser = argparse.ArgumentParser(description='Find sandbox inspection commands and retired records in Legion.')
parser.add_argument('root', type=Path)
parser.add_argument('--self-test', action='store_true')
parser.add_argument('--runfiles', action='store_true', help='read the declared Bazel runfiles tree')
args = parser.parse_args()
try:
    if args.self_test:
        sys.exit(self_test(args.runfiles))
    sys.exit(scan(args.root, read_allowlist(args.root / SCANNER / 'allow.txt'), args.runfiles, workers=4))
except (OSError, ValueError, subprocess.CalledProcessError) as error:
    print(f'census could not run: {error}', file=sys.stderr)
    sys.exit(2)
PY
