#!/usr/bin/env python3
"""census.py: the tests a change adds or changes, and what the base lacks where a line of
scripts/red-at-base.sh reads BUILD-FAILED.

usage:
  census.py rows --base <commit> --head <commit> --list <file> [--typed]
  census.py copies --base <commit> --head <commit> --list <file>
  census.py causes --base <commit> --head <commit> --output <file>

It runs in the git checkout of the current directory, and reads both commits from its object
store; it writes nothing in the checkout.

rows. The census reads each test of the diff from base to head:
  - each Go test function (func TestXxx(t *testing.T)) of a package directory that holds a test
    file the diff adds, changes or removes; a test is one of the diff where head's package holds a
    test of its name and base's package holds none, or one whose body's tokens differ (a change of
    comments or blank lines alone is no change), or one that calls, or hands on as a value, a
    function or method of its own file whose body the diff changes or adds there, directly or
    through others of that file;
  - each case of a Bun test file the diff adds or changes, by the name bun test -t matches: each
    enclosing describe's name and its own, with a blank between them, each row of a test.each table
    and each pass of a for ... of loop over a literal array named on its own; a case is one of the
    diff where the file at base holds no case of its name, or one whose callback's tokens, or the
    values its table row or loop gives it, differ, or one that calls a top-level function of its
    own file that the diff changes or adds there, directly or through others of that file;
  - each test method of a unittest.TestCase class of a Python test file (test_*.py, *_test.py) the
    diff adds or changes, by module.Class.method, with its body read the same way.
It then looks for a line of the list that runs each one, as scripts/red-at-base.sh runs a line:
  - a Go test of a file every build holds: a go line whose directory is the test's package, whose
    regex selects the test's name, and which copies the test's file;
  - a Go test of a file only a build with the tag e2e holds: an e2e line that copies the file and
    whose script names the test, or a cmd line that copies the file and whose command's -run regex
    selects it, or one of whose scripts names it;
  - a Bun case: a bun line that copies the case's file, under the line's directory, and whose
    regex matches the case's name, as bun test -t matches it;
  - a Python method: a python line whose directory is the file's, whose third field is the
    method's module.Class.method, and which copies the file.
A line that reads GREEN at the base takes one of three cases: 1, the test's own text is the base's
and only a helper changes, so its line goes; 2, its change checks nothing new, so the test returns
to its base form and its line goes; 3, it gains an assertion of the change, so it reads RED. A
comment line "# case 1: <kind> <dir> <test>" (a Bun case by its name in double quotes) records the
first case and stands in for the line; a record of a test whose own text changes, of a test a line
also runs, or of no test the census lists, is refused.
It prints "NO ROW <kind> <dir> <test> (<file>:<line>, added|changed|changed through <helper>)"
for each test no line runs, "CASE 1 line <n>: <test>" for each record it accepts, "CASE 1 REFUSED"
and "CASE 1 STALE" for each it refuses, "UNNAMED" for a Bun case whose name it cannot expand, and
"UNCHECKED" for a Go test no linux/amd64 build holds, so that no line can run it. It also reads
each file a line names - each file it copies, a python line's production file and an e2e line's
script - and prints "NO FILE line <n>: <kind> <dir> <test> -- <path>" for each that is no file of
head, since red-at-base.sh refuses such a line and runs no line of the list. As information that
owes no line, it prints
"ANOTHER FILE <test>" for each test that changes only through a helper of another file: a Bun case
through a test-support module it imports, and, with --typed, a Go test through a function or
method of another test file of its package, read with types (go list -export compiles each
package's imports in a checkout of head's modules under the census's own directory). A count ends
the output. Exit 0 when a line or a case-1 record stands for each test and lines name files of
head alone, 1 when a test has neither, a record is refused, a name cannot be expanded, a test is
UNCHECKED, a line names a file head lacks, or the diff adds or changes no test at all (UNKNOWN: a
census of nothing checked nothing), and 2 when it refuses its arguments, the list, or a commit.

copies. For each go line, with base the commit red-at-base.sh builds on (main's merge-base with
head), the files the line must copy and does not: each test file of head (a *_test.go file, or a
file of a test-support package) that declares a name, method or field that a Go file the line
copies uses, read with types, directly or through the files it must copy, where the base with the
line's copies in place lacks that declaration or holds it with other text; and each file a copied
Go file names in a "//ci:reads <path>" line that the base lacks or holds otherwise. A name of
production code is the base's to lack: that is what the line's BUILD-FAILED reads. It prints
"COPY line <n>: go <dir> <regex> -- needs <file> (<name>: <why>)" and a count. Exit 0 when each go
line copies each file it needs, 1 when one does not or the list holds no go line (UNKNOWN), and 2
when it refuses its arguments. It reads one direction only: what a copied file uses, not what a
copied file no longer declares, which a file of the base that the line leaves alone may still
use. A base build that fails on such a name needs the base's caller copied from head as well.

causes. For each BUILD-FAILED line of a run's stdout, it reads what the build errors name and
says whether the change's production code is what the base lacks:
  - Go: "undefined: X" and "undefined: pkg.X", "T has no field or method X", "unknown field X in
    struct literal of type T", in each compile error the line names (red-at-base.sh names every
    one); an e2e line that names no compile error, by its "what the base lacks: ..." list;
  - Python: the missing production file a python line's guard names;
  - Bun: "Export named 'X' not found in module 'M'".
Each name reads PRODUCTION when head declares it in a file that is no test file and base declares
it in none, TEST-HELPER when head declares it only in test files, and UNJUDGED otherwise. A Go test
file is a *_test.go file, or any Go file of a test-support package: one whose directory, or a
directory above it, is named test... or ...test (testpg, testdb, testnats, checkstatetest,
testdata). A Go name with no package or type is looked up in the package of the file whose
compile error names it. A line reads PRODUCTION only when every name it names does, and UNJUDGED
when it names none. It prints "<reading> line <n>: <kind> <dir> <test> -- <name>: <why>; ..." for
each BUILD-FAILED line and a count. Exit 0 when every BUILD-FAILED line reads PRODUCTION, 1 when
one does not or the output holds no verdict line at all (UNKNOWN), and 2 when it refuses its
arguments.

The census builds its Go reader (census/go-tests, beside this file) with the go on PATH, with no
GOFLAGS, GOWORK off, GOPROXY off and no switch of toolchain (for --typed, once more with the
toolchain head's module selects, so that it reads the export data that toolchain writes), and runs
its Bun reader (census-ts-tests.cjs) with the bun on PATH; that reader takes the typescript package
from CENSUS_TYPESCRIPT, or else from the checkout's node_modules. census_read.py, beside this
file, holds what it reads a checkout with.
"""
import argparse
import ast
import hashlib
import os
from pathlib import Path, PurePosixPath
import posixpath
import re
import subprocess
import sys

