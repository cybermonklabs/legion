#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
exec "${LEGION_TEST_PYTHON:-python3}" -IS - "$root" "$@" <<'PY'
import argparse
from collections import Counter
from functools import partial
import json
import multiprocessing
import os
from pathlib import Path
import re
import shlex
import stat
import subprocess
import sys
import tempfile

SCOPES = ('packages', 'docs', 'deploy', 'scripts', '.github')
TOOL = r'''(?:"(?:[^"\n]*/)?(?:git|jj)"|'(?:[^'\n]*/)?(?:git|jj)'|`(?:[^`\n]*/)?(?:git|jj)`|(?:\w+\.)?(?:git|jj)(?:Bin(?:ary)?|Executable|Program|Path))'''
GO = re.compile(r'\bexec\.Command(?P<context>Context)?\s*\(\s*')
GO_EXECUTABLE = re.compile(r'\s*' + TOOL + r'(?=\s*[,)])')
TS = re.compile(r'\b(?:Bun\.)?spawn(?:Sync)?\s*\(\s*')
TS_EXECUTABLE = re.compile(r'\[?\s*' + TOOL + r'(?=\s*[,\])])')
TS_CMD_PROPERTY = re.compile(r'''\s*(?:cmd|"cmd"|'cmd')\s*:\s*''')
TOOL_NAME = re.compile(r'''(git|jj)(?:Bin(?:ary)?|Executable|Program|Path)?["'`]?$''')
GO_ARGV = re.compile(r'append\s*\(\s*\[\s*\]\s*string\s*\{')
SUBCOMMAND = re.compile(r'[\w-]+')
REPOSITORY_OPTIONS = {'-C', '-R', '--git-dir', '--work-tree', '--repository'}
CONFIG_OPTIONS = {'-c', '--config', '--config-env', '--config-file'}
LITERALS = r'''"(?:[^"\\\r\n]|\\(?:\r\n|.))*"|'(?:[^'\\\r\n]|\\(?:\r\n|.))*'|`(?:[^`\\]|\\.)*`'''
TOKENS = re.compile(LITERALS + r'|[\[\](){},]', re.DOTALL)
OPEN_TOKENS = {'(': ')', '[': ']', '{': '}'}
JJ_REPOSITORY_OPTIONS = {'-R', '--repository'}
CHILD_PROCESS_METHODS = {'execFile', 'execFileSync', 'exec', 'execSync'}
JS_IDENTIFIER = r'[A-Za-z_$][\w$]*'
JS_REFERENCE = rf'{JS_IDENTIFIER}(?:\s*\.\s*{JS_IDENTIFIER})*'
JS_DECLARATION = r'(?<![\w$.])(?:const|let|var)\s+'
JS_NAMESPACE = rf'(?:\*\s+as\s+)?({JS_IDENTIFIER})'
JS_NAMED_BINDINGS = r'\{[^}]*\}'
JS_MODULE = r"""(?P<quote>['"])(?:node:)?(?P<module>child_process|util)(?P=quote)"""
JS_LITERAL = re.compile(LITERALS, re.DOTALL)
RETIRED_TERMS = (
    'issue_bundle', 'idle_release_declines', 'workspace_no_reader_observations',
    'workspace_release_confirmations', 'workspace-work', 'workspace-work-result', 'read-unpushed',
    'read-unpushed-result', 'confirm_pod_release', 'confirm-pod-release', 'pod-release-confirmation',
    'pod-release-records', 'OriginTips', 'ReadWork', 'ReadAllWork', 'ReadReleaseWork', 'merged_heads',
    'a-pod-no-reader-can-read', 'workspace-kept', 'workspace-taken', 'workspace-no-reader',
    'podReleaseRecords', 'WorkspaceWorkReader', 'PodWorkspaceReader', 'deleted_clean', 'deleted_unread',
    'deleted_lost', 'deleted_read_refused', 'workspace-read', 'findPushedBranchHead',
)
RETIRED = re.compile(r'(?<![\w-])(?:' + '|'.join(RETIRED_TERMS) + r'|quietKept\w*)(?![\w-])')
RETIRED_PREFIXES = tuple(term.encode() for term in (*RETIRED_TERMS, 'quietKept'))
SCANNER = 'scripts/no-sandbox-git-reads/'
PLUGIN_PREFIXES = ('packages/pi-', 'packages/claude-envoy/', 'packages/envoy-client/')
DAEMON_PREFIXES = ('packages/daemon/', 'packages/envoy/cmd/listener/')


