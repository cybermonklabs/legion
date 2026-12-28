#!/usr/bin/env python3
"""cb-architecture-notes' readings of the change from BASE to HEAD, from git objects alone.

    readings.py REPOSITORY BASE HEAD [--controls]

Each reading names what breaks a rule of the check:
  order     a line that the change adds to checks/subject-order as an exclusion, a `!` file or an allow entry, and one that it removes
  nolint    an added //nolint that reaches depguard on an import
  imports   an added import of another module's package, in a non-test file that no rule of depguard.yml matches, that no depends_on
            build edges reach from the importer's module note; and one by which Dispatch imports an Envoy package that allowsImport
            of internal/lint/dispatchboundary at 64a0cebf5226 refuses
  cycles    an added build edge between module notes that closes a cycle
  packages  a package directory that the change adds, or takes out of a note's paths, that only the root note holds, but one that a
            program outside Dispatch's server imports
  paths     a path that a note names, that exists at BASE and that the change deletes
--controls then plants controls (b) to (f) of the check, each in a local commit on HEAD, and holds the readings to naming it.
Exit: 0 where nothing is named and each control is, else 1.
"""
import collections
import os
import re
import subprocess
import sys
import tempfile

ENVOY, MODULE, NOTES = 'packages/envoy', 'github.com/sjawhar/envoy/', '.dispatch/architecture'
ORDER, SERVER, ROOT_NOTE = f'{ENVOY}/checks/subject-order', 'dispatch-server', 'envoy'
# allowsImport's list at 64a0cebf5226.
ALLOWED = set('''contracts ciphertoken cipherclient buildversion nettimeout metrics pglisten pgmigrate redact fold oidc principal redirects
    weborigin githubappjwt googleidentity serverwait legionclaim ratelimit logging statetoken githubrepo testwait testcleanup logtest
    testpg/testdb explaintest githubtest testnats eventstoreimage/helper'''.split())


class Git:
    def __init__(self, repository):
        self.repository = repository
        self.blobs = subprocess.Popen(['git', '-C', repository, 'cat-file', '--batch'], stdin=subprocess.PIPE, stdout=subprocess.PIPE)

    def __call__(self, *argv, data=None, env=None):
        return subprocess.run(['git', '-C', self.repository, *argv], input=data, capture_output=True, text=True, check=True,
                              env={**os.environ, **(env or {})}).stdout

    def show(self, name):
        self.blobs.stdin.write(f'{name}\n'.encode())
        self.blobs.stdin.flush()
        header = self.blobs.stdout.readline().decode().split()
        assert header[1] == 'blob', f'{name}: {header}'
        return self.blobs.stdout.read(int(header[2]) + 1)[:-1].decode()


def globbed(pattern):
    """depguard's glob, whose * stays in one directory and whose ** does not."""
    parts = re.split(r'(\*\*|\*)', pattern.replace('$test', '**/*_test.go').replace('$all', '**/*.go'))
    return re.compile(''.join({'**': '.*', '*': '[^/]*'}.get(part, re.escape(part)) for part in parts) + r'\Z')