from census_read import (BUN_TEST, PYTHON_TEST, Readers, Refusal, Test, commit, diff, first_reached, go_env,
                         go_ignored, import_dir, is_test_file, module_dirs, reaching, show, tree)

KINDS = ('go', 'bun', 'python', 'e2e', 'cmd')


# ---- the list ------------------------------------------------------------------------------------

class Row:
    def __init__(self, number, fields):
        self.number = number
        self.kind = fields[0]
        self.dir = fields[1].rstrip('/') or '.'
        self.test = fields[2]
        self.command = []
        self.required = None
        if self.kind == 'cmd':
            if '--' not in fields[3:]:
                raise Refusal(f'line {number} of the list: a cmd line has no field --')
            at = fields.index('--', 3)
            self.files, self.command = fields[3:at], fields[at + 1:]
        elif self.kind == 'python':
            if len(fields) < 5:
                raise Refusal(f'line {number} of the list: a python line names a production file and a test file')
            self.required, self.files = fields[3], fields[4:]
        else:
            self.files = fields[3:]

    def named(self):
        """Each file the line names: the files it copies, a python line's production file and an
        e2e line's script."""
        return ([self.dir] if self.kind == 'e2e' else []) + ([self.required] if self.required else []) + self.files


def read_list(path):
    try:
        text = Path(path).read_text()
    except OSError as error:
        raise Refusal(f'the list {path} cannot be read: {error}')
    rows = []
    for number, line in enumerate(text.splitlines(), 1):
        fields = line.split()
        if not fields or fields[0].startswith('#'):
            continue
        if len(fields) < 4:
            raise Refusal(f'line {number} of the list has {len(fields)} fields')
        if fields[0] not in KINDS:
            raise Refusal(f'line {number} of the list: {fields[0]} is no kind')
        rows.append(Row(number, fields))
    if not rows:
        raise Refusal(f'the list {path} holds no line')
    return rows


CASE_ONE = re.compile(r'^#\s*case 1:\s*(go|bun)\s+(\S+)\s+(.+?)\s*$')


def read_case_one(path):
    """Each case-1 record of the list: a comment line "# case 1: <kind> <dir> <test>", a Bun case
    named in double quotes. It records a test whose own text the diff leaves alike, that changes
    only through a helper, and that reads GREEN at the base, so that its line is removed (case 1 of
    the three cases the docstring above states), and the record stands for it."""
    out = []
    for number, line in enumerate(Path(path).read_text().splitlines(), 1):
        match = CASE_ONE.match(line.strip())
        if not match:
            continue
        name = match.group(3)
        if match.group(1) == 'bun':
            if len(name) < 2 or name[0] != '"' or name[-1] != '"':
                raise Refusal(f'line {number} of the list: a bun case-1 record names its case in double quotes')
            name = name[1:-1]
        out.append((number, match.group(1), match.group(2).rstrip('/') or '.', name))
    return out


def split_regexp(text):
    """testing/match.go's split: alternatives at each | and levels at each /, outside [] and ()."""
    alternatives, levels = [], []
    brackets = parens = 0
    i = 0
    while i < len(text):
        c = text[i]
        if c == '[':
            brackets += 1
        elif c == ']':
            brackets = max(brackets - 1, 0)
        elif c == '(' and brackets == 0:
            parens += 1
        elif c == ')' and brackets == 0:
            parens -= 1
        elif c == '\\':
            i += 1
        elif c in '/|' and brackets == 0 and parens == 0:
            levels.append(text[:i])
            if c == '|':
                alternatives.append(levels)
                levels = []
            text = text[i + 1:]
            i = 0
            continue
        i += 1
    alternatives.append(levels + [text])
    return alternatives


def compiled(row, pattern):
    try:
        return re.compile(pattern)
    except re.error as error:
        raise Refusal(f'line {row.number} of the list: the regex {pattern} cannot be read: {error}')


def go_selects(row, pattern, name):
    """Whether go test -run pattern runs the top-level test name."""
    return any(compiled(row, levels[0].replace(' ', '_')).search(name)
               for levels in split_regexp(pattern))


def run_patterns(words):
    for i, word in enumerate(words):
        if word in ('-run', '--run', '-test.run') and i + 1 < len(words):
            yield words[i + 1]
        elif word.startswith(('-run=', '--run=', '-test.run=')):
            yield word.split('=', 1)[1]


# ---- the census ----------------------------------------------------------------------------------


