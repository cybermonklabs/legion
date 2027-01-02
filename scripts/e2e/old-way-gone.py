#!/usr/bin/env python3
"""Show that the code of Legion v1 is gone from the source tree and the worker image. It changes nothing."""

import argparse
import contextlib
import io
import json
import os
import pathlib
import re
import subprocess
import sys
import tarfile
import tempfile

DAEMON = 'packages/daemon/'
INTERNAL = DAEMON + 'internal/'
API = INTERNAL + 'api/'
SUPERVISE = INTERNAL + 'supervise/'
CLAUDE = 'packages/claude-envoy/'
SHARED = 'packages/pi-shared/src/'
PI = 'packages/pi-legion/'
CONTRACTS = 'packages/contracts/'
EVERYWHERE = re.compile('')
SCRIPTS = re.compile(r'(packages|plugins)/.*\.[cm]?[jt]sx?$')
LEFT_OUT = {says: re.compile(rule) for says, rule in {
    'changelogs': r'(^|/)CHANGELOG\.md$', 'change notes': r'/\.changes/', 'database migrations': r'/store/migrations/',
    'plans, research and pages on rollbacks': r'^docs/(plans|superpowers|research|rollbacks)/',
    'this script and its page': r'^scripts/e2e/(docs/)?old-way-gone\.(py|md)$'}.items()}
TESTS = re.compile(r'_test\.go$|\.test\.ts$|(^|/)(testdata|fixtures|tests|\w*test)/')
PROGRAM = 'opt/legion/bin/legion'
DEBIAN = 'etc/debian_version'
ROUTE = re.compile(r'"(GET|HEAD|POST|PUT|PATCH|DELETE|OPTIONS) ([^"\n]*)"(?:\s*\+\s*([\w.]+))?')
CONSTANT = re.compile(r'^\s*(?:const )?(\w+)\s+= "(/[^"]*)"', re.M)
TABLE = re.compile(r'\[\]route\{\n(.*?)^\t\}', re.M | re.S)
SERVED = re.compile(r'\b(?:mux\.Handle|\w+\.HandleFunc)\(([^,\n]+),')
CALL = re.compile(r'["`](/legion/v1/[^"`?$]+)')
NO_ROUTE = '"/", s.noRoute}'
STATE = 'GET /legion/v1/state'
KEPT = {STATE, 'GET /legion/v1/issues/{key}/record', 'GET /healthz', 'GET /readyz', 'GET /stream', *(f'POST /legion/v1/{path}' for path in (
    'claims/register', 'grants', 'controller/secret', 'controller/github-credential', 'controller/notice', 'claims/fresh-session', 'claims/compact',
    'claims/cancel-turn', 'agents/stop', 'agents/retry', 'issues/pod-update', 'issues/retry', 'issues/pod-delete', 'intake/replay',
    'intake/discard', 'project/pause', 'project/resume', 'project/p0-bound', 'project/p0-bound/clear', 'checks/reschedule'))}
OPERATOR = '/legion/v1/operator/'
PI_FILES = re.compile(rf'{PI}(src|extensions|preload)/')
KEPT_PI_FILES = {PI + 'extensions/legion.ts', PI + 'preload/not-dumpable.ts', *(f'{PI}src/{name}.ts' for name in (
    'classify', 'controller-session', 'host-stop', 'model-fallback', 'repository-skills', 'role-skills', 'session-title', 'tools', 'turn-end'))}
OPERATIONS = re.compile(r'^const OPERATIONS\b(.*?);$', re.M | re.S)
NAMES_OPERATIONS_ONLY = (PI + 'src/tools.test.ts', PI + 'scripts/forward-count/forward-count.ts')
OPERATION_PLACES = re.compile(rf'(?!(?:{"|".join(map(re.escape, NAMES_OPERATIONS_ONLY))})$){SCRIPTS.pattern}')
KEPT_OPERATIONS = {'read_state', 'read_build', 'replace_pod', 'fresh_session', 'compact', 'stop', 'retry', 'pause', 'resume', 'set_p0_bound',
                   'clear_p0_bound', 'replay_give_up', 'discard_give_up'}

