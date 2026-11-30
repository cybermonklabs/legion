#!/usr/bin/env python3
"""Offline contract tests for models.py."""

from contextlib import redirect_stderr, redirect_stdout
from copy import deepcopy
from fnmatch import fnmatchcase
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import models


class ManifestTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.fixture = 'tests/models/fixture'
        directory = self.root / self.fixture
        (directory / 'faults').mkdir(parents=True)
        (directory / 'fixture.qnt').write_text('module fixture {\n'
                                               '  invariant mutex = true\n'
                                               '  val bothEntered = false\n'
                                               '}\n')
        (directory / 'faults/guard.patch').write_text(
            f'--- a/{self.fixture}/fixture.qnt\n'
            f'+++ b/{self.fixture}/fixture.qnt\n'
            '@@ -1,3 +1,3 @@\n'
            ' module fixture {\n'
            '-  invariant mutex = true\n'
            '+  invariant mutex = false\n'
            '   val bothEntered = false\n')
        self.manifest = self.root / models.MANIFEST
        self.model = {
            'id': 'fixture', 'kind': 'quint', 'dir': self.fixture, 'code': [],
            'protocol': 'This fixture models a lock.', 'owner': 'DEMO-1',
            'quint': {'main': 'fixture.qnt', 'module': 'fixture', 'tests': []},
            'properties': [{'name': 'mutex', 'kind': 'hold'}, {'name': 'bothEntered', 'kind': 'witness'}],
            'faults': [{'name': 'no-guard', 'patch': self.fixture + '/faults/guard.patch', 'violates': 'mutex'}],
            'depths': {depth: {'limit': '1m', 'simulate': {'seed': '0', 'samples': 1, 'steps': 1},
                               'exhaustive': {'workers': 1, 'heap': '1G'}} for depth in ('ci', 'deep')},
            'inputs': [],
        }
        self.data = {'schema': 1, 'models': [self.model]}

    def command(self, *args):
        self.manifest.write_text(json.dumps(self.data))
        with redirect_stderr(io.StringIO()) as stderr, redirect_stdout(io.StringIO()) as stdout:
            status = models.main(args, root=self.root)
        return status, stdout.getvalue(), stderr.getvalue()

    def assert_refused(self, field, reason, model='models[0] (fixture)'):
        status, stdout, stderr = self.command('validate')
        self.assertEqual(status, 2, stderr)
        self.assertEqual(stdout, '')
        lines = stderr.splitlines()
        self.assertEqual(len(lines), 1, lines)
        self.assertTrue(lines[0].startswith(f'manifest: {model}.{field}: '), lines)
        self.assertIn(reason, lines[0])

    def test_fixture_needs_no_go_tests(self):
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (1 models)\n', ''))

    def test_non_object_manifest_reports_no_field(self):
        self.data = []
        self.assertEqual(self.command('validate'), (2, '', 'manifest: expected an object\n'))

    def test_protocol_is_required_and_nonempty(self):
        del self.model['protocol']
        self.assert_refused('protocol', 'required')
        for value in ('', ' ', '\n', 1):
            with self.subTest(value=value):
                self.model['protocol'] = value
                self.assert_refused('protocol', 'expected a non-empty string')

    def test_owner_is_required_and_is_an_issue_key(self):
        del self.model['owner']
        self.assert_refused('owner', 'required')
        for value in ('fixture', 'demo-1', 'DEMO-0', None):
            with self.subTest(value=value):
                self.model['owner'] = value
                self.assert_refused('owner', 'expected a Dispatch issue key')

    def test_ci_limit_is_required_for_both_model_kinds(self):
        lean = self.add_lean_model()
        del lean['depths']['ci']['limit']
        self.assert_refused('depths.ci.limit', 'required', model='models[1] (lean)')
        del self.model['depths']['ci']['limit']
        self.assert_refused('depths.ci.limit', 'required')

    def test_ci_limit_cannot_exceed_five_minutes(self):
        self.model['depths']['ci']['limit'] = '300s'
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (1 models)\n', ''))
        self.model['depths']['ci']['limit'] = '5m1ns'
        self.assert_refused('depths.ci.limit', 'must be at most 5 minutes')

    def test_limit_must_be_a_positive_duration(self):
        for name in ('ci', 'deep'):
            for value in ('tomorrow', '0s', '-1m', 60, None):
                with self.subTest(depth=name, value=value):
                    self.model['depths'][name]['limit'] = value
                    self.assert_refused(f'depths.{name}.limit', 'expected a positive Go duration')
            self.model['depths'][name]['limit'] = '1m'

    def test_seeds_must_be_a_nonempty_array_of_nonnegative_integer_strings(self):
        depth = self.model['depths']['deep']
        depth['seeds'] = '0'
        self.assert_refused('depths.deep.seeds', 'expected an array')
        depth['seeds'] = []
        self.assert_refused('depths.deep.seeds', 'expected a non-empty array')
        for value in ('-1', '1.5', 0, True, ''):
            with self.subTest(value=value):
                depth['seeds'] = ['0', value]
                self.assert_refused('depths.deep.seeds[1]', 'expected a nonnegative integer string')

    def test_cases_must_be_a_positive_integer(self):
        for value in (0, -1, True, '1', 1.5):
            with self.subTest(value=value):
                self.model['depths']['ci']['cases'] = value
                self.assert_refused('depths.ci.cases', 'expected a positive integer')

    def test_missing_git_is_a_prerequisite_error(self):
        with patch.dict(os.environ, PATH=str(self.root)):
            self.assertEqual(self.command('validate'), (1, '', 'models: missing prerequisite: git is not on PATH\n'))

    def test_invalid_exhaustive_timeout_names_field(self):
        bounds = self.model['depths']['deep']['exhaustive']
        for value in ('tomorrow', '0s', '-1m', 1800, None):
            with self.subTest(value=value):
                bounds['timeout'] = value
                self.assert_refused('depths.deep.exhaustive.timeout', 'expected a positive Go duration')

    def test_unknown_timeout_kind_names_field(self):
        self.model['depths']['deep']['exhaustive']['timeouts'] = {'retry': '5m'}
        self.assert_refused('depths.deep.exhaustive.timeouts.retry', 'unknown field')

    def test_invalid_timeout_override_names_field(self):
        for value in ('1d', '0.5ns', '0s', '-1m', '9223372036854775808ns', [], 60):
            with self.subTest(value=value):
                self.model['depths']['deep']['exhaustive']['timeouts'] = {'fault': value}
                self.assert_refused('depths.deep.exhaustive.timeouts.fault', 'expected a positive Go duration')

    def test_deep_budget_is_per_model(self):
        bounds = self.model['depths']['deep']['exhaustive']
        bounds['timeouts'] = {'hold': '200m'}  # One combined hold run, with simulation backing.
        second = deepcopy(self.model)
        second['id'] = 'second'
        self.data['models'].append(second)
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (2 models)\n', ''))
        second['depths']['deep']['exhaustive']['timeouts']['hold'] = '350m1ns'
        self.assert_refused('depths.deep', '21000.000000001s, exceeding the 350-minute job limit (21000s)',
                            model='models[1] (second)')

    def add_lean_model(self):
        (self.root / self.fixture / 'Proofs.lean').write_text('theorem verified : True := by trivial\n')
        lean = {
            'id': 'lean', 'kind': 'lean', 'dir': self.fixture, 'code': [],
            'protocol': 'This model proves a trivial theorem.', 'owner': 'DEMO-1',
            'lean': {'exe': 'proof', 'proofs': 'Proofs.lean', 'axioms_script': self.fixture + '/fixture.qnt',
                     'exe_env': 'PROOF'},
            'properties': [{'name': 'verified', 'kind': 'hold', 'theorem': 'Proofs.verified'}],
            'faults': [], 'inputs': [], 'depths': {'ci': {'limit': '1m'}, 'deep': {}},
        }
        self.data['models'].append(lean)
        return lean

    def test_lean_proofs_with_invalid_utf8_name_field(self):
        lean = self.add_lean_model()
        (self.root / lean['dir'] / lean['lean']['proofs']).write_bytes(b'\xff')
        self.assert_refused('lean.proofs', 'invalid start byte', model='models[1] (lean)')

    def test_lean_theorem_requires_hold(self):
        lean = self.add_lean_model()
        for kind in ('violate', 'witness'):
            with self.subTest(kind=kind):
                lean['properties'][0]['kind'] = kind
                self.assert_refused('properties[0].kind', 'a Lean theorem must be a hold property',
                                    model='models[1] (lean)')

    def test_lean_without_fuzz_targets_refuses_fuzz(self):
        lean = self.add_lean_model()
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (2 models)\n', ''))
        self.add_go_test(lean, 'compare')
        lean['properties'].append({'name': 'goAgrees', 'kind': 'hold', 'go_test': 'compare'})
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (2 models)\n', ''))
        for name, depth in lean['depths'].items():
            with self.subTest(depth=name):
                depth['fuzz'] = '1s'
                self.assert_refused(f'depths.{name}.fuzz', 'unknown field', model='models[1] (lean)')
                del depth['fuzz']

    def test_lean_with_fuzz_target_requires_fuzz_at_each_depth(self):
        lean = self.add_lean_model()
        self.add_go_test(lean, 'compare')['fuzz'] = 'FuzzCompare'
        lean['properties'].append({'name': 'goAgrees', 'kind': 'hold', 'go_test': 'compare'})
        for depth in lean['depths'].values():
            depth['fuzz'] = '1s'
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (2 models)\n', ''))
        for name, depth in lean['depths'].items():
            with self.subTest(depth=name):
                duration = depth.pop('fuzz')
                self.assert_refused(f'depths.{name}.fuzz', 'required', model='models[1] (lean)')
                depth['fuzz'] = duration

    def test_lean_deep_budget_counts_fuzz_per_target(self):
        lean = self.add_lean_model()
        self.add_go_test(lean, 'one')['fuzz'] = 'FuzzOne'
        lean['properties'].append({'name': 'compareOne', 'kind': 'hold', 'go_test': 'one'})
        lean['depths']['ci']['fuzz'] = '1s'
        lean['depths']['deep']['fuzz'] = '200m'
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (2 models)\n', ''))
        self.add_go_test(lean, 'two')['fuzz'] = 'FuzzTwo'
        lean['properties'].append({'name': 'compareTwo', 'kind': 'hold', 'go_test': 'two'})
        self.assert_refused('depths.deep', '24000s, exceeding the 350-minute job limit (21000s)',
                            model='models[1] (lean)')

    def test_depth_without_search_names_depth(self):
        for name in ('ci', 'deep'):
            with self.subTest(depth=name):
                original = self.model['depths'][name]
                self.model['depths'][name] = {key: original[key] for key in ('limit',) if key in original}
                self.assert_refused(f'depths.{name}', 'needs simulate or exhaustive')
                self.model['depths'][name] = original

    def declare_temporal_property(self):
        main = self.root / self.fixture / 'fixture.qnt'
        source, closing, end = main.read_text().rpartition('}')
        main.write_text(source + '  temporal live = always(mutex)\n' + closing + end)
        self.model['properties'].append({'name': 'live', 'kind': 'hold', 'temporal': True})
        return main

    def test_temporal_property_and_fault_require_exhaustive(self):
        self.declare_temporal_property()
        self.model['faults'][0]['violates'] = 'live'
        for name in ('ci', 'deep'):
            with self.subTest(depth=name):
                depth = self.model['depths'][name]
                bounds = depth.pop('exhaustive')
                self.assert_refused(f'depths.{name}.exhaustive', 'properties[2].temporal, faults[0].violates')
                depth['exhaustive'] = bounds
        self.model['faults'] = []
        self.model['depths']['ci'].pop('exhaustive')
        self.assert_refused('depths.ci.exhaustive', 'properties[2].temporal')

    def test_fault_on_witness_requires_exhaustive(self):
        self.model['faults'][0]['violates'] = 'bothEntered'
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (1 models)\n', ''))
        self.model['depths']['ci'].pop('exhaustive')
        self.assert_refused('depths.ci.exhaustive', 'faults[0].violates')
        self.model['faults'] = []
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (1 models)\n', ''))

    def test_fault_on_go_checked_property_is_not_counted_for_tlc(self):
        self.add_go_test()
        prop = {'name': 'goAgrees', 'kind': 'hold', 'go_test': 'replay'}
        self.model['properties'].append(prop)
        self.model['faults'][0]['violates'] = prop['name']
        for name, depth in self.model['depths'].items():
            with self.subTest(depth=name):
                exhaustive = depth.pop('exhaustive')
                # With no simulation backing the TLC run, only Go checks this fault.
                self.assertEqual(models.tlc_run_count(self.model, {'exhaustive': exhaustive},
                                                      models.SEARCH_STAGES)['fault'], 0)
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (1 models)\n', ''))

    def test_temporal_flag_must_match_declaration(self):
        self.model['properties'][0]['temporal'] = True
        self.assert_refused('properties[0].temporal', 'must not be true for a non-temporal declaration')
        del self.model['properties'][0]['temporal']
        self.declare_temporal_property()
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (1 models)\n', ''))
        temporal = self.model['properties'][-1]
        del temporal['temporal']
        self.assert_refused('properties[2].temporal', 'must be true for a temporal declaration')
        temporal['temporal'] = False
        self.assert_refused('properties[2].temporal', 'must be true for a temporal declaration')

    def test_stage_override_must_match_temporal_flag(self):
        main = self.declare_temporal_property()
        override = main.with_name('override.qnt')
        override.write_text(main.read_text().replace('temporal live = always(mutex)', 'invariant live = mutex'))
        self.model['depths']['ci']['exhaustive']['main'] = override.name
        self.assert_refused('depths.ci.exhaustive.module', 'live does not match its temporal flag')

    def test_text_listing_shows_per_kind_bounds(self):
        self.model['depths']['deep']['exhaustive'].update(timeout='1h', timeouts={'hold': '2h', 'fault': '30s'})
        status, stdout, stderr = self.command('list')
        self.assertEqual((status, stderr), (0, ''))
        depths, = [json.loads(line.removeprefix('  depths: '))
                   for line in stdout.splitlines() if line.startswith('  depths: ')]
        self.assertEqual(depths['ci']['exhaustive']['timeouts'],
                         {'hold': '1800s', 'violate': '1800s', 'temporal': '1800s', 'witness': '1800s', 'fault': '1800s'})
        self.assertEqual(depths['deep']['exhaustive']['timeouts'],
                         {'hold': '2h', 'violate': '1h', 'temporal': '1h', 'witness': '1h', 'fault': '30s'})

    def test_text_listing_shows_model_metadata_and_depth_fields(self):
        self.model['depths']['ci'].update(seeds=['0', '26449'], cases=4000)
        self.model['depths']['deep']['limit'] = '6m'
        status, stdout, stderr = self.command('list')
        self.assertEqual((status, stderr), (0, ''))
        settings = dict(line.strip().split(': ', 1) for line in stdout.splitlines() if line.startswith('  '))
        for key in ('protocol', 'owner'):
            self.assertEqual(json.loads(settings[key]), self.model[key])
        depths = json.loads(settings['depths'])
        self.assertEqual(depths['ci']['limit'], self.model['depths']['ci']['limit'])
        self.assertEqual(depths['ci']['seeds'], ['0', '26449'])
        self.assertEqual(depths['ci']['cases'], 4000)
        self.assertEqual(depths['deep']['limit'], '6m')

    def test_json_listing_preserves_manifest(self):
        status, stdout, stderr = self.command('list', '--json')
        self.assertEqual((status, stderr), (0, ''))
        self.assertEqual(json.loads(stdout), self.data)

    def add_go_test(self, model=None, name='replay'):
        (self.root / self.fixture / 'go.mod').write_text('module example.com/fixture\n')
        test = {'name': name, 'module': self.fixture, 'package': '.', 'run': '^TestReplay$'}
        (self.model if model is None else model).setdefault('go_tests', []).append(test)
        return test

    def test_go_test_without_property_names_go_tests(self):
        self.add_go_test()
        self.assert_refused('go_tests', 'each Go test must be named by a property')

    def test_go_test_requires_hold(self):
        self.add_go_test()
        for kind in ('violate', 'witness'):
            with self.subTest(kind=kind):
                self.model['properties'].append({'name': 'compare', 'kind': kind, 'go_test': 'replay'})
                self.assert_refused('properties[2].go_test', 'only hold properties can name a Go test')
                self.model['properties'].pop()

    def test_quint_go_test_cannot_fuzz(self):
        self.add_go_test()['fuzz'] = 'FuzzReplay'
        self.model['properties'].append({'name': 'compare', 'kind': 'hold', 'go_test': 'replay'})
        self.assert_refused('go_tests[0].fuzz', 'only Lean models can fuzz Go tests')

    def test_build_tag_names_invalid_element(self):
        test = self.add_go_test()
        self.model['properties'].append({'name': 'compare', 'kind': 'hold', 'go_test': 'replay'})
        test['tags'] = ['go1.27', 'integration_2', 'Local']
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (1 models)\n', ''))
        for value in ('bad-tag', 'a,b', 'a b', '', 1):
            with self.subTest(tag=value):
                test['tags'][1] = value
                self.assert_refused('go_tests[0].tags[1]', 'expected a Go build tag')

    def test_missing_directory_names_dir(self):
        self.model['dir'] = 'tests/models/missing'
        self.assert_refused('dir', 'does not exist')

    def test_nonapplying_patch_names_patch(self):
        bad = self.root / self.fixture / 'faults/bad.patch'
        bad.write_text('--- a/tests/models/fixture/fixture.qnt\n'
                       '+++ b/tests/models/fixture/fixture.qnt\n'
                       '@@ -1,1 +1,1 @@\n'
                       '-a line the fixture model does not hold\n'
                       '+a line in its place\n')
        self.model['faults'][0]['patch'] = bad.relative_to(self.root).as_posix()
        self.assert_refused('faults[0].patch', 'patch does not apply')

    def test_fault_without_property_names_violates(self):
        self.model['faults'][0]['violates'] = 'missing'
        self.assert_refused('faults[0].violates', 'must name a hold or witness property')

    def test_package_model_with_other_product_names_code(self):
        self.model['dir'] = 'packages/first/fixture'
        shutil.copytree(self.root / self.fixture, self.root / self.model['dir'])
        other = self.root / 'packages/second'
        other.mkdir(parents=True)
        self.model['code'] = ['packages/second']
        self.assert_refused('code[0]', 'code must be under packages/first/')

    def test_validation_paths_cover_the_paths_validate_checks(self):
        model = self.add_lean_model()
        model.update(dir='packages/example/model', code=['packages/example/code'])
        model['lean']['axioms_script'] = 'packages/example/check-axioms.sh'
        model['inputs'] = [{'path': 'packages/example/input', 'depth': 'ci', 'use': 'go-test-data'}]
        test = self.add_go_test(model)
        test.update(module='packages/example', package='./go-check')
        model['properties'].append({'name': 'goAgrees', 'kind': 'hold', 'go_test': 'replay'})
        shutil.copytree(self.root / self.fixture, self.root / model['dir'])
        (self.root / 'packages/example/go-check').mkdir()
        for path in (*model['code'], model['lean']['axioms_script'], model['inputs'][0]['path'],
                     'packages/example/go.mod'):
            (self.root / path).touch()
        patch_name = 'packages/example/fault.patch'
        (self.root / 'packages/example/target').write_text('old\n')
        (self.root / patch_name).write_text('--- a/packages/example/target\n'
                                            '+++ b/packages/example/target\n'
                                            '@@ -1 +1 @@\n-old\n+new\n')
        model['faults'] = [{'name': 'fault', 'patch': patch_name, 'violates': 'verified'}]
        # Exercise the Quint override as well as the main and test files.
        shutil.copyfile(self.root / self.fixture / 'fixture.qnt', self.root / self.fixture / 'override.qnt')
        self.model['depths']['deep']['exhaustive']['main'] = 'override.qnt'

        checked = set()
        targets = set()
        validator_path = models.Validator.path
        run = subprocess.run

        def record_path(validator, value, field, *args, **kwargs):
            path = validator_path(validator, value, field, *args, **kwargs)
            # The module directory is checked for go.mod, not read as a tree.
            read = path / 'go.mod' if field.startswith('go_tests[') and field.endswith('.module') else path
            checked.add(read.relative_to(self.root))
            return path

        def record_apply(command, **kwargs):
            if command[:3] == ['git', 'apply', '--check']:
                listing = run([*command[:2], '--numstat', '-z', *command[3:]],
                              **kwargs, check=True)
                for row in listing.stdout.rstrip('\0').split('\0'):
                    _, _, target = row.split('\t', 2)
                    targets.add(Path(target))
            return run(command, **kwargs)

        with patch.object(models.Validator, 'path', record_path), patch.object(subprocess, 'run', record_apply):
            self.assertEqual(self.command('validate'), (0, 'manifest: valid (2 models)\n', ''))
        self.assertTrue(targets, 'validate did not run git apply --check on a fault')
        declared = {path for model in self.data['models'] for path, _ in models.validation_paths(model, self.root)}
        for path in sorted(checked | targets):
            with self.subTest(path=path):
                self.assertTrue(any(path == read or ((self.root / read).is_dir() and path.is_relative_to(read))
                                    for read in declared), f'validate checked undeclared path {path}')

    def test_derived_read_for_created_target_uses_nearest_existing_directory(self):
        parent = self.root / 'packages/example'
        parent.mkdir(parents=True)
        (parent / 'README.md').touch()
        target = 'packages/example/new/subdir/file'
        patch_file = self.root / self.model['faults'][0]['patch']
        patch_file.write_text(f'--- /dev/null\n+++ b/{target}\n@@ -0,0 +1 @@\n+new\n'
                              f'--- a/{target}\n+++ b/{target}\n@@ -1 +1 @@\n-new\n+updated\n')
        self.assertTrue(models.patch_paths(patch_file)[target])
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (1 models)\n', ''))
        reads = models.model_manifest_reads(self.root)
        self.assertIn(('packages/example/**', 'fixture', 'fault patch target'), reads)
        self.assertNotIn(target, {glob for glob, _, _ in reads})

    def test_derived_reads_are_empty_when_manifest_cannot_load(self):
        self.assert_no_derived_reads()
        self.manifest.write_text('{not JSON')
        self.assert_no_derived_reads()

    def test_derived_reads_are_empty_when_manifest_is_too_deep(self):
        self.manifest.write_text('[' * 100000)
        for patches_only in (False, True):
            with self.subTest(patches_only=patches_only):
                self.assert_no_derived_reads(patches_only=patches_only)

    def test_derived_reads_are_empty_when_an_entry_has_the_wrong_shape(self):
        for invalid in ({'id': None}, {'faults': None}, {'code': 'not-a-list'}, {'faults': {}}):
            with self.subTest(invalid=invalid):
                second = dict(self.model, id='second')
                for field, value in invalid.items():
                    if value is None:
                        del second[field]
                    else:
                        second[field] = value
                self.manifest.write_text(json.dumps(dict(self.data, models=[self.model, second])))
                self.assert_no_derived_reads()

    def assert_no_derived_reads(self, *, patches_only=False):
        with redirect_stderr(io.StringIO()) as stderr, redirect_stdout(io.StringIO()) as stdout:
            self.assertEqual(models.model_manifest_reads(self.root, patches_only=patches_only), [])
        self.assertEqual((stdout.getvalue(), stderr.getvalue()), ('', ''))

    def test_derived_reads_use_parent_for_nonexistent_paths(self):
        existing = self.fixture + '/fixture.qnt'
        missing = self.fixture + '/missing/subdir/mistyped.qnt'
        self.model['code'] = [existing, missing]
        self.manifest.write_text(json.dumps(self.data))
        reads = models.model_manifest_reads(self.root)
        self.assertIn((existing, 'fixture', 'modelled code path'), reads)
        self.assertIn((self.fixture + '/**', 'fixture', 'modelled code path'), reads)
        self.assertNotIn(missing, {glob for glob, _, _ in reads})

    def test_derived_reads_use_parent_for_nonexistent_fault_patch_in_both_modes(self):
        parent = self.root / 'packages/example'
        parent.mkdir(parents=True)
        (parent / 'README.md').touch()
        self.model['faults'][0]['patch'] = 'packages/example/faults/missing.patch'
        self.manifest.write_text(json.dumps(self.data))
        for patches_only in (False, True):
            with self.subTest(patches_only=patches_only):
                reads = models.model_manifest_reads(self.root, patches_only=patches_only)
                self.assertIn(('packages/example/**', 'fixture', 'fault patch'), reads)

    def test_derived_reads_match_code_path_after_rename(self):
        old = 'packages/example/original.go'
        source = self.root / old
        source.parent.mkdir(parents=True)
        source.touch()
        self.model['code'] = [old]
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (1 models)\n', ''))
        source.rename(source.with_name('renamed.go'))
        reads = models.model_manifest_reads(self.root)
        self.assertTrue(any(fnmatchcase(old, glob) for glob, _, role in reads if role == 'modelled code path'),
                        reads)
        self.assert_refused('code[0]', 'path does not exist')