class GoCensus:
    """The Go tests of the diff, and what the typed reading of other files' helpers needs: the
    tests whose own text the diff leaves alike, and the helpers it changes."""

    def __init__(self, tests, alike, changed):
        self.tests, self.alike, self.changed = tests, alike, changed


def go_census(readers, base, head, changes):
    """Each Go test the diff adds, changes, or changes through a helper of its own file: a function
    or method of that file that it calls, directly or through other helpers of that file, whose
    body differs from the base's or that the file lacks at the base. A method call counts every
    changed method of that name in the file, since the census reads no types."""
    dirs = set()
    for _, old, new in changes:
        for path in (old, new):
            if path and path.endswith('_test.go') and not go_ignored(path):
                dirs.add(posixpath.dirname(path) or '.')
    if not dirs:
        return GoCensus([], [], set())

    def read(revision):
        files = [p for d in sorted(dirs) for p in tree(revision, d)
                 if p.endswith('_test.go') and (posixpath.dirname(p) or '.') == d]
        return readers.go('tests', revision, paths=files) if files else []

    def where(entry):
        return posixpath.dirname(entry['file']) or '.'

    renamed = {old: new for status, old, new in changes if status == 'R'}
    base_entries, head_entries = read(base), read(head)
    before = {(where(t), t['name']): t['hash'] for t in base_entries if t['kind'] == 'test'}
    base_helpers = {(renamed.get(h['file'], h['file']), h['recv'], h['name']): h['hash']
                    for h in base_entries if h['kind'] == 'helper'}
    helpers, by_ref = {}, {}
    for h in head_entries:
        if h['kind'] != 'helper':
            continue
        key = (h['file'], h['recv'], h['name'])
        helpers[key] = h
        by_ref.setdefault((h['file'], ('m:' if h['recv'] else 'f:') + h['name']), []).append(key)

    def callees(file, refs):
        return sorted({key for ref in refs for key in by_ref.get((file, ref), [])})

    changed = {key for key, h in helpers.items() if base_helpers.get(key) != h['hash']}
    reach = reaching({key: callees(key[0], h['refs']) for key, h in helpers.items()}, changed)
    out, alike = [], []
    for t in head_entries:
        if t['kind'] != 'test':
            continue
        directory = where(t)
        old = before.get((directory, t['name']))
        if old is None or old != t['hash']:
            how = 'added' if old is None else 'changed'
        else:
            reached = first_reached(callees(t['file'], t['refs']), reach)
            if reached is None:
                alike.append(t)
                continue
            how = f'changed through {reached[1] + "." if reached[1] else ""}{reached[2]}'
        out.append(Test('go', directory, t['name'], t['file'], t['line'], how, t['build']))
    return GoCensus(out, alike, changed)


def head_checkout(readers, head, dirs):
    """head's tree of each Go module that holds one of the directories, and of each module a
    replace line of those names by a path, extracted under the census's own directory; with the
    toolchain those modules select (go env GOVERSION, which fetches it into a cold module cache)."""
    modules = sorted(module_dirs(head).values(), key=len, reverse=True)
    queue = [next((m for m in modules if d == m or d.startswith(m + '/')), None) for d in dirs]
    wanted = set()
    while queue:
        module = queue.pop()
        if module is None or module in wanted:
            continue
        wanted.add(module)
        for target in re.findall(r'=>\s*(\.\.?/\S+)', show(head, posixpath.join(module, 'go.mod')) or ''):
            queue.append(posixpath.normpath(posixpath.join(module, target)))
    if not wanted:
        raise Refusal(f'no Go module of {head[:12]} holds {", ".join(sorted(dirs))}')
    root = Path(readers.tmp) / 'head'
    root.mkdir()
    archive = subprocess.run(['git', 'archive', '--format=tar', head, '--', *sorted(wanted)], capture_output=True)
    if archive.returncode != 0:
        raise Refusal(f'git archive {head[:12]}: {archive.stderr.decode(errors="replace").strip()}')
    subprocess.run(['tar', '-x', '-C', str(root)], input=archive.stdout, check=True)
    version = subprocess.run(['go', 'env', 'GOVERSION'], cwd=root / sorted(wanted)[0], env=go_env(False),
                             capture_output=True, text=True)
    if version.returncode != 0:
        raise Refusal(f'go env GOVERSION in {sorted(wanted)[0]}: {version.stderr.strip()}')
    return root, version.stdout.strip()


def typed_beyond(readers, go, head):
    """Each Go test whose own text and own file's helpers the diff leaves alike, and that calls,
    or names, a function or method of another test file of its package that the diff changes,
    directly or through others: read with types, from a checkout of head's modules in which go
    list -export compiles what each package imports. Information only: no line is owed for it."""
    held = {'none': '', 'e2e': 'e2e'}
    dirs = {}
    for t in go.alike:
        if t['build'] in held:
            dirs.setdefault(t['build'], set()).add(posixpath.dirname(t['file']) or '.')
    if not dirs:
        return []
    root, toolchain = head_checkout(readers, head, set().union(*dirs.values()))
    out = []
    for build, where in sorted(dirs.items()):
        found = readers.go('calls', str(root), held[build], paths=sorted(where), toolchain=toolchain)
        edges = {(c['file'], c['recv'], c['name']): [(k['file'], k['recv'], k['name']) for k in c['calls']]
                 for c in found}
        reach = reaching(edges, go.changed)
        for t in go.alike:
            if t['build'] != build:
                continue
            reached = first_reached(edges.get((t['file'], '', t['name']), []), reach)
            if reached is not None:
                name = f'{reached[1]}.{reached[2]}' if reached[1] else reached[2]
                out.append(Test('go', posixpath.dirname(t['file']) or '.', t['name'], t['file'], t['line'],
                                f'changed through {reached[0]} {name}', build))
    return out


