#!/usr/bin/env python3
"""Check the repository's formal models with pinned tools."""

import argparse
from collections import defaultdict
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager, nullcontext, suppress
from dataclasses import dataclass
from decimal import Decimal, localcontext
from functools import cache, partial
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import socket
import subprocess
import stat
import sys
import tempfile
import threading
import time

ROOT = Path(__file__).resolve().parents[2]
MANIFEST = 'tests/models/manifest.json'
INSTALLER = '.github/actions/install-model-tools/install.sh'
ELAN_INSTALLER = '.github/actions/install-elan/install.sh'
FETCH_HELPER = '.github/scripts/ci-tools.sh'
TOOL_ROWS = '.github/ci-tools.yaml'
GLOBAL_PATHS = (MANIFEST, 'tests/models/models.py', 'tests/models/models_test.py', TOOL_ROWS, FETCH_HELPER,
                '.github/actions/install-model-tools', '.github/actions/install-elan',
                '.github/actions/go-test-events-upload', '.github/workflows/ci.yaml')
STAGES = {'quint': ('typecheck', 'test', 'simulate', 'exhaustive', 'go-tests'),
          'lean': ('build', 'axioms', 'go-tests', 'fuzz')}
PIPELINE_BACKEND = 'pipeline schema 1'
DEFAULT_QUINT_TEST_BOUNDS = {'seed': '0x51a7', 'samples': 10000}
DEFAULT_JOBS = os.cpu_count() or 1
CHECK_TIMEOUT = 600
IDENT = r'[A-Za-z_][A-Za-z0-9_]*'
LEAN_THEOREM = r'\s*(?:private\s+)?theorem\s+([^\s\[({:]+)'
DURATION_PART = r'([0-9]+(?:\.[0-9]*)?|\.[0-9]+)(ns|us|µs|μs|ms|s|m|h)'
NS_PER_SECOND = 1_000_000_000
DEFAULT_TLC_TIMEOUT = '1800s'
TLC_KINDS = ('hold', 'violate', 'temporal', 'witness', 'fault')
SEARCH_STAGES = ('simulate', 'exhaustive')
CI_LIMIT_NS = 5 * 60 * NS_PER_SECOND
# Each model's deep checks must fit within one CI job of this length.
DEEP_JOB_TIMEOUT_MINUTES = 350

_CHECKER_GROUPS = set()
_CHECKER_LOCK = threading.Lock()
_CHECKER_INTERRUPTED = threading.Event()

_TLC_PORTS = set()
_TLC_PORT_LOCK = threading.Lock()


@contextmanager
def tlc_endpoint():
    # Quint starts its own Apalache server. Close the probe before Quint binds,
    # but keep the port assigned to this run until the checker exits.
    dualstack = socket.has_dualstack_ipv6()
    family, host = (socket.AF_INET6, '::') if dualstack else (socket.AF_INET, '0.0.0.0')
    with _TLC_PORT_LOCK:
        while True:
            with socket.socket(family, socket.SOCK_STREAM) as probe:
                if dualstack:
                    probe.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 0)
                probe.bind((host, 0))
                port = probe.getsockname()[1]
                if port not in _TLC_PORTS:
                    _TLC_PORTS.add(port)
                    break
    try:
        yield f'--server-endpoint=localhost:{port}'
    finally:
        with _TLC_PORT_LOCK:
            _TLC_PORTS.remove(port)


class UsageError(ValueError):
    pass


def one_line(text):
    return ' '.join(str(text).split())


def matches(pattern, value):
    return isinstance(value, str) and re.fullmatch(pattern, value) is not None


def positive(value):
    return type(value) is int and value > 0


def seed_ok(value):
    # Quint's CLI reads a natural number as a BigInt.
    return matches(r'[0-9]+|0[xX][0-9a-fA-F]+|0[bB][01]+|0[oO][0-7]+', value)


def seed_value(value):
    if value[:2].lower() in {'0x', '0b', '0o'}:
        return int(value, 0)
    return int(value.lstrip('0') or '0', 10)


def duration_nanoseconds(value):
    """Read a positive Go duration, returning zero if it is invalid."""
    if not matches(rf'\+?(?:{DURATION_PART})+', value):
        return 0
    scale = {'ns': 1, 'us': 1_000, 'µs': 1_000, 'μs': 1_000, 'ms': 1_000_000,
             's': NS_PER_SECOND, 'm': 60 * NS_PER_SECOND, 'h': 3600 * NS_PER_SECOND}
    duration = 0
    with localcontext() as context:
        for number, unit in re.findall(DURATION_PART, value):
            # Go truncates each component to whole nanoseconds before adding it.
            context.prec = len(number) + len(str(scale[unit]))
            part = Decimal(number) * scale[unit]
            if part >= (1 << 63):
                return 0
            duration += int(part)
            if duration >= (1 << 63):
                return 0
    return duration


def tlc_timeout(bounds):
    return bounds.get('timeout', DEFAULT_TLC_TIMEOUT)


def tlc_timeouts(bounds):
    default = tlc_timeout(bounds)
    overrides = bounds.get('timeouts', {})
    return {kind: overrides.get(kind, default) for kind in TLC_KINDS}


def quint_entry(config, bounds):
    return Path(bounds.get('main', config['main'])), bounds.get('module', config['module'])


def tlc_only_fault_targets(properties):
    """Name the properties whose faults simulation cannot decide."""
    return {prop['name'] for prop in properties
            if prop.get('temporal') or prop['kind'] == 'witness'}


def simulation_backs_tlc(model, depth, stages):
    return (all(stage in stages and stage in depth for stage in SEARCH_STAGES)
            and quint_entry(model['quint'], depth['simulate']) == quint_entry(model['quint'], depth['exhaustive']))


def tlc_run_count(model, depth, stages):
    """Count TLC runs by kind when every hold passes and simulation finds every trace."""
    counts = dict.fromkeys(TLC_KINDS, 0)
    if 'exhaustive' not in stages or 'exhaustive' not in depth:
        return counts
    backed = simulation_backs_tlc(model, depth, stages)
    fault_targets = tlc_only_fault_targets(model['properties'])
    for prop in model['properties']:
        if 'go_test' in prop:
            continue
        kind = prop['kind']
        if prop.get('temporal'):
            counts['temporal'] += 1
        elif kind == 'hold':
            counts['hold'] = 1
            if not backed:
                fault_targets.add(prop['name'])
        elif not backed:
            counts[kind] += 1
    counts['fault'] = sum(fault['violates'] in fault_targets for fault in model['faults'])
    return counts


def tlc_budget_nanoseconds(model, depth, stages):
    if 'exhaustive' not in depth:
        return 0
    bounds = tlc_timeouts(depth['exhaustive'])
    return sum(count * duration_nanoseconds(bounds[kind])
               for kind, count in tlc_run_count(model, depth, stages).items())


def product(path):
    parts = Path(path).parts
    return parts[1] if len(parts) >= 2 and parts[0] == 'packages' else None


def quint_definitions(path, module):
    # Read declaration names and qualifiers offline; Quint checks syntax, types, effects and imports.
    source = re.sub(r'//[^\n]*|/\*[\s\S]*?\*/|"(?:\\.|[^"\\])*"', ' ', path.read_text())
    tokens = re.findall(rf'{IDENT}(?:::{IDENT})*|[{{}}]', source)
    scope = 0
    active = False
    definitions = None
    for i, token in enumerate(tokens):
        if scope == 0 and token == 'module' and tokens[i + 1:i + 3] == [module, '{']:
            active = True
            definitions = {}
        elif token == '{':
            scope += 1
        elif token == '}':
            scope -= 1
            if active and scope == 0:
                break
        elif active and scope == 1 and token in {'val', 'def', 'invariant', 'observation', 'temporal'}:
            name = tokens[i + 1:i + 2]
            if name and matches(rf'{IDENT}(?:::{IDENT})*', name[0]):
                definitions[name[0]] = token
    return definitions


def patch_paths(path):
    """Map the repository paths of a -p1 unified diff to whether the patch creates them."""
    lines = path.read_text().splitlines()
    paths = {}
    for old, new, hunk in zip(lines, lines[1:], lines[2:]):
        if not (old.startswith('--- ') and new.startswith('+++ ') and hunk.startswith('@@ ')):
            continue
        creates_file = old[4:].split('\t', 1)[0] == '/dev/null'
        for line, prefix in ((old, 'a/'), (new, 'b/')):
            name = line[4:].split('\t', 1)[0]
            if name == '/dev/null':
                continue
            if not name.startswith(prefix) or not relative_path(name[2:]):
                raise ValueError('diff paths must use a/<path> and b/<path>')
            name = name[2:]
            paths[name] = paths.get(name, False) or creates_file
    if not paths:
        raise ValueError('expected a unified diff with a/<path> and b/<path> headers')
    return paths


def manifest_path(value):
    if not relative_path(value):
        raise UsageError('expected a relative path without ..')
    return Path(value)


def fault_patch_paths(model, root):
    for _, fault in Validator(root).array(model['faults'], 'faults'):
        yield manifest_path(fault['patch'])


def nearest_existing_parent(root, path):
    return next(parent for parent in path.parents if (root / parent).is_dir())


def validation_paths(model, root):
    """List the paths Validator.model checks, for the CI gate that runs validate."""
    directory = manifest_path(model['dir'])
    array = Validator(root).array
    yield directory, 'model directory'
    for _, path in array(model['code'], 'code'):
        yield manifest_path(path), 'modelled code path'
    for patch in fault_patch_paths(model, root):
        yield patch, 'fault patch'
        if not (root / patch).is_file():
            continue
        if not (root / patch).resolve().is_relative_to(root.resolve()):
            raise UsageError('fault patch leaves the repository')
        for name, creates_file in sorted(patch_paths(root / patch).items()):
            path = Path(name)
            if creates_file and not (root / path).exists():
                # The target does not exist until the patch is applied.
                path = nearest_existing_parent(root, path)
            yield path, 'fault patch target'
    for _, item in array(model['inputs'], 'inputs'):
        yield manifest_path(item['path']), 'input path'
    if model['kind'] == 'lean':
        yield directory / manifest_path(model['lean']['proofs']), 'Lean proofs file'
        yield manifest_path(model['lean']['axioms_script']), 'Lean axioms script path'
    # The model directory already covers the Quint main, tests and depth overrides.
    for _, test in array(model.get('go_tests', []), 'go_tests'):
        module = manifest_path(test['module'])
        yield module / 'go.mod', 'Go module file'
        yield module / manifest_path(test['package']), 'Go package directory'