class Tree:
    """What the readings take from one commit."""

    def __init__(self, git, commit):
        self.git, self.commit = git, commit
        self.files = set(git('ls-tree', '-r', '--name-only', commit).splitlines())
        self.packages = {f.rsplit('/', 1)[0] for f in self.files if f.startswith(ENVOY + '/') and f.endswith('.go')
                         and not f.endswith('_test.go') and '/testdata/' not in f}
        self.directories = {f.rsplit('/', n)[0] for f in self.files for n in range(1, f.count('/') + 1)}
        self.parent, self.edges, self.paths = {}, {}, []
        for file in sorted(f for f in self.files if re.fullmatch(re.escape(NOTES) + r'/[^/]+\.md', f)):
            self.note(file.rsplit('/', 1)[1][:-3].lower(), self.show(file).split('\n---', 1)[0])
        self.rules = self.depguard(self.show(f'{ORDER}/depguard.yml'))

    def show(self, file):
        return self.git.show(f'{self.commit}:{file}')

    def note(self, name, matter):
        self.parent[name] = (re.search(r'^parent: *(\S+)', matter, re.M) or [None, None])[1]
        edges = re.search(r'^depends_on: *(.*)$', matter, re.M)
        assert edges is None or re.fullmatch(r'\{.*\}', edges[1]), f'{name}: depends_on in a form that this reading does not take'
        self.edges[name] = {to for to, kind in re.findall(r'([\w-]+): *(\w+)', edges[1]) if kind == 'build'} if edges else set()
        paths = re.search(r'^paths: *(.*)((?:\n *- .*)*)', matter, re.M)
        assert paths is None or re.fullmatch(r'(\[.*\])?', paths[1]), f'{name}: paths in a form that this reading does not take'
        listed = [p.strip() for p in paths[1][1:-1].split(',')] + [line.strip()[2:].strip() for line in paths[2].splitlines()] if paths else []
        self.paths += [(p.strip('\'"').rstrip('/'), name) for p in listed if p]

    @staticmethod
    def depguard(text):
        rules, name, inside = {}, None, False
        for line in text.splitlines():
            if m := re.fullmatch(r' {8}([\w-]+):', line):
                name, inside = m[1], False
                rules[name] = ([], [])
            elif re.fullmatch(r' {10}files:', line):
                inside = True
            elif inside and (m := re.fullmatch(r' {12}- "(!?)(.*)"', line)):
                rules[name][bool(m[1])].append(globbed(m[2]))
            elif line.strip() and not line.strip().startswith('#'):
                inside = False
        assert rules and all(on for on, _ in rules.values()), 'depguard.yml in a form that this reading does not take'
        return rules

    def holder(self, path):
        """The note whose paths hold path, the longest path deciding; the root note where no other does."""
        held = [(len(p), name) for p, name in self.paths if path == p or path.startswith(p + '/')]
        return max(held)[1] if held else None

    def module(self, note):
        """The note under dispatch-server that note is or stands below, or None for a note outside Dispatch's server."""
        while note and self.parent.get(note) != SERVER:
            note = self.parent.get(note)
        return note

    def graph(self):
        found = collections.defaultdict(set)
        for note, edges in self.edges.items():
            if self.parent[note] == SERVER:
                found[note] |= {self.module(to) for to in edges} - {None, note}
        return found

    def rule(self, file):
        path = '/' + file
        return next((name for name, (on, off) in self.rules.items() if any(p.match(path) for p in on) and not any(p.match(path) for p in off)), None)

    def imports(self, file):
        """{import path: line number} of a Go file."""
        found, block = {}, False
        for number, line in enumerate(self.show(file).splitlines() if file in self.files else [], 1):
            if re.match(r'(func|type|var|const)\b', line):
                break
            if re.match(r'import\s*\(', line):
                block = True
            elif block and line.startswith(')'):
                block = False
            elif (block or line.startswith('import')) and not line.strip().startswith('//') and (m := re.search(r'"([^"]+)"', line)):
                found[m[1]] = number
        return found


def route(graph, start, end):
    """The shortest list of module notes from start to end, or None."""
    seen, queue = {start}, collections.deque([[start]])
    while queue:
        path = queue.popleft()
        if path[-1] == end:
            return path
        for to in sorted(graph.get(path[-1], ())):
            if to not in seen:
                seen.add(to)
                queue.append(path + [to])
    return None


def allows(path):
    inside = path.removeprefix(MODULE + 'internal/')
    return inside == path or inside.startswith(('dispatch/', 'cipher/')) or inside in ALLOWED