TS_MODULE = ('', '.ts', '.tsx', '.mts', '.cts', '.js', '.jsx', '.mjs', '.cjs', '/index.ts', '/index.js')


def test_support(path):
    """A module that is test code: a test file, one under a directory named test, tests,
    __tests__ or e2e, or named test... or ...test, or one whose name says fixture, helper or test."""
    parts = PurePosixPath(path).parts
    return (any(part in ('tests', '__tests__', 'e2e') or part.startswith('test') or part.endswith('test')
                for part in parts[:-1])
            or bool(re.search(r'fixture|helper|test', parts[-1], re.I)))


def bun_modules(readers, revision, test_files):
    """The helpers and imports of each test file and of each test-support module they import,
    directly or through other such modules, at the revision: {file: {'helpers', 'imports'}}, and
    for each file the module path each relative import resolves to."""
    present = set(tree(revision))
    read = readers.bun(revision, test_files)
    files, resolved = dict(read['files']), {}
    pending = list(files)
    while pending:
        wanted = []
        for name in pending:
            for local, imported in files[name]['imports'].items():
                target = posixpath.normpath(posixpath.join(posixpath.dirname(name), imported['spec']))
                path = next((target + ext for ext in TS_MODULE if target + ext in present), None)
                if path and test_support(path):
                    resolved[(name, local)] = (path, imported['name'])
                    if path not in files and path not in wanted:
                        wanted.append(path)
        files.update(readers.bun(revision, wanted)['files'] if wanted else {})
        pending = wanted
    return read['cases'], files, resolved


def bun_census(readers, base, head, changes):
    """Each Bun case the diff adds, changes, or changes through a helper of its own file: a
    top-level function of the file that its callback calls, directly or through other helpers of
    the file, whose tokens differ from the base's or that the file lacks at the base. And, as
    information that needs no line, each case whose own text and own file's helpers the diff leaves
    alike and that calls such a helper of a test-support module it imports (test_support), directly
    or through other helpers. A production module a test imports holds no helper: it is the code the
    test tests."""
    pairs = [(old if status != 'A' else None, new) for status, old, new in changes
             if new and BUN_TEST.search(posixpath.basename(new))]
    if not pairs:
        return [], [], []
    # A case is keyed by its file at the head and its name; one the reader cannot name, by the
    # text of its name in its place, so that a case the diff leaves alike is matched all the same.
    def key(case):
        return (case['name'] is None, case['name'] if case['name'] is not None else case['template'])

    before = {}
    olds = [old for old, _ in pairs if old]
    renamed = {old: new for old, new in pairs if old}
    base_cases, base_files, _ = bun_modules(readers, base, olds)
    for case in base_cases:
        before.setdefault((renamed[case['file']], *key(case)), []).append(case['hash'])
    head_cases, head_files, resolved = bun_modules(readers, head, [new for _, new in pairs])
    base_hashes = {(renamed.get(name, name), helper): body['hash']
                   for name, info in base_files.items() for helper, body in info['helpers'].items()}
    changed = {(name, helper) for name, info in head_files.items() for helper, body in info['helpers'].items()
               if base_hashes.get((name, helper)) != body['hash']}

    def callees(name, refs, own_file):
        """The helpers the names a function of file name uses can mean: a helper of the file,
        or, unless own_file, one a test-support module it imports declares."""
        found = set()
        for ref in refs:
            target = (name, ref) if ref in head_files[name]['helpers'] else \
                None if own_file else resolved.get((name, ref))
            if target is not None and target[1] in head_files.get(target[0], {}).get('helpers', {}):
                found.add(target)
        return sorted(found)

    graph = {own_file: {(name, helper): callees(name, body['refs'], own_file)
                        for name, info in head_files.items() for helper, body in info['helpers'].items()}
             for own_file in (True, False)}
    reach = {own_file: reaching(graph[own_file], changed) for own_file in graph}
    out, unnamed, beyond = [], [], []
    for case in head_cases:
        hashes = before.get((case['file'], *key(case)))
        if hashes and case['hash'] in hashes:
            hashes.remove(case['hash'])
            reached = first_reached(callees(case['file'], case['refs'], True), reach[True])
            if reached is None:
                reached = first_reached(callees(case['file'], case['refs'], False), reach[False])
                if reached is not None and case['name'] is not None:
                    beyond.append(Test('bun', posixpath.dirname(case['file']) or '.', case['name'], case['file'],
                                       case['line'], f'changed through {reached[0]} {reached[1]}'))
                continue
            how = f'changed through {reached[1]}'
        else:
            how = 'changed' if hashes is not None else 'added'
        if case['name'] is None:
            unnamed.append(f"UNNAMED bun {case['file']}:{case['line']}: {case['why']}")
            continue
        out.append(Test('bun', posixpath.dirname(case['file']) or '.', case['name'], case['file'],
                        case['line'], how))
    return out, unnamed, beyond