ROWS = (
    {'row': 'plugins', 'says': "Legion's parts of the plugins for Oh My Pi, Claude Code and Codex", 'estimate': 14455,
     'counts': rf'{PI}(src|extensions|preload)/|{CLAUDE}src/legion|{SHARED}(claim-first-turn-bound|daemon-client|goal-context|handoff-record|'
               r'legion-claim-core|legion-phase-ops|phase-reminder|phase-stall|register-retry-budget|role-claim-\w+(-\w+)?|session-activity|'
               r'stall-limits|task-report-store|update-answered|workspace-recreated)\.ts',
     'files': (*(f'{CLAUDE}src/{name}' for name in (
         'legion/', 'legion-claim.ts', 'legion-inbox.ts', 'legion-phase-hook.ts', 'legion-role-claim.ts', 'legion-tool.ts')),
               *(f'{SHARED}{name}.ts' for name in (
                   'handoff-record', 'legion-phase-ops', 'phase-reminder', 'phase-stall', 'session-activity', 'task-report-store')),
               *(f'{PI}src/{name}.ts' for name in (
                   'arm-prompt-exposure', 'capability-report', 'claim-session', 'first-reflection', 'goal-context-hook',
                   'stall-evidence', 'turn-outcome', 'vendor-base-trial', 'workspace-recreated'))),
     'pi': True,
     'words': {'"phase-worker"': SCRIPTS, **{f'"{name}"': OPERATION_PLACES for name in (
         'handoff_complete', 'sign_off', 'declare_wait', 'register_plan', 'take_task', 'request_backward_move', 'report_defect', 'withdraw_defect',
         'close_root', 'ready_for_update')}},
     'image': ('opt/legion/pi-legion/', 'opt/legion/claude-envoy/legion/')},
    {'row': 'versions', 'says': 'Version checks between daemon and plugins', 'estimate': 10457,
     'counts': rf'{API}(contract_\w+|contracts|shaping|version)\.go|{SUPERVISE}plugin\.go|{CONTRACTS}src/(legion-api|daemon-contract)\.ts',
     'files': (API + 'contract_', API + 'contracts.go', API + 'shaping.go', SUPERVISE + 'plugin.go', CONTRACTS + 'fixtures/daemon-api/contracts/',
               'scripts/check-daemon-api-contract.sh'),
     'words': {word: EVERYWHERE for word in ('stale_plugin', 'LegionOwedRequest', 'LegionTurnOutcomeRequest', 'LegionClaimTaskRequest')}},
    {'row': 'api', 'says': "The daemon's HTTP API for agents", 'estimate': 7923, 'counts': rf'{API}(?!contract_|contracts\.|shaping\.|version\.)\w+\.go',
     'files': tuple(f'{API}{name}.go' for name in ('claim_task', 'handoff', 'owed', 'wait')),
     'words': {') claimGrant(': re.compile(API), 'claim.RegisterResponse{': re.compile(API)}, 'routes': ('plans/register', 'tasks/take', 'roots/close')},
    {'row': 'bridges', 'says': 'The protocol bridges for Claude Code and Codex', 'estimate': 4173,
     'counts': rf'{INTERNAL}(claude|codex)bridge/|{DAEMON}cmd/legion/(claude|codex)_bridge\w*\.go',
     'files': (INTERNAL + 'claudebridge/', INTERNAL + 'codexbridge/'),
     'words': {word: EVERYWHERE for word in ('claudebridge', 'codexbridge', 'claude-bridge', 'codex-bridge', 'LEGION_CLAUDE_INBOX')},
     'commands': ('claude-bridge', 'codex-bridge'), 'bytes': ('internal/claudebridge.', 'internal/codexbridge.')},
    {'row': 'count, stream and shim', 'says': 'The count of messages, the old connection to the agent, and most of the worker shim', 'estimate': 5800,
     'counts': rf'{SUPERVISE}(asked|delivery|outcome|owed|turnoutcome|worker_events)\.go|{INTERNAL}shim/|{INTERNAL}shimwire/(chunks|dedupe|totals)\.go|'
               rf'{INTERNAL}stream/(conn|events|unpushed)\.go|{DAEMON}cmd/legion/worker_shim\.go',
     'files': (*(f'{SUPERVISE}{name}.go' for name in ('asked', 'delivery', 'outcome', 'owed', 'turnoutcome')), INTERNAL + 'shim/',
               *(f'{INTERNAL}shimwire/{name}.go' for name in ('chunks', 'dedupe', 'totals')),
               *(f'{INTERNAL}stream/{name}.go' for name in ('conn', 'events', 'unpushed'))),
     'words': {**{word: EVERYWHERE for word in ('prompt_failure_limit', 'prompt_retire_limit', 'worker-shim')},
               **{word: re.compile(INTERNAL) for word in ('TypeHello2', 'TypeNegotiateProtocol', 'func (PromptResult) FrameType()')}},
     'commands': ('worker-shim',), 'bytes': ('internal/shim.',)},
    {'row': 'setting', 'says': 'The setting acp_roles', 'estimate': None, 'counts': rf'{INTERNAL}config/acproles\.go',
     'files': (INTERNAL + 'config/acproles.go',), 'words': {'acp_roles': EVERYWHERE, 'ACPRoles': EVERYWHERE}, 'bytes': ('acp_roles',)},
)
NEW = {
    'the launcher and its programs': rf'{INTERNAL}(agentrun|acphub|launcherconn)/|{INTERNAL}launcher/agentrun\w*\.go',
    "the daemon's side": rf'{INTERNAL}(taskway|actortoken)/|{INTERNAL}daemon/taskway\w*\.go',
    "Dispatch's ACP client": r'packages/envoy/acpclient/',
    'the commands of an agent': r'packages/envoy-client/src/(dispatch-)?launcher-\S+\.ts',
}
NEW_ESTIMATE = 11400