def model_manifest_reads(root, *, patches_only=False):
    """Return (glob, model id, role) reads without running the validator or printing errors."""
    found = []
    try:
        for model in read_manifest(root)['models']:
            model_id = model['id']
            if not isinstance(model_id, str):
                return []
            paths = ((patch, 'fault patch') for patch in fault_patch_paths(model, root)) if patches_only else (
                validation_paths(model, root))
            for path, role in paths:
                full = root / path
                if full.is_file():
                    found.append((path.as_posix(), model_id, role))
                else:
                    if not full.exists():
                        # A deletion or rename can leave the manifest pointing at the old path.
                        path = nearest_existing_parent(root, path)
                    elif patches_only or not full.is_dir():
                        continue
                    found.append(((path / '**').as_posix(), model_id, role))
    except (OSError, ValueError, KeyError, TypeError, RecursionError):
        # The manifest check reports malformed input. Do not stop CI filter generation.
        return []
    return found


def relative_path(value):
    return (isinstance(value, str) and bool(value) and not value.startswith('/')
            and '\x00' not in value and '\n' not in value and '\r' not in value
            and '..' not in Path(value).parts)


class Validator:
    def __init__(self, root, prefix='manifest: '):
        self.root = root
        self.prefix = prefix

    def error(self, field, why):
        location = f'{field}: ' if field else ''
        return UsageError(f'{self.prefix}{location}{why}')

    def require(self, condition, field, why):
        if not condition:
            raise self.error(field, why)

    def fields(self, value, field, required='', optional=''):
        self.require(isinstance(value, dict), field, 'expected an object')
        prefix = field + '.' if field else ''
        for name in required.split():
            self.require(name in value, prefix + name, 'required')
        for name in value.keys() - set((required + ' ' + optional).split()):
            raise self.error(prefix + name, 'unknown field')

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
            raise self.error(field + '.main', str(err)) from err
        self.require(definitions is not None, field + '.module', f'{module} is not declared in {main.name}')
        return definitions

    def model(self, model):
        self.fields(model, '', 'id kind protocol owner dir code properties faults depths inputs', 'quint lean go_tests')
        self.string(model['protocol'], 'protocol')
        self.require(matches(r'[A-Z][A-Z0-9]{1,9}-[1-9][0-9]*', model['owner']),
                     'owner', 'expected a Dispatch issue key')
        kind = model['kind']
        self.require(kind in ('quint', 'lean'), 'kind', 'expected quint or lean')
        other = 'lean' if kind == 'quint' else 'quint'
        self.require(other not in model, other, f'not a field of a {kind} model')
        directory = self.path(model['dir'], 'dir', kind='directory')
        try:
            has_readme = stat.S_ISREG((directory / 'README.md').lstat().st_mode)
        except FileNotFoundError:
            has_readme = False
        self.require(has_readme, 'dir', 'the model directory holds no regular README.md')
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
        if kind == 'quint':
            self.fields(config, kind, 'main module tests')
            definitions = self.quint_main(config, kind, directory)
            for i, path in self.array(config['tests'], 'quint.tests'):
                self.path(path, f'quint.tests[{i}]', directory, 'file')
        else:
            self.fields(config, kind, 'exe proofs axioms_script exe_env')
            self.require(matches(r'[A-Za-z0-9_-][A-Za-z0-9_.-]*', config['exe']), 'lean.exe', 'expected a binary name')
            proofs = self.path(config['proofs'], 'lean.proofs', directory, 'file')
            try:
                source = proofs.read_text(encoding='utf-8')
            except (OSError, UnicodeError) as err:
                raise self.error('lean.proofs', str(err)) from err
            definitions = set(re.findall('^' + LEAN_THEOREM, source, re.M))
            self.path(config['axioms_script'], 'lean.axioms_script', kind='file')
            self.require(matches(IDENT, config['exe_env']), 'lean.exe_env', 'expected an environment variable name')

        go_names = set()
        fuzz_targets = 0
        for i, test in self.array(model.get('go_tests', []), 'go_tests'):
            field = f'go_tests[{i}]'
            self.fields(test, field, 'name module package run', 'fuzz tags')
            self.unique(test['name'], go_names, field + '.name')
            module = self.path(test['module'], field + '.module', kind='directory')
            self.require((module / 'go.mod').is_file(), field + '.module', 'directory has no go.mod')
            self.path(test['package'], field + '.package', module, 'directory')
            self.require(not test['package'].startswith('-'), field + '.package', 'expected a Go package path')
            self.string(test['run'], field + '.run')
            if 'fuzz' in test:
                self.require(kind == 'lean', field + '.fuzz', 'only Lean models can fuzz Go tests')
                fuzz_targets += 1
                self.require(matches(r'Fuzz' + IDENT + r'|Fuzz', test['fuzz']), field + '.fuzz', 'expected a Go fuzz target name')
            for j, tag in self.array(test.get('tags', []), field + '.tags'):
                self.require(matches(r'[A-Za-z0-9_.]+', tag), f'{field}.tags[{j}]', 'expected a Go build tag')

        names = set()
        fault_targets = set()
        quint_props = set()
        temporal_fields = {}
        for i, prop in self.array(model['properties'], 'properties'):
            field = f'properties[{i}]'
            self.fields(prop, field, 'name kind', 'go_test theorem temporal')
            name = prop['name']
            self.unique(name, names, field + '.name', IDENT)
            self.require(prop['kind'] in ('hold', 'violate', 'witness'), field + '.kind', 'expected hold, violate or witness')
            if prop['kind'] != 'violate':
                fault_targets.add(name)
            if 'go_test' in prop:
                self.require(prop['kind'] == 'hold', field + '.go_test', 'only hold properties can name a Go test')
                self.require(isinstance(prop['go_test'], str) and prop['go_test'] in go_names,
                             field + '.go_test', 'must name one of this model’s go_tests')
                self.require('theorem' not in prop, field + '.theorem', 'a Go property does not name a theorem')
            elif kind == 'lean':
                theorem = prop.get('theorem')
                self.require(matches(rf'{IDENT}(?:\.{IDENT})*', theorem) and theorem.rsplit('.', 1)[-1] in definitions,
                             field + '.theorem', 'must name a theorem of lean.proofs')
                self.require(prop['kind'] == 'hold', field + '.kind', 'a Lean theorem must be a hold property')
            else:
                self.require('theorem' not in prop, field + '.theorem', 'a Quint property does not name a theorem')
                self.require(name in definitions, field + '.name', 'no such definition in the main module')
                quint_props.add(name)
            if 'temporal' in prop:
                self.require(type(prop['temporal']) is bool and kind == 'quint' and 'go_test' not in prop,
                             field + '.temporal', 'expected a boolean on a Quint property')
                self.require(not prop['temporal'] or prop['kind'] != 'witness',
                             field + '.temporal', 'a witness must be a state observation')
            if name in quint_props:
                declared_temporal = definitions[name] == 'temporal'
                self.require(prop.get('temporal', False) == declared_temporal, field + '.temporal',
                             'must be true for a temporal declaration' if declared_temporal
                             else 'must not be true for a non-temporal declaration')
                if declared_temporal:
                    temporal_fields[name] = field + '.temporal'
        self.require(names, 'properties', 'at least one property is required')
        self.require(go_names <= {p.get('go_test') for p in model['properties']},
                     'go_tests', 'each Go test must be named by a property')

        tlc_fault_targets = tlc_only_fault_targets(model['properties'])
        faults = set()
        exhaustive_fault_fields = []
        for i, fault in self.array(model['faults'], 'faults'):
            field = f'faults[{i}]'
            self.fields(fault, field, 'name patch violates')
            self.unique(fault['name'], faults, field + '.name')
            self.require(isinstance(fault['violates'], str) and fault['violates'] in fault_targets,
                         field + '.violates', 'must name a hold or witness property of this model')
            if fault['violates'] in tlc_fault_targets:
                exhaustive_fault_fields.append(field + '.violates')
            patch = self.path(fault['patch'], field + '.patch', kind='file')
            try:
                patch_paths(patch)
                check = subprocess.run(['git', 'apply', '--check', '-p1', str(patch.resolve())],
                                       cwd=self.root, capture_output=True, text=True, timeout=30)
            except (OSError, ValueError, subprocess.TimeoutExpired) as err:
                raise self.error(field + '.patch', str(err)) from err
            self.require(check.returncode == 0, field + '.patch',
                         'patch does not apply: ' + one_line(check.stderr))

        self.fields(model['depths'], 'depths', 'ci deep')
        for name, depth in model['depths'].items():
            field = 'depths.' + name
            required = 'limit' if name == 'ci' else ''
            optional = 'seeds cases' if name == 'ci' else 'limit seeds cases'
            if fuzz_targets:
                required += ' fuzz'
            if kind == 'quint':
                optional += ' simulate exhaustive'
            self.fields(depth, field, required, optional)
            if 'limit' in depth:
                limit_ns = duration_nanoseconds(depth['limit'])
                self.require(limit_ns > 0, field + '.limit', 'expected a positive Go duration')
                self.require(name != 'ci' or limit_ns <= CI_LIMIT_NS, field + '.limit', 'must be at most 5 minutes')
            if 'seeds' in depth:
                seeds = depth['seeds']
                entries = self.array(seeds, field + '.seeds')
                self.require(seeds, field + '.seeds', 'expected a non-empty array')
                for i, seed in entries:
                    self.require(seed_ok(seed), f'{field}.seeds[{i}]', 'expected a nonnegative integer string')
                    try:
                        fits = seed_value(seed) < 2**64
                    except ValueError:  # Python limits the number of decimal digits it parses.
                        fits = False
                    self.require(fits, f'{field}.seeds[{i}]', 'must fit in an unsigned 64-bit integer')
            if 'cases' in depth:
                self.require(positive(depth['cases']), field + '.cases', 'expected a positive integer')
            if kind == 'lean':
                if fuzz_targets:
                    self.require(duration_nanoseconds(depth['fuzz']) > 0, field + '.fuzz', 'expected a positive Go duration')
                continue
            stages = [stage for stage in SEARCH_STAGES if stage in depth]
            self.require(stages, field, 'a Quint depth needs simulate or exhaustive')
            if 'exhaustive' not in depth and (temporal_fields or exhaustive_fault_fields):
                fields = ', '.join([*temporal_fields.values(), *exhaustive_fault_fields])
                raise self.error(field + '.exhaustive', f'required by: {fields}')
            for stage in stages:
                bounds = depth[stage]
                key = field + '.' + stage
                if stage == 'simulate':
                    self.fields(bounds, key, 'seed samples steps' if name == 'ci' else 'samples steps', 'main module')
                    if name == 'ci':
                        self.require(seed_ok(bounds['seed']), key + '.seed', 'expected a nonnegative integer string')
                    ints = ('samples', 'steps')
                else:
                    self.fields(bounds, key, 'workers heap', 'main module timeout timeouts')
                    self.require(duration_nanoseconds(tlc_timeout(bounds)) > 0, key + '.timeout',
                                 'expected a positive Go duration')
                    overrides = bounds.get('timeouts', {})
                    self.fields(overrides, key + '.timeouts', optional=' '.join(TLC_KINDS))
                    for check_kind, timeout in overrides.items():
                        self.require(duration_nanoseconds(timeout) > 0, key + '.timeouts.' + check_kind,
                                     'expected a positive Go duration')
                    self.require(matches(r'[1-9][0-9]*[kKmMgG]', bounds['heap']), key + '.heap', 'expected a JVM heap size such as 2G')
                    ints = ('workers',)
                for count in ints:
                    self.require(positive(bounds[count]), key + '.' + count, 'expected a positive integer')
                if 'main' in bounds or 'module' in bounds:
                    override = self.quint_main(bounds, key, directory, config)
                    required_props = quint_props if stage == 'exhaustive' else quint_props - temporal_fields.keys()
                    missing = required_props - override.keys()
                    self.require(not missing, key + '.module', 'missing definitions: ' + ', '.join(sorted(missing)))
                    for prop_name in sorted(required_props):
                        self.require((override[prop_name] == 'temporal') == (prop_name in temporal_fields),
                                     key + '.module', f'{prop_name} does not match its temporal flag')

        for i, item in self.array(model['inputs'], 'inputs'):
            field = f'inputs[{i}]'
            self.fields(item, field, 'path depth use')
            self.require(item['use'] in ('quint-test', 'go-test-data'), field + '.use', 'expected quint-test or go-test-data')
            self.require(item['use'] != 'quint-test' or kind == 'quint', field + '.use', 'quint-test needs a Quint model')
            self.path(item['path'], field + '.path', kind='file' if item['use'] == 'quint-test' else 'path')
            self.require(item['depth'] in ('ci', 'deep'), field + '.depth', 'expected ci or deep')

        deep = model['depths']['deep']
        if kind == 'lean':
            deep_ns = fuzz_targets * duration_nanoseconds(deep['fuzz']) if fuzz_targets else 0
        else:
            deep_ns = tlc_budget_nanoseconds(model, deep, SEARCH_STAGES)
        limit = DEEP_JOB_TIMEOUT_MINUTES * 60
        deep_seconds = Decimal(deep_ns) / NS_PER_SECOND
        self.require(deep_ns <= limit * NS_PER_SECOND, 'depths.deep',
                     f'check bounds total {deep_seconds:f}s, exceeding the {DEEP_JOB_TIMEOUT_MINUTES}-minute job limit ({limit}s)')