def python_methods(path, text):
    """Each test method of a TestCase class: (module.Class.method, line, hash)."""
    try:
        module = ast.parse(text)
    except SyntaxError as error:
        raise Refusal(f'{path} does not parse: {error}')
    stem = posixpath.basename(path)[:-len('.py')]
    cases, out = set(), []
    for node in module.body:
        if not isinstance(node, ast.ClassDef):
            continue
        bases = [b.attr if isinstance(b, ast.Attribute) else getattr(b, 'id', '') for b in node.bases]
        if not any(b.endswith('TestCase') or b in cases for b in bases):
            continue
        cases.add(node.name)
        for item in node.body:
            if not isinstance(item, (ast.FunctionDef, ast.AsyncFunctionDef)) or not item.name.startswith('test'):
                continue
            body = item.body
            if body and isinstance(body[0], ast.Expr) and isinstance(getattr(body[0], 'value', None), ast.Constant) \
                    and isinstance(body[0].value.value, str):
                body = body[1:]
            text_of = ast.dump(item.args) + ''.join(ast.dump(s) for s in body) + \
                ''.join(ast.dump(d) for d in item.decorator_list)
            out.append((f'{stem}.{node.name}.{item.name}', item.lineno,
                        hashlib.sha256(text_of.encode()).hexdigest()))
    return out


def python_census(base, head, changes):
    out = []
    for status, old, new in changes:
        if not new or not PYTHON_TEST.match(posixpath.basename(new)):
            continue
        before = {}
        if status != 'A':
            text = show(base, old)
            if text is not None:
                before = {name: digest for name, _, digest in python_methods(old, text)}
        for name, line, digest in python_methods(new, show(head, new) or ''):
            if before.get(name) == digest:
                continue
            out.append(Test('python', posixpath.dirname(new) or '.', name, new, line,
                            'changed' if name in before else 'added'))
    return out


def names_word(text, name):
    return text is not None and re.search(rf'(?<![A-Za-z0-9_]){re.escape(name)}(?![A-Za-z0-9_])', text)


def row_for(test, rows, head):
    """The line that runs the test, or None; and, where a line selects it but does not copy its
    file, a note that says so."""
    note = ''
    for row in rows:
        if test.kind == 'go' and test.build == 'none':
            if row.kind != 'go' or row.dir != test.dir or not go_selects(row, row.test, test.name):
                continue
        elif test.kind == 'go':
            if row.kind == 'e2e':
                if not names_word(show(head, row.dir), test.name):
                    continue
            elif row.kind == 'cmd':
                scripts = [w for w in row.files + row.command if w.endswith('.sh')]
                if not (any(go_selects(row, p, test.name) for p in run_patterns(row.command))
                        or any(names_word(show(head, s), test.name) for s in scripts)):
                    continue
            else:
                continue
        elif test.kind == 'bun':
            under = row.dir == '.' or test.file.startswith(row.dir + '/')
            if row.kind != 'bun' or not under or not compiled(row, row.test).search(test.name):
                continue
        elif test.kind == 'python':
            if row.kind != 'python' or row.dir != test.dir or row.test != test.name:
                continue
        if test.file in row.files:
            return row, ''
        note = f'; line {row.number} selects it but does not copy {test.file}'
    return None, note


def rows_command(args):
    base, head = commit(args.base), commit(args.head)
    rows = read_list(args.list)
    records = read_case_one(args.list)
    changes = diff(base, head)
    readers = Readers()
    try:
        go = go_census(readers, base, head, changes)
        bun, unnamed, beyond = bun_census(readers, base, head, changes)
        tests = go.tests + bun
        if args.typed:
            beyond = typed_beyond(readers, go, head) + beyond
    finally:
        readers.close()
    tests += python_census(base, head, changes)
    counts = {kind: sum(t.kind == kind for t in tests) for kind in ('go', 'bun', 'python')}
    if not tests and not unnamed:
        print(f'census: UNKNOWN: the diff from {base[:12]} to {head[:12]} adds or changes no Go, Bun '
              'or Python test, so no line was checked')
        return 1
    by_record = {(kind, directory, name): number for number, kind, directory, name in records}
    used, refused = set(), 0
    missing = unchecked = case_one = 0
    for test in tests:
        if test.kind == 'go' and test.build == 'unbuilt':
            unchecked += 1
            print(f'UNCHECKED {test.shown()}: no linux/amd64 build holds its file, so no line runs it')
            continue
        row, note = row_for(test, rows, head)
        record = by_record.get((test.kind, test.dir, test.name))
        if record is not None:
            used.add(record)
            if not test.how.startswith('changed through'):
                refused += 1
                print(f'CASE 1 REFUSED line {record}: {test.shown()}: its own text changes, so case 1 cannot apply')
            elif row is not None:
                refused += 1
                print(f'CASE 1 REFUSED line {record}: {test.shown()}: line {row.number} runs it as well')
            else:
                case_one += 1
                print(f'CASE 1 line {record}: {test.shown()}')
            continue
        if row is None:
            missing += 1
            print(f'NO ROW {test.shown()}{note}')
    for number, kind, directory, name in records:
        if number not in used:
            refused += 1
            print(f'CASE 1 STALE line {number}: {kind} {directory} {name}: the census lists no such test')
    for line in unnamed:
        print(line)
    files = set(tree(head))
    absent = 0
    for row in rows:
        for path in row.named():
            if path not in files:
                absent += 1
                print(f'NO FILE line {row.number}: {row.kind} {row.dir} {row.test} -- {path}: no file of {head[:12]}')
    for test in beyond:
        print(f'ANOTHER FILE {test.shown()}')
    print(f'census: {len(tests)} tests the diff from {base[:12]} to {head[:12]} adds or changes '
          f'(go {counts["go"]}, bun {counts["bun"]}, python {counts["python"]}); {missing} without a '
          f'row; {case_one} by case 1; {refused} case-1 records refused; {len(unnamed)} unnamed; '
          f'{unchecked} unchecked; {absent} naming a file the head lacks; information: {len(beyond)} '
          f'changed only through another file\'s helper{"" if args.typed else " (Go read with --typed only)"}')
    return 1 if missing or refused or unnamed or unchecked or absent else 0


# ---- copies --------------------------------------------------------------------------------------

