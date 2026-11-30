#!/usr/bin/env python3
"""Run the repository's formal models with the pinned checkers."""

import argparse
from collections import defaultdict
from contextlib import contextmanager, suppress
from dataclasses import dataclass
import json
import math
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[2]
MANIFEST = 'tests/models/manifest.json'
INSTALLER = '.github/actions/install-model-tools/install.sh'
ELAN_INSTALLER = '.github/actions/install-elan/install.sh'
FETCH_HELPER = '.github/scripts/ci-tools.sh'
TOOL_ROWS = '.github/ci-tools.yaml'
GLOBAL_PATHS = (MANIFEST, 'tests/models/models.py', 'tests/models/models_test.py', TOOL_ROWS, FETCH_HELPER,
                '.github/actions/install-model-tools', '.github/actions/install-elan',
                '.github/actions/go-test-events-upload', '.github/ci-gates/formal-models.py',
                '.github/workflows/ci.yaml', '.github/workflows/ci-job-formal-models.yaml',
                '.github/workflows/formal-models-deep.yaml')
STAGES = {'quint': ('typecheck', 'test', 'simulate', 'exhaustive', 'go-tests'),
          'lean': ('build', 'axioms', 'go-tests', 'fuzz')}
IDENT = r'[A-Za-z_][A-Za-z0-9_]*'
LEAN_THEOREM = r'\s*(?:private\s+)?theorem\s+([^\s\[({:]+)'
DURATION_PART = r'(\d+(?:\.\d*)?|\.\d+)(ns|us|µs|μs|ms|s|m|h)'
CHECK_TIMEOUT = 600
DEFAULT_TLC_TIMEOUT = '1800s'
# Keep in sync with jobs.formal-models.timeout-minutes in .github/workflows/ci-job-formal-models.yaml.
DEEP_JOB_TIMEOUT_MINUTES = 350
JOB_IMAGE = ('docker.io/library/debian:bookworm-slim@sha256:'
             'e67eeead736ff7bbe258ef088bff683635c561b1fcfefad0806c1df4ab49ce0e')


class UsageError(ValueError):
    pass


def matches(pattern, value):
    return isinstance(value, str) and re.fullmatch(pattern, value) is not None


def positive(value):
    return type(value) is int and value > 0


def seed_ok(value):
    # Quint's CLI reads a natural number as a BigInt.
    return matches(r'[0-9]+|0[xX][0-9a-fA-F]+|0[bB][01]+|0[oO][0-7]+', value)


def duration_seconds(value):
    scale = {'ns': 1e-9, 'us': 1e-6, 'µs': 1e-6, 'μs': 1e-6,
             'ms': .001, 's': 1, 'm': 60, 'h': 3600}
    if not matches(rf'\+?(?:{DURATION_PART})+', value):
        return 0
    seconds = sum(float(number) * scale[unit] for number, unit in re.findall(DURATION_PART, value))
    return seconds if seconds <= 9223372036.854775807 else 0


def tlc_timeout(bounds):
    return bounds.get('timeout', DEFAULT_TLC_TIMEOUT)


def quint_entry(config, bounds):
    return bounds.get('main', config['main']), bounds.get('module', config['module'])


def tlc_follows_simulation(depth, stages):
    """Whether this run's exhaustive stage follows its simulate stage, so TLC decides what sampling missed."""
    return all(stage in stages and stage in depth for stage in ('simulate', 'exhaustive'))


def simulation_backed(model, depth, stages):
    """Whether a simulated trace also decides for TLC: both stages run the same main file and module."""
    if not tlc_follows_simulation(depth, stages):
        return False
    sim_file, sim_module = quint_entry(model['quint'], depth['simulate'])
    tlc_file, tlc_module = quint_entry(model['quint'], depth['exhaustive'])
    return Path(sim_file) == Path(tlc_file) and sim_module == tlc_module


def quint_stage_checks(props, stage, depth):
    """Yield each property the stage checks and whether TLC checks it in the combined run."""
    if stage not in depth:
        return
    tlc = stage == 'exhaustive'
    for prop in props:
        temporal = prop.get('temporal', False)
        if 'go_test' in prop or (not tlc and temporal):
            continue
        combined = tlc and not temporal and prop['kind'] == 'hold'
        yield prop, combined


def tlc_run_count(model, depth, stages):
    """Count the TLC runs when simulation finds every trace and holds pass."""
    if 'exhaustive' not in stages:
        return 0
    backed = simulation_backed(model, depth, stages)
    combined_run, singles, fault_targets = False, 0, set()
    for prop, combined in quint_stage_checks(model['properties'], 'exhaustive', depth):
        combined_run |= combined
        if not backed or prop.get('temporal'):
            singles += not combined
            fault_targets.add(prop['name'])
    return combined_run + singles + sum(fault['violates'] in fault_targets for fault in model['faults'])


def deep_check_seconds(model):
    depth = model['depths']['deep']
    if model['kind'] == 'lean':
        return duration_seconds(depth['fuzz'])
    if 'exhaustive' not in depth:
        return 0
    return tlc_run_count(model, depth, STAGES['quint']) * duration_seconds(tlc_timeout(depth['exhaustive']))


def under(path, parent):
    return path == parent or path.startswith(parent.rstrip('/') + '/')


def product(path):
    parts = Path(path).parts
    return parts[1] if len(parts) >= 2 and parts[0] == 'packages' else None


def quint_definitions(path, module):
    # Check declaration names offline; Quint itself checks syntax, types, effects and imports.
    source = re.sub(r'//[^\n]*|/\*[\s\S]*?\*/|"(?:\\.|[^"\\])*"', ' ', path.read_text())
    tokens = re.findall(rf'{IDENT}(?:::{IDENT})*|[{{}}]', source)
    scope = 0
    active = False
    definitions = None
    for i, token in enumerate(tokens):
        if scope == 0 and token == 'module' and tokens[i + 1:i + 3] == [module, '{']:
            active = True
            definitions = set()
        elif token == '{':
            scope += 1
        elif token == '}':
            scope -= 1
            if active and scope == 0:
                break
        elif active and scope == 1 and token in {'val', 'def', 'invariant', 'observation', 'temporal'}:
            definitions.update(tokens[i + 1:i + 2])
    return definitions


def patch_paths(path):
    """Read the repository paths from a -p1 unified diff (including new/deleted files)."""
    lines = path.read_text().splitlines()
    paths = set()
    for old, new, hunk in zip(lines, lines[1:], lines[2:]):
        if not (old.startswith('--- ') and new.startswith('+++ ') and hunk.startswith('@@ ')):
            continue
        for line, prefix in ((old, 'a/'), (new, 'b/')):
            name = line[4:].split('\t', 1)[0]
            if name == '/dev/null':
                continue
            if not name.startswith(prefix) or not relative_path(name[2:]):
                raise ValueError('diff paths must use a/<path> and b/<path>')
            paths.add(name[2:])
    if not paths:
        raise ValueError('expected a unified diff with a/<path> and b/<path> headers')
    return paths


def relative_path(value):
    return (isinstance(value, str) and bool(value) and not value.startswith('/')
            and '\x00' not in value and '\n' not in value and '\r' not in value
            and '..' not in Path(value).parts)