class Unread(Exception):
    """Something that the search needs could not be read."""


def git(repository, *command, **options):
    """Run git in a repository, also where the environment names another one, as it does in a hook."""
    own = {name: value for name, value in os.environ.items() if not name.startswith('GIT_') or name.startswith('GIT_CONFIG')}
    done = subprocess.run(('git', '-C', str(repository), *command), capture_output=True, env=own | {'GIT_NO_LAZY_FETCH': '1'}, **options)
    if done.returncode:
        raise Unread(f"git {command[0]}: {done.stderr.decode(errors='replace').strip()[:300]}")
    return done.stdout


def read_tree(repository, revision):
    """Each path of the tree at a commit with its text, and how many files were left out for which reason. A link has no text."""
    commit = git(repository, 'rev-parse', '--verify', '--quiet', f'{revision}^{{commit}}').decode().strip()
    tree, wanted, left_out = {}, [], dict.fromkeys((*LEFT_OUT, 'links and submodules'), 0)
    for entry in git(repository, 'ls-tree', '-r', '-z', commit).decode(errors='surrogateescape').split('\0'):
        if not entry:
            continue
        (mode, kind, blob), path = entry.split('\t', 1)[0].split(), entry.split('\t', 1)[1]
        reason = next((says for says, rule in LEFT_OUT.items() if rule.search(path)), None)
        if reason:
            left_out[reason] += 1
            continue
        tree[path] = None
        if kind == 'blob' and mode != '120000':
            wanted.append((path, blob))
        else:
            left_out['links and submodules'] += 1
    answer = git(repository, 'cat-file', '--batch', input=''.join(f'{blob}\n' for _, blob in wanted).encode())
    at = 0
    for path, _ in wanted:
        end = answer.index(b'\n', at)
        head = answer[at:end].split()
        if head[-1] == b'missing':
            raise Unread(f'this clone does not hold {path} of {commit}')
        at = end + 1 + int(head[2])
        tree[path] = answer[end + 1:at].decode(errors='replace')
        at += 1
    return commit, tree, left_out


def routes_of(tree):
    """Each route that the daemon's HTTP API names in any place, with the paths that a constant holds. One that cannot be read is an error."""
    source = {path: text for path, text in tree.items() if text and path.startswith(INTERNAL) and path.endswith('.go') and not TESTS.search(path)}
    constants = {f"{path.split('/')[-2]}.{name}": value for path, text in source.items() for name, value in CONSTANT.findall(text)}
    routes = set()
    for path, text in source.items():
        if not path.startswith(API):
            continue
        entries = [line.strip() for table in TABLE.findall(text) for line in table.split('\n') if line.strip().startswith('{')]
        entries = [entry[1:] for entry in entries] + [first for first in SERVED.findall(text) if first != 'route.pattern']
        for entry in entries:
            if not ROUTE.match(entry) and not entry.startswith(NO_ROUTE):
                raise Unread(f'the search cannot read the route {entry[:80]} in {path}')
        for verb, start, name in ROUTE.findall(text):
            rest = constants.get(name if '.' in name else f"{path.split('/')[-2]}.{name}") if name else ''
            if rest is None or not (start + rest).startswith('/'):
                raise Unread(f'the search cannot read the route {verb} {start}{name} in {path}')
            routes.add(f'{verb} {start}{rest}')
    if STATE not in routes:
        raise Unread(f'the search finds no route {STATE} in {API}, so it does not see the routes')
    return sorted(routes)


def operations_of(tree):
    """Each operation that the tool legion of pi-legion has. A list that cannot be read is an error."""
    text = tree.get(PI + 'src/tools.ts')
    if text is None and not any(PI_FILES.match(path) for path in tree):
        return []
    names = [name for body in OPERATIONS.findall(text or '') for name in re.findall(r'"([a-z0-9_]+)"', body)]
    if 'read_state' not in names:
        raise Unread(f'the search finds no operation read_state in {PI}src/tools.ts, so it does not see the operations')
    return sorted({*names})


def agents_only(route):
    return route not in KEPT and not route.split(' ', 1)[1].startswith(OPERATOR)


class Remembered:
    """A stream that remembers its end. A tar archive ends with two empty blocks, and Python takes one without them as whole."""

    def __init__(self, source):
        self.source, self.end = source, b''

    def read(self, size=-1):
        data = self.source.read(size)
        self.end = (self.end + data[-1024:])[-1024:]
        return data