class GoTree:
    """The Go files of one revision, read a directory at a time, and each directory's declarations
    that a build with no tag holds, by name."""

    def __init__(self, readers, revision):
        self.readers, self.revision, self.dirs, self.index = readers, revision, {}, {}

    def files(self, directory):
        if directory not in self.dirs:
            paths = [p for p in tree(self.revision, directory)
                     if p.endswith('.go') and (posixpath.dirname(p) or '.') == directory]
            read = self.readers.go('files', self.revision, paths=paths) if paths else []
            self.dirs[directory] = {f['file']: f for f in read}
        return self.dirs[directory]

    def declared(self, directory, package, name):
        """Each declaration that a build with no tag holds of name in the package of the
        directory, (file, '', hash); or, for a name '.<method>', of each method of that name,
        (file, receiver's type, hash)."""
        if directory not in self.index:
            index = {}
            for f in self.files(directory).values():
                if f['build'] != 'none':
                    continue
                for d in f['decls']:
                    keys = [(key, '') for key in d['names']] or ([('.' + d['method'], d['recv'])] if d.get('method') else [])
                    for key, member in keys:
                        index.setdefault(key, []).append((f['package'], f['file'], member, d['hash']))
            self.index[directory] = index
        return [(file, member, digest) for pkg, file, member, digest in self.index[directory].get(name, [])
                if pkg == package]

    def declaration_at(self, path, line):
        """The top-level declaration of a file that holds a line: (name, or '.<method>', the
        receiver's type or '', hash, package), or None."""
        info = self.files(posixpath.dirname(path) or '.').get(path)
        for d in (info or {}).get('decls', []):
            if d['first'] <= line <= d['last']:
                if d['names']:
                    return d['names'][0], '', d['hash'], info['package']
                if d.get('method'):
                    return '.' + d['method'], d['recv'], d['hash'], info['package']
        return None


class TypedUses:
    """For each Go file of head, where each name, method or field it uses from another file is
    declared, read with types (go list -export compiles what each package imports) in a checkout
    of head's modules, a directory at a time."""

    def __init__(self, readers, head, dirs):
        self.readers, self.modules, self.uses, self.read = readers, module_dirs(head), {}, set()
        self.root, self.toolchain = head_checkout(readers, head, dirs)
        self.fetch(dirs)

    def fetch(self, dirs):
        wanted = sorted(set(dirs) - self.read)
        if wanted:
            self.read.update(wanted)
            for f in self.readers.go('uses', str(self.root), '', paths=wanted, toolchain=self.toolchain):
                self.uses[f['file']] = f['uses']

    def of(self, path):
        """Each (file, line) path uses from another file, the file as a path of the checkout."""
        self.fetch([posixpath.dirname(path) or '.'])
        out = []
        for use in self.uses.get(path, []):
            file = use['file']
            if file.startswith('/') or not any(file.startswith(m + '/') for m in self.modules):
                out.append((file, use['line']))
                continue
            directory = import_dir(self.modules, posixpath.dirname(file))
            if directory is not None:
                out.append((posixpath.join(directory, posixpath.basename(file)), use['line']))
        return out


CI_READS = re.compile(r'^//ci:reads (\S+)', re.M)


def needed_copies(row, head_tree, base_tree, typed):
    """Each test file a go line must copy and does not: the test files of head that declare a name,
    method or field the line's copied Go files use, directly or through the files it must copy,
    where the base with the line's copies in place lacks that declaration or holds it with other
    text; and each file a copied Go file names in a "//ci:reads <path>" line, the file it reads
    as it runs, that the base lacks or holds with other text. A name of production code is the
    base's to lack: that is what the line's BUILD-FAILED reads."""
    copied = set(row.files)
    queue, seen, needs = [p for p in row.files if p.endswith('.go')], set(), []
    while queue:
        path = queue.pop(0)
        if path in seen:
            continue
        seen.add(path)
        for read in CI_READS.findall(show(head_tree.revision, path) or ''):
            if read in copied or show(base_tree.revision, read) == show(head_tree.revision, read):
                continue
            copied.add(read)
            needs.append((read, 'ci:reads', 'the base lacks it' if show(base_tree.revision, read) is None
                          else 'the base holds it otherwise'))
        for file, line in typed.of(path):
            if file == path or file in copied or not is_test_file(file):
                continue
            decl = head_tree.declaration_at(file, line)
            if decl is None:
                continue
            name, member, digest, package = decl
            at_base = [(f, d) for f, m, d in base_tree.declared(posixpath.dirname(file) or '.', package, name)
                       if m == member]
            if any(d == digest and f not in copied for f, d in at_base):
                continue
            copied.add(file)
            queue.append(file)
            needs.append((file, f'{member}{name}' if member else name,
                          'the base holds it otherwise' if at_base else 'the base lacks it'))
    return needs


def copies_command(args):
    base, head = commit(args.base), commit(args.head)
    rows = [row for row in read_list(args.list) if row.kind == 'go']
    if not rows:
        print(f'census: UNKNOWN: {args.list} holds no go line, so no copy set was read')
        return 1
    readers = Readers()
    short = 0
    try:
        head_tree, base_tree = GoTree(readers, head), GoTree(readers, base)
        dirs = {posixpath.dirname(p) or '.' for row in rows for p in row.files if p.endswith('.go')}
        typed = TypedUses(readers, head, dirs)
        for row in rows:
            needs = needed_copies(row, head_tree, base_tree, typed)
            short += bool(needs)
            for file, name, why in needs:
                print(f'COPY line {row.number}: go {row.dir} {row.test} -- needs {file} ({name}: {why})')
    finally:
        readers.close()
    print(f'census: {len(rows)} go lines read against {base[:12]}; {short} do not copy each test file they need')
    return 1 if short else 0


