#!/usr/bin/env python3
"""Offline contract tests for models.py."""

from contextlib import redirect_stderr, redirect_stdout
import io
import json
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

    def validate(self):
        self.manifest.write_text(json.dumps(self.data))
        with redirect_stderr(io.StringIO()) as stderr, redirect_stdout(io.StringIO()):
            status = models.main(['validate'], root=self.root)
        return status, stderr.getvalue()

    def assert_refused(self, field, reason):
        status, stderr = self.validate()
        self.assertEqual(status, 2, stderr)
        lines = stderr.splitlines()
        self.assertEqual(len(lines), 1, lines)
        self.assertTrue(lines[0].startswith(f'manifest: models[0] (fixture).{field}: '), lines)
        self.assertIn(reason, lines[0])

    def test_fixture_needs_no_go_tests(self):
        self.assertEqual(self.validate(), (0, ''))

    def test_go_test_without_property_names_go_tests(self):
        module = self.root / self.fixture
        (module / 'go.mod').write_text('module example.com/fixture\n')
        self.model['go_tests'] = [
            {'name': 'replay', 'module': self.fixture, 'package': '.', 'run': '^TestReplay$'}
        ]
        self.assert_refused('go_tests', 'each Go test must be named by a property')

    def test_missing_directory_names_dir(self):
        self.model['dir'] = 'tests/models/missing'
        self.assert_refused('dir', 'does not exist')

    def test_nonapplying_patch_names_patch(self):
        # Keep the unified diff valid, but use a hunk for a guard that is not present.
        bad = self.root / self.fixture / 'faults/bad.patch'
        original = self.root / self.model['faults'][0]['patch']
        bad.write_text(original.read_text().replace('-    holders == Set(),', '-    holders == Set("bad"),'))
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


class QuintVerdictTest(unittest.TestCase):
    hold = {'kind': 'hold', 'name': 'mutex'}
    witness = {'kind': 'witness', 'name': 'bothEntered'}
    ok = '[ok] No violation found (3ms).\nChecked invariants: mutex\n'
    violated = ('An example execution:\n\n[State 0] { holders: Set() }\n'
                '[violation] Found an issue (2ms).\n  ❌ mutex\n')
    tlc_ok = ('Model checking completed. No error has been found.\n'
              '9 states generated, 5 distinct states found, 0 states left on queue.\n'
              '[ok] No violation found (43ms).\n')
    tlc_bad = ('Error: Invariant q_inv is violated.\nError: The behavior up to this point is:\n'
               'State 1: <Initial predicate>\n[violation] Found an issue (40ms).\n')

    def verdict(self, text, prop=None, *, code=0, tlc=False):
        return models.quint_verdict(models.Output(text, code), prop or self.hold, tlc=tlc)

    def test_ok(self):
        self.assertEqual(self.verdict(self.ok).status, 'PASS')
        self.assertEqual(self.verdict(self.tlc_ok, tlc=True).status, 'PASS')
        self.assertEqual(self.verdict(self.tlc_ok.replace('5 distinct', '0 distinct'), tlc=True).status, 'NORESULT')
        self.assertEqual(self.verdict(self.ok, tlc=True).status, 'NORESULT')

    def test_violation_of_named_property(self):
        for text, tlc in ((self.violated, False), (self.tlc_bad, True)):
            with self.subTest(tlc=tlc):
                verdict = self.verdict(text, code=1, tlc=tlc)
                self.assertEqual(verdict.status, 'FAIL')
                self.assertTrue(verdict.counterexample)
                self.assertEqual(verdict.trace, text)
                self.assertEqual(models.fault_verdict(verdict).status, 'PASS')
                self.assertEqual(self.verdict(text, dict(self.hold, kind='violate'), tlc=tlc).status, 'PASS')

    def test_violation_of_another_property(self):
        for text, tlc in ((self.violated.replace('❌ mutex', '❌ other'), False),
                          (self.tlc_bad.replace('q_inv', 'other'), True)):
            with self.subTest(tlc=tlc):
                verdict = self.verdict(text, code=1, tlc=tlc)
                self.assertEqual(verdict.status, 'NORESULT')
                self.assertFalse(verdict.counterexample)
                self.assertNotEqual(models.fault_verdict(verdict).status, 'PASS')

    def test_tlc_temporal_violation_is_not_an_invariant_violation(self):
        # The first wording is what the TLC inside Apalache 0.62.4's jar prints for Quint 0.35.0.
        for line in ('Error: Temporal property q_temporalProps was violated.',
                     'Error: Temporal properties were violated.'):
            with self.subTest(line=line):
                text = line + '\n[violation] Found an issue (2ms).\n'
                temporal = dict(self.hold, temporal=True)
                self.assertEqual(self.verdict(text, tlc=True).status, 'NORESULT')
                self.assertEqual(self.verdict(text, temporal, tlc=True).status, 'FAIL')
                self.assertEqual(self.verdict(text, dict(temporal, kind='violate'), tlc=True).status, 'PASS')
        other = 'Error: Temporal property q_other was violated.\n[violation] Found an issue (2ms).\n'
        self.assertEqual(self.verdict(other, dict(self.hold, temporal=True), tlc=True).status, 'NORESULT')

    def test_observed(self):
        text = '[observed] Observed bothEntered, which stopped the run (2ms).\n'
        self.assertEqual(self.verdict(text, self.witness).status, 'PASS')
        self.assertEqual(self.verdict(text.replace('bothEntered', 'other'), self.witness).status, 'NORESULT')
        tlc = 'Error: Invariant q_noObservation0 is violated.\n' + text
        self.assertEqual(self.verdict(tlc, self.witness, tlc=True).status, 'PASS')

    def test_not_observed(self):
        text = '[not observed] No trace reached bothEntered (5ms).\n'
        result = self.verdict(text, self.witness, code=1)
        self.assertEqual(result.status, 'FAIL')
        self.assertEqual(models.fault_verdict(result).status, 'PASS')
        tlc = self.tlc_ok.split('[ok]')[0] + '[not observed] No reachable state satisfies bothEntered (5ms).\n'
        self.assertEqual(self.verdict(tlc, self.witness, code=1, tlc=True).status, 'FAIL')

    def test_empty_output(self):
        self.assertEqual(self.verdict('', code=1).status, 'NORESULT')

    def test_exit_zero_without_result(self):
        self.assertEqual(self.verdict('Checked invariants: mutex\n').status, 'NORESULT')

    def test_fetch_overrides_result(self):
        for tool, line in (('Rust evaluator', 'Fetching Rust evaluator v0.8.0...'),
                           ('Apalache', 'Downloading Apalache distribution 0.62.4... done.')):
            with self.subTest(tool=tool):
                result = self.verdict(line + '\n' + self.ok)
                self.assertEqual(result.status, 'NORESULT')
                self.assertIn(tool, result.detail)