def read_manifest(root):
    try:
        data = json.loads((root / MANIFEST).read_text())
    except (OSError, ValueError, RecursionError) as err:
        raise UsageError(f'manifest: {err}') from err
    top = Validator(root)
    top.fields(data, '', 'schema models')
    top.require(type(data['schema']) is int and data['schema'] == 1, 'schema', 'expected 1')
    top.array(data['models'], 'models')
    return data


def load_manifest(root):
    if shutil.which('git') is None:
        raise RuntimeError('missing prerequisite: git is not on PATH')
    data = read_manifest(root)
    ids = set()
    for i, model in enumerate(data['models']):
        name = model.get('id', '?') if isinstance(model, dict) else '?'
        if not matches(r'[^\s()]+', name):
            name = '?'
        prefix = f'manifest: models[{i}] ({name}).'
        validator = Validator(root, prefix)
        validator.require(isinstance(model, dict), 'model', 'expected an object')
        validator.unique(model.get('id'), ids, 'id', r'[a-z][a-z0-9]*(-[a-z0-9]+)*')
        validator.model(model)
    return data


@dataclass
class Output:
    text: str
    code: int | None = 0
    problem: str = ''
    stderr: str = ''
    elapsed: float | None = None

    def incomplete(self):
        return bool(self.problem) or self.code is None or self.code < 0


def capture(args, cwd, env, timeout=CHECK_TIMEOUT, split_stderr=False):
    # A checker can leave a child holding its output descriptors after it exits.
    with tempfile.TemporaryFile() as stdout, tempfile.TemporaryFile() as stderr:
        problem = ''
        started = time.monotonic()
        proc = None
        try:
            # Hold the lock across launch and registration so cancellation cannot miss a process.
            with _CHECKER_LOCK:
                if _CHECKER_INTERRUPTED.is_set():
                    return Output('', None, 'interrupted')
                proc = subprocess.Popen(args, cwd=cwd, env=env, stdout=stdout, start_new_session=True,
                                        stderr=stderr if split_stderr else subprocess.STDOUT)
                _CHECKER_GROUPS.add(proc.pid)
            with proc:
                try:
                    proc.wait(timeout=timeout)
                except (subprocess.TimeoutExpired, KeyboardInterrupt) as err:
                    with suppress(ProcessLookupError):
                        os.killpg(proc.pid, signal.SIGKILL)
                    if isinstance(err, KeyboardInterrupt):
                        raise
                    problem = f'timed out after {timeout:g}s'
                code = proc.wait()
                elapsed = time.monotonic() - started
        except OSError as err:
            return Output('', None, str(err))
        finally:
            if proc is not None:
                with _CHECKER_LOCK:
                    _CHECKER_GROUPS.discard(proc.pid)
        stdout.seek(0)
        stderr.seek(0)
        try:
            return Output(stdout.read().decode(), code, problem, stderr.read().decode(), elapsed)
        except UnicodeError:
            return Output('', code, 'checker output is not UTF-8', elapsed=elapsed)


@dataclass
class Verdict:
    status: str
    detail: str
    trace: str = ''
    counterexample: bool = False
    searched: bool = False


def noresult(output, detail):
    return Verdict('NORESULT', output.problem or detail, output.text + output.stderr)


def quint_problem(output):
    fetch = re.search(r'^\s*(?:Fetching (Rust evaluator)|Downloading (Apalache))\b', output.text + output.stderr, re.M)
    if fetch:
        return Verdict('NORESULT', f'Quint tried to fetch {fetch[1] or fetch[2]}')
    if output.incomplete():
        return noresult(output, 'Quint did not complete')
    return None


def tlc_completed(text):
    return (re.search(r'^Model checking completed\. No error has been found\.', text, re.M)
            and re.search(r'\b[1-9][0-9]* distinct states found, 0 states left on queue\b', text))


def simulation_completed(text):
    return re.search(r'^\[(?:ok\] No violation found\b|warning\] No violation found, but no trace reached )', text, re.M)


def simulation_violation(text):
    return re.search(r'^\[violation\] Found an issue\b', text, re.M)


def tlc_invariant_violation(text, name='q_inv'):
    return re.search(rf'^Error: Invariant (?:q_inv|{re.escape(name)}) is violated\b', text, re.M)


def quint_verdict(output, prop, *, tlc=False, defer_absence=False):
    """None means the search completed but did not find a deciding trace."""
    if problem := quint_problem(output):
        return problem
    name, kind = prop['name'], prop['kind']
    text, quoted = output.text, re.escape(name)
    checked = tlc_completed(text) if tlc else simulation_completed(text)
    if kind == 'witness':
        if (not tlc or re.search(r'^Error: Invariant q_noObservation0 is violated\b', text, re.M)) and re.search(
                rf'^\[observed\] Observed {quoted}(?:, which stopped the run)?(?:\s|$)', text, re.M):
            return Verdict('PASS', f'observed {name}')
        if (not tlc or checked) and re.search(
                rf'^\[not observed\] (?:No trace reached|No reachable state satisfies) {quoted}(?:\s|$)', text, re.M):
            if defer_absence:
                return None
            return Verdict('FAIL', f'no trace reached {name}', text, tlc)
    else:
        if tlc:
            violated = (re.search(rf'^Error: Temporal (?:property (?:q_temporalProps|{quoted}) was|properties were) violated\b',
                                  text, re.M)
                        if prop.get('temporal') else tlc_invariant_violation(text, name))
        else:
            violated = simulation_violation(text) and re.search(rf'^\s*❌\s+{quoted}\s*$', text, re.M)
        if violated:
            return Verdict('PASS' if kind == 'violate' else 'FAIL', f'{name} was violated', text, True)
        if checked:
            if defer_absence:
                return None
            return Verdict('FAIL' if kind == 'violate' else 'PASS', f'no violation of {name} found')
    return noresult(output, f'no checker result for {name} (exit {output.code})')


def quint_hold_verdicts(output, props, *, tlc):
    if problem := quint_problem(output):
        return dict.fromkeys((p['name'] for p in props), problem)
    if tlc and len(props) > 1 and tlc_invariant_violation(output.text):
        # Quint gives the name of the combined invariant, not the one that failed.
        return {}
    verdicts = {p['name']: quint_verdict(output, p, tlc=tlc) for p in props}
    if not tlc and simulation_violation(output.text) and any(v.counterexample for v in verdicts.values()):
        return {name: v for name, v in verdicts.items() if v.counterexample}
    return verdicts


def quint_witness_verdicts(output, props):
    if problem := quint_problem(output):
        return dict.fromkeys((p['name'] for p in props), problem)
    if not (simulation_completed(output.text) or re.search(r'^\[not observed\] No trace reached ', output.text, re.M)):
        verdict = noresult(output, f'no checker result for witnesses (exit {output.code})')
        return dict.fromkeys((p['name'] for p in props), verdict)
    reached = set(re.findall(rf'^({IDENT}) was observed in [1-9][0-9]* trace\(s\) out of [0-9]+ explored\b',
                             output.text, re.M))
    return {p['name']: Verdict('PASS', f"observed {p['name']}") for p in props if p['name'] in reached}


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