# ---- causes --------------------------------------------------------------------------------------

VERDICT = re.compile(r'^(RED|BUILD-FAILED|GREEN|NO-TEST) line (\d+): (\S+) (\S+) (\S+) -- (.*)$')
ERROR_FILE = re.compile(r'(?:^|\s)((?:[^\s:]*/)?[^\s:/]+\.go):\d+:\d+: ')
UNDEFINED = re.compile(r'(?:^|\s)undefined: ([A-Za-z_]\w*(?:\.[A-Za-z_]\w*)?)')
NO_MEMBER = re.compile(r'\(type (\S+?) has no field or method ([A-Za-z_]\w*)')
UNKNOWN_FIELD = re.compile(r'unknown field ([A-Za-z_]\w*) in struct literal of type ([^\s,);]+)')
LACKS = re.compile(r'what the base lacks: ([^:]*): ')
DRIVER = re.compile(r'the e2e driver in (\S+) \(')
MISSING_FILE = re.compile(r'production implementation missing: (\S+)')
MISSING_EXPORT = re.compile(r"Export named '([^']+)' not found in module '([^']+)'")
WORKTREE = re.compile(r'/red-at-base\.[^/]+/base/(.+)$')


class GoName:
    def __init__(self, label, name, home, pkg=None, type_name=None, either=None):
        self.label, self.name, self.home = label, name, home
        self.pkg, self.type_name, self.either = pkg, type_name, either

    def matches(self, d):
        if self.either:
            return any(other.matches(d) for other in self.either)
        if d['name'] != self.name:
            return False
        if self.type_name:
            if d['type'] != self.type_name:
                return False
            return d['package'] == self.pkg if self.pkg else d['dir'] == self.home
        if d['type']:
            return False
        return d['package'] == self.pkg if self.pkg else d['dir'] == self.home


def short_type(text):
    """A type as an error writes it: (package, type name), its pointer, path and arguments left out."""
    text = re.sub(r'\[.*\]$', '', text.lstrip('*').replace('"', ''))
    text = text.rsplit('/', 1)[-1]
    pkg, _, name = text.rpartition('.')
    return pkg or None, name


def in_worktree(path):
    match = WORKTREE.search(path)
    if match:
        return match.group(1)
    return None if path.startswith('/') else posixpath.normpath(path)


def error_home(where, home):
    """The package directory of the file a compile error names: its path is relative to the
    directory go ran in, or a path in the base's worktree."""
    if where.startswith('/'):
        mapped = in_worktree(where)
        return posixpath.dirname(mapped) or '.' if mapped else home
    return posixpath.normpath(posixpath.join(home, posixpath.dirname(where)))


def error_names(text, home):
    """The names one compile error says the base lacks, each looked up from home."""
    out = []
    for match in UNDEFINED.finditer(text):
        pkg, _, name = match.group(1).rpartition('.')
        out.append(GoName(match.group(1), name, home, pkg=pkg or None))
    for pattern, member_first in ((NO_MEMBER, False), (UNKNOWN_FIELD, True)):
        for match in pattern.finditer(text):
            member, typ = (match.group(1), match.group(2)) if member_first else (match.group(2), match.group(1))
            pkg, type_name = short_type(typ)
            out.append(GoName(f'{type_name}.{member}', member, home, pkg=pkg, type_name=type_name))
    return out


def go_names(text, home):
    """The names the compile errors of a line say the base lacks: each error, from its
    <file>:<line>:<column> to the next one's, looked up from the package of its own file. Text with
    no such error is read whole from home."""
    found = list(ERROR_FILE.finditer(text))
    if not found:
        return error_names(text, home)
    out = []
    for at, match in enumerate(found):
        end = found[at + 1].start() if at + 1 < len(found) else len(text)
        out += error_names(text[match.start():end], error_home(match.group(1), home))
    return out


def lacks_names(item, home):
    parts = item.split('.')
    if len(parts) == 1:
        return GoName(item, item, home)
    if len(parts) == 2:
        return GoName(item, parts[1], home, either=[GoName(item, parts[1], home, pkg=parts[0]),
                                                    GoName(item, parts[1], home, type_name=parts[0])])
    return GoName(item, parts[-1], home, pkg=parts[-3], type_name=parts[-2])


def names_of(kind, directory, why):
    """What one BUILD-FAILED line names: Go names, and ('file', path) or ('export', path, name)."""
    out = []
    if kind == 'e2e':
        driver = DRIVER.search(why)
        home = driver.group(1) if driver else directory
        lacks = LACKS.search(why)
        errors = why[lacks.end():] if lacks else why
        if lacks and not ERROR_FILE.search(errors):
            # No compile error names a file, so the names are read from the list, in the driver's
            # package.
            items = [i.strip() for i in lacks.group(1).split(',') if i.strip()]
            if items and items[-1].endswith('...'):
                items.pop()
            out += [lacks_names(item, home) for item in items]
        out += go_names(errors, home)
    elif kind == 'go':
        out += go_names(why, directory)
    for match in MISSING_FILE.finditer(why):
        out.append(('file', in_worktree(match.group(1)), match.group(1)))
    for match in MISSING_EXPORT.finditer(why):
        out.append(('export', in_worktree(match.group(2)), match.group(1)))
    seen, unique = set(), []
    for name in out:
        key = (name.label, name.home) if isinstance(name, GoName) else name
        if key not in seen:
            seen.add(key)
            unique.append(name)
    return unique