class TlcRunCountTest(unittest.TestCase):
    def test_run_count_and_budget_depend_on_stages_and_entry(self):
        model = {
            'quint': {'main': 'model.qnt', 'module': 'example'},
            'properties': [
                {'kind': 'hold', 'name': 'first'},
                {'kind': 'hold', 'name': 'second'},
                {'kind': 'violate', 'name': 'broken'},
                {'kind': 'hold', 'name': 'always', 'temporal': True},
                {'kind': 'violate', 'name': 'never', 'temporal': True},
                {'kind': 'witness', 'name': 'reached'},
                {'kind': 'hold', 'name': 'goOnly', 'go_test': 'go'},
            ],
            'faults': [{'violates': name} for name in ('always', 'always', 'first', 'reached', 'goOnly')],
        }
        depth = {
            'exhaustive': {'timeout': '11s', 'timeouts': {'hold': '2s', 'temporal': '5s', 'witness': '7s', 'fault': '3s'}},
            'simulate': {'main': './model.qnt'},
        }
        backed = {'hold': 1, 'violate': 0, 'temporal': 2, 'witness': 0, 'fault': 3}
        unbacked = {'hold': 1, 'violate': 1, 'temporal': 2, 'witness': 1, 'fault': 4}

        def check(selected_depth, stages, counts, seconds):
            self.assertEqual(models.tlc_run_count(model, selected_depth, stages), counts)
            self.assertEqual(models.tlc_budget_nanoseconds(model, selected_depth, stages), seconds * 10**9)

        check(depth, models.SEARCH_STAGES, backed, 21)
        check(depth, ('exhaustive',), unbacked, 42)
        for override in ({'main': 'other.qnt'}, {'module': 'other'}):
            with self.subTest(override=override):
                different = dict(depth, simulate=override)
                check(different, models.SEARCH_STAGES, unbacked, 42)
        empty = {'hold': 0, 'violate': 0, 'temporal': 0, 'witness': 0, 'fault': 0}
        check(depth, ('simulate',), empty, 0)
        check({'simulate': {}}, models.SEARCH_STAGES, empty, 0)