def lean_build_verdict(output, proofs, directory, theorem=None):
    if output.incomplete():
        return noresult(output, 'lake build did not complete')
    errors = re.findall(r'^error: ([^:\n]+):(\d+):', output.text, re.M)
    if errors:
        names = set()
        for file, line in errors:
            if (directory / file).resolve() != (directory / proofs).resolve():
                return noresult(output, f'build error outside {proofs}: {file}:{line}')
        declarations = []
        for i, line in enumerate((directory / proofs).read_text().splitlines(), 1):
            if match := re.match(LEAN_THEOREM, line):
                declarations.append((i, match[1]))
        for _, line in errors:
            name = next((name for start, name in reversed(declarations) if start <= int(line)), None)
            if name is None:
                return noresult(output, f'build error before any theorem: {proofs}:{line}')
            names.add(name)
        if output.code != 0 and theorem and theorem.rsplit('.', 1)[-1] in names:
            return Verdict('FAIL', f'lake build failed in {theorem}', output.text, True)
        return noresult(output, 'build failed in ' + ', '.join(sorted(names)))
    if output.code == 0 and re.search(r'^Build completed successfully(?: \(\d+ jobs?\))?\.$', output.text, re.M):
        return Verdict('PASS', 'lake build completed successfully')
    return noresult(output, 'lake did not report a completed build')


def theorem_build_verdict(output, baseline, proofs, directory, theorem):
    if baseline.status == 'PASS':
        return baseline
    verdict = lean_build_verdict(output, proofs, directory, theorem)
    return baseline if verdict.status == 'PASS' else verdict


def axioms_verdict(output, theorem):
    if output.incomplete():
        return noresult(output, 'axioms script did not complete')
    lines = re.findall(rf"^'{re.escape(theorem)}' (depends on axioms: \[([^\]\n]*)\]|does not depend on any axioms)\.?$",
                       output.text, re.M)
    if not lines:
        errors = re.findall(r'^(?:error:|.+:\d+:\d+: error:).*$', output.text, re.M) + output.stderr.splitlines()
        if output.code or errors:
            detail = '; '.join(map(repr, errors)) or 'no error lines'
            return noresult(output, f'axioms script failed (exit {output.code}): {detail}')
    if len(lines) != 1:
        return noresult(output, f'expected one axioms line for {theorem}')
    axioms = set(lines[0][1].split(', ')) - {''}
    extra = axioms - {'propext', 'Classical.choice', 'Quot.sound'}
    if extra:
        return Verdict('FAIL', f'{theorem} depends on additional axioms: ' + ', '.join(sorted(extra)),
                       output.text + output.stderr, True)
    return Verdict('PASS', f"{theorem} axioms: {', '.join(sorted(axioms)) or 'none'}")


def go_verdict(output, expected, import_path, *, fuzz=False):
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
    result = _go_verdict(output, events, expected, import_path, malformed, fuzz=fuzz)
    return result, raw_events


def _go_verdict(output, events, expected, import_path, malformed, *, fuzz):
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
        if re.search(r'model replay unavailable:|start lean model |write to model:|read from model:|'
                     r'model could not parse case |fatal error:', trace):
            return Verdict('NORESULT', 'the comparison did not complete cleanly', trace)
        if 'panic:' in trace:
            target_panic = fuzz and any(
                e.get('Test') in failed and re.search(r'(?m)^[ \t]*panic:', e.get('Output', '')) for e in events)
            if not target_panic:
                return Verdict('NORESULT', 'the comparison did not complete cleanly', trace)
        children = {e['Test'] for e in events if e['Action'] == 'fail' and
                    any(e.get('Test', '').startswith(name + '/') for name in failed)}
        return Verdict('FAIL', f'Go tests failed: {", ".join(sorted(children or failed))}', trace, True)
    if not failed and events[-1]['Action'] == 'pass':
        trace = ''.join(e.get('Output', '') for e in events if e.get('Test', '').partition('/')[0] in expected)
        return Verdict('PASS', 'Go tests passed: ' + ', '.join(sorted(expected)), trace)
    return noresult(output, 'package failed without a failure of a selected test')


def prepend_path(env, directory):
    env['PATH'] = str(directory) + os.pathsep + env.get('PATH', os.defpath)


def install_lake(root, env):
    if shutil.which('lake', path=env.get('PATH')):
        return
    home = Path(env.get('ELAN_HOME') or tools_dir() / 'elan').resolve()
    lake = home / 'bin/lake'
    if not lake.is_file():
        output = capture(['bash', str(root / ELAN_INSTALLER), str(home)], root, env, timeout=1800)
        if output.text:
            print(output.text, end='', file=sys.stderr)
        if output.incomplete() or output.code != 0 or not lake.is_file():
            raise RuntimeError(output.problem or 'installation of elan did not provide lake')
    env['ELAN_HOME'] = str(home)
    prepend_path(env, lake.parent)


def paths_of(model):
    return [model['dir'], *model['code'], *(f['patch'] for f in model['faults']),
            *(i['path'] for i in model['inputs']),
            *([model['lean']['axioms_script']] if model['kind'] == 'lean' else []),
            *(str(Path(t['module']) / pin) for t in model.get('go_tests', []) for pin in ('go.mod', 'go.sum')),
            *(str(Path(t['module']) / t['package']) for t in model.get('go_tests', []))]


def go_package(package):
    package = Path(package).as_posix()
    return package if package == '.' else './' + package


def go_tags(tags):
    return ['-tags', ','.join(tags)] if tags else []


def go_test_packages(root, test):
    """Map the test's same-module package directories to the files they embed."""
    return _go_test_packages(root.resolve(), test['module'], test['package'], tuple(test.get('tags', ())))


@cache
def _go_test_packages(root, module_path, package, tags):
    module = (root / module_path).resolve()
    template = ('{{if not .Standard}}{{.Dir}}'
                '{{range .EmbedFiles}}{{"\t"}}{{.}}{{end}}'
                '{{range .TestEmbedFiles}}{{"\t"}}{{.}}{{end}}'
                '{{range .XTestEmbedFiles}}{{"\t"}}{{.}}{{end}}{{end}}')
    listed = subprocess.run(['go', 'list', *go_tags(tags), '-deps', '-test', '-f', template, go_package(package)],
                            cwd=module, env=dict(os.environ, GOWORK='off'), capture_output=True, text=True,
                            timeout=300)
    if listed.returncode:
        raise RuntimeError(one_line(listed.stderr) or f'go list exited {listed.returncode}')
    packages = defaultdict(set)
    for line in listed.stdout.splitlines():
        if not line:
            continue
        path, *embedded = line.split('\t')
        directory = Path(path).resolve()
        if directory == module or module in directory.parents:
            packages[directory.relative_to(root)].update(embedded)
    if not packages:
        raise RuntimeError(f"go list named no package of {module_path} for {package}")
    return packages


def go_test_changed(root, test, changed, parents):
    if not any(path.is_relative_to(test['module']) for path in changed):
        return False
    packages = go_test_packages(root, test)
    return (not parents.isdisjoint(packages)
            or any(directory / name in changed for directory, embedded in packages.items() for name in embedded))


def select_changed(models, changed, root=ROOT):
    changed = set(map(Path, changed))
    if not changed:
        return []
    if any(path.is_relative_to(key) for path in changed for key in GLOBAL_PATHS):
        return models
    parents = {path.parent for path in changed}
    selected = []
    for model in models:
        keys = list(map(Path, paths_of(model)))
        if any(path.is_relative_to(key) or key.is_relative_to(path) for path in changed for key in keys):
            selected.append(model)
            continue
        try:
            if any(go_test_changed(root, test, changed, parents) for test in model.get('go_tests', [])):
                selected.append(model)
        except (OSError, RuntimeError, subprocess.TimeoutExpired) as err:
            print(f"Selecting {model['id']}: the Go packages its tests compile are unknown: "
                  f"{one_line(err)}", file=sys.stderr)
            selected.append(model)
    return selected


def git_output(root, *args):
    check = subprocess.run(['git', *args], cwd=root, capture_output=True, text=True, timeout=30)
    if check.returncode:
        raise UsageError('git: ' + one_line(check.stderr))
    return check.stdout


def changed_paths(root, rev):
    base = git_output(root, 'rev-parse', '--verify', '--end-of-options', rev + '^{commit}').strip()
    return [path for path in git_output(root, 'diff', '--name-only', '-z', '--no-renames',
                                       base, 'HEAD', '--').split('\0') if path]


def copy_paths(source, target, paths):
    paths = sorted({Path(p).as_posix() for p in paths}, key=lambda p: (p.count('/'), p))
    copied_dirs = []
    ignore = shutil.ignore_patterns('.git', '.jj', '__pycache__', '.lake')
    for name in paths:
        if any(Path(name).is_relative_to(parent) for parent in copied_dirs):
            continue
        src, dst = source / name, target / name
        if src.is_dir():
            shutil.copytree(src, dst, ignore=ignore, dirs_exist_ok=True)
            copied_dirs.append(name)
        elif src.is_file():
            dst.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(src, dst)


def elapsed_seconds(*outputs):
    times = [output.elapsed for output in outputs if output.elapsed is not None]
    return sum(times) if times else None


@dataclass
class Result:
    model: str
    property: str | None
    check: str
    verdict: Verdict
    backend: str
    bounds: str = 'none'
    seed: str = 'none'
    fault: str = ''
    elapsed: float | None = None

    def line(self):
        status = self.verdict.status
        subject = f'{self.model} {self.property}' if self.property is not None else self.model
        if self.fault:
            subject += f' fault {self.fault}'
        completed = status in {'PASS', 'FAIL', 'DEFERRED'} or self.verdict.searched
        timing = f'; time={self.elapsed:.1f}s' if self.elapsed is not None else ''
        completion = 'yes' if completed else 'no'
        return (f'{status} {subject} {self.check}: {self.verdict.detail} '
                f'[backend={self.backend}; bounds={self.bounds}; seed={self.seed}; completed={completion}{timing}]')


def selected_properties(model, names):
    return [p for p in model['properties'] if not names or p['name'] in names]