def read_image(source):
    """The files in an image, and its program legion. The source is a registry's reference or a file that crane export wrote."""
    saved = pathlib.Path(source).is_file()
    export = None if saved else subprocess.Popen(('crane', 'export', '--platform', 'linux/amd64', source, '-'), stdout=subprocess.PIPE)
    files, program = [], None
    with open(source, 'rb') if saved else export.stdout as opened:
        stream = Remembered(opened)
        try:
            with tarfile.open(fileobj=stream, mode='r|') as layers:
                for entry in layers:
                    name = entry.name.removeprefix('./').lstrip('/')
                    files.append(name + ('/' if entry.isdir() else ''))
                    if name == PROGRAM and entry.isfile():
                        program = layers.extractfile(entry).read()
        except tarfile.TarError as error:
            raise Unread(f'the image {source} could not be read: {error}') from error
        while stream.read(1 << 20):
            pass
    if export and export.wait():
        raise Unread(f'crane export of {source} ended with {export.returncode}')
    if stream.end != bytes(1024):
        raise Unread(f'the image {source} is cut off: its archive has no end')
    if program is None:
        raise Unread(f'the image {source} has no {PROGRAM}')
    if DEBIAN not in files:
        raise Unread(f'{source} is not the worker image, which has {DEBIAN}: the distribution image has the same program')
    found, commit = search_image({'name': source, 'files': files, 'program': program})
    return {'name': source, 'commit': commit, 'found': found}


def run(program, command):
    done = subprocess.run((program, command), capture_output=True, text=True, stdin=subprocess.DEVNULL, timeout=60, env={'PATH': '/nowhere'})
    return done.stdout + done.stderr


def knows(program, command):
    """Whether the program legion has a command. It names a command that it does not know."""
    return f'unknown command "{command}"' not in run(program, command)


def called(call):
    """Whether a path that a plugin calls is a kept route. A path may end where a key is put in."""
    kept = [route.split(' ', 1)[1] for route in KEPT]
    return call in kept or call.startswith(OPERATOR) or call.endswith('/') and any(path.startswith(call) for path in kept)


def search_tree(tree):
    """The places of each name of each row in a source tree."""
    found = {}
    for row in ROWS:
        names = found[row['row']] = {name: [path for path in tree if path.startswith(name)] for name in row['files']}
        for word, where in row['words'].items():
            names[f'the word {word}'] = [f'{path}:{number}' for path, text in tree.items() if text and word in text and where.match(path)
                                         for number, line in enumerate(text.split('\n'), 1) if word in line]
        if 'pi' in row:
            names['files of pi-legion that nothing needs now'] = [path for path in tree if PI_FILES.match(path) and not TESTS.search(path)
                                                                  and path not in KEPT_PI_FILES]
            names['operations of the tool legion for an agent'] = [name for name in operations_of(tree) if name not in KEPT_OPERATIONS]
        if 'routes' in row:
            routes = routes_of(tree)
            names['routes of the daemon for an agent'] = [route for route in routes if agents_only(route)]
            names |= {f'the route {name}': [route for route in routes if route.endswith(f' /legion/v1/{name}')] for name in row['routes']}
            names['calls of these routes outside the daemon'] = sorted({
                f'{path}: {call}' for path, text in tree.items() if text and SCRIPTS.match(path) and not TESTS.search(path)
                for call in CALL.findall(text) if not called(call)})
    return found


def search_image(image):
    """The places of each name of each row in an image, and the commit that its program names. None is a name that no image was there to show."""
    found, commit = {row['row']: {} for row in ROWS}, None
    with tempfile.TemporaryDirectory() as scratch:
        program = pathlib.Path(scratch) / 'legion'
        if image:
            program.write_bytes(image['program'])
            program.chmod(0o700)
            if knows(program, 'no-such-command'):
                raise Unread(f"the program legion of {image['name']} does not name a command that it does not know")
            commit = (re.findall(r'^legion \S+ commit ([0-9a-f]{40})$', run(program, 'version'), re.M) or [None])[0]
        for row in ROWS:
            names = found[row['row']]
            for start in row.get('image', ()):
                names[f'{start} in the image'] = image and [file for file in image['files'] if file.startswith(start)]
            for text in row.get('bytes', ()):
                names[f'{text} in the program legion of the image'] = image and [PROGRAM] * image['program'].count(text.encode())
            for command in row.get('commands', ()):
                names[f'the command legion {command} of the image'] = image and [f'legion {command}'] * knows(program, command)
    return found, commit


NO_IMAGE = {'name': None, 'commit': None, 'found': search_image(None)[0]}