class ToolsTest(unittest.TestCase):
    def test_empty_tools_dir_uses_default(self):
        with tempfile.TemporaryDirectory() as scratch, patch.dict(os.environ, MODELS_TOOLS_DIR=''), \
                patch.object(tempfile, 'gettempdir', return_value=scratch):
            directory = models.tools_dir()
            self.assertEqual(directory, Path(scratch).resolve() / 'legion-models-tools')
            self.assertEqual(directory.stat().st_mode & 0o777, 0o700)

    def test_tools_refuses_group_writable_directory(self):
        with tempfile.TemporaryDirectory() as scratch:
            directory = Path(scratch) / 'tools'
            directory.mkdir()
            directory.chmod(0o770)
            self.assertEqual(directory.stat().st_uid, os.geteuid())
            with patch.dict(os.environ, MODELS_TOOLS_DIR=str(directory)), \
                    redirect_stderr(io.StringIO()) as stderr, redirect_stdout(io.StringIO()) as stdout:
                self.assertEqual(models.main(['tools'], root=Path(scratch)), 1)
            self.assertEqual(stdout.getvalue(), '')
            self.assertEqual(stderr.getvalue(), f'models: tools directory {str(directory)!r} must be a directory '
                                                'you own and not writable by group or others\n')

    def test_tools_prints_installer_lines_unchanged(self):
        with tempfile.TemporaryDirectory() as scratch:
            root = Path(scratch)
            installer = root / models.INSTALLER
            installer.parent.mkdir(parents=True)
            installer.write_text(
                'set -eu\n'
                'test "$#" -eq 1\n'
                'printf "QUINT=%s/quint\\nQUINT_VERSION=1\\nQUINT_HOME=%s/home\\nQUINT_EVALUATOR_VERSION=2\\n" "$1" "$1"\n'
            )
            directory = root / 'tools with spaces'
            with patch.dict(os.environ, MODELS_TOOLS_DIR=str(directory)), redirect_stdout(io.StringIO()) as stdout:
                self.assertEqual(models.main(['tools'], root=root), 0)
            self.assertEqual(stdout.getvalue(), f'QUINT={directory}/quint\nQUINT_VERSION=1\n'
                                                f'QUINT_HOME={directory}/home\nQUINT_EVALUATOR_VERSION=2\n')


