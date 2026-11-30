#!/usr/bin/env python3
"""Offline contract tests for models.py."""

from contextlib import redirect_stderr, redirect_stdout
from copy import deepcopy
import io
import json
import os
from pathlib import Path
import shutil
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
            'lean': {'exe': 'proof', 'proofs': 'Proofs.lean', 'axioms_script': self.fixture + '/fixture.qnt',
                     'exe_env': 'PROOF'},
            'properties': [{'name': 'verified', 'kind': 'hold', 'theorem': 'Proofs.verified'}],
            'faults': [], 'inputs': [], 'depths': {'ci': {'fuzz': '1s'}, 'deep': {'fuzz': '350m'}},
        }
        self.data['models'].append(lean)
        return lean

    def test_lean_proofs_with_invalid_utf8_name_field(self):
        lean = self.add_lean_model()
        (self.root / lean['dir'] / lean['lean']['proofs']).write_bytes(b'\xff')
        self.assert_refused('lean.proofs', 'invalid start byte', model='models[1] (lean)')

    def test_lean_deep_budget_counts_fuzz(self):
        lean = self.add_lean_model()
        self.assertEqual(self.command('validate'), (0, 'manifest: valid (2 models)\n', ''))
        lean['depths']['deep']['fuzz'] = '350m1s'
        self.assert_refused('depths.deep', '21001s, exceeding the 350-minute job limit (21000s)',
                            model='models[1] (lean)')

    def test_depth_without_search_names_depth(self):
        for name in ('ci', 'deep'):
            with self.subTest(depth=name):
                original = self.model['depths'][name]
                self.model['depths'][name] = {}
                self.assert_refused(f'depths.{name}', 'needs simulate or exhaustive')
                self.model['depths'][name] = original

    def test_temporal_property_and_fault_require_exhaustive(self):
        self.model['properties'][0]['temporal'] = True
        for name in ('ci', 'deep'):
            with self.subTest(depth=name):
                depth = self.model['depths'][name]
                bounds = depth.pop('exhaustive')
                self.assert_refused(f'depths.{name}.exhaustive', 'properties[0].temporal, faults[0].violates')
                depth['exhaustive'] = bounds
        self.model['faults'] = []
        self.model['depths']['ci'].pop('exhaustive')
        self.assert_refused('depths.ci.exhaustive', 'required for temporal checks: properties[0].temporal')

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

    def test_json_listing_preserves_manifest(self):
        status, stdout, stderr = self.command('list', '--json')
        self.assertEqual((status, stderr), (0, ''))
        self.assertEqual(json.loads(stdout), self.data)

    def add_go_test(self):
        (self.root / self.fixture / 'go.mod').write_text('module example.com/fixture\n')
        test = {'name': 'replay', 'module': self.fixture, 'package': '.', 'run': '^TestReplay$'}
        self.model['go_tests'] = [test]
        return test

    def test_go_test_without_property_names_go_tests(self):
        self.add_go_test()
        self.assert_refused('go_tests', 'each Go test must be named by a property')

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
        backed = {'hold': 1, 'violate': 0, 'temporal': 2, 'witness': 0, 'fault': 2}
        unbacked = {'hold': 1, 'violate': 1, 'temporal': 2, 'witness': 1, 'fault': 4}

        def check(selected_depth, stages, counts, seconds):
            self.assertEqual(models.tlc_run_count(model, selected_depth, stages), counts)
            self.assertEqual(models.tlc_budget_nanoseconds(model, selected_depth, stages), seconds * 10**9)

        check(depth, models.SEARCH_STAGES, backed, 18)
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
        with patch.dict(os.environ, MODELS_TOOLS_DIR=''):
            self.assertEqual(models.tools_dir(), Path(tempfile.gettempdir()).resolve() / 'legion-models-tools')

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