def js_pattern(pattern):
    return re.compile(rf'(?P<code>{pattern})|{LITERALS}|//[^\n]*|/\*.*?\*/', re.DOTALL)


JS_IMPORT = js_pattern(
    rf'(?<![\w$.])import\s+(?P<bindings>(?:{JS_IDENTIFIER}\s*,\s*)?'
    rf'(?:{JS_NAMED_BINDINGS}|{JS_NAMESPACE}))\s+from\s+{JS_MODULE}'
)
JS_MODULE_ASSIGNMENT = js_pattern(
    rf'{JS_DECLARATION}(?P<bindings>{JS_NAMED_BINDINGS}|{JS_IDENTIFIER})\s*=\s*'
    rf'(?:require|(?:await\s+)?import)\s*\(\s*{JS_MODULE}\s*\)'
    rf'(?:\s*\.\s*(?P<member>{JS_IDENTIFIER}))?'
)
JS_PROMISIFY = js_pattern(
    rf'{JS_DECLARATION}(?P<binding>{JS_IDENTIFIER})\s*=\s*(?P<wrapper>{JS_REFERENCE})\s*'
    rf'\(\s*(?P<callee>{JS_REFERENCE})\s*,?\s*\)'
)
JS_CALL = js_pattern(
    rf'(?<![\w$.])(?:(?P<wrapper>{JS_REFERENCE})\s*\(\s*(?P<wrapped>{JS_REFERENCE})\s*,?\s*\)\s*'
    rf'|(?P<callee>{JS_REFERENCE})\s*)\('
)


def js_matches(pattern, source):
    return (match for match in pattern.finditer(source) if match['code'])


def child_process_bindings(source):
    modules = {'child_process': {}, 'util': {}}
    for pattern, separator in ((JS_IMPORT, r'\s+as\s+'), (JS_MODULE_ASSIGNMENT, r'\s*:\s*')):
        for match in js_matches(pattern, source):
            module = match['module']
            bindings = modules[module]
            members = CHILD_PROCESS_METHODS if module == 'child_process' else {'promisify'}
            head, brace, names = match['bindings'].partition('{')
            member = match.groupdict().get('member')
            for entry in head.split(','):
                namespace = re.fullmatch(JS_NAMESPACE, entry.strip())
                if namespace and member is None:
                    for name in members:
                        bindings[f'{namespace[1]}.{name}'] = name
                elif namespace and member in members:
                    bindings[namespace[1]] = member
            if not brace:
                continue
            for entry in names.removesuffix('}').split(','):
                member, *alias = re.split(separator, entry.strip(), maxsplit=1)
                if member in members and (not alias or re.fullmatch(JS_IDENTIFIER, alias[0])):
                    bindings[alias[0] if alias else member] = member
    bindings = modules['child_process']
    if bindings and modules['util']:
        for match in js_matches(JS_PROMISIFY, source):
            wrapper = ''.join(match['wrapper'].split())
            callee = ''.join(match['callee'].split())
            if wrapper in modules['util'] and callee in bindings:
                bindings[match['binding']] = bindings[callee]
    return bindings, modules['util']


def git_files(root):
    result = subprocess.run(
        ['git', 'ls-files', '--cached', '--others', '--exclude-standard', '--deduplicate', '-z', '--', *SCOPES],
        cwd=root, check=True, stdout=subprocess.PIPE,
    )
    return (os.fsdecode(name) for name in result.stdout.split(b'\0') if name)


def raise_walk_error(error):
    raise error


def runfiles(root, source_links):
    yield from source_links
    for scope in SCOPES:
        for directory, subdirectories, names in os.walk(root / scope, onerror=raise_walk_error):
            relative = os.path.relpath(directory, root)
            subdirectories[:] = [name for name in subdirectories if f'{relative}/{name}' not in source_links]
            for name in names:
                path = f'{relative}/{name}'
                if path not in source_links:
                    yield path


def read_source(path, name, source_links):
    if source_links is not None:
        if name in source_links:
            return os.fsencode(source_links[name])
        info = path.stat()
    else:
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