class QuintVerdictTest(unittest.TestCase):
    def test_typecheck_requires_structured_result(self):
        with tempfile.TemporaryDirectory() as scratch:
            path = Path(scratch) / 'typecheck.json'
            self.assertEqual(models.typecheck_verdict(models.Output(''), path).status, 'NORESULT')
            path.write_text(json.dumps({'stage': 'typechecking', 'modules': [{}], 'types': {}}))
            self.assertEqual(models.typecheck_verdict(models.Output(''), path).status, 'PASS')
            path.write_text(json.dumps({'errors': [{'message': 'wrong type'}]}))
            self.assertEqual(models.typecheck_verdict(models.Output('', 1), path).status, 'FAIL')

    def test_test_requires_completed_tests_and_refuses_fetch(self):
        for text, want in (('done\n', 'NORESULT'), ('  1 passing (3ms)\n', 'PASS'),
                           ('  1 failed\n', 'FAIL'), ('Fetching Rust evaluator\n  1 passing (3ms)\n', 'NORESULT')):
            with self.subTest(text=text):
                self.assertEqual(models.quint_test_verdict(models.Output(text)).status, want)


def go_events(action='pass'):
    package = {'Package': 'example.com/checks'}
    test = dict(package, Test='TestComparison')
    return [dict(package, Action='start'), dict(test, Action='run'),
            dict(test, Action='output', OutputType='frame',
                 Output=f'--- {action.upper()}: TestComparison (0.00s)\n'),
            dict(test, Action=action), dict(package, Action='fail' if action == 'fail' else 'pass')]