def readings(git, base, head):
    """The report's lines and what they name."""
    old, new, report, named = Tree(git, base), Tree(git, head), [], []

    order = git('diff', '-U0', '--no-color', base, head, '--', ORDER).splitlines()
    changed = [line for line in order if re.match(r'[-+](?![-+])', line)]
    report.append(f'**`{ORDER}`**: the change edits {len(changed)} lines of it.')
    for line in changed:
        report.append(f'    {line}')
        if line[0] == '-' or re.search(r'^\+\s*(- "!|allow:|exclusions:)', line):
            named.append(f'order: {line}')

    lines = git('diff', '-U0', '--no-color', '--no-renames', base, head, '--', '*.go').splitlines()
    muted, file, at = [], '', 0
    for line in lines:
        if line.startswith('+++ '):
            file = line[6:]
        elif m := re.match(r'@@ -\S+ \+(\d+)', line):
            at = int(m[1]) - 1
        elif line.startswith('+'):
            at += 1
            if m := re.search(r'//\s*nolint(?::([\w, -]+))?', line):
                linters = {name.strip() for name in m[1].split('//')[0].split(',')} if m[1] else {'all'}
                if linters & {'all', 'depguard'}:
                    muted.append(f'nolint: `{file}:{at}`: `{line[1:].strip()}`')
    report.append(f'\n**Added `//nolint` that reaches depguard**: {len(muted)}.')
    named += muted

    graph, rows = new.graph(), []
    files = git('diff', '--name-only', '--no-renames', '--diff-filter=AM', base, head, '--', f'{ENVOY}/').splitlines()
    for file in (f for f in files if f.endswith('.go') and not f.endswith('_test.go') and '/testdata/' not in f):
        had, directory = old.imports(file), file.rsplit('/', 1)[0]
        for path, line in new.imports(file).items():
            if path in had or not path.startswith(MODULE):
                continue
            package = path.removeprefix(MODULE)
            source, target = new.module(new.holder(file)), new.module(new.holder(f'{ENVOY}/{package}'))
            rule = new.rule(file)
            if source is None or target is None:
                answer = f'no import between modules: {new.holder(file)} to {new.holder(f"{ENVOY}/{package}")}'
            elif source == target:
                answer = f'inside {source}'
            elif steps := route(graph, source, target):
                answer = 'build edges ' + ' > '.join(steps)
            elif rule:
                answer = f'rule `{rule}` matches the file, so subject_order_test holds it: {source} to {target}'
            else:
                answer = f'NAMED: no build edges from {source} to {target}, and no rule matches the file'
                named.append(f'import: `{file}:{line}` imports `{package}`')
            if in_dispatch(file) and not allows(path):
                answer += '; NAMED: allowsImport refuses it'
                named.append(f'boundary: `{file}:{line}` imports `{package}`')
            rows.append(f'| `{file.removeprefix(ENVOY + "/")}:{line}` | `{package}` | {answer} |')
    report += [f'\n**Added imports of the module\'s packages in non-test files**: {len(rows)}.\n', '| File | Imports | Answer |', '| --- | --- | --- |', *rows]

    before = old.graph()
    edges = [(a, b) for a in graph for b in graph[a] - before.get(a, set())]
    report.append(f'\n**Added build edges between module notes**: {len(edges)}.')
    for a, b in edges:
        back = route(graph, b, a)
        report.append(f'- {a} to {b}: ' + ('closes ' + ' > '.join([a, *back]) if back else 'closes no cycle'))
        named += [f'cycle: {" > ".join([a, *back])}'] if back else []

    moved = sorted(p for p in new.packages if (p not in old.packages or old.holder(p) != ROOT_NOTE) and new.holder(p) == ROOT_NOTE)
    added = sorted(new.packages - old.packages)
    report.append(f'\n**Added package directories**: {len(added)}. **Taken out of a note\'s paths**: {len(set(moved) - set(added))}.')
    for package in sorted({*added, *moved}):
        note = new.holder(package)
        if note != ROOT_NOTE:
            report.append(f'- `{package}`: {note}')
            continue
        outside = outsiders(git, new, package)
        report.append(f'- `{package}`: the root note, ' + (f'and {", ".join(outside)} outside Dispatch\'s server imports it' if outside else 'NAMED: no other note holds it'))
        named += [] if outside else [f'package: `{package}`']

    gone = [(p, note) for p, note in new.paths if (p in old.files or p in old.directories) and p not in new.files and p not in new.directories]
    report.append(f'\n**Paths of notes that the change deletes**: {len(gone)}.')
    named += [f'path: `{p}`, which {note}.md names' for p, note in gone]

    report.append(f'\n**Named**: {len(named)}.')
    report += [f'- {name}' for name in named]
    return report, named, new