def git_exec(source, match):
    if not match['context']:
        return GO_EXECUTABLE.match(source, match.end())
    start = source.find('(', match.start(), match.end())
    for token, depth in delimited_tokens(source, start):
        if depth == 1 and token[0] == ',':
            return GO_EXECUTABLE.match(source, token.end())
    return None


def git_spawn(source, match):
    start = match.end()
    if source[start:start + 1] != '{':
        return TS_EXECUTABLE.match(source, start)
    for token, depth in delimited_tokens(source, start):
        if depth == 1 and token[0] in ('{', ','):
            command = TS_CMD_PROPERTY.match(source, token.end())
            if command and (executable := TS_EXECUTABLE.match(source, command.end())):
                return executable
    return None


def command_text(source, match):
    start = source.rfind('(', match.start(), match.end())
    for token, depth in delimited_tokens(source, start):
        if depth == 0:
            return source[match.start():token.end()]
    return source[match.start():match.end()]


def arguments(source, start):
    begin = start + 1
    for token, depth in delimited_tokens(source, start):
        if depth == 0 or (depth == 1 and token[0] == ','):
            arg = source[begin:token.start()].strip()
            if arg:
                yield arg
            begin = token.end()


def spawn_property(options, name):
    if not options.startswith('{'):
        return ''
    for prop in arguments(options, 0):
        key, colon, value = prop.partition(':')
        if key.strip().strip('\'"') == name:
            return value.strip() if colon else name
    return ''


def positional_options(args):
    return next((arg for arg in args[:2] if arg.startswith('{')), '')


def positional_argv(args):
    return list(arguments(args[0], 0)) if args and args[0].startswith('[') else []


def launch_key(call, tool, *, go_context=None):
    args = list(arguments(call, call.index('(')))
    if go_context is not None:
        argv = args[2 if go_context else 1:]
        if argv and (inline := GO_ARGV.match(argv[0])):
            argv = list(arguments(argv[0], inline.end() - 1))
        return command_key(tool, argv)
    command = args[0] if args else ''
    if command.startswith('{'):
        options = command
        command = spawn_property(options, 'cmd')
    elif command.startswith('['):
        options = args[1] if len(args) > 1 else ''
    else:
        return command_key(tool, positional_argv(args[1:]), positional_options(args[1:]))
    argv = list(arguments(command, 0))[1:] if command.startswith('[') else []
    return command_key(tool, argv, options)


def shell_words(literal):
    escapes = {'n': '\n', 'r': '\r', 't': '\t'}
    command = re.sub(r'''\\([\\'"`nrt])''', lambda m: escapes.get(m[1], m[1]), literal[1:-1])
    words = shlex.shlex(command, posix=True, punctuation_chars=';&|()<>\n')
    words.whitespace = ' \t\r'
    words.whitespace_split = True
    try:
        for word in words:
            if word and all(char in words.punctuation_chars for char in word):
                break
            yield word
    except ValueError:
        return


def child_process_launches(source):
    bindings, promisifiers = child_process_bindings(source)
    if not bindings:
        return
    for match in js_matches(JS_CALL, source):
        callee = match['callee']
        if callee is None and ''.join(match['wrapper'].split()) in promisifiers:
            callee = match['wrapped']
        method = bindings.get(''.join(callee.split())) if callee is not None else None
        if not method or source[:match.start()].rstrip().endswith('.'):
            continue
        args = list(arguments(source, match.end() - 1))
        if not args or not JS_LITERAL.fullmatch(args[0]):
            continue
        if method in ('exec', 'execSync'):
            words = shell_words(args[0])
            executable = next(words, '')
            argv = [json.dumps(word, ensure_ascii=False) for word in words]
            options = args[1] if len(args) > 1 else ''
        else:
            executable = args[0][1:-1]
            argv = positional_argv(args[1:])
            options = positional_options(args[1:])
        tool = executable.rsplit('/', 1)[-1]
        if tool in ('git', 'jj'):
            yield match, command_key(tool, argv, options)