class Validator:
    def __init__(self, root, prefix='manifest: '):
        self.root = root
        self.prefix = prefix

    def require(self, condition, field, why):
        if not condition:
            raise UsageError(f'{self.prefix}{field}: {why}')

    def fields(self, value, field, required='', optional=''):
        self.require(isinstance(value, dict), field, 'expected an object')
        prefix = field + '.' if field else ''
        for name in required.split():
            self.require(name in value, prefix + name, 'required')
        for name in value.keys() - set((required + ' ' + optional).split()):
            self.require(False, prefix + name, 'unknown field')

    def array(self, value, field):
        self.require(isinstance(value, list), field, 'expected an array')
        return enumerate(value)

    def string(self, value, field):
        self.require(matches(r'[^\x00\r\n]+', value) and value.strip(), field, 'expected a non-empty string')

    def unique(self, value, seen, field, pattern=None):
        self.string(value, field)
        self.require(pattern is None or matches(pattern, value), field, f'expected {pattern}')
        self.require(value not in seen, field, 'duplicate name')
        seen.add(value)

    def path(self, value, field, parent=None, kind='path'):
        parent = self.root if parent is None else parent
        self.require(relative_path(value), field, 'expected a relative path without ..')
        path = parent / value
        self.require(path.resolve().is_relative_to(parent.resolve()), field, 'path leaves its directory')
        check = {'path': path.exists, 'file': path.is_file, 'directory': path.is_dir}[kind]
        self.require(check(), field, f'{kind} does not exist: {value}')
        return path

    def quint_main(self, config, field, directory, fallback=None):
        main = self.path(config.get('main', (fallback or {}).get('main')), field + '.main', directory, 'file')
        module = config.get('module', (fallback or {}).get('module'))
        self.require(matches(IDENT, module), field + '.module', 'expected a Quint module name')
        try:
            definitions = quint_definitions(main, module)
        except (OSError, UnicodeError) as err:
            self.require(False, field + '.main', str(err))
        self.require(definitions is not None, field + '.module', f'{module} is not declared in {main.name}')
        return definitions

    def model(self, model):
        self.fields(model, '', 'id kind dir code properties faults depths inputs', 'quint lean go_tests')
        kind = model['kind']
        self.require(kind in ('quint', 'lean'), 'kind', 'expected quint or lean')
        other = 'lean' if kind == 'quint' else 'quint'
        self.require(other not in model, other, f'not a field of a {kind} model')
        directory = self.path(model['dir'], 'dir', kind='directory')
        location = directory.resolve().relative_to(self.root.resolve()).as_posix()
        products = set()
        for i, path in self.array(model['code'], 'code'):
            resolved = self.path(path, f'code[{i}]').resolve().relative_to(self.root.resolve()).as_posix()
            products.add(product(resolved))
            self.require(not product(location) or product(location) == product(resolved),
                         f'code[{i}]', f'code must be under packages/{product(location)}/')
        self.require(len(products - {None}) <= 1 or location == f'tests/models/{model["id"]}',
                     'dir', f'cross-product models must be under tests/models/{model["id"]}')

        config = model.get(kind)
        definitions = {}
        if kind == 'quint':
            self.fields(config, kind, 'main module tests')
            definitions['quint'] = self.quint_main(config, kind, directory)
            for i, path in self.array(config['tests'], 'quint.tests'):
                self.path(path, f'quint.tests[{i}]', directory, 'file')
        else:
            self.fields(config, kind, 'exe proofs axioms_script exe_env')
            self.require(matches(r'[A-Za-z0-9_-][A-Za-z0-9_.-]*', config['exe']), 'lean.exe', 'expected a binary name')
            proofs = self.path(config['proofs'], 'lean.proofs', directory, 'file')
            definitions['lean'] = set(re.findall('^' + LEAN_THEOREM, proofs.read_text(), re.M))
            self.path(config['axioms_script'], 'lean.axioms_script', kind='file')
            self.require(matches(IDENT, config['exe_env']), 'lean.exe_env', 'expected an environment variable name')

        go_names = set()
        for i, test in self.array(model.get('go_tests', []), 'go_tests'):
            field = f'go_tests[{i}]'
            self.fields(test, field, 'name module package run', 'fuzz')
            self.unique(test['name'], go_names, field + '.name')
            module = self.path(test['module'], field + '.module', kind='directory')
            self.require((module / 'go.mod').is_file(), field + '.module', 'directory has no go.mod')
            self.path(test['package'], field + '.package', module, 'directory')
            self.require(not test['package'].startswith('-'), field + '.package', 'expected a Go package path')
            self.string(test['run'], field + '.run')
            if 'fuzz' in test:
                self.require(matches(r'Fuzz' + IDENT + r'|Fuzz', test['fuzz']), field + '.fuzz', 'expected a Go fuzz target name')

        names = set()
        fault_targets = set()
        quint_props = set()
        for i, prop in self.array(model['properties'], 'properties'):
            field = f'properties[{i}]'
            self.fields(prop, field, 'name kind', 'go_test theorem temporal')
            name = prop['name']
            self.unique(name, names, field + '.name', IDENT)
            self.require(prop['kind'] in ('hold', 'violate', 'witness'), field + '.kind', 'expected hold, violate or witness')
            if prop['kind'] != 'violate':
                fault_targets.add(name)
            if 'go_test' in prop:
                self.require(isinstance(prop['go_test'], str) and prop['go_test'] in go_names,
                             field + '.go_test', 'must name one of this model’s go_tests')
                self.require('theorem' not in prop, field + '.theorem', 'a Go property does not name a theorem')
            elif kind == 'lean':
                theorem = prop.get('theorem')
                self.require(matches(rf'{IDENT}(?:\.{IDENT})*', theorem) and
                             theorem.rsplit('.', 1)[-1] in definitions['lean'],
                             field + '.theorem', 'must name a theorem of lean.proofs')
            else:
                self.require('theorem' not in prop, field + '.theorem', 'a Quint property does not name a theorem')
                self.require(name in definitions['quint'], field + '.name', 'no such definition in the main module')
                quint_props.add(name)
            if 'temporal' in prop:
                self.require(type(prop['temporal']) is bool and kind == 'quint' and 'go_test' not in prop,
                             field + '.temporal', 'expected a boolean on a Quint property')
                self.require(not prop['temporal'] or prop['kind'] != 'witness',
                             field + '.temporal', 'a witness must be a state observation')
        self.require(names, 'properties', 'at least one property is required')
        self.require(go_names <= {p.get('go_test') for p in model['properties']},
                     'go_tests', 'each Go test must be named by a property')

        faults = set()
        for i, fault in self.array(model['faults'], 'faults'):
            field = f'faults[{i}]'
            self.fields(fault, field, 'name patch violates')
            self.unique(fault['name'], faults, field + '.name')
            self.require(isinstance(fault['violates'], str) and fault['violates'] in fault_targets,
                         field + '.violates', 'must name a hold or witness property of this model')
            patch = self.path(fault['patch'], field + '.patch', kind='file')
            try:
                patch_paths(patch)
                check = subprocess.run(['git', 'apply', '--check', '-p1', str(patch.resolve())],
                                       cwd=self.root, capture_output=True, text=True, timeout=30)
            except (OSError, ValueError, subprocess.TimeoutExpired) as err:
                self.require(False, field + '.patch', str(err))
            self.require(check.returncode == 0, field + '.patch',
                         'patch does not apply: ' + ' '.join(check.stderr.split()))

        self.fields(model['depths'], 'depths', 'ci deep')
        for name, depth in model['depths'].items():
            field = 'depths.' + name
            if kind == 'lean':
                self.fields(depth, field, 'fuzz')
                self.require(duration_seconds(depth['fuzz']) > 0, field + '.fuzz', 'expected a positive Go duration')
                continue
            self.fields(depth, field, optional='simulate exhaustive')
            for stage, bounds in depth.items():
                key = field + '.' + stage
                if stage == 'simulate':
                    self.fields(bounds, key, 'seed samples steps', 'main module')
                    self.require(seed_ok(bounds['seed']), key + '.seed', 'expected a nonnegative integer string')
                    ints = ('samples', 'steps')
                else:
                    self.fields(bounds, key, 'workers heap', 'main module timeout')
                    self.require(duration_seconds(tlc_timeout(bounds)) > 0, key + '.timeout',
                                 'expected a positive Go duration')
                    self.require(matches(r'[1-9][0-9]*[kKmMgG]', bounds['heap']), key + '.heap', 'expected a JVM heap size such as 2G')
                    ints = ('workers',)
                for count in ints:
                    self.require(positive(bounds[count]), key + '.' + count, 'expected a positive integer')
                if 'main' in bounds or 'module' in bounds:
                    override = self.quint_main(bounds, key, directory, config)
                    required = quint_props if stage == 'exhaustive' else {
                        p['name'] for p in model['properties'] if p['name'] in quint_props and not p.get('temporal')}
                    self.require(not required - override, key + '.module',
                                 'missing definitions: ' + ', '.join(sorted(required - override)))

        for i, item in self.array(model['inputs'], 'inputs'):
            field = f'inputs[{i}]'
            self.fields(item, field, 'path depth use')
            self.require(item['use'] in ('quint-test', 'go-test-data'), field + '.use', 'expected quint-test or go-test-data')
            self.require(item['use'] != 'quint-test' or kind == 'quint', field + '.use', 'quint-test needs a Quint model')
            self.path(item['path'], field + '.path', kind='file' if item['use'] == 'quint-test' else 'path')
            self.require(item['depth'] in ('ci', 'deep'), field + '.depth', 'expected ci or deep')