class NativeVerdictTest(unittest.TestCase):
    def test_lean_attributes_only_proof_file_errors(self):
        with tempfile.TemporaryDirectory() as scratch:
            directory = Path(scratch)
            proofs = 'Proofs.lean'
            (directory / proofs).write_text('theorem first : True := by\n  trivial\n'
                                            'theorem second : True := by\n  trivial\n')
            output = models.Output('error: Proofs.lean:4:2: unsolved goals\n', 1)
            self.assertEqual(models.lean_build_verdict(output, proofs, directory, 'M.first').status, 'NORESULT')
            self.assertEqual(models.lean_build_verdict(output, proofs, directory, 'M.second').status, 'FAIL')
            output.text += 'error: Model.lean:4:2: type mismatch\n'
            verdict = models.lean_build_verdict(output, proofs, directory, 'M.second')
            self.assertEqual(verdict.status, 'NORESULT')
            self.assertIn('outside Proofs.lean', verdict.detail)

    def test_axioms_are_checked_by_theorem(self):
        good = "'M.T1' depends on axioms: [propext, Classical.choice, Quot.sound]\n"
        bad = "'M.T2' depends on axioms: [sorryAx]\n"
        output = models.Output(good + bad, 1, stderr='axiom outside the three: sorryAx')
        for theorem, status in (('M.T1', 'PASS'), ('M.T2', 'FAIL'), ('M.missing', 'NORESULT')):
            with self.subTest(theorem=theorem):
                self.assertEqual(models.axioms_verdict(output, theorem).status, status)

    def test_axioms_script_failure_without_theorems(self):
        for code, stdout, stderr in ((1, '', ''), (1, '', 'axiom outside the three: sorryAx'),
                                     (0, 'error: unexpected axioms script error', '')):
            with self.subTest(code=code, stdout=stdout, stderr=stderr):
                verdict = models.axioms_verdict(models.Output(stdout, code, stderr=stderr), 'M.T1')
                self.assertEqual(verdict.status, 'NORESULT')
                self.assertIn(repr(stdout or stderr) if stdout or stderr else 'exit 1', verdict.detail)

    def test_go_requires_each_selected_test_to_complete(self):
        for action, want in (('pass', 'PASS'), ('fail', 'FAIL'), ('skip', 'NORESULT')):
            with self.subTest(action=action):
                events = go_events(action)
                text = '\n'.join(map(json.dumps, events))
                output = models.Output(text, int(action == 'fail'))
                package = events[0]['Package']
                result, raw = models.go_verdict(output, {'TestComparison'}, package)
                self.assertEqual(result.status, want)
                self.assertEqual(raw, text.splitlines())
                result, _ = models.go_verdict(output, {'TestComparison', 'TestMissing'}, package)
                self.assertEqual(result.status, 'NORESULT')
        events = go_events('fail')
        text = '\n'.join(map(json.dumps, [events[0], events[-1]]))
        result, _ = models.go_verdict(models.Output(text, 1), {'TestComparison'}, events[0]['Package'])
        self.assertEqual(result.status, 'NORESULT')

    def test_capture_measures_started_processes(self):
        with patch.object(models.time, 'monotonic', side_effect=[5.0, 6.25]):
            output = models.capture([sys.executable, '-c', 'print("checked")'], models.ROOT, os.environ)
        self.assertEqual(output.text, 'checked\n')
        self.assertEqual(output.elapsed, 1.25)
        output = models.capture([str(models.ROOT / 'not-a-checker')], models.ROOT, os.environ)
        self.assertTrue(output.incomplete())
        self.assertIsNone(output.elapsed)