def deciding_stages(prop):
    if 'go_test' in prop:
        return ('go-tests', 'fuzz')
    if 'theorem' in prop:
        return ('axioms',)
    return ('exhaustive',) if prop.get('temporal') else SEARCH_STAGES


def deciding_verdict(rows, prop):
    return any(not row.fault and
               (row.verdict.status == 'FAIL' or (row.check in deciding_stages(prop) and row.verdict.status == 'PASS'))
               for row in rows)


def group_results(results):
    grouped = defaultdict(list)
    for row in results:
        grouped[row.model, row.property].append(row)
    return grouped


def row_events(base, row):
    yield dict(base, Action='output', Output=row.line() + '\n')
    if row.verdict.trace:
        yield dict(base, Action='output', Output=row.verdict.trace)


def report_events(results, selection, timings):
    grouped = group_results(results)
    for model, props in selection.items():
        package = {'Package': f'models:{model}'}
        yield dict(package, Action='start')
        model_rows = grouped[model, None]
        for row in model_rows:
            yield from row_events(package, row)
        bad = any(row.verdict.status != 'PASS' for row in model_rows)
        fault_rows = [row for row in results if row.model == model and row.fault]
        endings = []
        for prop in props:
            name = prop['name']
            test = dict(package, Test=name)
            rows = grouped[model, name]
            yield dict(test, Action='run')
            yield dict(test, Action='output', OutputType='frame', Output=f'=== RUN   {name}\n')
            for row in rows:
                if row.fault:
                    continue
                yield from row_events(test, row)
            statuses = {row.verdict.status for row in rows} - {'DEFERRED'}
            bad |= bool(statuses - {'PASS'})
            if 'FAIL' in statuses:
                action = 'fail'
            elif statuses == {'PASS'} and deciding_verdict(rows, prop):
                action = 'pass'
            else:
                continue
            seconds = f'{sum(row.elapsed for row in rows if row.elapsed is not None):.2f}'
            end = [dict(test, Action='output', OutputType='frame', Output=f'--- {action.upper()}: {name} ({seconds}s)\n'),
                   dict(test, Action=action, Elapsed=float(seconds))]
            if fault_rows:
                endings.extend(end)
            else:
                yield from end
        for row in fault_rows:
            test = dict(package, Test=row.property)
            yield from row_events(test, row)
        yield from endings
        seconds = f'{sum(elapsed for _, elapsed in timings.get(model, ())):.3f}'
        label = 'FAIL' if bad else 'ok  '
        summary = dict(package, Action='output', Output=f"{label}\t{package['Package']}\t{seconds}s\n")
        if bad:
            summary['OutputType'] = 'frame'
        yield summary
        yield dict(package, Action='fail' if bad else 'pass', Elapsed=float(seconds))


def write_report(path, results, selection, go_events, timings):
    with path.open('w') as file:
        for event in report_events(results, selection, timings):
            print(json.dumps(event), file=file)
        for event in go_events:
            print(event, file=file)


def summary_lines(results, selection, timings=None):
    yield '## Formal models'
    yield ''
    grouped = group_results(results)
    for model, checks in (timings or {}).items():
        total = sum(seconds for _, seconds in checks)
        yield f'- `{model}`: {total:.1f}s total checker time.'
        for check, seconds in checks:
            yield f'  - {check}: {seconds:.1f}s'
    subjects = {(model, prop['name']): ('witness ' if prop['kind'] == 'witness' else '') + f"`{prop['name']}`"
                for model, props in selection.items() for prop in props}
    failed = [r for r in results if r.verdict.status not in {'PASS', 'DEFERRED'}]
    for row in failed:
        subject = f'`{row.model}`'
        if row.property is not None:
            subject += ' / ' + subjects[row.model, row.property]
        if row.fault:
            subject += f' / fault `{row.fault}`'
        yield f'- {subject} ({row.check}): **{row.verdict.status}** — {row.verdict.detail}'
    undecided = [(model, prop['name']) for model, props in selection.items() for prop in props
                 if not deciding_verdict(grouped[model, prop['name']], prop)]
    for model, name in undecided:
        yield f'- `{model}` / {subjects[model, name]}: not decided by this run.'
    if not selection:
        yield 'No models selected.'
    elif not failed and not undecided:
        yield 'All selected checks passed.'


def write_summary(path, results, selection, timings=None):
    lines = list(summary_lines(results, selection, timings))
    for line in lines:
        print(line, flush=True)
    if path is not None:
        path.write_text('\n'.join(lines) + '\n')


def expected_names(pattern):
    # A literal list promises that every named test exists, even if Go omits a misspelt name.
    if match := re.fullmatch(rf'\^(?:({IDENT})|\(({IDENT}(?:\|{IDENT})*)\))\$', pattern):
        return set((match[1] or match[2]).split('|'))
    return set()


def go_run_pattern(test, fuzztime):
    return f"^{test['fuzz']}$" if fuzztime is not None else test['run']


def fuzz_applies(test, fuzztime):
    return fuzztime is not None and 'fuzz' in test


def fuzz_corpus(output, import_path, target):
    cache_dir = Path(output.text.strip())
    if output.incomplete() or output.code != 0 or not cache_dir.is_absolute():
        return noresult(output, 'go env did not report GOCACHE')
    directory = cache_dir / 'fuzz' / import_path / target
    entries = [path.stat().st_size for path in directory.iterdir() if path.is_file()] if directory.is_dir() else []
    print(f'Go fuzz corpus: {directory} ({len(entries)} entries, {sum(entries)} bytes)', flush=True)
    return None


def fuzz_inputs(directory):
    return {p for p in directory.iterdir() if p.is_file() and not p.is_symlink()} if directory.is_dir() else set()


def save_fuzz_inputs(verdict, inputs, report):
    if not inputs:
        return
    try:
        parent = report.parent.resolve() if report is not None else None
        destination = Path(tempfile.mkdtemp(prefix='legion-models-fuzz-', dir=parent))
        for path in sorted(inputs):
            saved = destination / path.name
            shutil.copyfile(path, saved)
            verdict.detail += f'; failing fuzz input: {saved}'
    except OSError as err:
        verdict.detail += f'; could not save failing fuzz inputs: {one_line(err)}'


def record_result(results, model, prop, check, verdict, backend, bounds='none', seed='none', *, elapsed=None):
    row = Result(model['id'], prop['name'] if prop is not None else None, check, verdict, backend, bounds, seed,
                 elapsed=elapsed)
    emit_result(results, row)


def emit_result(results, row):
    verdict = row.verdict
    previous = results[-1] if results else None
    results.append(row)
    print(row.line(), flush=True)
    if verdict.trace and not (previous and previous.model == row.model and previous.verdict.trace == verdict.trace):
        print(verdict.trace.rstrip(), flush=True)


def record_missing(results, model, props, stages, start, *, fuzztime):
    ran = {(row.property, row.check) for row in results[start:] if not row.fault}
    fuzz_tests = {test['name'] for test in model.get('go_tests', ()) if fuzz_applies(test, fuzztime)}
    for prop in props:
        deciding = deciding_stages(prop)
        if deciding[-1] == 'exhaustive' and any((prop['name'], stage) in ran for stage in SEARCH_STAGES):
            continue  # Search can defer a verdict or skip a check already decided by a trace.
        for stage in deciding:
            if stage == 'fuzz' and prop.get('go_test') not in fuzz_tests:
                continue
            if stage in stages and (prop['name'], stage) not in ran:
                record_result(results, model, prop, stage,
                              Verdict('NORESULT', 'selected check did not produce a result'), PIPELINE_BACKEND)


def fault_verdict(verdict):
    if verdict.counterexample:
        return Verdict('PASS', 'caught: ' + verdict.detail, verdict.trace)
    if verdict.status in {'PASS', 'FAIL'}:
        return Verdict('FAIL', 'fault escaped: ' + verdict.detail, verdict.trace)
    return verdict


def quint_flags(prop):
    name = prop['name']
    if prop['kind'] == 'witness':
        return ['--no-invariant', f'--observation={name}']
    if prop.get('temporal'):
        return ['--no-invariant', f'--temporal={name}']
    return [f'--invariant={name}']