def load_manifest(root):
    try:
        data = json.loads((root / MANIFEST).read_text())
    except (OSError, ValueError) as err:
        raise UsageError(f'manifest: {err}') from err
    top = Validator(root)
    top.fields(data, '', 'schema models')
    top.require(type(data['schema']) is int and data['schema'] == 1, 'schema', 'expected 1')
    ids = set()
    for i, model in top.array(data['models'], 'models'):
        name = model.get('id', '?') if isinstance(model, dict) else '?'
        if not matches(r'[^\s()]+', name):
            name = '?'
        prefix = f'manifest: models[{i}] ({name}).'
        validator = Validator(root, prefix)
        validator.require(isinstance(model, dict), 'model', 'expected an object')
        validator.unique(model.get('id'), ids, 'id', r'[a-z][a-z0-9]*(-[a-z0-9]+)*')
        validator.model(model)
    deep_seconds = math.fsum(deep_check_seconds(model) for model in data['models'])
    budget = DEEP_JOB_TIMEOUT_MINUTES * 60
    top.require(deep_seconds <= budget, 'depths.deep',
                f'TLC and fuzz total {deep_seconds}s exceeds the {DEEP_JOB_TIMEOUT_MINUTES}-minute job limit ({budget}s)')
    return data


@dataclass
class Output:
    text: str
    code: int | None = 0
    problem: str = ''
    stderr: str = ''

    def incomplete(self):
        return bool(self.problem) or self.code is None or self.code < 0


def capture(args, cwd, env, timeout=CHECK_TIMEOUT, split_stderr=False):
    # Apalache inherits Quint's descriptors; a pipe can stay open after Quint exits.
    with tempfile.TemporaryFile() as stdout, tempfile.TemporaryFile() as stderr:
        problem = ''
        try:
            with subprocess.Popen(args, cwd=cwd, env=env, stdout=stdout, start_new_session=True,
                                  stderr=stderr if split_stderr else subprocess.STDOUT) as proc:
                try:
                    proc.wait(timeout=timeout)
                except (subprocess.TimeoutExpired, KeyboardInterrupt) as err:
                    with suppress(ProcessLookupError):
                        os.killpg(proc.pid, signal.SIGKILL)
                    if isinstance(err, KeyboardInterrupt):
                        raise
                    problem = f'timed out after {timeout:g}s'
                code = proc.wait()
        except OSError as err:
            return Output('', None, str(err))
        stdout.seek(0)
        stderr.seek(0)
        try:
            return Output(stdout.read().decode(), code, problem, stderr.read().decode())
        except UnicodeError:
            return Output('', code, 'checker output is not UTF-8')


@dataclass
class Verdict:
    status: str
    detail: str
    trace: str = ''
    counterexample: bool = False


def noresult(output, detail):
    return Verdict('NORESULT', output.problem or detail, output.text + output.stderr)


def quint_problem(output):
    fetch = re.search(r'^\s*(Fetching Rust evaluator|Downloading Apalache)\b', output.text, re.M)
    if fetch:
        tool = 'Rust evaluator' if fetch[1].startswith('Fetching') else 'Apalache'
        return Verdict('NORESULT', f'Quint tried to fetch {tool}')
    if output.incomplete():
        return noresult(output, 'Quint did not complete')
    return None


def tlc_completed(text):
    return (re.search(r'^Model checking completed\. No error has been found\.', text, re.M)
            and re.search(r'\b[1-9][0-9]* distinct states found\b', text))


def quint_verdict(output, prop, *, tlc=False, defer_absence=False) -> Verdict | None:
    """Return None for a completed search without a trace when TLC will decide."""
    if problem := quint_problem(output):
        return problem
    name, kind = prop['name'], prop['kind']
    text = output.text
    quoted = re.escape(name)
    tlc_done = tlc and tlc_completed(text)
    # `quint run` prints "[warning] No violation found, but no trace reached <O>" in place of
    # "[ok] No violation found" when a declared observation went unreached (Quint 0.35.0,
    # cliCommands.js); the invariant held either way, and the witness's own run judges <O>.
    checked = tlc_done if tlc else re.search(
        r'^\[(?:ok\] No violation found\b|warning\] No violation found, but no trace reached )', text, re.M)
    if kind == 'witness':
        if (not tlc or re.search(r'\bInvariant q_noObservation0 is violated\b', text)) and re.search(
                rf'^\[observed\] Observed {quoted}(?:, which stopped the run)?(?:\s|$)', text, re.M):
            return Verdict('PASS', f'observed {name}')
        if (not tlc or tlc_done) and re.search(
                rf'^\[not observed\] (?:No trace reached|No reachable state satisfies) {quoted}(?:\s|$)', text, re.M):
            if defer_absence:
                return None
            return Verdict('FAIL', f'no trace reached {name}', text, True)
    else:
        if tlc:
            # For a single property, Quint wraps it in q::inv or q::temporalProps.
            # The TLC inside Apalache 0.62.4's jar names the one temporal property it found violated
            # ("Error: Temporal property q_temporalProps was violated."); other TLC builds print
            # "Error: Temporal properties were violated." Both are a counterexample of this run's one property.
            violated = (re.search(rf'^Error: Temporal (?:property (?:q_temporalProps|{quoted}) was|properties were) violated\b',
                                  text, re.M)
                        if prop.get('temporal') else re.search(
                            rf'^Error: Invariant (?:q_inv|{quoted}) is violated\b', text, re.M))
        else:
            violated = (re.search(r'^\[violation\] Found an issue\b', text, re.M)
                        and re.search(rf'^\s*❌\s+{quoted}\s*$', text, re.M))
        if violated:
            status = 'PASS' if kind == 'violate' else 'FAIL'
            return Verdict(status, f'{name} was violated', text, True)
        if checked:
            if defer_absence:
                return None
            return Verdict('FAIL' if kind == 'violate' else 'PASS', f'no violation of {name} found')
    return noresult(output, f'no checker result for {name} (exit {output.code})')


def quint_hold_verdicts(output, props):
    if len(props) == 1:
        prop = props[0]
        return {prop['name']: quint_verdict(output, prop, tlc=True)}
    if problem := quint_problem(output):
        return {prop['name']: problem for prop in props}
    # Quint 0.35.0 joins --invariants into q::inv. A violation does not identify
    # which property failed, so leave verdicts unset to trigger single runs.
    if re.search(r'^Error: Invariant q_inv is violated\b', output.text, re.M):
        return {}
    if tlc_completed(output.text):
        return {p['name']: Verdict('PASS', f"no violation of {p['name']} found") for p in props}
    verdict = noresult(output, f'no checker result for combined invariants (exit {output.code})')
    return {prop['name']: verdict for prop in props}


def typecheck_verdict(output, result_file):
    if problem := quint_problem(output):
        return problem
    try:
        result = json.loads(result_file.read_text())
    except (OSError, ValueError):
        return noresult(output, 'Quint did not write a typecheck result')
    if isinstance(result, dict):
        if result.get('errors'):
            return Verdict('FAIL', 'Quint reported errors', json.dumps(result['errors'], indent=2))
        if result.get('stage') == 'typechecking' and result.get('modules') and 'types' in result:
            return Verdict('PASS', 'Quint checked types and effects')
    return noresult(output, 'Quint did not write a typecheck result')


def quint_test_verdict(output):
    if problem := quint_problem(output):
        return problem
    text = output.text
    if re.search(r'^\s*[1-9][0-9]* failed\s*$', text, re.M):
        return Verdict('FAIL', 'Quint tests failed', text)
    if re.search(r'^\s*[1-9][0-9]* passing \([0-9]+ms\)', text, re.M):
        return Verdict('PASS', 'Quint tests passed')
    return noresult(output, 'Quint reported no completed tests')


def lean_build_verdict(output, proofs, theorem=None, directory=None):
    if output.incomplete():
        return noresult(output, 'lake build did not complete')
    errors = re.findall(r'^error: ([^:\n]+):(\d+):', output.text, re.M)
    if errors:
        # As in airlock-mutants.sh, an error outside the proof file is not a proof failure.
        declarations = []
        for i, line in enumerate((directory / proofs).read_text().splitlines(), 1):
            if match := re.match(LEAN_THEOREM, line):
                declarations.append((i, match[1]))
        names = set()
        for file, line in errors:
            if (directory / file).resolve() != (directory / proofs).resolve():
                return noresult(output, f'build error outside {proofs}: {file}:{line}')
            name = next((name for start, name in reversed(declarations) if start <= int(line)), None)
            if name is None:
                return noresult(output, f'build error before any theorem: {proofs}:{line}')
            names.add(name)
        if theorem and theorem.rsplit('.', 1)[-1] in names:
            return Verdict('FAIL', f'lake build failed in {theorem}', output.text, True)
        return noresult(output, 'build failed in ' + ', '.join(sorted(names)))
    if output.code == 0 and re.search(r'^Build completed successfully(?: \(\d+ jobs?\))?\.$', output.text, re.M):
        return Verdict('PASS', 'lake build completed successfully')
    return noresult(output, 'lake did not report a completed build')


