#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
exec "${LEGION_TEST_PYTHON:-python3}" -IS - "$root" "$@" <<'PY'
import argparse
import ast
from collections import Counter
from functools import lru_cache, partial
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
EXECUTABLE = re.compile(TOOL)
BUN_EXECUTABLE = re.compile(r'\[?\s*' + TOOL + r'(?=\s*(?:[,\])]|$))')
TOOL_NAME = re.compile(r'''(git|jj)(?:Bin(?:ary)?|Executable|Program|Path)?["'`]?$''')
GO_ARGV = re.compile(r'append\s*\(\s*\[\s*\]\s*string\s*\{')
SUBCOMMAND = re.compile(r'[\w-]+')
REPOSITORY_OPTIONS = {'-C', '-R', '--git-dir', '--work-tree', '--repository'}
CONFIG_OPTIONS = {'-c', '--config', '--config-env', '--config-file'}
LITERALS = r'''"(?:[^"\\\r\n]|\\(?:\r\n|.))*"|'(?:[^'\\\r\n]|\\(?:\r\n|.))*'|`(?:[^`\\]|\\.)*`'''
TOKENS = re.compile(LITERALS + r'|[\[\](){},]', re.DOTALL)
OPEN_TOKENS = {'(': ')', '[': ']', '{': '}'}
REPOSITORY_TOKENS = re.compile(LITERALS + r'|[+()\[\]{}]', re.DOTALL)
JJ_REPOSITORY_OPTIONS = {'-R', '--repository'}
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
SOURCE_ROOT = Path(sys.argv[1])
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


def go_launch_key(call, tool, go_context):
    args = list(arguments(call, call.index('(')))
    argv = args[2 if go_context else 1:]
    if argv and (inline := GO_ARGV.match(argv[0])):
        argv = list(arguments(argv[0], inline.end() - 1))
    return command_key(tool, argv)


def bun_launch_key(args):
    command = args[0] if args else ''
    if command.startswith('{'):
        options = command
        command = spawn_property(options, 'cmd')
    elif command.startswith('['):
        options = args[1] if len(args) > 1 else ''
    else:
        options = positional_options(args[1:])
    executable = BUN_EXECUTABLE.match(command)
    if executable is None:
        return None
    tool = TOOL_NAME.search(executable[0])[1]
    argv = list(arguments(command, 0))[1:] if command.startswith('[') else positional_argv(args[1:])
    return command_key(tool, argv, options, javascript=True)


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


def javascript_launch_key(method, args):
    if method == 'bunSpawn':
        return bun_launch_key(args)
    if not args:
        return None
    if method in ('exec', 'execSync'):
        if not JS_LITERAL.fullmatch(args[0]):
            return None
        words = shell_words(args[0])
        executable = next(words, '')
        argv = [json.dumps(word, ensure_ascii=False) for word in words]
        options = args[1] if len(args) > 1 else ''
    else:
        executable = EXECUTABLE.fullmatch(args[0])
        if executable is None:
            return None
        tool = TOOL_NAME.search(executable[0])[1]
        return command_key(tool, positional_argv(args[1:]), positional_options(args[1:]), javascript=True)
    tool = executable.rsplit('/', 1)[-1]
    return command_key(tool, argv, options, javascript=True) if tool in ('git', 'jj') else None


@lru_cache(maxsize=1)
def javascript_calls(sources):
    compiler = os.environ.get('LEGION_SCAN_TYPESCRIPT') or SOURCE_ROOT / 'node_modules/typescript/lib/typescript.js'
    helper = SOURCE_ROOT / SCANNER / 'child-process.ts'
    result = subprocess.run(['bun', helper, compiler], check=True, stdout=subprocess.PIPE,
                            text=True, input=json.dumps(sources))
    return json.loads(result.stdout)


def javascript_hits(sources):
    if not sources:
        return
    calls = javascript_calls(tuple(sorted(sources.items())))
    if calls.keys() != sources.keys():
        raise ValueError('the TypeScript scanner did not account for every candidate file')
    for name, launches in calls.items():
        source = sources[name]
        seen = set()
        for start, end, method, args in launches:
            key = javascript_launch_key(method, args)
            occurrence = start, end, key
            if key is not None and occurrence not in seen:
                seen.add(occurrence)
                line = source.count('\n', 0, start) + 1
                yield name, line, key, ' '.join(source[start:end].split())


def unparenthesized(value):
    while value.startswith('(') and any(
        depth == 0 and token.end() == len(value)
        for token, depth in delimited_tokens(value, 0)
    ):
        value = value[1:-1].strip()
    return value


def dynamic_repository_concatenation(value):
    start = depth = 0
    parts = []
    for token in REPOSITORY_TOKENS.finditer(value):
        word = token[0]
        if word in OPEN_TOKENS:
            depth += 1
        elif word in OPEN_TOKENS.values():
            depth -= 1
        elif word == '+' and depth == 0:
            parts.append(value[start:token.start()].strip())
            start = token.end()
    return bool(parts) and any(
        not JS_LITERAL.fullmatch(part) for part in (*parts, value[start:].strip())
    )