class NativeVerdictTest(unittest.TestCase):
    def test_lean_attributes_only_proof_file_errors(self):
        with tempfile.TemporaryDirectory() as scratch:
            directory = Path(scratch)
            proofs = 'Proofs.lean'
            (directory / proofs).write_text('theorem first : True := by\n  trivial\n'
                                            'theorem second : True := by\n  trivial\n')
            output = models.Output('error: Proofs.lean:4:2: unsolved goals\n', 1)
            self.assertEqual(models.lean_build_verdict(output, proofs, 'M.first', directory).status, 'NORESULT')
            verdict = models.lean_build_verdict(output, proofs, 'M.second', directory)
            self.assertEqual(models.fault_verdict(verdict).status, 'PASS')
            output.text += 'error: Model.lean:4:2: type mismatch\n'
            verdict = models.lean_build_verdict(output, proofs, 'M.second', directory)
            self.assertEqual(verdict.status, 'NORESULT')
            self.assertIn('outside Proofs.lean', verdict.detail)
            self.assertFalse(verdict.counterexample)

    def test_axioms_are_checked_by_theorem(self):
        good = "'M.first' depends on axioms: [propext, Classical.choice, Quot.sound]\n"
        bad = "'M.second' depends on axioms: [sorryAx]\n"
        theorems = [{'theorem': 'M.first'}, {'theorem': 'M.second'}]
        verdicts = models.axioms_verdicts(models.Output(good + bad, 1), theorems)
        self.assertEqual([v.status for v in verdicts], ['PASS', 'FAIL'])
        self.assertEqual(models.axioms_verdict(models.Output(good, 1), 'M.missing').status, 'NORESULT')

        clean = good + "'M.second' does not depend on any axioms\n"
        for code, stdout, stderr in ((0, '', ''), (1, '', ''), (1, '', 'axiom outside the three: sorryAx'),
                                     (0, 'error: unexpected axioms script error', '')):
            with self.subTest(code=code, stdout=stdout, stderr=stderr):
                verdicts = models.axioms_verdicts(models.Output(clean + stdout, code, stderr=stderr), theorems)
                error = stdout or stderr
                want = 'FAIL' if code or error else 'PASS'
                self.assertEqual([v.status for v in verdicts], [want, want])
                for verdict in verdicts:
                    self.assertFalse(verdict.counterexample)
                    if error:
                        self.assertIn(repr(error), verdict.detail)

    def test_go_requires_each_selected_test_to_complete(self):
        package = {'Package': 'example.com/test'}
        test = dict(package, Test='TestComparison')
        for action, want in (('pass', 'PASS'), ('fail', 'FAIL'), ('skip', 'NORESULT')):
            with self.subTest(action=action):
                rows = [dict(package, Action='start'), dict(test, Action='run'),
                        dict(test, Action='output', OutputType='frame',
                             Output=f'--- {action.upper()}: TestComparison (0.00s)\n'),
                        dict(test, Action=action),
                        dict(package, Action='fail' if action == 'fail' else 'pass')]
                text = '\n'.join(map(json.dumps, rows))
                output = models.Output(text, int(action == 'fail'))
                result, raw = models.go_verdict(output, {'TestComparison'}, package['Package'])
                self.assertEqual(result.status, want)
                self.assertEqual(result.counterexample, action == 'fail')
                self.assertEqual(raw, text.splitlines())
                result, _ = models.go_verdict(output, {'TestComparison', 'TestMissing'}, package['Package'])
                self.assertEqual(result.status, 'NORESULT')
        text = '\n'.join(map(json.dumps, [dict(package, Action='start'), dict(package, Action='fail')]))
        result, _ = models.go_verdict(models.Output(text, 1), {'TestComparison'}, package['Package'])
        self.assertEqual(result.status, 'NORESULT')
        self.assertFalse(result.counterexample)