def axioms_verdict(output, theorem):
    if output.incomplete():
        return noresult(output, 'axioms script did not complete')
    if re.search(r'^lake env lean .+ exited [1-9]\d*\b', output.text + output.stderr, re.M):
        return noresult(output, 'Lean did not complete the axioms check')
    lines = re.findall(rf"^'{re.escape(theorem)}' (depends on axioms: \[([^\]\n]*)\]|does not depend on any axioms)\.?$",
                       output.text, re.M)
    if len(lines) != 1:
        return noresult(output, f'expected one axioms line for {theorem}')
    axioms = set(lines[0][1].split(', ')) - {''}
    extra = axioms - {'propext', 'Classical.choice', 'Quot.sound'}
    if extra:
        return Verdict('FAIL', f'{theorem} depends on additional axioms: ' + ', '.join(sorted(extra)),
                       output.text + output.stderr)
    return Verdict('PASS', f"{theorem} axioms: {', '.join(sorted(axioms)) or 'none'}")


def axioms_verdicts(output, theorems):
    verdicts = [axioms_verdict(output, prop['theorem']) for prop in theorems]
    if any(verdict.status != 'PASS' for verdict in verdicts):
        return verdicts
    # The script checks every theorem in Axioms.lean and writes its diagnostics to stderr.
    errors = re.findall(r'^(?:error:|.+:\d+:\d+: error:).*$', output.text, re.M) + output.stderr.splitlines()
    if not output.code and not errors:
        return verdicts
    detail = '; '.join(map(repr, errors)) or 'no error lines'
    return [Verdict('FAIL', f'axioms script failed (exit {output.code}): {detail}') for _ in verdicts]


def go_verdict(output, expected, import_path):
    """Read top-level end events and their frames, not a build failure or a test's own text."""
    raw_events, events = [], []
    malformed = False
    for line in output.text.splitlines():
        try:
            event = json.loads(line)
            if (not isinstance(event, dict) or not event.get('Action') or
                    any(not isinstance(event[key], str) for key in
                        ('Action', 'Package', 'Test', 'Output', 'OutputType') if key in event)):
                raise ValueError('not a go test event')
        except ValueError:
            malformed = True
            continue
        raw_events.append(line)
        events.append(event)
    result = _go_verdict(output, events, expected, import_path, malformed)
    return result, raw_events


def _go_verdict(output, events, expected, import_path, malformed):
    if output.incomplete() or malformed:
        return noresult(output, 'Go did not complete a readable test run')
    if not expected:
        return noresult(output, 'the run pattern names no tests')
    events = [e for e in events if e.get('Package') == import_path]
    ends = {'pass', 'fail', 'skip'}
    if (not events or events[0]['Action'] != 'start' or events[-1]['Action'] not in ends
            or events[-1].get('Test')):
        return noresult(output, 'Go did not report a complete package run (build or test process failed)')
    failed = []
    for name in sorted(expected):
        test = [e for e in events if e.get('Test') == name]
        terminal = [e['Action'] for e in test if e['Action'] in ends]
        if not test or test[0]['Action'] != 'run' or len(terminal) != 1 or terminal[0] == 'skip':
            return noresult(output, f'{name} skipped, did not run or did not complete')
        action = terminal[0]
        frame = f'--- {action.upper()}: {name} ('
        frames = ''.join(e.get('Output', '') for e in test[:-1] if e.get('OutputType') == 'frame')
        if test[-1]['Action'] != action or not any(line.startswith(frame) for line in frames.splitlines()):
            return noresult(output, f'{name} has no completed Go test frame')
        if action == 'fail':
            failed.append(name)
    if failed and events[-1]['Action'] == 'fail':
        trace = ''.join(e.get('Output', '') for e in events) + output.stderr
        if re.search(r'model replay unavailable:|start lean model |write to model:|read from model:|model could not parse case |panic:|fatal error:', trace):
            return Verdict('NORESULT', 'the comparison did not complete cleanly', trace)
        children = [e['Test'] for e in events if e['Action'] == 'fail' and
                    any(e.get('Test', '').startswith(name + '/') for name in failed)]
        return Verdict('FAIL', f'Go tests failed: {", ".join(children or failed)}', trace, True)
    if not failed and events[-1]['Action'] == 'pass':
        # Show the evidence from selected tests even when the comparison passes.
        trace = ''.join(e.get('Output', '') for e in events if e.get('Test', '').partition('/')[0] in expected)
        return Verdict('PASS', 'Go tests passed: ' + ', '.join(sorted(expected)), trace)
    return noresult(output, 'package failed without a failure of a selected test')


def tools_dir():
    return Path(os.environ.get('MODELS_TOOLS_DIR', Path(tempfile.gettempdir()) / 'legion-models-tools')).resolve()


def install_tools(root, java):
    command = ['bash', str(root / INSTALLER), *(['--java'] if java else []), str(tools_dir())]
    output = capture(command, root, os.environ.copy(), timeout=1800, split_stderr=True)
    if output.stderr:
        print(output.stderr, end='', file=sys.stderr)
    if output.problem or output.code != 0:
        raise RuntimeError(output.problem or f'model tools installer exited {output.code}')
    keys = {'QUINT', 'QUINT_VERSION', 'QUINT_HOME', 'QUINT_EVALUATOR_VERSION'}
    if java:
        keys.update({'JAVA_HOME', 'APALACHE_VERSION'})
    values = {}
    for line in output.text.splitlines():
        key, separator, value = line.partition('=')
        if not separator or not value or key not in keys or key in values:
            raise RuntimeError(f'unexpected model tools installer output: {line!r}')
        values[key] = value
    if keys - values.keys():
        raise RuntimeError('model tools installer omitted ' + ', '.join(sorted(keys - values.keys())))
    return values


def prepend_path(env, directory):
    env['PATH'] = str(directory) + os.pathsep + env.get('PATH', os.defpath)


def install_lake(root, env):
    if shutil.which('lake', path=env.get('PATH')):
        return
    home = tools_dir() / 'elan'
    if not (home / 'bin/lake').is_file():
        output = capture(['bash', str(root / ELAN_INSTALLER), str(home)], root, env, timeout=1800)
        if output.text:
            print(output.text, end='', file=sys.stderr)
        if output.incomplete() or output.code != 0 or not (home / 'bin/lake').is_file():
            raise RuntimeError(output.problem or 'installation of elan did not provide lake')
    env['ELAN_HOME'] = str(home)
    prepend_path(env, home / 'bin')


def go_module_replacements(root, module):
    directory = (root / module).resolve()
    command = ['go', 'mod', 'edit', '-json']
    output = capture(command, directory, dict(os.environ, GOWORK='off'), timeout=30, split_stderr=True)
    if output.problem or output.code != 0:
        raise RuntimeError(f"{' '.join(command)} in {module}: {output.problem or output.stderr.strip()}")
    paths = set()
    for replacement in json.loads(output.text).get('Replace') or []:
        target = replacement['New']
        if target.get('Version'):
            continue
        path = Path(target['Path'])
        if path.is_absolute():
            raise RuntimeError(f"{module}: local Go replacement must be relative: {path}")
        try:
            paths.add((directory / path).resolve().relative_to(root.resolve()).as_posix())
        except ValueError as err:
            raise RuntimeError(f"{module}: local Go replacement is outside the repository: {path}") from err
    return paths


def go_replacement_paths(root, model, *, cache=None):
    if cache is None:
        cache = {}
    for module in sorted({t['module'] for t in model.get('go_tests', [])}):
        if module not in cache:
            cache[module] = go_module_replacements(root, module)
        yield from cache[module]


def paths_of(model, root=ROOT):
    return [model['dir'], *model['code'], *(f['patch'] for f in model['faults']),
            *(i['path'] for i in model['inputs']),
            *([model['lean']['axioms_script']] if model['kind'] == 'lean' else []),
            *(str(Path(t['module']) / pin) for t in model.get('go_tests', []) for pin in ('go.mod', 'go.sum')),
            *(str(Path(t['module']) / t['package']) for t in model.get('go_tests', [])),
            *go_replacement_paths(root, model)]