def lines_of(tree, rule):
    """The lines of Go and TypeScript, without tests, in the files of a rule."""
    return sum(text.count('\n') for path, text in tree.items() if text and path.endswith(('.go', '.ts')) and re.match(rule, path) and not TESTS.search(path))


def reading_of(commit, tree, image, left_out=None):
    found, image = search_tree(tree), image or NO_IMAGE
    return {'commit': commit, 'image': image['name'], 'image_commit': image['commit'], 'files_read': sum(text is not None for text in tree.values()),
            'folders': sorted({path.split('/')[0] for path in tree if '/' in path}), 'left_out': left_out or {},
            'found': {row: found[row] | names for row, names in image['found'].items()},
            'lines': {row['row']: lines_of(tree, row['counts']) for row in ROWS}, 'new': {name: lines_of(tree, rule) for name, rule in NEW.items()}}


def reading(repository, revision, source):
    commit, tree, left_out = read_tree(repository, revision)
    return reading_of(commit, tree, read_image(source) if source else None, left_out)


def judge(control, now):
    """The verdict and its reasons. A control that misses one name makes everything unknown, because the search then uses a wrong name."""
    wrong = [f'the control {control["commit"][:12]} does not have "{name}" ({row}), so the search uses a wrong name' if places == [] else
             f'no image of the control was read, so nothing shows that the search would find "{name}" ({row})'
             for row, names in control['found'].items() for name, places in names.items() if not places]
    if now is None:
        return ('UNKNOWN', wrong) if wrong else ('EVERY ROW FOUND', [])
    wrong += [f'no image was read for "{name}" ({row})' for row, names in now['found'].items() for name, places in names.items() if places is None]
    if now['image'] and now['image_commit'] != now['commit']:
        wrong.append(f"the image {now['image']} was built from {now['image_commit'] or 'a commit that it does not name'}, and not from {now['commit']}")
    left = [f'{row}: {name}: {len(places)}, such as {", ".join(places[:3])}' for row, names in now['found'].items() for name, places in names.items() if places]
    return ('UNKNOWN', wrong + left) if wrong else ('FAIL', left) if left else ('PASS', [])


def table(control, now):
    def total(read, row):
        places = read['found'][row].values()
        return f"{sum(bool(each) for each in places)} of {sum(each is not None for each in places)}"

    yield '| Row | Names found before | Names found now | Estimate | Lines before | Lines now | Lines less |'
    yield '| --- | --- | --- | --- | --- | --- | --- |'
    less = 0
    for row in ROWS:
        name, before = row['row'], control['lines'][row['row']]
        after = now and now['lines'][name]
        less += before - after if now else 0
        yield (f"| {row['says']} | {total(control, name)} | {total(now, name) if now else '-'} | {row['estimate'] or '-'} | {before} | "
               f"{after if now else '-'} | {before - after if now else '-'} |")
    yield (f"| Together | | | {sum(row['estimate'] or 0 for row in ROWS)} | {sum(control['lines'].values())} | {sum(now['lines'].values()) if now else '-'} | "
           f"{less if now else '-'} |")
    new = (now or control)['new']
    yield ''
    yield f"New lines in their place at {(now or control)['commit'][:12]}: {sum(new.values())} ({', '.join(f'{name} {lines}' for name, lines in new.items())}). The estimate was {NEW_ESTIMATE}."


def check(repository, control, control_image, revision, image, record):
    result = {'control': None, 'now': None}
    try:
        result['control'] = reading(repository, control, control_image)
        result['now'] = reading(repository, revision, image) if revision is not None else None
        result['verdict'], result['reasons'] = judge(result['control'], result['now'])
        for says, read in (('the control', result['control']), ('the judged commit', result['now'])):
            if read:
                print(f"Searched in {says} {read['commit'][:12]}: {read['files_read']} files, of the root and of {', '.join(read['folders'])}. "
                      f"The image: {read['image'] or 'none'}, built from {read['image_commit'] or 'no commit that it names'}. "
                      f"Left out: {', '.join(f'{why} {count}' for why, count in read['left_out'].items())}.")
        print('', *table(result['control'], result['now']), sep='\n')
    except (Unread, OSError, subprocess.TimeoutExpired) as error:
        result['verdict'], result['reasons'] = 'UNKNOWN', [str(error)]
    if record:
        pathlib.Path(record).write_text(json.dumps(result, indent=1) + '\n')
    print(*(f'- {reason}' for reason in result['reasons']), result['verdict'], sep='\n')
    return {'PASS': 0, 'EVERY ROW FOUND': 0, 'FAIL': 1, 'UNKNOWN': 2}[result['verdict']]


