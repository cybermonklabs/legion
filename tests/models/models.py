#!/usr/bin/env python3
"""Validate or list the repository's formal models, or install pinned Quint tools."""

import argparse
from decimal import Decimal, localcontext
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import stat
import sys
import tempfile

ROOT = Path(__file__).resolve().parents[2]
MANIFEST = 'tests/models/manifest.json'
INSTALLER = '.github/actions/install-model-tools/install.sh'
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


class UsageError(ValueError):
    pass


def matches(pattern, value):
    return isinstance(value, str) and re.fullmatch(pattern, value) is not None


def positive(value):
    return type(value) is int and value > 0


def seed_ok(value):
    # Quint's CLI reads a natural number as a BigInt.
    return matches(r'[0-9]+|0[xX][0-9a-fA-F]+|0[bB][01]+|0[oO][0-7]+', value)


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
            if 'go_test' not in prop and (prop.get('temporal') or prop['kind'] == 'witness')}


def tlc_run_count(model, depth, stages):
    """Count TLC runs by kind when every hold passes and simulation finds every trace."""
    counts = dict.fromkeys(TLC_KINDS, 0)
    if 'exhaustive' not in stages or 'exhaustive' not in depth:
        return counts
    config = model['quint']
    backed = ('simulate' in stages and 'simulate' in depth
              and quint_entry(config, depth['simulate']) == quint_entry(config, depth['exhaustive']))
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
                         'patch does not apply: ' + ' '.join(check.stderr.split()))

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
                    self.fields(bounds, key, 'seed samples steps', 'main module')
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


def install_tools(root):
    output = subprocess.run(['bash', str(root / INSTALLER), str(tools_dir())], cwd=root,
                            stdout=subprocess.PIPE, text=True, timeout=1800)
    if output.returncode:
        raise RuntimeError(f'model tools installer exited {output.returncode}')
    keys = {'QUINT', 'QUINT_VERSION', 'QUINT_HOME', 'QUINT_EVALUATOR_VERSION'}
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


def main(argv=None, root=ROOT):
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='command', required=True)
    commands.add_parser('validate')
    commands.add_parser('list').add_argument('--json', action='store_true')
    commands.add_parser('tools')
    args = parser.parse_args(argv)
    try:
        if args.command == 'tools':
            for key, value in install_tools(root).items():
                print(f'{key}={value}')
            return 0
        data = load_manifest(root)
        if args.command == 'validate':
            print(f'manifest: valid ({len(data["models"])} models)')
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