def go_test_dirs(root, test):
    """Package directories inside the Go test's module that it compiles with GOWORK=off."""
    module = (root / test['module']).resolve()
    repo = root.resolve()
    listed = subprocess.run(['go', 'list', '-deps', '-test', '-f', '{{if not .Standard}}{{.Dir}}{{end}}',
                             './' + Path(test['package']).as_posix() if test['package'] != '.' else '.'],
                            cwd=module, env=dict(os.environ, GOWORK='off'), capture_output=True, text=True,
                            timeout=300)
    if listed.returncode:
        raise RuntimeError(' '.join(listed.stderr.split()) or f'go list exited {listed.returncode}')
    dirs = set()
    for line in listed.stdout.splitlines():
        directory = Path(line).resolve() if line else None
        if directory and (directory == module or module in directory.parents):
            dirs.add(directory.relative_to(repo).as_posix())
    if not dirs:
        raise RuntimeError(f"go list named no package of {test['module']} for {test['package']}")
    return dirs


def select_changed(models, changed, root=ROOT):
    changed = tuple(changed)
    if not changed:
        return []
    if any(under(path, key) for path in changed for key in GLOBAL_PATHS):
        return models
    selected = []
    changed_dirs = {Path(path).parent.as_posix() for path in changed}
    for model in models:
        try:
            keys = [Path(path).as_posix() for path in paths_of(model, root)]
            if any(under(path, key) or under(key, path) for path in changed for key in keys):
                selected.append(model)
                continue
            if any(changed_dirs & go_test_dirs(root, test) for test in model.get('go_tests', [])):
                selected.append(model)
        except (OSError, RuntimeError, ValueError, subprocess.TimeoutExpired) as err:
            print(f"Selecting {model['id']}: the Go packages its tests compile are unknown: "
                  f"{' '.join(str(err).split())}", file=sys.stderr)
            selected.append(model)
    return selected


def git_output(root, *args):
    check = subprocess.run(['git', *args], cwd=root, capture_output=True, text=True, timeout=30)
    if check.returncode:
        raise UsageError('git: ' + ' '.join(check.stderr.split()))
    return check.stdout


def changed_paths(root, rev):
    base = git_output(root, 'rev-parse', '--verify', '--end-of-options', rev + '^{commit}').strip()
    return [path for path in git_output(root, 'diff', '--name-only', '-z', '--no-renames',
                                       base, 'HEAD', '--').split('\0') if path]


def copy_paths(source, target, paths, *, warm=False):
    paths = sorted({Path(p).as_posix() for p in paths}, key=lambda p: (p.count('/'), p))
    copied = []
    ignore = shutil.ignore_patterns('.git', '.jj', '__pycache__', *([] if warm else ['.lake']))
    for name in paths:
        if any(under(name, parent) for parent in copied):
            continue
        src, dst = source / name, target / name
        if src.is_dir():
            shutil.copytree(src, dst, ignore=ignore, dirs_exist_ok=True)
        elif src.is_file():
            dst.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(src, dst)
        copied.append(name)


@dataclass
class Result:
    model: str
    property: str
    check: str
    verdict: Verdict
    backend: str
    bounds: str = 'none'
    seed: str = 'none'
    fault: str = ''
    property_kind: str = ''

    def line(self):
        status = self.verdict.status
        check = self.check
        detail = self.verdict.detail
        if self.fault:
            check = f'fault {self.fault} ({check})'
            detail = ('caught: ' if status == 'PASS' else 'not caught: ') + detail
        completed = 'yes' if status in {'PASS', 'FAIL'} else 'no'
        return (f'{status} {self.model} {self.property} {check}: {detail} '
                f'[backend={self.backend}; bounds={self.bounds}; seed={self.seed}; completed={completed}]')


def report_events(results):
    grouped = defaultdict(lambda: defaultdict(list))
    for result in results:
        grouped[result.model][result.property].append(result)
    for model, properties in grouped.items():
        package = {'Package': f'models:{model}'}
        yield dict(package, Action='start')
        bad = False
        for name, rows in properties.items():
            test = dict(package, Test=name)
            yield dict(test, Action='run')
            yield dict(test, Action='output', OutputType='frame', Output=f'=== RUN   {name}\n')
            statuses = {row.verdict.status for row in rows}
            for row in rows:
                yield dict(test, Action='output', Output=row.line() + '\n')
                if row.verdict.trace:
                    yield dict(test, Action='output', Output=row.verdict.trace)
            bad |= statuses != {'PASS'}
            if 'FAIL' in statuses or statuses == {'PASS'}:
                action = 'fail' if 'FAIL' in statuses else 'pass'
                yield dict(test, Action='output', OutputType='frame',
                           Output=f'--- {action.upper()}: {name} (0.00s)\n')
                yield dict(test, Action=action, Elapsed=0)
        yield dict(package, Action='fail' if bad else 'pass', Elapsed=0)


def write_report(path, results, go_events):
    with path.open('w') as file:
        for event in report_events(results):
            print(json.dumps(event), file=file)
        for event in go_events:
            print(event, file=file)


def write_summary(path, results):
    with path.open('w') as file:
        print('## Formal models\n', file=file)
        for r in results:
            subject = f'witness `{r.property}`' if r.property_kind == 'witness' else f'`{r.property}`'
            check = r.check
            if r.fault:
                outcome = {'PASS': ' caught', 'FAIL': ' not caught'}.get(r.verdict.status, '')
                check = f'{check}, fault `{r.fault}`{outcome}'
            detail = ' '.join(r.verdict.detail.split())
            print(f'- `{r.model}` / {subject} ({check}): **{r.verdict.status}** — {detail}', file=file)
        if not results:
            print('No models selected.', file=file)


def fault_verdict(verdict):
    if verdict.counterexample:
        return Verdict('PASS', verdict.detail, verdict.trace)
    if verdict.status == 'PASS':
        return Verdict('FAIL', verdict.detail)
    return verdict


def expected_names(pattern):
    # The anchored literal form promises that *each* listed test exists, even when Go's
    # listing omits a misspelt name. For a general regexp, Go supplies the matching names.
    if match := re.fullmatch(rf'\^(?:({IDENT})|\(({IDENT}(?:\|{IDENT})*)\))\$', pattern):
        return set((match[1] or match[2]).split('|'))
    return set()


def selected_properties(model, names):
    return [p for p in model['properties'] if not names or p['name'] in names]


def record_result(results, model, props, check, verdict, backend, bounds='none', seed='none', fault=None):
    if fault:
        verdict = fault_verdict(verdict)
    for i, prop in enumerate(props):
        row = Result(model['id'], prop['name'], check, verdict, backend, bounds, seed,
                     fault['name'] if fault else '', prop['kind'])
        results.append(row)
        print(row.line(), flush=True)
        if verdict.trace and i == 0:
            print(verdict.trace.rstrip(), flush=True)


