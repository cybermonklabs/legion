#!/usr/bin/env python3
"""Offline contract tests for models.py."""

from contextlib import redirect_stderr, redirect_stdout
from copy import deepcopy
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import models


class ManifestTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name)
        self.fixture = 'tests/models/fixture'
        shutil.copytree(models.ROOT / self.fixture, self.root / self.fixture)
        self.manifest = self.root / models.MANIFEST
        data = json.loads((models.ROOT / models.MANIFEST).read_text())
        self.model = next(m for m in data['models'] if m['id'] == 'fixture')
        self.model.pop('go_tests', None)
        self.model['code'] = []
        self.model['properties'] = [p for p in self.model['properties'] if 'go_test' not in p]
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

    def test_fault_on_go_checked_witness_needs_no_exhaustive(self):
        self.add_go_test()
        self.model['properties'].append({'name': 'goReached', 'kind': 'witness', 'go_test': 'replay'})
        self.model['faults'][0]['violates'] = 'goReached'
        for name, depth in self.model['depths'].items():
            with self.subTest(depth=name):
                exhaustive = depth.pop('exhaustive')
                # Even when TLC runs, it does not check the fault that Go checks.
                self.assertEqual(models.tlc_run_count(self.model, dict(depth, exhaustive=exhaustive),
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
        with redirect_stderr(io.StringIO()) as stderr, redirect_stdout(io.StringIO()) as stdout:
            status = models.main(['validate'], root=self.root)
        self.assertEqual(status, 2, stderr.getvalue())
        self.assertEqual(stdout.getvalue(), '')
        self.assertTrue(stderr.getvalue().startswith('manifest: '), stderr.getvalue())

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
        self.assertIn(('packages/example/**', 'fixture', 'modelled code path'), reads)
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


if __name__ == '__main__':
    unittest.main()