class ReportTest(unittest.TestCase):
    props = [
        {'name': 'mutex', 'kind': 'hold'},
        {'name': 'bothEntered', 'kind': 'witness'},
        {'name': 'good', 'kind': 'hold', 'go_test': 'go'},
        {'name': 'bad', 'kind': 'hold', 'go_test': 'go'},
        {'name': 'unknown', 'kind': 'hold', 'go_test': 'go'},
    ]
    selection = {'fixture': props}

    def row(self, prop, stage, status, *, elapsed=None):
        return models.Result('fixture', prop, stage, models.Verdict(status, 'detail'), 'checker', elapsed=elapsed)

    def test_report_frames_and_ends(self):
        rows = [self.row(name, 'go-tests', status)
                for name, status in [('good', 'PASS'), ('bad', 'FAIL'), ('unknown', 'NORESULT')]]
        go_event = '{"Action":"start","Package":"example.com/checks"}'
        with tempfile.TemporaryDirectory() as scratch:
            path = Path(scratch) / 'report.jsonl'
            models.write_report(path, rows, self.selection, [go_event], {})
            lines = path.read_text().splitlines()
        self.assertEqual(lines[-1], go_event)
        events = [json.loads(line) for line in lines[:-1]]
        self.assertEqual(events[0], {'Package': 'models:fixture', 'Action': 'start'})
        self.assertEqual(events[-2], {'Package': 'models:fixture', 'Action': 'output', 'OutputType': 'frame',
                                      'Output': 'FAIL\tmodels:fixture\t0.000s\n'})
        self.assertEqual(events[-1], {'Package': 'models:fixture', 'Action': 'fail', 'Elapsed': 0})
        self.assertTrue(all('Elapsed' not in e for e in events if e['Action'] == 'output'))
        for row in rows:
            with self.subTest(property=row.property):
                name = row.property
                own = [event for event in events if event.get('Test') == name]
                actions = ['run', 'output', 'output']
                frames = [f'=== RUN   {name}\n']
                if row.verdict.status in {'PASS', 'FAIL'}:
                    actions += ['output', row.verdict.status.lower()]
                    frames += [f'--- {row.verdict.status}: {name} (0.00s)\n']
                    self.assertEqual(own[-1]['Elapsed'], 0)
                self.assertEqual([e['Action'] for e in own], actions)
                self.assertEqual([e['Output'] for e in own if e.get('OutputType') == 'frame'], frames)
                self.assertEqual(own[2]['Output'], row.line() + '\n')
                self.assertNotIn('time=', own[2]['Output'])

    def test_passing_package_output_is_not_a_frame(self):
        duration = 2.0123455901
        row = self.row('good', 'go-tests', 'PASS', elapsed=duration)
        events = list(models.report_events([row], self.selection, {'fixture': [('go-tests', duration)]}))
        self.assertEqual(events[-2], {'Package': 'models:fixture', 'Action': 'output',
                                      'Output': 'ok  \tmodels:fixture\t2.012s\n'})
        self.assertEqual(events[-1], {'Package': 'models:fixture', 'Action': 'pass', 'Elapsed': 2.012})

    def test_report_reader_finds_property_times_on_terminal_events(self):
        rows = [self.row(None, 'typecheck', 'PASS', elapsed=0.5004),
                self.row('good', 'build', 'PASS', elapsed=1.2542),
                self.row('good', 'go-tests', 'PASS', elapsed=2.0018),
                self.row('bad', 'go-tests', 'FAIL', elapsed=0.7578)]
        timings = {'fixture': [(row.check, row.elapsed) for row in rows]}
        with tempfile.TemporaryDirectory() as scratch:
            path = Path(scratch) / 'report.jsonl'
            models.write_report(path, rows, self.selection, [], timings)
            events = [json.loads(line) for line in path.read_text().splitlines()]
        # Like go_legs_groups.py, read Elapsed from the event that ends each test.
        seconds = {e['Test']: float(e.get('Elapsed', 0.0)) for e in events
                   if e.get('Test') and e['Action'] in ('pass', 'fail', 'skip')}
        self.assertEqual(seconds, {'good': 3.26, 'bad': 0.76})
        output = [e for e in events if e['Action'] == 'output']
        self.assertTrue(all('Elapsed' not in e for e in output))
        self.assertIn('--- PASS: good (3.26s)\n', [e['Output'] for e in output])
        self.assertIn('--- FAIL: bad (0.76s)\n', [e['Output'] for e in output])
        self.assertEqual(events[-2]['Output'], 'FAIL\tmodels:fixture\t4.514s\n')
        self.assertEqual(events[-1]['Elapsed'], 4.514)

    def test_typecheck_is_not_a_property_pass(self):
        row = self.row(None, 'typecheck', 'PASS')
        events = list(models.report_events([row], self.selection, {}))
        output = next(event for event in events if event.get('Output') == row.line() + '\n')
        self.assertNotIn('Test', output)
        self.assertEqual([event['Action'] for event in events if event.get('Test') == 'mutex'],
                         ['run', 'output'])

    def test_property_needs_all_rows_to_pass(self):
        selection = {'fixture': [{'name': 'proof', 'kind': 'hold', 'theorem': 'M.proof'}]}
        for status, end in (('PASS', ['pass']), ('FAIL', ['fail']), ('NORESULT', [])):
            with self.subTest(status=status):
                rows = [self.row('proof', 'build', 'PASS'), self.row('proof', 'axioms', status)]
                events = models.report_events(rows, selection, {})
                self.assertEqual([e['Action'] for e in events
                                  if e.get('Test') == 'proof' and e['Action'] in {'pass', 'fail'}], end)

    def test_build_failure_fails_theorem_without_axioms(self):
        selection = {'fixture': [{'name': 'proof', 'kind': 'hold', 'theorem': 'M.proof'}]}
        rows = [self.row('proof', 'build', 'FAIL')]
        events = list(models.report_events(rows, selection, {}))
        self.assertTrue(any(e['Action'] == 'fail' and e.get('Test') == 'proof' for e in events))
        summary = '\n'.join(models.summary_lines(rows, selection))
        self.assertIn('`proof` (build): **FAIL**', summary)
        self.assertNotIn('not decided', summary)

    def test_only_adjacent_rows_of_the_same_model_share_printed_traces(self):
        trace = 'compiler log\n'
        failure = models.Verdict('NORESULT', 'build failed', trace)
        clean = models.Verdict('PASS', 'check passed')
        rows = []
        first, second = self.props[:2]
        with redirect_stdout(io.StringIO()) as stdout:
            for model, prop, verdict in (('fixture', first, failure), ('fixture', second, failure),
                                         ('fixture', None, clean), ('fixture', None, failure),
                                         ('other', None, failure)):
                models.record_result(rows, {'id': model}, prop, 'build', verdict, 'checker')
        self.assertEqual(stdout.getvalue().splitlines(),
                         [rows[0].line(), 'compiler log', rows[1].line(), rows[2].line(), rows[3].line(),
                          'compiler log', rows[4].line(), 'compiler log'])
        events = models.report_events(rows, {'fixture': [first, second], 'other': []}, {})
        self.assertEqual([e['Test'] for e in events if e.get('Output') == trace and 'Test' in e],
                         [first['name'], second['name']])

    def test_summary_names_undecided_properties(self):
        rows = [self.row(None, 'typecheck', 'PASS'), self.row('good', 'go-tests', 'PASS')]
        summary = '\n'.join(models.summary_lines(rows, self.selection))
        self.assertIn('`fixture` / `mutex`: not decided by this run.', summary)
        self.assertIn('`fixture` / witness `bothEntered`: not decided by this run.', summary)
        self.assertNotIn('`good`: not decided', summary)
        self.assertNotIn('All selected checks passed.', summary)

    def test_summary_lines_reach_stdout(self):
        rows = [self.row('good', 'go-tests', 'PASS')]
        with tempfile.TemporaryDirectory() as scratch, redirect_stdout(io.StringIO()) as stdout:
            path = Path(scratch) / 'summary.md'
            models.write_summary(path, rows, {'fixture': [self.props[2]]})
            self.assertEqual(path.read_text(), stdout.getvalue())
            self.assertIn('All selected checks passed.', stdout.getvalue())