class Runner:
    def __init__(self, root, work, tools, args, java):
        self.root, self.work, self.args, self.java = root, work, args, java
        self.tools = tools
        self.env = dict(os.environ, **tools, NO_COLOR='1', FORCE_COLOR='0',
                        LEGION_MODELS_QUINT_VERSION=tools['QUINT_VERSION'])
        if java:
            prepend_path(self.env, Path(tools['JAVA_HOME']) / 'bin')
        prepend_path(self.env, Path(tools['QUINT']).parent)
        self.results = []
        self.go_events = []
        self.go_replacements = {}

    def record(self, model, props, check, verdict, backend, bounds='none', seed='none', fault=None):
        record_result(self.results, model, props, check, verdict, backend, bounds, seed, fault)

    def inputs(self, model, use):
        return [i['path'] for i in model['inputs']
                if i['use'] == use and (i['depth'] == 'ci' or self.args.depth == 'deep')]

    @contextmanager
    def tree(self, model, fault=None, *, warm=None, go=False):
        # Keep repository-relative paths in every copy so patches use the same -p1 as validate.
        with tempfile.TemporaryDirectory(prefix='tree-', dir=self.work) as scratch:
            tree = Path(scratch)
            paths = [model['dir'], *model['code'], *(i['path'] for i in model['inputs'])]
            if go:
                modules = sorted({t['module'] for t in model.get('go_tests', [])})
                paths.extend(modules)
                paths.extend(go_replacement_paths(self.root, model, cache=self.go_replacements))
                if model['kind'] == 'quint':
                    paths.append(TOOL_ROWS)  # The replay harness finds the scratch root and pins here.
            if fault:
                paths.extend(patch_paths(self.root / fault['patch']))
            copy_paths(self.root, tree, paths)
            if warm is not None:
                copy_paths(warm, tree, [model['dir'] + '/.lake'], warm=True)
            if fault:
                patch = str(self.root / fault['patch'])
                args = (['patch', '-p1', '--batch', '--forward', '-i', patch]
                        if shutil.which('patch', path=self.env['PATH']) else ['git', 'apply', '-p1', patch])
                output = capture(args, tree, self.env)
                if output.problem or output.code != 0:
                    raise RuntimeError(output.problem or f'patch did not apply in the copy: {output.text.strip()}')
            yield tree

    def faults(self, model, prop):
        return (fault for fault in model['faults'] if fault['violates'] == prop['name'])

    def blocked_faults(self, model, prop, stage, backend, bounds='none', seed='none'):
        for fault in self.faults(model, prop):
            self.record(model, [prop], stage, Verdict('NORESULT', 'unpatched property did not pass'),
                        backend, bounds, seed, fault)

    def check_fault(self, model, fault, check, **tree_options):
        try:
            with self.tree(model, fault, **tree_options) as scratch:
                return check(scratch)
        except (OSError, RuntimeError, ValueError) as err:
            return Verdict('NORESULT', ' '.join(str(err).split()))

    def run_faults(self, model, prop, stage, backend, bounds, seed, check, **tree_options):
        for fault in self.faults(model, prop):
            verdict = self.check_fault(model, fault, check, **tree_options)
            self.record(model, [prop], stage, verdict, backend, bounds, seed, fault)

    def quint(self, model, props, stages, depth, tree):
        quint = self.tools['QUINT']
        version = 'quint ' + self.tools['QUINT_VERSION']
        rust = version + ' / rust-evaluator ' + self.tools['QUINT_EVALUATOR_VERSION']
        config = model['quint']
        directory = tree / model['dir']
        main = directory / config['main']
        sim = depth.get('simulate')
        if 'typecheck' in stages:
            files = [main, *(directory / bounds['main'] for bounds in depth.values() if 'main' in bounds)]
            for file in dict.fromkeys(files):
                result = self.work / 'typecheck.json'
                result.unlink(missing_ok=True)
                output = capture([quint, 'typecheck', str(file), '--out', str(result)], directory, self.env)
                self.record(model, props, 'typecheck', typecheck_verdict(output, result),
                            version, f'main={file.relative_to(directory)}')
        if 'test' in stages:
            bounds = sim or {'seed': '0x51a7', 'samples': 10000}
            seed, samples = bounds['seed'], bounds['samples']
            files = [*(directory / file for file in config['tests']),
                     *(tree / path for path in self.inputs(model, 'quint-test'))]
            for file in dict.fromkeys(files):
                args = [quint, 'test', str(file), '--backend=rust', f'--seed={seed}',
                        f'--max-samples={samples}', '--verbosity=3']
                if file == main:
                    args += ['--main', config['module']]
                output = capture(args, directory, self.env)
                self.record(model, props, 'test', quint_test_verdict(output), rust,
                            f'file={file.relative_to(tree)} samples={samples}', seed)
        # A sampled miss gives no verdict wherever TLC follows; a simulated trace spares TLC's run of
        # that check only where both stages run the same main file and module (plan decision 10).
        follows = tlc_follows_simulation(depth, stages)
        backed = simulation_backed(model, depth, stages)
        sim_passes = {}
        sim_decided_faults = set()
        for stage in ('simulate', 'exhaustive'):
            if stage not in stages or stage not in depth:
                continue
            bounds = depth[stage]
            tlc = stage == 'exhaustive'
            sampled = follows and not tlc
            trusted = backed and not tlc
            if tlc:
                apalache = self.tools.get('APALACHE_VERSION') or self.apalache_pin()
                backend = f'TLC (Apalache {apalache}, {version})'
                timeout_value = tlc_timeout(bounds)
                timeout = duration_seconds(timeout_value)
                limits = f"workers={bounds['workers']} heap={bounds['heap']} timeout={timeout_value}"
                seed = 'none'
                if self.java:
                    config_path = self.work / 'tlc-config.json'
                    config_path.write_text(json.dumps({'workers': bounds['workers'], 'maxHeap': '-Xmx' + bounds['heap']}))
                    opts = ['verify', '--backend=tlc', '--apalache-version', self.tools['APALACHE_VERSION'],
                            '--tlc-config', str(config_path), '--verbosity=3']
            else:
                backend = rust
                seed = bounds['seed']
                timeout = CHECK_TIMEOUT
                limits = f"samples={bounds['samples']} steps={bounds['steps']} threads=1"
                opts = ['run', '--backend=rust', '--n-threads=1', f"--max-samples={bounds['samples']}",
                        f"--max-steps={bounds['steps']}", f'--seed={seed}', '--verbosity=3']
            main_file, module = quint_entry(config, bounds)
            limits += f' main={main_file} module={module}'

            def run_check(scratch, flags):
                cwd = scratch / model['dir']
                return capture([quint, *opts, str(cwd / main_file), '--main', module, *flags],
                               cwd, self.env, timeout=timeout)

            checks = list(quint_stage_checks(props, stage, depth))
            notrun = self.exhaustive_notrun(model) if tlc and not self.java else None
            hold_verdicts = {}
            if tlc and self.java:
                holds = [prop for prop, combined in checks if combined]
                if holds:
                    output = run_check(tree, ['--invariants', *(p['name'] for p in holds)])
                    hold_verdicts = quint_hold_verdicts(output, holds)

            def note_no_trace(label):
                print(f"note: {model['id']} {label}: no trace in {bounds['samples']} samples "
                      f"of {bounds['steps']} steps; TLC decides", flush=True)

            for prop, _ in checks:
                name = prop['name']
                if prop['kind'] == 'witness':
                    flags = ['--no-invariant', f'--observation={name}']
                else:
                    flag = 'temporal' if prop.get('temporal') else 'invariant'
                    flags = [f'--{flag}={name}']

                def check(scratch, *, defer_absence=False):
                    return quint_verdict(run_check(scratch, flags), prop, tlc=tlc, defer_absence=defer_absence)

                verdict = sim_passes.get(name) if tlc else None
                if verdict is None:
                    needs_trace = prop['kind'] != 'hold'
                    verdict = notrun or hold_verdicts.get(name) or check(tree, defer_absence=sampled and needs_trace)
                    if verdict is None:
                        note_no_trace(f'{name} simulate')
                        continue
                    self.record(model, [prop], stage, verdict, backend, limits, seed)
                    if trusted and needs_trace and verdict.status == 'PASS':
                        sim_passes[name] = verdict

                for fault in self.faults(model, prop):
                    if tlc and fault['name'] in sim_decided_faults:
                        continue
                    if notrun:
                        planted = notrun
                    elif verdict.status != 'PASS':
                        planted = Verdict('NORESULT', 'unpatched property did not pass')
                    else:
                        planted = self.check_fault(model, fault,
                                                   lambda scratch: check(scratch, defer_absence=sampled))
                        if planted is None:
                            note_no_trace(f"{name} fault {fault['name']} (simulate)")
                            continue
                        if trusted and planted.status in {'PASS', 'FAIL'}:
                            sim_decided_faults.add(fault['name'])
                    self.record(model, [prop], stage, planted, backend, limits, seed, fault)

    def apalache_pin(self):
        return tool_field(self.root, 'apalache', 'version')

    def exhaustive_notrun(self, model):
        return Verdict('NOTRUN', 'exhaustive runs TLC on a JDK only in CI (formal-models) or in a build Job: '
                       f"python3 tests/models/models.py job {model['id']} --depth {self.args.depth} "
                       f'--stage exhaustive --image {JOB_IMAGE} '
                       "--node-selector 'cloud.google.com/compute-class=<a build class>' --runtime-class gvisor "
                       '| kubectl -n <the build namespace> create -f - '
                       '(see "Tools and Java" in tests/models/README.md for cluster placement options)')

    def lean(self, model, props, stages, tree):
        config = model['lean']
        proofs = config['proofs']
        directory = tree / model['dir']
        exe = directory / '.lake/build/bin' / config['exe']
        backend = 'Lean ' + (directory / 'lean-toolchain').read_text().strip()
        theorems = [p for p in props if 'theorem' in p]
        env = self.env.copy()
        try:
            install_lake(self.root, env)
            output = capture(['lake', 'build'], directory, env, timeout=1800)
        except (OSError, RuntimeError) as err:
            output = Output('', None, str(err))
        built = lean_build_verdict(output, proofs, directory=directory)
        baseline = built
        if built.status == 'PASS' and not (exe.is_file() and os.access(exe, os.X_OK)):
            baseline = Verdict('NORESULT', f"lake build did not make an executable {config['exe']}")
        if 'build' in stages:
            for prop in theorems or props:
                theorem = prop.get('theorem')
                verdict = (lean_build_verdict(output, proofs, theorem, directory)
                           if built.status != 'PASS' and theorem
                           else baseline)
                self.record(model, [prop], 'build', verdict, backend)
                if theorem:
                    def check(scratch):
                        cwd = scratch / model['dir']
                        return lean_build_verdict(capture(['lake', 'build'], cwd, env), proofs, theorem, cwd)

                    if baseline.status == 'PASS':
                        self.run_faults(model, prop, 'build', backend, 'none', 'none', check, warm=tree)
                    else:
                        self.blocked_faults(model, prop, 'build', backend)
        if 'axioms' in stages and theorems:
            if baseline.status == 'PASS':
                axioms = capture(['bash', str(self.root / config['axioms_script']), str(directory)], directory, env,
                                 split_stderr=True)
                verdicts = axioms_verdicts(axioms, theorems)
            else:
                verdicts = [Verdict('NORESULT', 'unpatched build did not pass')] * len(theorems)
            for prop, verdict in zip(theorems, verdicts):
                self.record(model, [prop], 'axioms', verdict, backend)
        return exe if baseline.status == 'PASS' else None

    def go_tests(self, model, props, stages, depth, tree, exe):
        if not {'go-tests', 'fuzz'}.intersection(stages):
            return
        for test in model.get('go_tests', []):
            targeted = [p for p in props if p.get('go_test') == test['name']]
            if not targeted:
                continue
            goenv = dict(self.env, GOWORK='off')
            if exe:
                goenv[model['lean']['exe_env']] = str(exe)
            mod = tree / test['module']
            pinned = re.search(r'^go\s+(\S+)', (mod / 'go.mod').read_text(), re.M)
            backend = 'Go ' + (pinned[1] if pinned else '(no version in go.mod)')
            package = './' + Path(test['package']).as_posix() if test['package'] != '.' else '.'
            imported = None
            for stage in ('go-tests', 'fuzz'):
                if stage not in stages or (stage == 'fuzz' and ('fuzz' not in test or 'fuzz' not in depth)):
                    continue
                fuzz = stage == 'fuzz'
                pattern = '^' + test['fuzz'] + '$' if fuzz else test['run']
                bounds = f'run={pattern}' + (f" fuzztime={depth['fuzz']}" if fuzz else '')
                argv = ['go', 'test', '-json', '-count=1', '-run', pattern]
                timeout = CHECK_TIMEOUT
                if fuzz:
                    timeout += duration_seconds(depth['fuzz'])
                    argv += ['-fuzz', pattern, '-fuzztime', depth['fuzz'], '-timeout=0']
                if model['kind'] == 'lean' and exe is None:
                    verdict = Verdict('NORESULT', 'unpatched Lean build did not pass')
                    expected, import_path = set(), ''
                else:
                    env = self.go_env(goenv, model, tree)
                    if imported is None:
                        imported = capture(['go', 'list', '-f', '{{.ImportPath}}', package], mod, env)
                    import_path = imported.text.strip()
                    expected = expected_names(pattern)
                    if not expected:
                        listing = capture(['go', 'test', '-list', pattern, package], mod, env)
                        if listing.code == 0:
                            expected = {line for line in listing.text.splitlines() if matches(IDENT, line)}
                    if imported.problem or imported.code != 0 or not import_path or '\n' in import_path:
                        verdict = noresult(imported, 'go list did not report the package import path')
                    elif fuzz and (problem := self.fuzz_corpus(mod, env, import_path, test['fuzz'])):
                        verdict = problem
                    else:
                        verdict = self.check_go(argv, package, test, model, tree, goenv, expected, import_path,
                                                timeout=timeout)
                for prop in targeted:
                    if prop['kind'] == 'violate' and verdict.status in {'PASS', 'FAIL'}:
                        seen = Verdict('PASS' if verdict.counterexample else 'FAIL', verdict.detail,
                                       verdict.trace, verdict.counterexample)
                    else:
                        seen = verdict
                    self.record(model, [prop], stage, seen, backend, bounds)
                    if not fuzz:
                        if verdict.status == 'PASS':
                            def check(scratch):
                                return self.check_go(argv, package, test, model, scratch, goenv, expected, import_path)

                            self.run_faults(model, prop, stage, backend, bounds, 'none', check, go=True)
                        else:
                            self.blocked_faults(model, prop, stage, backend, bounds)

    def go_env(self, env, model, tree):
        return dict(env, LEGION_MODEL_INPUTS='\n'.join(str(tree / path) for path in self.inputs(model, 'go-test-data')))

    def check_go(self, argv, package, test, model, tree, env, expected, import_path, timeout=CHECK_TIMEOUT):
        output = capture([*argv, package], tree / test['module'], self.go_env(env, model, tree),
                         timeout=timeout, split_stderr=True)
        verdict, events = go_verdict(output, expected, import_path)
        self.go_events.extend(events)
        return verdict

    def fuzz_corpus(self, mod, env, import_path, target):
        output = capture(['go', 'env', 'GOCACHE'], mod, env)
        if output.problem or output.code != 0 or not Path(output.text.strip()).is_absolute():
            return noresult(output, 'go env did not report GOCACHE')
        directory = Path(output.text.strip()) / 'fuzz' / import_path / target
        entries = [p.stat().st_size for p in directory.iterdir() if p.is_file()] if directory.is_dir() else []
        print(f'Go fuzz corpus: {directory} ({len(entries)} entries, {sum(entries)} bytes)', flush=True)
        return None

    def model(self, model):
        stages = self.args.stage or (('simulate',) if self.args.depth == 'sim' else STAGES[model['kind']])
        props = selected_properties(model, self.args.property)
        if not props:
            return
        if self.args.depth == 'sim':
            defaults = model['depths']['ci'].get('simulate', {})
            depth = {'simulate': dict(defaults, seed=self.args.seed, samples=self.args.samples,
                                      steps=self.args.steps or defaults.get('steps', 20))}
        else:
            depth = model['depths'][self.args.depth]
        go = bool({'go-tests', 'fuzz'}.intersection(stages)) and any('go_test' in p for p in props)
        with self.tree(model, go=go) as tree:
            start = len(self.results)
            exe = None
            if model['kind'] == 'quint':
                self.quint(model, props, stages, depth, tree)
            else:
                exe = self.lean(model, props, stages, tree)
            self.go_tests(model, props, stages, depth, tree, exe)
            if len(self.results) == start:
                self.record(model, props, 'selection', Verdict('NORESULT', 'no selected check ran at this depth'),
                            'pipeline schema 1')