def controls(git, base, head, tree):
    asks, freeze = f'{ENVOY}/internal/dispatch/asks', f'{ENVOY}/internal/dispatch/hnswfreeze'
    planted = 'infra7302_control.go'

    def source(package, imported, mute=''):
        return f'package {package}\n\nimport _ "{MODULE}{imported}"{mute}\n'

    alone = next(p for p, note in tree.paths if p in tree.packages and tree.module(note) and not any(p != q and p.startswith(q + '/') for q, n in tree.paths if n != ROOT_NOTE)
                 and not outsiders(git, tree, p))
    note = f'{NOTES}/{tree.holder(alone)}.md'
    without = re.sub(rf'(\n *- {re.escape(alone)}(?=\n))|((?<=\[){re.escape(alone)}(, )?)|(, {re.escape(alone)}(?=[,\]]))', '', tree.show(note), count=1)
    named_file = next(p for p, n in tree.paths if p in tree.files and n != ROOT_NOTE)
    plants = [
        ('b', f'{asks}/{planted}', source('asks', 'internal/dispatch/delivery', ' //nolint:depguard'), f'nolint: `{asks}/{planted}:3`'),
        ('c', f'{freeze}/{planted}', source('hnswfreeze', 'internal/dispatch/docs'), f'import: `{freeze}/{planted}:3` imports `internal/dispatch/docs`'),
        ('d', note, without, f'package: `{alone}`'),
        ('e', named_file, None, f'path: `{named_file}`'),
        ('f', f'{asks}/{planted}', source('asks', 'internal/bus'), f'boundary: `{asks}/{planted}:3` imports `internal/bus`'),
    ]
    held, rows = True, ['\n### Controls (b) to (f), each in a local commit on the head\n', '| Control | Commit | Edits | Named | Holds |', '| --- | --- | --- | --- | --- |']
    for letter, file, content, expected in plants:
        with tempfile.TemporaryDirectory() as scratch:
            env = {'GIT_INDEX_FILE': f'{scratch}/index'}
            git('read-tree', head, env=env)
            if content is None:
                git('update-index', '--force-remove', '--', file, env=env)
            else:
                blob = git('hash-object', '-w', '--stdin', data=content).strip()
                git('update-index', '--add', '--cacheinfo', f'100644,{blob},{file}', env=env)
            planted_tree = git('write-tree', env=env).strip()
        commit = git('-c', 'user.name=control', '-c', 'user.email=control@example.invalid', 'commit-tree', planted_tree, '-p', head, '-m', f'control ({letter})').strip()
        found = [name for name in readings(git, base, commit)[1] if name.startswith(expected)]
        held &= bool(found)
        rows.append(f'| ({letter}) | `{commit[:12]}` | `{file}` | {"; ".join(found) or "nothing"} | {"yes" if found else "NO"} |')
    return rows, held


def in_dispatch(file):
    return re.match(re.escape(ENVOY) + r'/(internal/dispatch|cmd/dispatch(-[^/]*)?)/', file)


def outsiders(git, tree, package):
    """The directories outside Dispatch's server whose non-test files import package."""
    imported = f'"{MODULE}{package.removeprefix(ENVOY + "/")}"'
    out = subprocess.run(['git', '-C', git.repository, 'grep', '-lF', imported, tree.commit, '--', f'{ENVOY}/'], capture_output=True, text=True).stdout
    files = [line.split(':', 1)[1] for line in out.splitlines() if not line.endswith('_test.go')]
    return sorted({f.rsplit('/', 1)[0] for f in files if not in_dispatch(f) and tree.module(tree.holder(f)) is None})


def main(argv):
    asked = '--controls' in argv
    argv = [a for a in argv if a != '--controls']
    if len(argv) != 3:
        print(__doc__, file=sys.stderr)
        return 64
    git = Git(argv[0])
    base, head = (git('rev-parse', '--verify', f'{a}^{{commit}}').strip() for a in argv[1:])
    report, named, tree = readings(git, base, head)
    held = True
    if asked:
        rows, held = controls(git, base, head, tree)
        report += rows
    print(f'### The readings of `{head}` from its merge base `{base}`\n\n' + '\n'.join(report))
    return 0 if not named and held else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