class LeanRunTest(unittest.TestCase):
    def setUp(self):
        self.scratch = tempfile.TemporaryDirectory()
        self.addCleanup(self.scratch.cleanup)
        self.report = Path(self.scratch.name) / 'report.jsonl'
        self.summary = Path(self.scratch.name) / 'summary.md'
        self.root = Path(self.scratch.name) / 'repo'
        directory = self.root / 'lean'
        directory.mkdir(parents=True)
        (directory / 'lean-toolchain').write_text('leanprover/lean4:test\n')
        (directory / 'axioms.sh').touch()
        self.lean = {
            'id': 'airlock', 'kind': 'lean', 'dir': 'lean', 'code': [], 'inputs': [],
            'lean': {'exe': 'airlock-model', 'proofs': 'Proofs.lean', 'axioms_script': 'lean/axioms.sh'},
            'properties': [{'name': name, 'kind': 'hold', 'theorem': f'Airlock.{name}'} for name in ('T1', 'T2')],
        }
        self.quint = {
            'id': 'fixture', 'kind': 'quint',
            'properties': [{'name': 'lockAgrees', 'kind': 'hold', 'go_test': 'replay'}],
        }
        load = patch.object(models, 'load_manifest', return_value={'models': [self.quint, self.lean]})
        load.start()
        self.addCleanup(load.stop)

    def run_models(self, args):
        return models.main(args, root=self.root)

    def lake_output(self, argv, directory, env, **kwargs):
        if argv == ['lake', 'build']:
            exe = directory / '.lake/build/bin/airlock-model'
            exe.parent.mkdir(parents=True)
            exe.touch(mode=0o700)
            return models.Output("warning: Airlock/Proofs.lean: declaration uses 'sorry'\n"
                                 'Build completed successfully.\n', elapsed=1.4)
        self.assertEqual(argv[0], 'bash')
        return models.Output("'Airlock.T1' depends on axioms: [sorryAx]\n", 1)

    def test_build_with_sorry_does_not_pass_theorem(self):
        args = ['run', 'airlock', '--depth', 'ci', '--property', 'T1',
                '--report', str(self.report), '--summary', str(self.summary)]
        with (patch.object(models, 'install_lake'),
              patch.object(models, 'capture', side_effect=self.lake_output) as capture,
              redirect_stdout(io.StringIO()) as stdout):
            self.assertEqual(self.run_models([*args, '--stage', 'build']), 0)
            self.assertEqual([call.args[0] for call in capture.call_args_list], [['lake', 'build']])
            self.assertIn('PASS airlock T1 build', stdout.getvalue())
            self.assertIn('`airlock` / `T1`: not decided by this run.', self.summary.read_text())
            events = [json.loads(line) for line in self.report.read_text().splitlines()]
            self.assertEqual([e['Action'] for e in events if e.get('Test') == 'T1'],
                             ['run', 'output', 'output'])
            self.assertEqual(self.run_models(args), 1)
        self.assertIn('FAIL airlock T1 axioms: Airlock.T1 depends on additional axioms: sorryAx', stdout.getvalue())
        events = [json.loads(line) for line in self.report.read_text().splitlines()]
        self.assertTrue(any(e['Action'] == 'fail' and e.get('Test') == 'T1' for e in events))

    def test_lean_only_does_not_install_quint(self):
        args = ['run', '--all', '--depth', 'ci', '--stage', 'build']
        with (patch.object(models, 'install_tools', side_effect=RuntimeError('could not install Quint')) as install,
              patch.object(models, 'install_lake'),
              patch.object(models, 'capture', side_effect=self.lake_output) as capture,
              redirect_stdout(io.StringIO()) as stdout):
            self.assertEqual(self.run_models(args), 0)
        install.assert_not_called()
        capture.assert_called_once()
        self.assertEqual(capture.call_args.args[2].get('PATH'), os.environ.get('PATH'))
        self.assertIn('PASS airlock T1 build', stdout.getvalue())

    def test_failed_quint_install_does_not_stop_lean(self):
        args = ['run', '--all', '--depth', 'ci', '--stage', 'build', '--stage', 'axioms', '--stage', 'go-tests',
                '--report', str(self.report)]

        def checker(argv, directory, env, **kwargs):
            if argv == ['lake', 'build']:
                return self.lake_output(argv, directory, env, **kwargs)
            self.assertEqual(argv[0], 'bash')
            return models.Output("'Airlock.T1' does not depend on any axioms\n"
                                 "'Airlock.T2' does not depend on any axioms\n", elapsed=1.4)

        with (patch.object(models, 'install_tools', side_effect=RuntimeError('could not install Quint')) as install,
              patch.object(models, 'install_lake'),
              patch.object(models, 'capture', side_effect=checker) as capture,
              redirect_stdout(io.StringIO()) as stdout):
            self.assertEqual(self.run_models(args), 1)
        install.assert_called_once_with(self.root)
        self.assertEqual([call.args[0][0] for call in capture.call_args_list], ['lake', 'bash'])
        lines = stdout.getvalue().splitlines()
        self.assertEqual([line.split(': ', 1)[0] for line in lines
                          if line.startswith(('PASS ', 'FAIL ', 'NORESULT '))],
                         ['NORESULT fixture tools', 'NORESULT fixture lockAgrees go-tests',
                          'PASS airlock T1 build', 'PASS airlock T2 build',
                          'PASS airlock T1 axioms', 'PASS airlock T2 axioms'])
        for name in ('T1', 'T2'):
            for stage in ('build', 'axioms'):
                line, = [line for line in lines if line.startswith(f'PASS airlock {name} {stage}: ')]
                self.assertIn('time=1.4s]', line)
        self.assertIn('- `airlock`: 2.8s total checker time.', lines)
        events = [json.loads(line) for line in self.report.read_text().splitlines()]
        airlock = [e for e in events if e['Package'] == 'models:airlock']
        self.assertEqual([(e.get('Test'), e['Elapsed']) for e in airlock if e['Action'] == 'pass'],
                         [('T1', 2.8), ('T2', 2.8), (None, 2.8)])
        self.assertEqual(airlock[-2]['Output'], 'ok  \tmodels:airlock\t2.800s\n')

    def test_summary_without_file_follows_results(self):
        args = ['run', 'airlock', '--depth', 'ci', '--stage', 'build']
        with (patch.object(models, 'install_lake'),
              patch.object(models, 'capture', side_effect=self.lake_output),
              redirect_stdout(io.StringIO()) as stdout):
            self.assertEqual(self.run_models(args), 0)
        lines = stdout.getvalue().splitlines()
        self.assertTrue(lines[0].startswith('PASS airlock T1 build: '))
        self.assertIn('- `airlock` / `T1`: not decided by this run.', lines[lines.index('## Formal models'):])
        self.assertFalse(self.summary.exists())

    def test_summary_counts_build_when_only_axioms_selected(self):
        args = ['run', 'airlock', '--depth', 'ci', '--stage', 'axioms', '--property', 'T1']
        with (patch.object(models, 'install_lake'),
              patch.object(models, 'capture', side_effect=self.lake_output),
              redirect_stdout(io.StringIO()) as stdout):
            self.assertEqual(self.run_models(args), 1)
        self.assertIn('  - build: 1.4s', stdout.getvalue().splitlines())
        self.assertNotIn('PASS airlock T1 build:', stdout.getvalue())


class RunnerTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name) / 'repo'
        work = Path(scratch.name) / 'work'
        work.mkdir()
        self.runner = models.Runner(self.root, work, {'QUINT': '/quint'}, 'ci')
        self.test = {'name': 'comparison', 'module': 'mod', 'package': './checks',
                     'run': 'TestComp', 'tags': ['linux_model', 'lean']}
        self.prop = {'name': 'agrees', 'kind': 'hold', 'go_test': 'comparison'}
        self.model = {'id': 'fixture', 'kind': 'quint', 'dir': 'model', 'code': ['source/logic.go'],
                      'inputs': [{'use': 'go-test-data', 'depth': 'ci', 'path': 'fixed/data.json'}],
                      'faults': [], 'go_tests': [self.test], 'properties': [self.prop]}
        for name in ('model/model.qnt', 'source/logic.go', 'fixed/data.json', 'mod/go.mod', 'mod/go.sum',
                     'mod/checks/main_test.go', 'mod/checks/testdata/case', 'mod/library/dep.go',
                     'mod/library/embed/file.txt', 'mod/unrelated/unused.go', models.TOOL_ROWS):
            self.file(name)
        (self.root / 'mod/go.mod').write_text('go 1.27.3\n')

    def file(self, name):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.touch()

    def test_check_tree_keeps_only_its_inputs(self):
        packages = {Path('mod/checks'): set(), Path('mod/library'): {'embed/file.txt'}}
        for options in ({}, {'lean': True}, {'test': self.test}):
            with (self.subTest(options=options),
                  patch.object(models, 'go_test_packages', return_value=packages),
                  self.runner.tree(self.model, **options) as tree):
                self.assertTrue((tree / 'model/model.qnt').is_file())
                self.assertEqual((tree / 'source/logic.go').exists(), bool(options))
                for name in ('fixed/data.json', 'mod/go.mod', 'mod/go.sum', 'mod/checks/main_test.go',
                             'mod/checks/testdata/case', 'mod/library/dep.go', 'mod/library/embed/file.txt',
                             models.TOOL_ROWS):
                    self.assertEqual((tree / name).is_file(), 'test' in options, name)
                self.assertFalse((tree / 'mod/unrelated').exists())

    def test_go_test_cannot_start(self):
        with (patch.object(models.subprocess, 'run', side_effect=FileNotFoundError('go not found')),
              redirect_stdout(io.StringIO())):
            self.runner.model(self.model, [self.prop], ['go-tests'])
        row, = self.runner.results
        self.assertEqual((row.property, row.check, row.verdict.status), ('agrees', 'go-tests', 'NORESULT'))
        self.assertIn('go not found', row.verdict.detail)
        self.assertIsNone(row.elapsed)

    def test_missing_deciding_row_counts_as_noresult(self):
        with patch.object(self.runner, 'go_tests'), redirect_stdout(io.StringIO()):
            self.runner.model(self.model, [self.prop], ['go-tests'])
        self.assertEqual([(r.property, r.check, r.verdict.status) for r in self.runner.results],
                         [(None, 'selection', 'NORESULT'), ('agrees', 'go-tests', 'NORESULT')])
        self.assertEqual(self.runner.results[0].verdict.detail, 'no selected check ran at this depth')

    def test_go_tags_reach_listing_and_test(self):
        events = go_events()
        deps = SimpleNamespace(returncode=0, stdout=f"{self.root / 'mod/checks'}\n{self.root / 'mod/library'}\n")
        with (patch.object(models.subprocess, 'run', return_value=deps) as listing,
              patch.object(models, 'capture', side_effect=[
                  models.Output('example.com/checks\n', elapsed=0.5),
                  models.Output('TestComparison\n', elapsed=1.0),
                  models.Output('\n'.join(map(json.dumps, events)), elapsed=2.0),
              ]) as capture, redirect_stdout(io.StringIO()) as stdout):
            self.assertEqual(models.select_changed([self.model], ['mod/library/dep.go'], self.root), [self.model])
            self.runner.go_tests(self.model, [self.prop], None)
        tags = ['-tags', 'linux_model,lean']
        package = './checks'
        row, = self.runner.results
        self.assertEqual(row.verdict.status, 'PASS')
        self.assertEqual(row.elapsed, 3.5)
        self.assertIn('time=3.5s]', stdout.getvalue())
        listing.assert_called_once()
        self.assertEqual(listing.call_args.args[0][:5], ['go', 'list', *tags, '-deps'])
        self.assertEqual([call.args[0] for call in capture.call_args_list],
                         [['go', 'list', *tags, '-f', '{{.ImportPath}}', package],
                          ['go', 'test', *tags, '-list', 'TestComp', package],
                          ['go', 'test', *tags, '-json', '-count=1', '-run', 'TestComp', package]])
        for call in capture.call_args_list:
            self.assertEqual(call.args[2]['LEGION_MODEL_INPUTS'], str(call.args[1].parent / 'fixed/data.json'))
        self.assertEqual([json.loads(line) for line in self.runner.go_events], events)