class QuintSearch:
    def __init__(self, runner, model, stage, bounds):
        self.runner, self.model, self.stage, self.bounds = runner, model, stage, bounds
        self.file, self.module = quint_entry(model['quint'], bounds)
        self.tlc = stage == 'exhaustive'
        self.unavailable = self.tlc and not runner.java
        if self.tlc:
            apalache = runner.apalache_version()
            self.backend = f"TLC (Apalache {apalache}, quint {runner.tools['QUINT_VERSION']})"
            self.timeouts = tlc_timeouts(bounds)
            self.limits = f"workers={bounds['workers']} heap={bounds['heap']}"
            if not self.unavailable:
                config = runner.work / 'tlc-config.json'
                config.write_text(json.dumps({'workers': bounds['workers'], 'maxHeap': '-Xmx' + bounds['heap']}))
                self.options = ['verify', '--backend=tlc', '--apalache-version', apalache, '--tlc-config', str(config)]
        else:
            self.backend = runner.rust_backend()
            self.limits = f"samples={bounds['samples']} steps={bounds['steps']} threads=1"
            self.options = ['run', '--backend=rust', '--n-threads=1', f"--max-samples={bounds['samples']}",
                            f"--max-steps={bounds['steps']}"]

    def run(self, tree, flags, kind, *, fault=''):
        timeout, seed, opts = CHECK_TIMEOUT, 'none', self.options
        if self.tlc:
            timeout = duration_nanoseconds(self.timeouts[kind]) / NS_PER_SECOND
        else:
            seed = self.runner.simulation_seed(self.bounds)
            opts = [*opts, f'--seed={seed}']
        cwd = tree / self.model['dir']
        with tlc_endpoint() if self.tlc else nullcontext() as endpoint:
            if endpoint is not None:
                opts = [*opts, endpoint]
            output = capture([self.runner.tools['QUINT'], *opts, '--verbosity=3', str(cwd / self.file),
                              '--main', self.module, *flags],
                             cwd, self.runner.env, timeout=timeout)
        if not fault:
            self.runner.time_check(self.model, self.stage, output.elapsed, f'{kind} {self.limits}')
        return output, seed

    def row(self, prop, kind, verdict, seed='none', fault='', *, elapsed=None):
        limits = self.limits
        if self.tlc:
            limits += f' timeout={self.timeouts[kind]}'
        limits += f' main={self.file} module={self.module}'
        return Result(self.model['id'], prop['name'], self.stage, verdict, self.backend, limits, seed, fault, elapsed)

    def one(self, tree, prop, kind, *, fault=''):
        if self.unavailable:
            return self.row(prop, kind, Verdict('NOTRUN', 'exhaustive runs TLC on a Java runtime only with MODELS_JAVA=1'),
                            fault=fault)
        output, seed = self.run(tree, quint_flags(prop), kind, fault=fault)
        verdict = quint_verdict(output, prop, tlc=self.tlc, defer_absence=not self.tlc and
                                (bool(fault) or prop['kind'] != 'hold'))
        if verdict and fault:
            verdict = fault_verdict(verdict)
        return self.row(prop, kind, verdict or Verdict('NOTRUN', 'sampling found no deciding trace', searched=True),
                        seed, fault, elapsed=output.elapsed)

    def baseline(self, tree, props, *, follows=False):
        holds = [p for p in props if p['kind'] == 'hold' and not p.get('temporal')]
        witnesses = [p for p in props if p['kind'] == 'witness']
        grouped = {}
        if holds and not self.unavailable:
            output, seed = self.run(tree, ['--invariants', *(p['name'] for p in holds)], 'hold')
            verdicts = quint_hold_verdicts(output, holds, tlc=self.tlc)
            for p in holds:
                if p['name'] in verdicts:
                    grouped[p['name']] = self.row(p, 'hold', verdicts[p['name']], seed, elapsed=output.elapsed)
                elif follows and not self.tlc:
                    verdict = Verdict('NOTRUN', 'simulation stopped at a violation', searched=True)
                    grouped[p['name']] = self.row(p, 'hold', verdict, seed, elapsed=output.elapsed)
        if witnesses and not self.tlc:
            output, seed = self.run(tree, ['--no-invariant', '--witnesses', *(p['name'] for p in witnesses)], 'witness')
            verdicts = quint_witness_verdicts(output, witnesses)
            for p in witnesses:
                verdict = verdicts.get(p['name']) or Verdict('NOTRUN', 'sampling found no deciding trace', searched=True)
                grouped[p['name']] = self.row(p, 'witness', verdict, seed, elapsed=output.elapsed)
        for prop in props:
            kind = 'temporal' if prop.get('temporal') else prop['kind']
            row = grouped.get(prop['name']) or self.one(tree, prop, kind)
            yield defer_sample(row) if follows else row


def defer_sample(row):
    if row.verdict.status == 'NOTRUN':
        row.verdict = Verdict('DEFERRED', row.verdict.detail + '; TLC decides')
    return row


def quint_fault(runner, model, prop, fault, searches, base, backed):
    name = fault['name']
    follows = len(searches) == 2

    def evaluate(tree):
        rows = []
        for search in searches:
            baseline = base.get(search.stage)
            if search.unavailable or (baseline and baseline.verdict.status == 'PASS'):
                row = search.one(tree, prop, 'fault', fault=name)
            elif not search.tlc and follows and baseline and baseline.verdict.status == 'DEFERRED':
                continue
            else:
                row = search.row(prop, 'fault', Verdict('NORESULT', 'unpatched property did not pass'), fault=name)
            rows.append(defer_sample(row) if follows and not search.tlc else row)
            if not search.tlc and backed and row.verdict.status == 'PASS':
                break
        return rows

    for search in searches:
        baseline = base.get(search.stage)
        if not search.unavailable and baseline and baseline.verdict.status == 'PASS':
            return runner.check_fault(model, fault, evaluate,
                                      error=lambda v: [search.row(prop, 'fault', v, fault=name)])
    return evaluate(None)


def run_depth(model, args):
    if args.depth != 'sim':
        return model['depths'][args.depth]
    defaults = model['depths']['ci'].get('simulate', {})
    return {'simulate': dict(defaults, seed=args.seed, samples=args.samples, steps=args.steps or defaults.get('steps', 20))}