PROGRAM_TEXT = '''#!/bin/sh
case $1 in version) echo "legion v1 commit {commit}" ;; {known}) echo "usage: legion $1" ;; *) echo "legion: unknown command \\"$1\\" for \\"legion\\"" >&2; exit 2 ;; esac
'''


def old_tree():
    """A small tree with each name of each row once."""
    tree = {API + 'server.go': f'\treturn []route{{\n\t\t{{"{STATE}", s.state}},\n\t\t{{"POST /legion/v1/claims/ready", s.ready}},\n\t\t{{"POST " + takePath, s.take}},\n'
                              '\t\t{"POST /legion/v1/plans/register", s.plan},\n\t\t{"POST /legion/v1/roots/close", s.close},\n\n\t\t{"/", s.noRoute},\n\t}\n',
            API + 'take.go': 'const takePath = "/legion/v1/tasks/take"\n', PI + 'src/controller-session.ts': 'call("/legion/v1/grants")\n',
            PI + 'src/tools.ts': 'const OPERATIONS = {\n  architect: ["escalate"],\n  controller: ["read_state"],\n};\n',
            'packages/envoy-client/src/client.ts': 'call("/legion/v1/claims/ready")\n'}
    for row in ROWS:
        for name in row['files']:
            tree[name + 'one.go' if name.endswith(('/', '_')) else name] = 'one line\n'
        for word, where in row['words'].items():
            path = next(folder + name for folder in ('deploy/', 'packages/envoy-client/src/', API)
                        for name in (f'words-{len(tree)}.ts', f'words-{len(tree)}.go') if where.match(folder + name))
            tree[path] = f'{word}\n'
    return tree


def write_image(path, files, known, words, commit, base=(DEBIAN,)):
    program = PROGRAM_TEXT.format(commit=commit, known='|'.join(known or ()) or 'none').encode() + ''.join(f'# {word}\n' for word in words).encode()
    with tarfile.open(path, 'w') as image:
        for name, body in {**{name: b'' for name in files}, **({PROGRAM: program} if known is not None else {}), **{name: b'' for name in base}}.items():
            entry = tarfile.TarInfo(name)
            entry.size, entry.mode = len(body), 0o755
            image.addfile(entry, io.BytesIO(body))
    return str(path)