class ChangedSinceTest(unittest.TestCase):
    def setUp(self):
        self.catalog = {
            'fixture': {'id': 'fixture', 'kind': 'quint', 'dir': 'models/fixture', 'code': [],
                        'faults': [], 'inputs': [], 'properties': [{'name': 'mutex', 'kind': 'hold'}],
                        'go_tests': [{'module': 'packages/envoy', 'package': './fixturechecks'}]},
            'airlock': {'id': 'airlock', 'kind': 'lean', 'dir': 'models/airlock', 'code': [],
                        'faults': [], 'inputs': [], 'lean': {'axioms_script': 'scripts/axioms.sh'},
                        'properties': [{'name': 'T1', 'kind': 'hold', 'theorem': 'Airlock.T1'}],
                        'go_tests': [{'module': 'packages/envoy', 'package': './airlockchecks'}]},
        }
        compiled = {
            './fixturechecks': {Path('packages/envoy/fixturechecks'): set()},
            './checks': {Path('products/app/checks'): set(),
                         Path('products/app/library'): {'templates/x.html'}},
        }
        mock = patch.object(models, 'go_test_packages', side_effect=lambda root, test: compiled[test['package']])
        mock.start()
        self.addCleanup(mock.stop)

    def test_run_selects_the_touched_model(self):
        args = models.arguments(['run', '--all', '--depth', 'ci', '--changed-since', 'base'])
        model = dict(self.catalog['airlock'], dir='models/example', code=['products/app/code'],
                     faults=[{'patch': 'faults/example.patch'}], inputs=[{'path': 'inputs/seeds'}],
                     go_tests=[{'module': 'products/app', 'package': './checks'}])
        catalog = {'fixture': self.catalog['fixture'], 'airlock': model}
        for path in ('models/example/Proofs.lean', 'products/app/code/new.go', 'faults/example.patch',
                     'inputs/seeds/new', 'products/app/checks/test.go', 'products/app/go.mod',
                     model['lean']['axioms_script'], 'products/app/library/dependency.go',
                     'products/app/library/data.txt'):
            with self.subTest(path=path), patch.object(models, 'changed_paths', return_value=[path]) as diff:
                self.assertEqual(models.run_selection(models.ROOT, catalog, args), [model])
                diff.assert_called_once_with(models.ROOT, 'base')
        for path in ('docs/model-notes.md', 'models/example-other/file', 'products/app/library/sub/file.go'):
            with self.subTest(path=path), patch.object(models, 'changed_paths', return_value=[path]):
                self.assertEqual(models.run_selection(models.ROOT, catalog, args), [])

    def test_changed_embedded_file_selects_model(self):
        model = dict(self.catalog['airlock'], go_tests=[{'module': 'products/app', 'package': './checks'}])
        self.assertEqual(models.select_changed([model], ['products/app/library/templates/x.html']), [model])
        self.assertEqual(models.select_changed([model], ['products/app/library/templates/y.html']), [])

    def test_no_go_list_outside_the_module(self):
        with patch.object(models, 'go_test_packages') as packages:
            self.assertEqual(models.select_changed([self.catalog['fixture']], ['unknown.go']), [])
        packages.assert_not_called()

    def test_filters_apply_before_listing_go_packages(self):
        for option, value in (('--stage', 'build'), ('--property', 'T1')):
            args = models.arguments(['run', '--all', '--depth', 'ci', '--changed-since', 'base', option, value])
            path = 'packages/envoy/internal/somewhere/unknown.go'
            airlock_test, = self.catalog['airlock']['go_tests']
            with (self.subTest(option=option), patch.object(models, 'changed_paths', return_value=[path]),
                  patch.object(models, 'go_test_packages', return_value={Path(path).parent: set()}) as packages):
                self.assertEqual(models.run_selection(models.ROOT, self.catalog, args), [self.catalog['airlock']])
                packages.assert_called_once_with(models.ROOT, airlock_test)

    def test_shared_inputs_select_every_model(self):
        selected = list(self.catalog.values())
        for path in (models.MANIFEST, 'tests/models/models.py', 'tests/models/models_test.py',
                     models.TOOL_ROWS, models.FETCH_HELPER, models.INSTALLER,
                     '.github/workflows/ci.yaml', '.github/actions/install-elan/action.yml'):
            with self.subTest(path=path):
                self.assertEqual(models.select_changed(selected, [path]), selected)

    def test_unknown_go_reads_select_the_model_and_say_why(self):
        err = io.StringIO()
        with patch.object(models, 'go_test_packages', side_effect=RuntimeError('go list failed')), redirect_stderr(err):
            selected = models.select_changed([self.catalog['fixture']], ['packages/envoy/unknown.go'])
        self.assertEqual(selected, [self.catalog['fixture']])
        self.assertIn('Selecting fixture: the Go packages its tests compile are unknown: go list failed', err.getvalue())

    def test_run_refuses_invalid_selections(self):
        for options, message in (([], 'name one or more models or use --all'),
                                 (['fixture', '--all'], 'name one or more models or use --all'),
                                 (['unknown'], 'unknown model unknown'),
                                 (['fixture', '--stage', 'build'], 'no selected model has stage build'),
                                 (['fixture', '--property', 'T1'], 'no selected model has property T1')):
            with self.subTest(options=options):
                args = models.arguments(['run', '--depth', 'ci', *options])
                with self.assertRaisesRegex(models.UsageError, message):
                    models.run_selection(models.ROOT, self.catalog, args)


if __name__ == '__main__':
    unittest.main()