class ReportTest(unittest.TestCase):
    def test_report_frames_and_ends(self):
        rows = [models.Result('fixture', name, 'simulate', models.Verdict(status, 'detail'), 'quint 0.35.0')
                for name, status in [('good', 'PASS'), ('bad', 'FAIL'), ('unknown', 'NORESULT'), ('later', 'NOTRUN')]]
        go_event = '{"Action":"start","Package":"example.com/pkg"}'
        with tempfile.TemporaryDirectory() as scratch:
            path = Path(scratch) / 'report.jsonl'
            models.write_report(path, rows, [go_event])
            lines = path.read_text().splitlines()
        self.assertEqual(lines[-1], go_event)
        events = [json.loads(line) for line in lines[:-1]]
        self.assertEqual(events[0], {'Package': 'models:fixture', 'Action': 'start'})
        self.assertEqual(events[-1], {'Package': 'models:fixture', 'Action': 'fail', 'Elapsed': 0})
        self.assertTrue(all(event['Package'] == 'models:fixture' for event in events))
        for row in rows:
            with self.subTest(property=row.property):
                name = row.property
                own = [e for e in events if e.get('Test') == name]
                actions = ['run', 'output', 'output']
                frames = [f'=== RUN   {name}\n']
                if row.verdict.status in {'PASS', 'FAIL'}:
                    actions += ['output', row.verdict.status.lower()]
                    frames += [f'--- {row.verdict.status}: {name} (0.00s)\n']
                self.assertEqual([e['Action'] for e in own], actions)
                self.assertEqual([e['Output'] for e in own if e.get('OutputType') == 'frame'], frames)
                self.assertEqual(own[2]['Output'], row.line() + '\n')

    def test_summary_names_missed_fault_and_unreached_witness(self):
        rows = [
            models.Result('fixture', 'mutex', 'simulate', models.Verdict('FAIL', 'no violation found'),
                          'quint 0.35.0', fault='unguarded'),
            models.Result('fixture', 'bothEntered', 'simulate', models.Verdict('FAIL', 'no trace reached'),
                          'quint 0.35.0', property_kind='witness'),
        ]
        with tempfile.TemporaryDirectory() as scratch:
            path = Path(scratch) / 'summary.md'
            models.write_summary(path, rows)
            lines = path.read_text().splitlines()
        self.assertIn('`fixture` / `mutex` (simulate, fault `unguarded` not caught)', lines[2])
        self.assertIn('`fixture` / witness `bothEntered` (simulate)', lines[3])


class ChangedSinceTest(unittest.TestCase):
    def setUp(self):
        data = json.loads((models.ROOT / models.MANIFEST).read_text())
        self.catalog = {m['id']: m for m in data['models']}
        readers = {
            './internal/modelreplay/fixturelock': ['packages/envoy/internal/modelreplay/*'],
            './checks': ['products/app/library/*', 'products/app/fixtures/**', 'products/app/data.txt'],
        }
        mock = patch.object(models, 'go_test_reads', side_effect=lambda root, test: readers[test['package']])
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
                     'products/app/fixtures/nested/input.json', 'products/app/data.txt'):
            with self.subTest(path=path), patch.object(models, 'changed_paths', return_value=[path]) as diff:
                self.assertEqual(models.run_selection(models.ROOT, catalog, args), [model])
                diff.assert_called_once_with(models.ROOT, 'base')
        for path in ('docs/model-notes.md', 'models/example-other/file', 'products/app/library/sub/file.go'):
            with self.subTest(path=path), patch.object(models, 'changed_paths', return_value=[path]):
                self.assertEqual(models.run_selection(models.ROOT, catalog, args), [])

    def test_shared_inputs_select_every_model(self):
        selected = list(self.catalog.values())
        for path in (models.MANIFEST, 'tests/models/models.py', 'tests/models/models_test.py',
                     models.TOOL_ROWS, models.FETCH_HELPER, models.INSTALLER,
                     '.github/ci-gates/formal-models.py', '.github/workflows/ci-job-formal-models.yaml',
                     '.github/actions/install-elan/action.yml'):
            with self.subTest(path=path):
                self.assertEqual(models.select_changed(selected, [path]), selected)

    def test_unknown_go_reads_select_the_model_and_say_why(self):
        err = io.StringIO()
        with patch.object(models, 'go_test_reads', side_effect=RuntimeError('go list failed')), redirect_stderr(err):
            selected = models.select_changed([self.catalog['fixture']], ['unknown.go'])
        self.assertEqual(selected, [self.catalog['fixture']])
        self.assertIn('Selecting fixture: Go read set unknown: go list failed', err.getvalue())


if __name__ == '__main__':
    unittest.main()