def exports(text, name):
    if text is None:
        return False
    word = re.escape(name)
    return bool(re.search(rf'\bexport\s+(?:declare\s+)?(?:default\s+)?(?:async\s+)?'
                          rf'(?:function\*?|class|const|let|var|type|interface|enum|namespace)\s+{word}\b', text)
                or re.search(rf'\bexport\s*(?:type\s*)?\{{[^}}]*\b{word}\b[^}}]*\}}', text))


def judge_go(name, decls):
    def where(revision, test):
        return sorted({d['file'] for d in decls[revision] if name.matches(d) and is_test_file(d['file']) == test})
    head_production, head_tests, base_production = where('head', False), where('head', True), where('base', False)
    if head_production and not base_production:
        return 'PRODUCTION', f'declared at HEAD in {", ".join(head_production)}, and at BASE in no production file'
    if not head_production and head_tests:
        return 'TEST-HELPER', f'declared at HEAD only in test files: {", ".join(head_tests)}'
    if head_production:
        return 'UNJUDGED', f'declared in production at BASE as well: {", ".join(base_production)}'
    return 'UNJUDGED', 'declared at HEAD in no Go file the census reads'


def judge_file(name, base, head):
    kind, path = name[0], name[1]
    if path is None:
        return f'{name[2]}', ('UNJUDGED', 'the path is in no worktree of the base the census knows')
    if kind == 'file':
        at_head, at_base = show(head, path) is not None, show(base, path) is not None
        label = path
    else:
        at_head, at_base = exports(show(head, path), name[2]), exports(show(base, path), name[2])
        label = f'{path} {name[2]}'
    if at_head and is_test_file(path):
        return label, ('TEST-HELPER', 'a test file holds it at HEAD')
    if at_head and not at_base:
        return label, ('PRODUCTION', 'HEAD holds it and BASE does not')
    if at_head:
        return label, ('UNJUDGED', 'BASE holds it as well')
    return label, ('UNJUDGED', 'HEAD does not hold it')


def causes_command(args):
    base, head = commit(args.base), commit(args.head)
    try:
        lines = Path(args.output).read_text(errors='replace').splitlines()
    except OSError as error:
        raise Refusal(f'the output {args.output} cannot be read: {error}')
    verdicts = [m for m in map(VERDICT.match, lines) if m]
    if not verdicts:
        print(f'census: UNKNOWN: {args.output} holds no verdict line of red-at-base.sh, so no cause was read')
        return 1
    failed = [(m, names_of(m.group(3), m.group(4), m.group(6))) for m in verdicts if m.group(1) == 'BUILD-FAILED']
    wanted = sorted({n.name for _, names in failed for n in names if isinstance(n, GoName)})
    decls = {'head': [], 'base': []}
    if wanted:
        readers = Readers()
        try:
            for key, revision in (('head', head), ('base', base)):
                files = [p for p in tree(revision) if p.endswith('.go')]
                decls[key] = readers.go('decls', revision, *wanted, paths=files)
        finally:
            readers.close()
    counts = {'PRODUCTION': 0, 'TEST-HELPER': 0, 'UNJUDGED': 0}
    for match, names in failed:
        readings = []
        for name in names:
            if isinstance(name, GoName):
                readings.append((name.label, judge_go(name, decls)))
            else:
                readings.append(judge_file(name, base, head))
        found = {reading for _, (reading, _) in readings}
        reading = 'TEST-HELPER' if 'TEST-HELPER' in found else 'UNJUDGED' if 'UNJUDGED' in found or not readings else 'PRODUCTION'
        counts[reading] += 1
        said = '; '.join(f'{label}: {r} ({why})' for label, (r, why) in readings) or \
            'the build error names nothing the census reads'
        print(f'{reading} line {match.group(2)}: {match.group(3)} {match.group(4)} {match.group(5)} -- {said}')
    print(f'census: {len(failed)} BUILD-FAILED lines of {len(verdicts)} verdict lines: PRODUCTION '
          f'{counts["PRODUCTION"]}, TEST-HELPER {counts["TEST-HELPER"]}, UNJUDGED {counts["UNJUDGED"]}')
    return 0 if counts['PRODUCTION'] == len(failed) else 1


def main(argv):
    parser = argparse.ArgumentParser(prog='census.py', description=__doc__.split('\n\n')[0])
    commands = parser.add_subparsers(dest='command', required=True)
    rows = commands.add_parser('rows', help='each test of the diff with no line of the list')
    copies = commands.add_parser('copies', help='each file a go line must copy and does not')
    causes = commands.add_parser('causes', help='what each BUILD-FAILED line says the base lacks')
    rows.add_argument('--base', required=True, help="the census base: the commit the change's tests are read against")
    for command in (copies, causes):
        command.add_argument('--base', required=True,
                             help="the commit red-at-base.sh builds on: main's merge-base with --head")
    for command in (rows, copies, causes):
        command.add_argument('--head', required=True)
    for command in (rows, copies):
        command.add_argument('--list', required=True)
    rows.add_argument('--typed', action='store_true',
                      help="also read, with types, each Go test changed only through another file's helper")
    causes.add_argument('--output', required=True)
    args = parser.parse_args(argv)
    try:
        top = subprocess.run(['git', 'rev-parse', '--show-toplevel'], capture_output=True, text=True)
        if top.returncode != 0:
            raise Refusal('the current directory is in no git checkout')
        if args.command == 'causes':
            args.output = os.path.abspath(args.output)
        else:
            args.list = os.path.abspath(args.list)
        os.chdir(top.stdout.strip())
        return {'rows': rows_command, 'copies': copies_command, 'causes': causes_command}[args.command](args)
    except Refusal as refusal:
        print(f'census.py: {refusal}', file=sys.stderr)
        return 2


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