class Runner:
    def __init__(self, root, work, tools, args, java=False):
        self.root, self.work, self.tools, self.args, self.java = root, work, tools, args, java
        self.depth = args.depth
        self._apalache_version = tools.get('APALACHE_VERSION')
        self.env = dict(os.environ, **tools, NO_COLOR='1', FORCE_COLOR='0')
        if 'QUINT' in tools:
            prepend_path(self.env, Path(tools['QUINT']).parent)
        if java:
            prepend_path(self.env, Path(tools['JAVA_HOME']) / 'bin')
        self.results = []
        self.go_events = []
        self.timings = defaultdict(list)

    def record(self, model, prop, check, verdict, backend, bounds='none', seed='none', *, elapsed=None):
        record_result(self.results, model, prop, check, verdict, backend, bounds, seed, elapsed=elapsed)

    def time_check(self, model, check, elapsed, bounds=None):
        if elapsed is not None:
            label = f'{check} ({bounds})' if bounds else check
            self.timings[model['id']].append((label, elapsed))

    def simulation_seed(self, bounds):
        return hex(secrets.randbits(64)) if self.depth == 'deep' else bounds['seed']

    def rust_backend(self):
        return f"quint {self.tools['QUINT_VERSION']} / rust-evaluator {self.tools['QUINT_EVALUATOR_VERSION']}"

    def apalache_version(self):
        if not self._apalache_version:
            output = capture(['bash', '-c', 'source "$1"; ci_tools_field apalache version',
                              'ci-tools', str(self.root / FETCH_HELPER)], self.root, self.env)
            if output.incomplete() or output.code != 0 or not output.text.strip():
                raise RuntimeError(output.problem or f'cannot read apalache.version from {TOOL_ROWS}')
            self._apalache_version = output.text.strip()
        return self._apalache_version

    def run_faults(self, model, tasks, *, tlc_workers=1):
        ordered = [tasks[f['name']] for f in model['faults'] if f['name'] in tasks]
        if not ordered:
            return
        jobs = max(1, getattr(self.args, 'jobs', DEFAULT_JOBS) // tlc_workers)
        pool = ThreadPoolExecutor(max_workers=min(jobs, len(ordered)))
        interrupted = False
        try:
            for rows in pool.map(lambda task: task(), ordered):
                for row in rows:
                    self.time_check(model, f'{row.check} fault {row.fault}', row.elapsed, row.bounds)
                    emit_result(self.results, row)
        except BaseException:
            interrupted = True
            _CHECKER_INTERRUPTED.set()
            with _CHECKER_LOCK:
                for pid in _CHECKER_GROUPS:
                    with suppress(ProcessLookupError):
                        os.killpg(pid, signal.SIGKILL)
            raise
        finally:
            pool.shutdown(wait=True, cancel_futures=True)
            if interrupted:
                _CHECKER_INTERRUPTED.clear()

    def check_fault(self, model, fault, check, *, error, **tree_options):
        try:
            with self.tree(model, fault=fault, **tree_options) as scratch:
                return check(scratch)
        except (OSError, RuntimeError, ValueError, subprocess.TimeoutExpired) as err:
            return error(Verdict('NORESULT', one_line(err)))

    def inputs(self, model, use):
        return [i['path'] for i in model['inputs']
                if i['use'] == use and (i['depth'] == 'ci' or self.depth == 'deep')]

    @contextmanager
    def tree(self, model, *, lean=False, axioms=False, test=None, quint_tests=(), fault=None, warm=None, patched=None):
        if patched is None:
            patched = patch_paths(self.root / fault['patch']) if fault else ()
        paths = [model['dir'], *quint_tests, *patched]
        if lean or test is not None or any(Path(p).is_relative_to(code) for p in patched for code in model['code']):
            paths.extend(model['code'])
        if axioms:
            paths.append(model['lean']['axioms_script'])
        if test is not None:
            module = Path(test['module'])
            paths.extend([module / 'go.mod', module / 'go.sum', module / test['package'] / 'testdata'])
            paths.extend(self.inputs(model, 'go-test-data'))
            # Copy package files and embeds, not unrelated subpackages of the module.
            for directory, embedded in go_test_packages(self.root, test).items():
                paths.extend(d.relative_to(self.root) for d in (self.root / directory).iterdir() if d.is_file())
                paths.extend(directory / name for name in embedded)
            if model['kind'] == 'quint':
                paths.append(TOOL_ROWS)  # The replay harness finds the scratch root and pins here.
        with tempfile.TemporaryDirectory(prefix='tree-', dir=self.work) as scratch:
            tree = Path(scratch)
            copy_paths(self.root, tree, paths)
            if warm is not None:
                lake = Path(model['dir']) / '.lake'
                if (warm / lake).is_dir():
                    shutil.copytree(warm / lake, tree / lake, dirs_exist_ok=True, symlinks=True)
            if fault:
                output = capture(['git', 'apply', '-p1', str(self.root / fault['patch'])], tree, self.env)
                if output.incomplete() or output.code != 0:
                    raise RuntimeError(output.problem or 'patch did not apply in the copy: ' + one_line(output.text))
            yield tree

    def quint_static(self, model, stages, depth):
        quint = self.tools['QUINT']
        version = 'quint ' + self.tools['QUINT_VERSION']
        config = model['quint']
        if 'typecheck' in stages:
            with self.tree(model) as tree:
                directory = tree / model['dir']
                files = [quint_entry(config, {})[0],
                         *(quint_entry(config, depth[stage])[0] for stage in SEARCH_STAGES if stage in depth)]
                result = tree / 'typecheck.json'
                for file in dict.fromkeys(files):
                    result.unlink(missing_ok=True)
                    output = capture([quint, 'typecheck', str(directory / file), '--out', str(result)],
                                     directory, self.env)
                    bounds = f'main={file}'
                    self.time_check(model, 'typecheck', output.elapsed, bounds)
                    self.record(model, None, 'typecheck', typecheck_verdict(output, result),
                                version, bounds, elapsed=output.elapsed)
        if 'test' in stages:
            inputs = self.inputs(model, 'quint-test')
            files = [*(Path(model['dir']) / file for file in config['tests']), *map(Path, inputs)]
            if not files:
                return
            bounds = depth.get('simulate', DEFAULT_QUINT_TEST_BOUNDS)
            rust = self.rust_backend()
            with self.tree(model, quint_tests=inputs) as tree:
                directory = tree / model['dir']
                for file in dict.fromkeys(files):
                    seed, samples = self.simulation_seed(bounds), bounds['samples']
                    args = [quint, 'test', str(tree / file), '--backend=rust', f'--seed={seed}',
                            f'--max-samples={samples}', '--verbosity=3']
                    if file == Path(model['dir']) / config['main']:
                        args += ['--main', config['module']]
                    output = capture(args, directory, self.env)
                    label = f'file={file} samples={samples}'
                    self.time_check(model, 'test', output.elapsed, label)
                    self.record(model, None, 'test', quint_test_verdict(output), rust,
                                label, seed, elapsed=output.elapsed)

    def quint(self, model, props, stages, depth, tree, *, tasks=None):
        searches = [QuintSearch(self, model, stage, depth[stage])
                    for stage in SEARCH_STAGES if stage in stages and stage in depth]
        if not searches:
            return 1
        props = [p for p in props if 'go_test' not in p]
        follows = len(searches) == 2
        backed = simulation_backs_tlc(model, depth, stages)
        by_stage = {}
        for search in searches:
            simulated = by_stage.get('simulate', {})
            skip = {p['name'] for p in props if backed and search.tlc and p['kind'] != 'hold'
                    and (row := simulated.get(p['name'])) and row.verdict.status == 'PASS'}
            checks = [p for p in props if p['name'] not in skip and (search.tlc or not p.get('temporal'))]
            rows = {row.property: row for row in search.baseline(tree, checks, follows=follows and not search.tlc)}
            for row in rows.values():
                emit_result(self.results, row)
            by_stage[search.stage] = dict(rows, **{name: simulated[name] for name in skip})
        if not any(search.tlc for search in searches):
            for prop in props:
                if prop.get('temporal'):
                    self.record(model, prop, 'exhaustive', Verdict('NOTRUN', 'temporal properties require exhaustive'),
                                PIPELINE_BACKEND)
        by_name = {p['name']: p for p in props}
        pending = {} if tasks is None else tasks
        for fault in model['faults']:
            if (prop := by_name.get(fault['violates'])) is None:
                continue
            eligible = [s for s in searches if s.tlc or (prop['kind'] != 'witness' and not prop.get('temporal'))]
            if not eligible:
                # A sampled search cannot establish that a witness is unreachable.
                row = Result(model['id'], prop['name'], 'exhaustive', Verdict('NOTRUN', 'fault requires exhaustive'),
                             PIPELINE_BACKEND, fault=fault['name'])
                pending[fault['name']] = lambda row=row: [row]
            else:
                base = {stage: rows.get(prop['name']) for stage, rows in by_stage.items()}
                pending[fault['name']] = partial(quint_fault, self, model, prop, fault, eligible, base, backed)
        tlc_workers = next((s.bounds['workers'] for s in searches if s.tlc and not s.unavailable), 1)
        if tasks is None:
            self.run_faults(model, pending, tlc_workers=tlc_workers)
        return tlc_workers

    def lean_build(self, model, directory):
        exe = directory / '.lake/build/bin' / model['lean']['exe']
        env = self.env.copy()
        try:
            install_lake(self.root, env)
            output = capture(['lake', 'build'], directory, env, timeout=1800)
        except (OSError, RuntimeError) as err:
            output = Output('', None, str(err))
        baseline = lean_build_verdict(output, model['lean']['proofs'], directory)
        if baseline.status == 'PASS' and not (exe.is_file() and os.access(exe, os.X_OK)):
            baseline = Verdict('NORESULT', f"lake build did not make an executable {model['lean']['exe']}")
        return output, baseline, exe, env

    def lean_axioms(self, model, tree, env):
        directory = tree / model['dir']
        return capture(['bash', str(tree / model['lean']['axioms_script']), str(directory)],
                       directory, env, split_stderr=True)

    def lean(self, model, props, stages, tree, tasks):
        directory = tree / model['dir']
        backend = 'Lean ' + (directory / 'lean-toolchain').read_text().strip()
        proofs = model['lean']['proofs']
        theorems = [p for p in props if 'theorem' in p]
        output, baseline, exe, env = self.lean_build(model, directory)
        self.time_check(model, 'build', output.elapsed)
        if 'build' in stages:
            if not theorems:
                self.record(model, None, 'build', baseline, backend, elapsed=output.elapsed)
            for prop in theorems:
                verdict = theorem_build_verdict(output, baseline, proofs, directory, prop['theorem'])
                self.record(model, prop, 'build', verdict, backend, elapsed=output.elapsed)
        if 'axioms' in stages and theorems:
            if baseline.status == 'PASS':
                axioms = self.lean_axioms(model, tree, env)
                self.time_check(model, 'axioms', axioms.elapsed)
            else:
                axioms = None
            for prop in theorems:
                verdict = (axioms_verdict(axioms, prop['theorem']) if axioms is not None
                           else Verdict('NORESULT', 'Lean build did not pass'))
                self.record(model, prop, 'axioms', verdict, backend, elapsed=axioms.elapsed if axioms else None)
                for fault in model['faults']:
                    if fault['violates'] == prop['name']:
                        tasks[fault['name']] = partial(self.lean_fault, model, prop, fault, tree, backend,
                                                       verdict.status == 'PASS')
        return exe if baseline.status == 'PASS' else None

    def lean_fault(self, model, prop, fault, warm, backend, passed):
        def row(verdict, stage='axioms', *, elapsed=None):
            return Result(model['id'], prop['name'], stage, verdict, backend, fault=fault['name'], elapsed=elapsed)

        def check(scratch):
            directory = scratch / model['dir']
            output, baseline, _, env = self.lean_build(model, directory)
            if baseline.status != 'PASS':
                verdict = theorem_build_verdict(output, baseline, model['lean']['proofs'], directory, prop['theorem'])
                return row(fault_verdict(verdict), 'build', elapsed=output.elapsed)
            axioms = self.lean_axioms(model, scratch, env)
            verdict = axioms_verdict(axioms, prop['theorem'])
            return row(fault_verdict(verdict), elapsed=elapsed_seconds(output, axioms))

        result = (self.check_fault(model, fault, check, error=row, lean=True, axioms=True, warm=warm)
                  if passed else row(Verdict('NORESULT', 'unpatched property did not pass')))
        return [result]

    def go_tests(self, model, props, exe, warm, tasks, *, fuzztime=None):
        stage = 'fuzz' if fuzztime is not None else 'go-tests'
        seeds, cases = self.go_inputs(model)
        for test in model.get('go_tests', []):
            targeted = [p for p in props if p.get('go_test') == test['name']]
            if not targeted or (stage == 'fuzz' and not fuzz_applies(test, fuzztime)):
                continue
            pattern = go_run_pattern(test, fuzztime)
            bounds = f'run={pattern}' + (f' cases={cases}' if cases is not None else '')
            if fuzztime is not None:
                bounds += f' fuzztime={fuzztime}'
            pinned = re.search(r'^go\s+(\S+)', (self.root / test['module'] / 'go.mod').read_text(), re.M)
            backend = 'Go ' + (pinned[1] if pinned else '(no version in go.mod)')
            try:
                verdict, elapsed = self.go_test(model, test, exe, fuzztime=fuzztime)
            except (OSError, RuntimeError, subprocess.TimeoutExpired) as err:
                verdict = Verdict('NORESULT', one_line(err))
                elapsed = None
            self.time_check(model, stage, elapsed, bounds)
            for prop in targeted:
                self.record(model, prop, stage, verdict, backend, bounds, seeds or 'none', elapsed=elapsed)
                if fuzztime is not None:
                    continue
                for fault in model['faults']:
                    if fault['violates'] == prop['name']:
                        tasks[fault['name']] = partial(self.go_fault, model, prop, fault, test, exe, warm,
                                                       backend, bounds, seeds or 'none', verdict.status == 'PASS')

    def go_test(self, model, test, exe, *, fuzztime=None):
        if model['kind'] == 'lean' and exe is None:
            return Verdict('NORESULT', 'Lean build did not pass'), None
        with self.tree(model, test=test) as tree:
            verdict, events, elapsed = self.check_go(model, test, exe, tree, fuzztime=fuzztime)
        self.go_events.extend(events)
        return verdict, elapsed

    def go_fault(self, model, prop, fault, test, exe, warm, backend, bounds, seeds, passed):
        def row(verdict, *, elapsed=None):
            return Result(model['id'], prop['name'], 'go-tests', verdict, backend, bounds, seeds, fault['name'], elapsed)

        if not passed:
            return [row(Verdict('NORESULT', 'unpatched property did not pass'))]
        try:
            patched = patch_paths(self.root / fault['patch'])
        except (OSError, ValueError) as err:
            return [row(Verdict('NORESULT', one_line(err)))]
        rebuild = exe is not None and any(Path(p).is_relative_to(model['dir']) for p in patched)

        def check(tree):
            elapsed = None
            fault_exe = exe
            if rebuild:
                output, build, fault_exe, _ = self.lean_build(model, tree / model['dir'])
                elapsed = output.elapsed
                if build.status != 'PASS':
                    verdict = Verdict('NORESULT', 'faulted Lean build did not pass', build.trace)
                    return row(verdict, elapsed=elapsed)
            verdict, _, go_elapsed = self.check_go(model, test, fault_exe, tree)
            times = [seconds for seconds in (elapsed, go_elapsed) if seconds is not None]
            return row(fault_verdict(verdict), elapsed=sum(times) if times else None)

        return [self.check_fault(model, fault, check, error=row, test=test, patched=patched,
                                 warm=warm if rebuild else None)]

    def check_go(self, model, test, exe, tree, *, fuzztime=None):
        pattern = go_run_pattern(test, fuzztime)
        package, tags = go_package(test['package']), go_tags(test.get('tags'))
        mod = tree / test['module']
        env = self.go_env(dict(self.env, GOWORK='off'), model, tree)
        if exe:
            env[model['lean']['exe_env']] = str(exe)
        imported = capture(['go', 'list', *tags, '-f', '{{.ImportPath}}', package], mod, env)
        outputs = [imported]
        import_path = imported.text.strip()
        if imported.incomplete() or imported.code != 0 or not import_path or '\n' in import_path:
            return noresult(imported, 'go list did not report the package import path'), [], imported.elapsed
        expected = expected_names(pattern)
        if not expected:
            listing = capture(['go', 'test', *tags, '-list', pattern, package], mod, env)
            outputs.append(listing)
            if listing.incomplete() or listing.code != 0:
                return noresult(listing, 'Go could not list selected tests'), [], elapsed_seconds(*outputs)
            expected = {line for line in listing.text.splitlines() if matches(IDENT, line)}
        argv = ['go', 'test', *tags, '-json', '-count=1', '-run', pattern]
        timeout = CHECK_TIMEOUT
        if fuzztime is not None:
            cached = capture(['go', 'env', 'GOCACHE'], mod, env)
            outputs.append(cached)
            if problem := fuzz_corpus(cached, import_path, test['fuzz']):
                return problem, [], elapsed_seconds(*outputs)
            argv += ['-fuzz', pattern, '-fuzztime', fuzztime, '-timeout=0']
            timeout += duration_nanoseconds(fuzztime) / NS_PER_SECOND
            corpus = mod / test['package'] / 'testdata/fuzz' / test['fuzz']
            original = fuzz_inputs(corpus)
        output = capture([*argv, package], mod, env, timeout=timeout, split_stderr=True)
        verdict, events = go_verdict(output, expected, import_path, fuzz=fuzztime is not None)
        if fuzztime is not None and verdict.status != 'PASS':
            save_fuzz_inputs(verdict, fuzz_inputs(corpus) - original, self.args.report)
        return verdict, events, elapsed_seconds(*outputs, output)

    def go_inputs(self, model):
        depth = model['depths'][self.depth]
        seeds = ','.join(str(seed_value(seed)) for seed in depth.get('seeds', ()))
        return seeds, depth.get('cases')

    def go_env(self, env, model, tree):
        seeds, cases = self.go_inputs(model)
        env['LEGION_MODEL_INPUTS'] = '\n'.join(str(tree / path) for path in self.inputs(model, 'go-test-data'))
        env.pop('LEGION_MODEL_SEEDS', None)
        env.pop('LEGION_MODEL_CASES', None)
        if seeds:
            env['LEGION_MODEL_SEEDS'] = seeds
        if cases is not None:
            env['LEGION_MODEL_CASES'] = str(cases)
        return env

    def model(self, model, props, stages, tools_error=None):
        start = len(self.results)
        go_tests = {p['go_test'] for p in props if 'go_test' in p}
        go = 'go-tests' in stages and bool(go_tests)
        fuzztime = None
        if model['kind'] == 'lean' and 'fuzz' in stages and go_tests:
            fuzztime = run_depth(model, self.args).get('fuzz')
        fuzz = any(fuzz_applies(test, fuzztime) and test['name'] in go_tests for test in model.get('go_tests', ()))
        axioms = 'axioms' in stages and any('theorem' in p for p in props)
        check, backend = 'setup', PIPELINE_BACKEND
        try:
            if tools_error is not None:
                check, backend = 'tools', 'ci-tools manifest'
                raise tools_error
            tasks = {}
            tlc_workers = 1
            if model['kind'] == 'quint' and (set(SEARCH_STAGES) | {'typecheck', 'test'}).intersection(stages):
                depth = run_depth(model, self.args)
                if {'typecheck', 'test'}.intersection(stages):
                    self.quint_static(model, stages, depth)
                if set(SEARCH_STAGES).intersection(stages) and any('go_test' not in p for p in props):
                    with self.tree(model) as tree:
                        tlc_workers = self.quint(model, props, stages, depth, tree, tasks=tasks)
            lean = model['kind'] == 'lean' and ('build' in stages or axioms or go or fuzz)
            with self.tree(model, lean=True, axioms=axioms) if lean else nullcontext(None) as tree:
                exe = self.lean(model, props, stages, tree, tasks) if lean else None
                if go:
                    self.go_tests(model, props, exe, tree, tasks)
                if fuzz:
                    self.go_tests(model, props, exe, tree, tasks, fuzztime=fuzztime)
                self.run_faults(model, tasks, tlc_workers=tlc_workers)
        except (OSError, RuntimeError, ValueError, subprocess.TimeoutExpired) as err:
            self.record(model, None, check, Verdict('NORESULT', one_line(err)), backend)
        if len(self.results) == start:
            self.record(model, None, 'selection', Verdict('NORESULT', 'no selected check ran at this depth'),
                        PIPELINE_BACKEND)
        record_missing(self.results, model, props, stages, start, fuzztime=fuzztime)


def tools_dir():
    override = os.environ.get('MODELS_TOOLS_DIR')
    directory = Path(override) if override else Path(tempfile.gettempdir()) / 'legion-models-tools'
    try:
        directory.mkdir(mode=0o700, parents=True)
    except FileExistsError:
        pass
    info = directory.lstat()
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o022:
        raise RuntimeError(f'tools directory {str(directory)!r} must be a directory you own and not writable by group or others')
    return directory.resolve()


def install_tools(root, java=False):
    command = ['bash', str(root / INSTALLER), *(['--java'] if java else []), str(tools_dir())]
    output = subprocess.run(command, cwd=root,
                            stdout=subprocess.PIPE, text=True, timeout=1800)
    if output.returncode:
        raise RuntimeError(f'model tools installer exited {output.returncode}')
    keys = {'QUINT', 'QUINT_VERSION', 'QUINT_HOME', 'QUINT_EVALUATOR_VERSION'}
    if java:
        keys.update({'JAVA_HOME', 'APALACHE_VERSION'})
    values = {}
    for line in output.stdout.splitlines():
        key, separator, value = line.partition('=')
        if not separator or not value or key not in keys or key in values:
            raise RuntimeError(f'unexpected model tools installer output: {line!r}')
        values[key] = value
    if keys - values.keys():
        raise RuntimeError('model tools installer omitted ' + ', '.join(sorted(keys - values.keys())))
    return values


def list_models(data):
    for model in data['models']:
        print(f'{model["id"]} ({model["kind"]}): {model["dir"]}')
        for key, value in model.items():
            if key == 'depths' and model['kind'] == 'quint':
                value = dict(value)
                for name, depth in value.items():
                    if 'exhaustive' in depth:
                        bounds = depth['exhaustive']
                        effective = dict(bounds, timeout=tlc_timeout(bounds), timeouts=tlc_timeouts(bounds))
                        value[name] = dict(depth, exhaustive=effective)
            print(f'  {key}: {json.dumps(value)}')
        if 'go_tests' not in model:
            print('  go_tests: []')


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
    run.add_argument('--jobs', type=int, default=DEFAULT_JOBS, help='maximum concurrent planted faults')
    run.add_argument('--stage', action='append', choices=sorted(set().union(*STAGES.values())))
    run.add_argument('--property', action='append')
    run.add_argument('--changed-since', metavar='REV')
    run.add_argument('--report', type=Path)
    run.add_argument('--summary', type=Path)
    return parser.parse_args(argv)


def run_selection(root, catalog, args):
    if bool(args.models) == args.all:
        raise UsageError('run: name one or more models or use --all')
    for name in args.models:
        if name not in catalog:
            raise UsageError(f'run: unknown model {name}')
    selected = [m for m in catalog.values() if args.all or m['id'] in args.models]
    if not positive(args.jobs):
        raise UsageError('run: --jobs must be a positive integer')
    if args.depth == 'sim':
        if not seed_ok(args.seed) or not positive(args.samples) or (args.steps is not None and not positive(args.steps)):
            raise UsageError('run: sim needs --seed, positive --samples and optional positive --steps')
        if set(args.stage or ()) - {'simulate'} or (not args.all and any(m['kind'] != 'quint' for m in selected)):
            raise UsageError('run: sim runs only the simulate stage of Quint models')
        selected = [m for m in selected if m['kind'] == 'quint']
    elif any(value is not None for value in (args.seed, args.samples, args.steps)):
        raise UsageError('run: --seed, --samples and --steps need --depth sim')
    for option, values, allowed in (
        ('stage', args.stage, {stage for m in selected for stage in STAGES[m['kind']]}),
        ('property', args.property, {p['name'] for m in selected for p in m['properties']}),
    ):
        if unknown := set(values or ()) - allowed:
            raise UsageError(f'run: no selected model has {option} ' + ', '.join(sorted(unknown)))
    if args.stage:
        selected = [m for m in selected if set(STAGES[m['kind']]).intersection(args.stage)]
    selected = [m for m in selected if selected_properties(m, args.property)]
    if args.changed_since is not None:
        selected = select_changed(selected, changed_paths(root, args.changed_since), root)
    return selected


def run_models(root, args, selected):
    selection = {model['id']: selected_properties(model, args.property) for model in selected}
    results, go_events, timings = [], [], {}
    if selected:
        java = (os.environ.get('MODELS_JAVA') == '1' and args.depth != 'sim'
                and (not args.stage or 'exhaustive' in args.stage)
                and any(m['kind'] == 'quint' and 'exhaustive' in m['depths'][args.depth]
                        and any('go_test' not in p for p in selection[m['id']]) for m in selected))
        with tempfile.TemporaryDirectory(prefix='legion-models-') as scratch:
            tools, tools_error = {}, None
            if any(model['kind'] == 'quint' for model in selected):
                try:
                    tools = install_tools(root, java)
                except (RuntimeError, OSError, subprocess.TimeoutExpired) as err:
                    tools_error = err
            runner = Runner(root, Path(scratch), tools, args, java=java and tools_error is None)
            for model in selected:
                kind = model['kind']
                stages = args.stage or (('simulate',) if args.depth == 'sim' else STAGES[kind])
                runner.model(model, selection[model['id']], stages, tools_error if kind == 'quint' else None)
            results, go_events, timings = runner.results, runner.go_events, runner.timings
    if args.report:
        write_report(args.report, results, selection, go_events, timings)
    write_summary(args.summary, results, selection, timings)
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
        if args.command == 'validate':
            print(f'manifest: valid ({len(data["models"])} models)')
        elif args.command == 'run':
            catalog = {model['id']: model for model in data['models']}
            return run_models(root, args, run_selection(root, catalog, args))
        elif args.json:
            print(json.dumps(data, indent=2))
        else:
            list_models(data)
    except UsageError as err:
        print(err, file=sys.stderr)
        return 2
    except (OSError, RuntimeError, subprocess.TimeoutExpired) as err:
        print(f'models: {err}', file=sys.stderr)
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