def tool_field(root, row, field):
    output = capture(['bash', '-c', 'source "$1"; ci_tools_field "$2" "$3"',
                      'ci-tools', str(root / FETCH_HELPER), row, field], root, os.environ)
    if output.problem or output.code != 0 or not output.text.strip():
        raise RuntimeError(output.problem or f'cannot read {row}.{field} from {TOOL_ROWS}')
    return output.text.strip()


def job_manifest(model, depth, image, sha, *, node_selector=None, runtime_class=None, labels=None):
    """Run the exhaustive stage in a Debian or Ubuntu Job with the pinned JRE.

    Install Python, Git, curl, CA certificates and patch from signed distribution packages.
    Install PyYAML because the pinned tools installer reads its pins with it.
    The Job has no credentials or explicit service account.
    """
    depth_config = model['depths'][depth]
    bounds = depth_config['exhaustive']
    runs = tlc_run_count(model, depth_config, ('exhaustive',))
    deadline = 1800 + math.ceil(runs * duration_seconds(tlc_timeout(bounds)))
    heap = bounds['heap'].lower()
    heap_mib = int(heap[:-1]) * {'g': 1024, 'm': 1, 'k': 1 / 1024}[heap[-1]]
    resources = {'cpu': str(bounds['workers']), 'memory': f'{int(heap_mib) + 2049}Mi'}
    container = {
        'name': 'models', 'image': image, 'workingDir': '/scratch',
        'env': [{'name': 'MODELS_JAVA', 'value': '1'}, {'name': 'TMPDIR', 'value': '/scratch'}],
        'volumeMounts': [{'name': 'scratch', 'mountPath': '/scratch'}],
        'resources': {'requests': resources, 'limits': resources},
        'command': ['sh', '-ec',
                    'apt-get update\n'
                    'apt-get install -y --no-install-recommends python3 python3-yaml git curl ca-certificates patch\n'
                    # The one commit, not the repository's whole history: GitHub serves a commit
                    # by its sha, and the stage reads the tree alone.
                    'git init -q repo\n'
                    'cd repo\n'
                    'git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$1"\n'
                    'git checkout -q --detach FETCH_HEAD\n'
                    'exec python3 tests/models/models.py run "$2" --depth "$3" --stage exhaustive',
                    'models'],
        'args': [sha, model['id'], depth],
    }
    pod = {'activeDeadlineSeconds': deadline, 'restartPolicy': 'Never', 'automountServiceAccountToken': False,
           'terminationGracePeriodSeconds': 30,
           'containers': [container], 'volumes': [{'name': 'scratch', 'emptyDir': {}}]}
    if node_selector:
        pod['nodeSelector'] = node_selector
    if runtime_class:
        pod['runtimeClassName'] = runtime_class
    pod_labels = {'app.kubernetes.io/name': 'formal-model', **(labels or {})}
    return {'apiVersion': 'batch/v1', 'kind': 'Job', 'metadata': {'generateName': f"model-{model['id'][:45]}-"},
            'spec': {'backoffLimit': 0, 'activeDeadlineSeconds': deadline, 'ttlSecondsAfterFinished': 86400,
                     'template': {'metadata': {'labels': pod_labels}, 'spec': pod}}}