def command_key(tool, argv, options=''):
    cwd = spawn_property(options, 'cwd')
    location = [f'cwd={cwd}'] if cwd else []

    subcommand = '<dynamic>'
    remaining = iter(argv)
    for arg in remaining:
        literal = TOKENS.match(arg)
        if not literal or literal[0][0] not in '"\'`':
            if subcommand == '<dynamic>':
                break
            continue
        word = literal[0][1:-1]
        if not word.startswith('-'):
            if subcommand == '<dynamic>':
                if literal.end() != len(arg) or not SUBCOMMAND.fullmatch(word):
                    break
                subcommand = word
                if tool != 'jj':
                    break
            continue
        if word == '--' and subcommand != '<dynamic>':
            break
        option, equals, _ = word.partition('=')
        repository_options = REPOSITORY_OPTIONS if subcommand == '<dynamic>' else JJ_REPOSITORY_OPTIONS
        if option in repository_options:
            location.append(arg if equals else f'{option}={next(remaining, "")}')
        elif option in CONFIG_OPTIONS and not equals:
            next(remaining, None)
    return ' '.join((tool, subcommand, *location)).replace('\t', r'\t').replace('\n', r'\n').replace('\r', r'\r')


def inspect_file(name, *, root, source_links):
    path = root / name
    try:
        data = read_source(path, name, source_links)
    except FileNotFoundError:
        if source_links is not None:
            raise
        return None, []
    matches = []
    if RETIRED.search(name):
        matches.append((name, 0, 'retired path', 'retired path'))
    if b'\0' in data:
        return None, matches
    scope = name.partition('/')[0]
    patterns = []
    if any(prefix in data for prefix in RETIRED_PREFIXES):
        patterns.append(RETIRED)
    if name.startswith(DAEMON_PREFIXES) and name.endswith('.go') and b'exec.Command' in data:
        patterns.append(GO)
    scan_child_process = False
    if name.startswith(PLUGIN_PREFIXES) and name.endswith(('.ts', '.tsx', '.js', '.mjs', '.cjs')):
        if b'git' in data or b'jj' in data:
            if b'spawn' in data:
                patterns.append(TS)
            scan_child_process = b'child_process' in data
    if patterns or scan_child_process:
        source = data.decode('utf-8', errors='surrogateescape')
        child_positions = set()
        if scan_child_process:
            for match, key in child_process_launches(source):
                child_positions.add(match.start())
                line = source.count('\n', 0, match.start()) + 1
                witness = command_text(source, match)
                matches.append((name, line, key, ' '.join(witness.split())))
        for pattern in patterns:
            for match in pattern.finditer(source):
                if pattern is RETIRED:
                    witness = key = match[0]
                else:
                    if pattern is TS and match.start() in child_positions:
                        continue
                    executable = git_exec(source, match) if pattern is GO else git_spawn(source, match)
                    if executable is None:
                        continue
                    witness = command_text(source, match)
                    tool = TOOL_NAME.search(executable[0])[1]
                    key = launch_key(witness, tool, go_context=bool(match['context']) if pattern is GO else None)
                line = source.count('\n', 0, match.start()) + 1
                matches.append((name, line, key, ' '.join(witness.split())))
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


def hits(root, source_links, workers):
    files = runfiles(root, source_links) if source_links is not None else git_files(root)
    files = (name for name in files if not name.startswith(SCANNER))
    inspect = partial(inspect_file, root=root, source_links=source_links)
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
        if len(columns) != 4 or not all(column.strip() for column in columns):
            raise ValueError(f'{path}:{n}: expected path, match key, count and reason separated by tabs')
        name, match, count, reason = columns
        if match == '*' or not re.fullmatch(r'[1-9][0-9]*', count):
            raise ValueError(f'{path}:{n}: expected an exact key and a positive decimal count')
        key = name, match
        if key in allowed:
            raise ValueError(f'{path}:{n}: duplicate exception for {key}')
        allowed[key] = int(count), reason
    return allowed


def scan(root, allowed, from_runfiles, report=print, *, workers=1, source_links=None):
    examined, matches = hits(root, (source_links or {}) if from_runfiles else None, workers)
    unexpected = 0
    counts = Counter()
    for path, line, match, witness in matches:
        key = path, match
        counts[key] += 1
        limit, reason = allowed.get(key, (0, ''))
        accepted = counts[key] <= limit
        if not accepted:
            unexpected += 1
            reason = f'occurrence {counts[key]} exceeds allowed count {limit}' if limit else ''
        location = f'{path}:{line}' if line else path
        report(f'{"allowed" if accepted else "unexpected"}\t{location}\t{witness}\t{reason}')
    stale = {key for key, (limit, _) in allowed.items() if counts[key] < limit}
    for path, match in sorted(stale):
        limit, reason = allowed[path, match]
        report(f'stale\t{path}\t{match}\texpected {limit}, found {counts[path, match]}\t{reason}')
    report(f'{sum(examined.values())} text files across {len(examined)} roots; '
           f'{len(matches)} matches, {unexpected} not allowed, {len(stale)} stale allow rows')
    return int(bool(unexpected or stale))