def repository_value(arg, literal, attached, remaining, javascript):
    if attached is None:
        value = next(remaining, '')
    else:
        suffix = arg[literal.end():]
        if not attached and (concat := re.match(r'\s*\+\s*', suffix)):
            value = suffix[concat.end():]
        else:
            quote = literal[0][0]
            value = f'{quote}{attached}{quote}{suffix}'
    value = unparenthesized(value)
    if not JS_LITERAL.fullmatch(value):
        return '<dynamic>' if dynamic_repository_concatenation(value) else value
    if javascript and value.startswith('`') and '${' in value:
        interpolation = re.fullmatch(r'`\$\{\s*([$A-Za-z_][\w$.]*)\s*\}`', value)
        return interpolation[1] if interpolation else '<dynamic>'
    if '\\' not in value or (not javascript and value.startswith('`')):
        return json.dumps(value[1:-1])
    if not value.startswith('`') and not re.search(r'''\\(?:[^\\'"bfnrtvxu]|x(?![0-7][0-9a-fA-F]))''', value):
        try:
            return json.dumps(ast.literal_eval(value))
        except (SyntaxError, ValueError):
            pass
    return value


def command_key(tool, argv, options='', *, javascript=False):
    cwd = spawn_property(options, 'cwd')
    location = [f'cwd={cwd}'] if cwd else []

    subcommand = '<dynamic>'
    remaining = iter(argv)
    for arg in remaining:
        arg = unparenthesized(arg)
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
        option, equals, attached = word.partition('=')
        if (tool == 'jj' and not equals and word.startswith('-R')
                and (len(word) > 2 or arg[literal.end():].lstrip().startswith('+'))):
            option, equals, attached = '-R', '=', word[2:]
        repository_options = REPOSITORY_OPTIONS if subcommand == '<dynamic>' else JJ_REPOSITORY_OPTIONS
        if option in repository_options:
            value = repository_value(arg, literal, attached if equals else None, remaining, javascript)
            location.append(f'{option}={value}')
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
        return None, [], None
    matches = []
    if RETIRED.search(name):
        matches.append((name, 0, 'retired path', 'retired path'))
    if b'\0' in data:
        return None, matches, None
    scope = name.partition('/')[0]
    patterns = []
    if any(prefix in data for prefix in RETIRED_PREFIXES):
        patterns.append(RETIRED)
    if name.startswith(DAEMON_PREFIXES) and name.endswith('.go') and b'exec.Command' in data:
        patterns.append(GO)
    scan_javascript = (
        name.startswith(PLUGIN_PREFIXES) and name.endswith(('.ts', '.tsx', '.js', '.mjs', '.cjs'))
        and (b'git' in data or b'jj' in data) and (b'child_process' in data or b'spawn' in data)
    )
    if patterns or scan_javascript:
        source = data.decode('utf-8', errors='surrogateescape')
        for pattern in patterns:
            for match in pattern.finditer(source):
                if pattern is RETIRED:
                    witness = key = match[0]
                else:
                    executable = git_exec(source, match)
                    if executable is None:
                        continue
                    witness = command_text(source, match)
                    tool = TOOL_NAME.search(executable[0])[1]
                    key = go_launch_key(witness, tool, bool(match['context']))
                line = source.count('\n', 0, match.start()) + 1
                matches.append((name, line, key, ' '.join(witness.split())))
    return scope, matches, (name, source) if scan_javascript else None