def self_test():
    """Judge an old tree and a clean one from git, and one tree or image for each name that is left or that the control lacks."""
    faults, tries = [], 0
    files = [start + 'package.json' for row in ROWS for start in row.get('image', ())]
    commands = [command for row in ROWS for command in row.get('commands', ())]
    words = [text for row in ROWS for text in row.get('bytes', ())]
    old = old_tree()
    clean = {API + 'server.go': f'\treturn []route{{\n\t\t{{"{STATE}", s.state}},\n\t\t{{"POST " + retryPath, s.retry}},\n\t\t{{"POST {OPERATOR}claims", s.spawn}},\n\t\t{{"/", s.noRoute}},\n\t}}\n',
             API + 'retry.go': 'const retryPath = "/legion/v1/issues/retry"\n',
             PI + 'src/controller-session.ts': 'call("/legion/v1/grants")\ncall(`/legion/v1/issues/${key}`)\n',
             PI + 'src/tools.ts': 'const OPERATIONS = ["read_state", "pause"] as const;\nconst OTHER = ["escalate"];\n',
             PI + 'CHANGELOG.md': 'acp_roles and worker-shim\n', DAEMON + '.changes/unreleased/1.md': 'claudebridge\n',
             'scripts/e2e/old-way-gone.py': 'acp_roles\n', INTERNAL + 'taskway/taskway.go': 'one\ntwo\n'}

    def expect(name, want, says, got):
        nonlocal tries
        tries += 1
        verdict, reasons = got
        if verdict != want or says not in '\n'.join(reasons):
            faults.append(f'{name}: {verdict} with {reasons[:3]}, want {want} with {says!r}')

    with tempfile.TemporaryDirectory() as scratch:
        scratch = pathlib.Path(scratch)
        repository, count, record = scratch / 'repository', iter(range(1000)), scratch / 'record.json'
        repository.mkdir()
        git(repository, 'init', '-q')

        def commit(tree):
            git(repository, 'rm', '-rqf', '--ignore-unmatch', '.')
            for path, text in tree.items():
                (repository / path).parent.mkdir(parents=True, exist_ok=True)
                (repository / path).write_text(text)
            git(repository, 'add', '-Af')
            git(repository, '-c', 'user.name=t', '-c', 'user.email=t@example.com', '-c', 'commit.gpgsign=false', 'commit', '-qm', 'a tree')
            return git(repository, 'rev-parse', 'HEAD').decode().strip()

        def image(files=(), known=(), words=(), of='1' * 40):
            return write_image(scratch / f'{next(count)}.tar', files, known, words, of)

        def whole(name, want, says, *arguments):
            with contextlib.redirect_stdout(io.StringIO()):
                code = check(repository, *arguments, record)
            saved = json.loads(record.read_text())
            expect(name, want, says, (saved['verdict'], saved['reasons']))
            if code != {'FAIL': 1, 'UNKNOWN': 2}.get(want, 0):
                faults.append(f'{name}: it ends with {code}')
            return saved

        before, after = commit(old), commit(clean)
        old_image, clean_image = image(files, commands, words, before), image(of=after)
        whole('the control alone', 'EVERY ROW FOUND', '', before, old_image, None, None)
        good = whole('everything gone', 'PASS', '', before, old_image, after, clean_image)
        if good['now'] and good['now']['new']["the daemon's side"] != 2 or good['control'] and good['control']['lines']['versions'] != 4:
            faults.append(f"the lines are wrong: {good['now']['new']} and {good['control']['lines']}")
        if good['now'] and (good['now']['files_read'] != 5 or good['now']['folders'] != ['packages'] or set(good['now']['left_out'].values()) != {0, 1}):
            faults.append(f"what was read and left out is wrong: {good['now']}")
        os.environ['GIT_DIR'] = '/nowhere'
        whole('another repository in the environment', 'PASS', '', before, old_image, after, clean_image)
        del os.environ['GIT_DIR']
        whole('an image of another commit', 'UNKNOWN', f'was built from {before}', before, old_image, after, image(of=before))
        whole('an image that names no commit', 'UNKNOWN', 'a commit that it does not name', before, old_image, after, image(of='unknown'))
        cut = scratch / 'cut.tar'
        cut.write_bytes(pathlib.Path(clean_image).read_bytes()[:512 * (1 + -(-len(PROGRAM_TEXT.format(commit=after, known='none')) // 512))])
        whole('an image that is cut between two files', 'UNKNOWN', 'is cut off', before, old_image, after, cut)
        cut.write_bytes(pathlib.Path(clean_image).read_bytes()[:600])
        whole('an image that is cut in a file', 'UNKNOWN', 'could not be read', before, old_image, after, cut)
        whole('nothing gone', 'FAIL', 'acp_roles', before, old_image, before, old_image)
        whole('no image', 'UNKNOWN', 'no image was read', before, old_image, after, None)
        whole('no image of the control', 'UNKNOWN', 'no image of the control', before, None, after, clean_image)
        whole('a commit that is not there', 'UNKNOWN', 'rev-parse', before, old_image, 'f' * 40, clean_image)
        whole('a tree without the daemon', 'UNKNOWN', 'does not see the routes', before, old_image, commit({'README.md': 'nothing\n'}), clean_image)
        whole('the distribution image', 'UNKNOWN', 'is not the worker image', before, old_image, after,
              write_image(scratch / 'distribution.tar', (), (), (), after, ()))
        whole('an image without the program', 'UNKNOWN', PROGRAM, before, old_image, after, image(files, None))
        whole('a program that knows every command', 'UNKNOWN', 'does not know', before, old_image, after, image((), ('*',)))

        for arguments in (['--rev', ''], ['--rev', after, '--image', ''], ['--image', clean_image], ['--control-image', ''], ['--control', '']):
            tries += 1
            with contextlib.redirect_stderr(io.StringIO()), contextlib.redirect_stdout(io.StringIO()):
                try:
                    ended = main(['--repository', str(repository), '--control', before, '--control-image', old_image, *arguments])
                except SystemExit as stop:
                    ended = stop.code
            if ended != 2:
                faults.append(f'the arguments {arguments} end with {ended}')

        both = read_image(old_image), read_image(image())
        control, now = reading_of('0' * 40, old, both[0]), reading_of('1' * 40, clean, both[1])
        for path, text in old.items():
            if path.startswith(API) and path.endswith(('server.go', 'take.go')) or path in KEPT_PI_FILES:
                continue
            left = judge(control, reading_of('1' * 40, clean | {path: text}, both[1]))
            said = text.strip() if 'words-' in path else path
            expect(f'{said} of {path} is left', 'FAIL', said, left)
            expect(f'the control lacks {path}', 'UNKNOWN', 'uses a wrong name',
                   judge(reading_of('3' * 40, {name: body for name, body in old.items() if name != path}, both[0]), now))
        expect('another file of pi-legion is left', 'FAIL', 'src/other.ts', judge(control, reading_of('1' * 40, clean | {PI + 'src/other.ts': 'x\n'}, both[1])))
        only_named = commit(clean | {path: '"handoff_complete" "request_backward_move"\n' for path in NAMES_OPERATIONS_ONLY})
        whole('files that only name operations of an agent', 'PASS', '', before, old_image, only_named, image(of=only_named))
        for path in (PI + 'scripts/skill-scenarios/score.ts', PI + 'src/tools.ts.test.ts', *(path.replace('.ts', '.tsx') for path in NAMES_OPERATIONS_ONLY)):
            expect(f'an operation of an agent is left in {path}', 'FAIL', 'handoff_complete', judge(control, reading_of('1' * 40, clean | {
                path: '"handoff_complete"\n'}, both[1])))
        expect('an operation of an agent is left', 'FAIL', 'escalate', judge(control, reading_of('1' * 40, clean | {
            PI + 'src/tools.ts': old[PI + 'src/tools.ts']}, both[1])))
        expect('the control lacks an operation of an agent', 'UNKNOWN', '"operations of the tool legion', judge(reading_of('4' * 40, old | {
            PI + 'src/tools.ts': clean[PI + 'src/tools.ts']}, both[0]), now))
        named = next(row['routes'] for row in ROWS if 'routes' in row)

        def serving(line):
            return {API + 'server.go': clean[API + 'server.go'].replace('\t\t{"/"', f'\t\t{{{line}}},\n\t\t{{"/"')}

        for name in ('claims/new', *named):
            expect(f'the route {name} is left', 'FAIL', name, judge(control, reading_of('1' * 40, clean | serving(f'"POST /legion/v1/{name}", s.left'), both[1])))
        expect('a route that a constant names is left', 'FAIL', 'tasks/take', judge(control, reading_of('1' * 40, clean | serving('"POST " + takePath, s.take') | {
            API + 'take.go': old[API + 'take.go']}, both[1])))
        for says, files_of_the_server in {
                'a route outside the table': {API + 'other.go': '\tmux.Handle("GET "+stream.Path, s)\n', INTERNAL + 'stream/wss.go': '\tPath = "/agents"\n'},
                'a route in a list': {API + 'other.go': '\troutes: []string{"POST /agents"},\n'}}.items():
            expect(f'{says} is left', 'FAIL', '/agents', judge(control, reading_of('1' * 40, clean | files_of_the_server, both[1])))
        for says, line in {'a path that no constant holds': '"POST " + lostPath, s.lost', 'a pattern in a variable': 'lostRoute, s.lost'}.items():
            tries += 1
            try:
                routes_of(clean | serving(line))
                faults.append(f'{says} is read as if it were no route')
            except Unread:
                pass
        for says, files_of_the_plugin in {'a list of operations with another name': {PI + 'src/tools.ts': 'const LIST = ["read_state"];\n'},
                                          'a tool in another file': {PI + 'src/more-tools.ts': 'const OPERATIONS = ["read_state"];\n'}}.items():
            tries += 1
            try:
                operations_of(files_of_the_plugin)
                faults.append(f'{says} is read as if it were empty')
            except Unread:
                pass
        for name in named:
            expect(f'the control lacks the route {name}', 'UNKNOWN', f'"the route {name}"', judge(reading_of('4' * 40, {
                path: text.replace(f'/legion/v1/{name}', '/legion/v1/other') for path, text in old.items()}, both[0]), now))
        for kind, every in enumerate((files, commands, words)):
            for one in every:
                only = [(one,) if kind == place else () for place in range(3)]
                rest = [[each for each in group if each != one] for group in (files, commands, words)]
                expect(f'the image still has {one}', 'FAIL', one.removesuffix('package.json'),
                       judge(control, reading_of('1' * 40, clean, read_image(image(*only)))))
                expect(f"the control's image lacks {one}", 'UNKNOWN', 'uses a wrong name',
                       judge(reading_of('6' * 40, old, read_image(image(*rest))), now))
    print(*faults, f'{tries} cases, {len(faults)} wrong', sep='\n')
    return not faults and tries > 100


def main(arguments=None):
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument('--self-test', action='store_true')
    parser.add_argument('--repository', default=pathlib.Path(__file__).resolve().parents[2])
    parser.add_argument('--control', help='a commit from before the first deletion')
    parser.add_argument('--control-image', help='the worker image of such a commit, or a file that crane export wrote')
    parser.add_argument('--rev', help='the commit to judge; without it only the control runs')
    parser.add_argument('--image', help='the worker image that was built from this commit, or a file that crane export wrote')
    parser.add_argument('--record', help='the JSON file to write')
    given = parser.parse_args(arguments)
    if given.self_test:
        return 0 if self_test() else 1
    if not given.control:
        parser.error('--control is needed')
    for name in ('control_image', 'rev', 'image', 'record'):
        if getattr(given, name) == '':
            parser.error(f"--{name.replace('_', '-')} is empty")
    if given.image and given.rev is None:
        parser.error('--image is judged together with --rev')
    return check(given.repository, given.control, given.control_image, given.rev, given.image, given.record)


if __name__ == '__main__':
    sys.exit(main())