def self_test(from_runfiles, source_root):
    clean = 'packages/daemon/internal/daemon/provision.go'
    provision_call = 'exec.Command("git", "-C", fixtureDir, "clone", url, dir)'
    provision_key = 'git clone -C=fixtureDir'
    plugin = 'packages/pi-shared/src/provision.ts'
    plugin_call = 'Bun.spawn(["git", "clone", url], {cwd: fixtureDir})'
    upgrade = 'packages/daemon/internal/daemon/sandbox_cutover_upgrade_test.go'
    history = read_allowlist(source_root / SCANNER / 'allow.txt')
    allowed = {key: value for key, value in history.items() if key[0] == upgrade}
    allowed[clean, provision_key] = (1, 'provision a new worktree')
    allowed[plugin, 'git clone cwd=fixtureDir'] = (1, 'provision the plugin test fixture')
    worker = 'packages/daemon/internal/daemon/composed_workflows_worker_live_test.go'
    allowed[worker, 'git rev-parse'] = (1, 'reads the worker test fixture revision')
    worker_call = 'exec.CommandContext(t.Context(), "git", "rev-parse", "--verify", "HEAD")'
    cases = (
        ('daemon Git status read', {
            'packages/daemon/internal/daemon/inspect.go': '\nexec.Command("git", "status")\n',
        }),
        ('Git status read with a nested Go context', {
            'packages/daemon/internal/daemon/inspect.go':
                '\nexec.CommandContext(wrap(withCancel(ctx)), "git", "status")\n',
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
        ('reintroduced branch-head helper', {
            'packages/pi-shared/src/read.ts': 'await findPushedBranchHead(branch, cwd);\n',
            'packages/another-package/src/read.ts': 'import { findPushedBranchHead } from "./helper";\n',
        }),
    )
    child_process_cases = (
        ('direct execFile', 'import { execFile } from "node:child_process";\n'
         'execFile("git", ["-C", dir, "status"], { cwd: work });', 'git status cwd=work -C=dir'),
        ('direct execFileSync', 'import { execFileSync } from "child_process";\n'
         'execFileSync("/bin/jj", ["--repository", repo, "log"]);', 'jj log --repository=repo'),
        ('multiline execFileSync after a regular expression', 'import { execFileSync } from "node:child_process";\n'
         "const marker = /'/;\nexecFileSync(\n  \"git\", [\"status\"], { cwd: fixtureDir });\nconst end = 'x';",
         'git status cwd=fixtureDir'),
        ('direct exec', 'import { exec } from "node:child_process";\n'
         '''exec('git -C "/repo path" status', { cwd: dir });''', 'git status cwd=dir -C="/repo path"'),
        ('direct execSync', 'import { execSync } from "child_process";\n'
         'execSync(`jj --repository=/repo log&& echo done`);', 'jj log "--repository=/repo"'),
        ('named import alias', 'import { execFile as run } from "node:child_process";\n'
         'run("git", ["status"]);', 'git status'),
        ('destructured require', 'const { execFileSync: run } = require("child_process");\n'
         'run("git", ["status"]);', 'git status'),
        ('destructured dynamic import', 'const { exec: run } = await import("node:child_process");\n'
         'run("jj log");', 'jj log'),
        ('namespace member', 'import * as child from "node:child_process";\n'
         'child . execFileSync("git", ["status"]);', 'git status'),
        ('default import member', 'import child, { spawn } from "child_process";\n'
         'child.execSync("git status");', 'git status'),
        ('require namespace member', 'const child = require("node:child_process");\n'
         'child.execFile("git", ["status"]);', 'git status'),
        ('promisified execFile', 'import { type ExecFileException, execFile } from "node:child_process";\n'
         'import { promisify } from "node:util";\nconst execFileAsync = promisify(execFile);\n'
         'await execFileAsync("jj", ["-R", cwd, ...args], { cwd });', 'jj <dynamic> cwd=cwd -R=cwd'),
        ('namespace promisify', 'import * as child from "node:child_process";\n'
         'import * as util from "util";\nconst run = util.promisify(child.exec);\n'
         'await run("git status");', 'git status'),
        ('inline promisify', 'import { execFile } from "node:child_process";\n'
         'import * as util from "node:util";\n'
         'await util.promisify(execFile)("git", ["status"]);', 'git status'),
        ('aliased promisify', 'import { exec as shell } from "child_process";\n'
         'import { promisify as toPromise } from "node:util";\nconst run = toPromise(shell);\n'
         'await run("jj log");', 'jj log'),
        ('alias with the spawn name', 'import { execFile as spawn } from "node:child_process";\n'
         'spawn("git", ["apply", "-C", "2"]);', 'git apply'),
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
        provision.write_text(f'cmd := {provision_call}\n')
        upgrade_source = root / upgrade
        upgrade_content = (source_root / upgrade).read_bytes()
        upgrade_source.write_bytes(upgrade_content)
        plugin_source = root / plugin
        plugin_source.parent.mkdir(parents=True)
        plugin_source.write_text(plugin_call + '\n')
        worker_source = root / worker
        worker_source.write_text(f'cmd := {worker_call}\n')
        observed = []
        if scan(root, allowed, from_runfiles, observed.append) or not any(
            s.startswith(f'allowed\t{clean}:1\t') for s in observed
        ):
            raise ValueError('the supported provisioning command was not enumerated and allowed')
        worker_source.write_text(f'ctx := t.Context()\ncmd := {worker_call.replace("t.Context()", "ctx")}\n')
        observed.clear()
        if scan(root, allowed, from_runfiles, observed.append):
            raise ValueError('binding the Go context to a variable changed the allowance:\n' + '\n'.join(observed))
        print(f'allowed the same Git command with a local context variable: {worker}')
        status = 'exec.Command("git", "status")'
        upgrade_source.write_bytes(upgrade_content + f'\nvar _ = {status}\n'.encode())
        observed.clear()
        if scan(root, allowed, from_runfiles, observed.append) != 1 or not any(
            s.startswith(f'unexpected\t{upgrade}:') and s.split('\t')[2] == status for s in observed
        ):
            raise ValueError('the historical upgrade test allowed a new Git command')
        print(f'caught added Git status in the historical upgrade test: {upgrade}')
        upgrade_source.write_bytes(upgrade_content)
        provision.write_text(f'cmd := {provision_call}\nvar _ = {provision_call}\n')
        observed.clear()
        if scan(root, allowed, from_runfiles, observed.append) != 1 or not any(
            s.startswith(f'unexpected\t{clean}:2\t{provision_call}\t') for s in observed
        ):
            raise ValueError('a duplicate Go provisioning command reused an existing exception')
        print(f'caught a second identical allowed Git command: {clean}')
        provision.write_text(f'cmd := {provision_call}\n')
        changed_call = provision_call.replace('fixtureDir', 'workerDir')
        provision.write_text(f'cmd := {changed_call}\n')
        observed.clear()
        if scan(root, allowed, from_runfiles, observed.append) != 1 or not any(
            s.startswith(f'unexpected\t{clean}:1\t{changed_call}\t') for s in observed
        ):
            raise ValueError('changing the Git -C option reused the original exception')
        print(f'caught changed Git -C working directory: {clean}')
        provision.write_text(f'cmd := {provision_call}\n')
        changed_call = plugin_call.replace('fixtureDir', 'workerDir')
        plugin_source.write_text(changed_call + '\n')
        observed.clear()
        if scan(root, allowed, from_runfiles, observed.append) != 1 or not any(
            s.startswith(f'unexpected\t{plugin}:1\t{changed_call}\t') for s in observed
        ):
            raise ValueError('changing the plugin working directory reused the original exception')
        print(f'caught changed Bun spawn working directory: {plugin}')
        plugin_source.write_text(plugin_call + '\n')
        for call, key in (
            ('Bun.spawn(["jj", "config", "list", "-R", fixtureDir])', 'jj config -R=fixtureDir'),
            ('Bun.spawn(["jj", "config", "list", "--repository=fixtureDir"])', 'jj config "--repository=fixtureDir"'),
            ('spawn("git", ["status"], { cwd: fixtureDir })', 'git status cwd=fixtureDir'),
        ):
            provision_allowed = dict(allowed)
            del provision_allowed[plugin, 'git clone cwd=fixtureDir']
            provision_allowed[plugin, key] = (1, 'use the fixture repository')
            plugin_source.write_text(call + '\n')
            observed.clear()
            if scan(root, provision_allowed, from_runfiles, observed.append):
                raise ValueError(f'expected exact key {key!r}:\n' + '\n'.join(observed))
            changed_call = call.replace('fixtureDir', 'otherDir')
            plugin_source.write_text(changed_call + '\n')
            observed.clear()
            if scan(root, provision_allowed, from_runfiles, observed.append) != 1 or not any(
                s.startswith(f'unexpected\t{plugin}:1\t{changed_call}\t') for s in observed
            ):
                raise ValueError(f'changed repository reused the allowance for {key!r}')
            print(f'caught changed repository for {key}')
        plugin_source.write_text(plugin_call + '\n')
        child_source = root / 'packages/pi-shared/src/child-process-control.ts'
        child_path = child_source.relative_to(root).as_posix()
        for name, content, key in child_process_cases:
            child_source.write_text(content + '\n')
            if scan(root, allowed, from_runfiles, observed.append) != 1:
                raise ValueError(f'{name}: the unallowed Node child process launch passed')
            observed.clear()
            if scan(root, {**allowed, (child_path, key): (1, name)}, from_runfiles, observed.append):
                raise ValueError(f'{name}: expected exact key {key!r}:\n' + '\n'.join(observed))
            print(f'caught {name}: {key}')
        child_source.write_text('''\
import { exec } from "node:child_process";
import * as child from "child_process";
import { exec as run } from "another-package";
other.exec("git status");
other . exec("git status");
other.child.exec("git status");
run("git status");
exec("echo git status");
// child.exec("git status");
const example = 'exec("git status")';
''')
        observed.clear()
        if scan(root, allowed, from_runfiles, observed.append):
            raise ValueError('unrelated exec calls or source examples were reported:\n' + '\n'.join(observed))
        print('ignored unrelated exec calls and source examples')
        child_source.unlink()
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
        source_links = {
            'docs/control-link.md': 'workspace-read.md',
            'docs/control-directory': '../workspace-read',
        }
        if not from_runfiles:
            (root / 'workspace-read').mkdir()
            (root / 'docs/control-link.md').symlink_to(source_links['docs/control-link.md'])
            (root / 'docs/control-directory').symlink_to(source_links['docs/control-directory'])
        observed.clear()
        if scan(root, allowed, from_runfiles, observed.append, source_links=source_links) != 1:
            raise ValueError('the old operation in source link targets was not found')
        for path in source_links:
            if not any(s.startswith(f'unexpected\t{path}:1\tworkspace-read\t') for s in observed):
                raise ValueError(f'the source link at {path} was not scanned')
            if not from_runfiles:
                (root / path).unlink()
        print('caught the retired targets of a source file link and a source directory link')
        if scan(root, allowed, from_runfiles, observed.append):
            raise ValueError('the known working tree stopped passing after the controls')
        observed.clear()
        inflated = {**allowed, (clean, provision_key): (2, 'old count')}
        if scan(root, inflated, from_runfiles, observed.append) != 1 or not any(
            s.startswith(f'stale\t{clean}\t{provision_key}\texpected 2, found 1\t') for s in observed
        ):
            raise ValueError('a mismatch with fewer occurrences did not fail the scan')
        print('caught a stale allow count')
    return 0


parser = argparse.ArgumentParser(description='Find sandbox inspection commands and retired records in Legion.')
parser.add_argument('root', type=Path)
parser.add_argument('--self-test', action='store_true')
parser.add_argument('--runfiles', action='store_true', help='read the declared Bazel runfiles tree')
parser.add_argument('--source-links', type=Path, help='declared source symlink targets from the Git index')
args = parser.parse_args()
try:
    if args.self_test:
        sys.exit(self_test(args.runfiles, args.root))
    if args.runfiles != bool(args.source_links):
        parser.error('--runfiles and --source-links are required together')
    source_links = json.loads(args.source_links.read_text()) if args.source_links is not None else None
    sys.exit(scan(args.root, read_allowlist(args.root / SCANNER / 'allow.txt'), args.runfiles,
                  workers=4, source_links=source_links))
except (OSError, ValueError, subprocess.CalledProcessError) as error:
    print(f'census could not run: {error}', file=sys.stderr)
    sys.exit(2)
PY