def collect_findings(results):
    examined = Counter()
    seen = []
    sources = {}
    for scope, matches, child_source in results:
        if scope:
            examined[scope] += 1
        seen.extend(matches)
        if child_source is not None:
            name, source = child_source
            sources[name] = source
    missing = set(SCOPES) - examined.keys()
    if missing:
        raise ValueError(f'no text files in {", ".join(sorted(missing))}')
    seen.extend(javascript_hits(sources))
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
         'function read(exec: (value: string) => void) { exec("git status"); }\n'
         '''exec('git -C "/repo path" status', { cwd: dir });''', 'git status cwd=dir -C="/repo path"'),
        ('direct execSync', 'import { execSync } from "child_process";\n'
         'execSync(`jj --repository=/repo log&& echo done`);', 'jj log --repository="/repo"'),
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
        ('Bun import beside Node imports', 'import { spawn } from "bun";\n'
         'import { execFile } from "node:child_process";\nspawn(["git", "status"]);', 'git status'),
        ('Node namespace named Bun', 'import * as Bun from "node:child_process";\n'
         'function format(Bun: Logger) { Bun.spawn("git", ["status"]); }\n'
         'Bun.spawn("git", ["status"]);', 'git status'),
        ('Node spawn with a Git executable variable', 'import { spawnSync } from "node:child_process";\n'
         'const gitBin = "/usr/bin/git";\nspawnSync(gitBin, ["status"]);', 'git status'),
        ('redeclaration of a process alias', 'var run = require("child_process").exec;\n'
         'var run;\nrun("git status");', 'git status'),
        ('multiply initialized process alias', 'var run = require("node:child_process").exec;\n'
         'run("git --version");\nvar run = () => {};', 'git <dynamic>'),
        ('process alias with two possible methods', 'var run = require("node:child_process").execFile;\n'
         'var run = require("node:child_process").exec;\nrun("git status");', 'git status'),
        ('multiple process methods with the same key', 'var run = require("node:child_process").execSync;\n'
         'var run = require("node:child_process").exec;\nrun("git status");', 'git status'),
        ('dynamic Git directory', 'Bun.spawn(["git", "--git-dir=" + left + right, "status"]);',
         'git status --git-dir=<dynamic>'),
        ('dynamic Git directory in parentheses', 'Bun.spawn(["git", ("--git-dir=" + left + right), "status"]);',
         'git status --git-dir=<dynamic>'),
        ('dynamic Git working directory', 'Bun.spawn(["git", "-C", left + right, "status"]);',
         'git status -C=<dynamic>'),
        ('dynamic Git work tree', 'Bun.spawn(["git", "--work-tree=/prefix/" + leaf, "status"]);',
         'git status --work-tree=<dynamic>'),
        ('Bun launch within an inline script', 'run(["bun", "-e", `Bun.spawn(["git", "push"]);`]);', 'git push'),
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
            ('Bun.spawn(["jj", "config", "list", "--repository=fixtureDir"])', 'jj config --repository="fixtureDir"'),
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
        child_allowances = {}
        for index, (name, content, key) in enumerate(child_process_cases):
            case_path = child_source.with_name(f'child-process-control-{index}.ts')
            case_path.write_text(content + '\n')
            child_allowances[case_path.relative_to(root).as_posix(), key] = (1, name)
        commonjs_source = child_source.with_suffix('.cjs')
        commonjs_source.write_text(
            'var run = require("node:child_process").exec;\n'
            'var run = require("node:child_process").execFile;\nrun("git", ["status"]);\n'
        )
        commonjs_path = commonjs_source.relative_to(root).as_posix()
        for key in ('git <dynamic>', 'git status'):
            child_allowances[commonjs_path, key] = (1, 'multiply initialized CommonJS process alias')
        observed.clear()
        failed = scan(root, allowed, from_runfiles, observed.append)
        unexpected = {row.split('\t')[1].split(':')[0] for row in observed if row.startswith('unexpected\t')}
        expected = {path for path, _ in child_allowances}
        if failed != 1 or unexpected != expected:
            missing = [name for (path, _), (_, name) in child_allowances.items() if path not in unexpected]
            raise ValueError(f'wrong unallowed Node child process launches; missing {missing}, extra {sorted(unexpected - expected)}')
        observed.clear()
        if scan(root, {**allowed, **child_allowances}, from_runfiles, observed.append):
            raise ValueError('a Node child process launch used the wrong key:\n' + '\n'.join(observed))
        for (path, key), (_, name) in child_allowances.items():
            print(f'caught {name}: {key}')
        for path in expected:
            (root / path).unlink()
        child_source.write_text('''\
import { exec } from "node:child_process";
import * as child from "child_process";
import { exec as run } from "another-package";
import { promisify } from "node:util";
const execAsync = promisify(exec);
other.exec("git status");
other . exec("git status");
other.child.exec("git status");
run("git status");
exec("echo git status");
// child.exec("git status");
const example = 'exec("git status")';
function read(exec: (value: string) => void) { exec("git status"); }
{ const exec = format; exec("git status"); }
{ const child = other; child.exec("git status"); }
function relay(execAsync: (value: string) => void) { execAsync("git status"); }
''')
        observed.clear()
        if scan(root, allowed, from_runfiles, observed.append):
            raise ValueError('shadowed or unrelated exec calls were reported:\n' + '\n'.join(observed))
        print('ignored shadowed exec bindings and source examples')
        for tool, separate, attached, key in (
            ('git', '"--git-dir", "/test repo"', '"--git-dir=/test repo"', 'git status --git-dir="/test repo"'),
            ('git', '"--git-dir", repoDir', '"--git-dir=" + repoDir', 'git status --git-dir=repoDir'),
            ('git', '"--git-dir", repoDir', '`--git-dir=${repoDir}`', 'git status --git-dir=repoDir'),
            ('git', r'"--git-dir", "/a\x37"', '"--git-dir=/a7"', 'git status --git-dir="/a7"'),
            ('git', '"--work-tree", "/test tree"', '"--work-tree=/test tree"', 'git status --work-tree="/test tree"'),
            ('jj', '"-R", "/test repo"', '"-R/test repo"', 'jj status -R="/test repo"'),
            ('jj', '"-R", repoDir', '"-R" + repoDir', 'jj status -R=repoDir'),
        ):
            with_repository = {**allowed, (child_path, key): (1, 'use the fixture repository')}
            for option in (separate, attached):
                child_source.write_text(f'Bun.spawn(["{tool}", {option}, "status"]);\n')
                observed.clear()
                if scan(root, with_repository, from_runfiles, observed.append):
                    raise ValueError(f'equivalent repository option {option!r} changed the key:\n' + '\n'.join(observed))
            print(f'allowed both spellings of {key}')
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