def key_value(value):
    key, separator, val = value.partition('=')
    if not key or not separator:
        raise argparse.ArgumentTypeError('expected KEY=VALUE')
    return key, val


def arguments(argv):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='command', required=True)
    commands.add_parser('validate')
    commands.add_parser('list').add_argument('--json', action='store_true')
    commands.add_parser('tools').add_argument('--java', action='store_true')
    run = commands.add_parser('run')
    run.add_argument('models', nargs='*', metavar='model')
    run.add_argument('--all', action='store_true')
    run.add_argument('--depth', required=True, choices=('ci', 'deep', 'sim'))
    run.add_argument('--seed')
    run.add_argument('--samples', type=int)
    run.add_argument('--steps', type=int)
    run.add_argument('--stage', action='append', choices=sorted(set().union(*STAGES.values())))
    run.add_argument('--property', action='append')
    run.add_argument('--changed-since', metavar='REV')
    run.add_argument('--report', type=Path)
    run.add_argument('--summary', type=Path)
    job = commands.add_parser('job', formatter_class=argparse.RawDescriptionHelpFormatter,
                              epilog=f'Example --image: {JOB_IMAGE}')
    job.add_argument('model')
    job.add_argument('--depth', required=True, choices=('ci', 'deep'))
    job.add_argument('--stage', required=True, choices=('exhaustive',))
    job.add_argument('--image', required=True, help='Debian or Ubuntu image')
    job.add_argument('--node-selector', metavar='KEY=VALUE', action='append', type=key_value, default=[],
                     help='pod node selector (repeatable)')
    job.add_argument('--runtime-class', metavar='NAME', help='pod runtime class')
    job.add_argument('--label', metavar='KEY=VALUE', action='append', type=key_value, default=[],
                     help='pod template label (repeatable)')
    job.add_argument('--commit', metavar='SHA')
    return parser.parse_args(argv)


def run_selection(root, catalog, args):
    if bool(args.models) == args.all:
        raise UsageError('run: name one or more models or use --all')
    for name in args.models:
        if name not in catalog:
            raise UsageError(f'run: unknown model {name}')
    selected = list(catalog.values()) if args.all else [catalog[n] for n in dict.fromkeys(args.models)]
    if args.depth == 'sim':
        if not seed_ok(args.seed) or not positive(args.samples) or (args.steps is not None and not positive(args.steps)):
            raise UsageError('run: sim needs --seed, positive --samples and optional positive --steps')
        if set(args.stage or ()) - {'simulate'} or any(m['kind'] != 'quint' for m in selected):
            raise UsageError('run: sim runs only the simulate stage of Quint models')
    elif any(value is not None for value in (args.seed, args.samples, args.steps)):
        raise UsageError('run: --seed, --samples and --steps need --depth sim')
    for option, values, allowed in (
        ('stage', args.stage, {stage for m in selected for stage in STAGES[m['kind']]}),
        ('property', args.property, {p['name'] for m in selected for p in m['properties']}),
    ):
        if unknown := set(values or ()) - allowed:
            raise UsageError(f'run: no selected model has {option} ' + ', '.join(sorted(unknown)))
    if args.changed_since is not None:
        selected = select_changed(selected, changed_paths(root, args.changed_since), root)
    if args.stage:
        selected = [m for m in selected if set(STAGES[m['kind']]).intersection(args.stage)]
    return [m for m in selected if selected_properties(m, args.property)]


def run_models(root, args, selected):
    results, go_events = [], []
    if selected:
        java = (
            os.environ.get('MODELS_JAVA') == '1'
            and 'exhaustive' in (args.stage or STAGES['quint'])
            and any(m['kind'] == 'quint' and 'exhaustive' in m['depths'].get(args.depth, {})
                    and any('go_test' not in p for p in selected_properties(m, args.property))
                    for m in selected)
        )
        with tempfile.TemporaryDirectory(prefix='legion-models-') as scratch:
            try:
                tools = install_tools(root, java)
            except (RuntimeError, OSError) as err:
                for model in selected:
                    record_result(results, model, selected_properties(model, args.property), 'tools',
                                  Verdict('NORESULT', ' '.join(str(err).split())), 'ci-tools manifest')
            else:
                runner = Runner(root, Path(scratch), tools, args, java)
                for model in selected:
                    try:
                        runner.model(model)
                    except (OSError, RuntimeError, ValueError) as err:
                        props = selected_properties(model, args.property)
                        runner.record(model, props, 'setup', Verdict('NORESULT', ' '.join(str(err).split())),
                                      'pipeline schema 1')
                results, go_events = runner.results, runner.go_events
    else:
        print('No models selected.')
    if args.report:
        write_report(args.report, results, go_events)
    if args.summary:
        write_summary(args.summary, results)
    statuses = {row.verdict.status for row in results}
    if statuses & {'FAIL', 'NORESULT'}:
        return 1
    return 3 if 'NOTRUN' in statuses else 0


def main(argv=None, root=ROOT):
    args = arguments(argv)
    try:
        if args.command == 'tools':
            for key, value in install_tools(root, args.java).items():
                print(f'{key}={value}')
            return 0
        data = load_manifest(root)
        catalog = {model['id']: model for model in data['models']}
        if args.command == 'validate':
            print(f'manifest: valid ({len(catalog)} models)')
        elif args.command == 'list':
            if args.json:
                print(json.dumps(data, indent=2))
            else:
                for name, model in catalog.items():
                    print(f'{name} ({model["kind"]}): {model["dir"]}')
                    for key, value in model.items():
                        if key == 'depths' and model['kind'] == 'quint':
                            value = dict(value)
                            for depth_name, depth in value.items():
                                if 'exhaustive' in depth:
                                    bounds = depth['exhaustive']
                                    value[depth_name] = dict(depth, exhaustive=dict(bounds, timeout=tlc_timeout(bounds)))
                        print(f'  {key}: {json.dumps(value)}')
                    if 'go_tests' not in model:
                        print('  go_tests: []')
        elif args.command == 'job':
            model = catalog.get(args.model)
            if not model or model['kind'] != 'quint' or 'exhaustive' not in model['depths'][args.depth]:
                raise UsageError('job: select a Quint model with an exhaustive check at this depth')
            sha = args.commit or git_output(root, 'rev-parse', 'HEAD').strip()
            if not matches(r'[0-9a-fA-F]{40}|[0-9a-fA-F]{64}', sha):
                raise UsageError('job: --commit must be a full commit SHA')
            manifest = job_manifest(model, args.depth, args.image, sha, node_selector=dict(args.node_selector),
                                    runtime_class=args.runtime_class, labels=dict(args.label))
            print(json.dumps(manifest, indent=2))
        else:
            return run_models(root, args, run_selection(root, catalog, args))
    except UsageError as err:
        print(err, file=sys.stderr)
        return 2
    except (OSError, RuntimeError, subprocess.TimeoutExpired) as err:
        print(f'models: {err}', file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
