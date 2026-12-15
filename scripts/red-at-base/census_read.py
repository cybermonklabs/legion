"""census_read.py: what census.py reads a checkout with: the git object store of the current
directory, the census's Go and Bun readers, and the graph of helpers its census walks."""
import functools
import json
import os
from pathlib import Path, PurePosixPath
import posixpath
import re
import shutil
import subprocess
import tempfile

HERE = Path(os.path.abspath(__file__)).parent
BUN_TEST = re.compile(r'(\.test\.|_test\.|\.spec\.|_spec\.)(ts|tsx|js|jsx|mjs|cjs|mts|cts)$')
PYTHON_TEST = re.compile(r'(^test_.*|.*_test)\.py$')


class Refusal(Exception):
    """An argument, the list or a commit the census cannot read: exit 2."""


def git(*args, stdin=None):
    run = subprocess.run(['git', *args], input=stdin, capture_output=True, text=True)
    if run.returncode != 0:
        raise Refusal(f'git {" ".join(args)}: {run.stderr.strip()}')
    return run.stdout


def commit(name):
    run = subprocess.run(['git', 'rev-parse', '--verify', '--quiet', f'{name}^{{commit}}'],
                         capture_output=True, text=True)
    if run.returncode != 0:
        raise Refusal(f'{name} names no commit of this checkout')
    return run.stdout.strip()


@functools.cache
def show(revision, path):
    run = subprocess.run(['git', 'show', f'{revision}:{path}'], capture_output=True, text=True)
    return run.stdout if run.returncode == 0 else None


def tree(revision, directory=None):
    """The paths of the revision: every file, or the entries of one directory ('.' the top)."""
    if directory is None:
        args = ['ls-tree', '-r', '-z', '--name-only', revision]
    elif directory == '.':
        args = ['ls-tree', '-z', '--name-only', revision]
    else:
        args = ['ls-tree', '-z', '--name-only', revision, '--', directory.rstrip('/') + '/']
    return [p for p in git(*args).split('\0') if p]


def go_ignored(path):
    return any(part == 'testdata' or part.startswith(('.', '_')) for part in PurePosixPath(path).parts[:-1])


def go_env(offline=True, **extra):
    """The environment of each go command the census runs: no GOFLAGS and GOWORK off; offline,
    GOPROXY off as well, and otherwise the caller's GOPROXY, so that a go command that reads head's
    modules can fetch the modules and the toolchain a cold module cache lacks."""
    env = {k: v for k, v in os.environ.items() if k != 'GOFLAGS'}
    env.update(GOWORK='off', **extra)
    if offline:
        env['GOPROXY'] = 'off'
    return env


class Readers:
    """The census's readers: its Go program, built once into a directory of its own with the go on
    PATH, offline (it needs no module), and once more for the typed reading with the toolchain head's
    module selects, whose go list may fetch modules; and its Bun reader, run with the bun on PATH."""

    def __init__(self):
        self.tmp = tempfile.mkdtemp(prefix='census.')
        self.built = {}

    def close(self):
        shutil.rmtree(self.tmp, ignore_errors=True)

    def program(self, toolchain):
        """The Go reader, built with the toolchain named ('local', the go on PATH)."""
        if toolchain not in self.built:
            module = Path(self.tmp) / f'module-{toolchain}'
            (module / 'census').mkdir(parents=True)
            shutil.copy(HERE / 'go.mod', module / 'go.mod')
            shutil.copytree(HERE / 'census' / 'go-tests', module / 'census' / 'go-tests')
            out = str(Path(self.tmp) / f'go-tests-{toolchain}')
            build = subprocess.run(['go', 'build', '-o', out, './census/go-tests'], cwd=module,
                                   env=go_env(toolchain == 'local', GOTOOLCHAIN=toolchain), capture_output=True,
                                   text=True)
            if build.returncode != 0:
                raise Refusal(f'the census could not build its Go reader: {build.stderr.strip()}')
            self.built[toolchain] = out
        return self.built[toolchain]

    def go(self, *args, paths, toolchain='local'):
        run = subprocess.run([self.program(toolchain), *args], input=''.join(p + '\n' for p in paths),
                             env=go_env(toolchain == 'local'), capture_output=True, text=True)
        if run.returncode != 0:
            raise Refusal(f'the Go reader failed: {run.stderr.strip()}')
        return json.loads(run.stdout)

    def bun(self, revision, paths):
        if not paths:
            return {'cases': [], 'files': {}}
        run = subprocess.run(['bun', str(HERE / 'census-ts-tests.cjs'), revision],
                             input=''.join(p + '\n' for p in paths), capture_output=True, text=True)
        if run.returncode != 0:
            raise Refusal(f'the Bun reader failed: {run.stderr.strip()}')
        return json.loads(run.stdout)


class Test:
    def __init__(self, kind, directory, name, file, line, how, build='none'):
        self.kind, self.dir, self.name, self.file, self.line = kind, directory, name, file, line
        self.how, self.build = how, build

    def shown(self):
        name = f'"{self.name}"' if self.kind == 'bun' else self.name
        return f'{self.kind} {self.dir} {name} ({self.file}:{self.line}, {self.how})'


def diff(base, head):
    """Each path the diff changes: (status, path at base, path at head)."""
    words = git('diff', '-z', '--name-status', '-M', base, head).split('\0')
    out, i = [], 0
    while i < len(words) and words[i]:
        status = words[i]
        if status[0] in 'RC':
            out.append((status[0], words[i + 1], words[i + 2]))
            i += 3
        else:
            path = words[i + 1]
            out.append((status[0], None if status[0] == 'A' else path, None if status[0] == 'D' else path))
            i += 2
    return out


def reaching(successors, changed):
    """For each helper, the first changed helper it reaches through the helpers it calls (itself
    when it changed), or None: a fixpoint over the graph successors gives (helper -> the helpers
    it calls, sorted), so each helper is read a bounded number of times however many tests call it."""
    reach = {node: (node if node in changed else None) for node in successors}
    moved = True
    while moved:
        moved = False
        for node in sorted(successors):
            if reach[node] is not None:
                continue
            for next_node in successors[node]:
                if reach.get(next_node) is not None:
                    reach[node] = reach[next_node]
                    moved = True
                    break
    return reach


def first_reached(callees, reach):
    """The first changed helper a test reaches through the helpers its body calls, or None."""
    return next((reach[callee] for callee in callees if reach.get(callee) is not None), None)


def module_dirs(revision):
    """Each Go module of the revision: its path, and the directory its go.mod is in."""
    out = {}
    for path in tree(revision):
        if posixpath.basename(path) == 'go.mod':
            match = re.search(r'^module\s+(\S+)', show(revision, path) or '', re.M)
            if match:
                out[match.group(1)] = posixpath.dirname(path) or '.'
    return out


def import_dir(modules, path):
    """The directory of the revision that holds the package of an import path, or None."""
    module = max((m for m in modules if path == m or path.startswith(m + '/')), key=len, default=None)
    if module is None:
        return None
    rest = path[len(module):].lstrip('/')
    return posixpath.normpath(posixpath.join(modules[module], rest)) if rest else modules[module]


def is_test_file(path):
    """A test file, or a Go file of a test-support package (a directory named test... or
    ...test above it)."""
    base = posixpath.basename(path)
    if base.endswith('.go') and any(part.startswith('test') or part.endswith('test')
                                    for part in PurePosixPath(path).parts[:-1]):
        return True
    return base.endswith('_test.go') or bool(BUN_TEST.search(base)) or bool(PYTHON_TEST.match(base))
