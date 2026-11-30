#!/usr/bin/env python3
"""Offline contract tests for models.py."""

from contextlib import nullcontext, redirect_stderr, redirect_stdout
from copy import deepcopy
import io
import json
import os
from pathlib import Path
import shutil
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import yaml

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

    def test_invalid_exhaustive_timeout_names_field(self):
        bounds = self.model['depths']['deep']['exhaustive']
        for value in ('tomorrow', '0s', '-1m', 1800, None):
            with self.subTest(value=value):
                bounds['timeout'] = value
                self.assert_refused('depths.deep.exhaustive.timeout', 'expected a positive Go duration')

    def test_deep_budget_sums_models_and_fuzz(self):
        # Each fixture needs one TLC run if simulation finds every trace.
        self.model['depths']['deep']['exhaustive']['timeout'] = '160m'
        second = deepcopy(self.model)
        second['id'] = 'second'
        (self.root / self.fixture / 'Proofs.lean').write_text('theorem verified : True := by trivial\n')
        lean = {
            'id': 'lean', 'kind': 'lean', 'dir': self.fixture, 'code': [],
            'lean': {'exe': 'proof', 'proofs': 'Proofs.lean', 'axioms_script': self.fixture + '/fixture.qnt',
                     'exe_env': 'PROOF'},
            'properties': [{'name': 'verified', 'kind': 'hold', 'theorem': 'Proofs.verified'}],
            'faults': [], 'inputs': [], 'depths': {'ci': {'fuzz': '1s'}, 'deep': {'fuzz': '30m'}},
        }
        self.data['models'] += [second, lean]
        self.assertEqual(self.validate(), (0, ''))  # 160m + 160m + 30m is exactly the limit.
        lean['depths']['deep']['fuzz'] = '30m1s'
        status, stderr = self.validate()
        self.assertEqual(status, 2)
        self.assertEqual(stderr.splitlines(), [
            'manifest: depths.deep: TLC and fuzz total 21001.0s exceeds the 350-minute job limit (21000s)',
        ])

    def test_text_listing_shows_default_and_custom_timeout(self):
        self.model['depths']['deep']['exhaustive']['timeout'] = '1h'
        self.manifest.write_text(json.dumps(self.data))
        with redirect_stdout(io.StringIO()) as stdout:
            self.assertEqual(models.main(['list'], root=self.root), 0)
        depths, = [json.loads(line.removeprefix('  depths: '))
                   for line in stdout.getvalue().splitlines() if line.startswith('  depths: ')]
        self.assertEqual([depths[d]['exhaustive']['timeout'] for d in ('ci', 'deep')], ['1800s', '1h'])

    def test_go_test_without_property_names_go_tests(self):
        module = self.root / self.fixture
        (module / 'go.mod').write_text('module example.com/fixture\n')
        self.model['go_tests'] = [
            {'name': 'replay', 'module': self.fixture, 'package': '.', 'run': '^TestReplay$'}
        ]
        self.assert_refused('go_tests', 'each Go test must be named by a property')

    def test_a_daemon_go_test_builds_in_the_scratch_tree(self):
        daemon, envoy = 'packages/daemon', 'packages/envoy'
        package = self.root / daemon / 'checks'
        package.mkdir(parents=True)
        (self.root / envoy).mkdir()
        (self.root / daemon / 'go.mod').write_text(
            'module example.com/daemon\n\ngo 1.18\n\nrequire example.com/envoy v0.0.0\n'
            'replace example.com/envoy => ../envoy\n'
            'replace example.com/unused => example.com/other v1.0.0\n')
        (self.root / envoy / 'go.mod').write_text('module example.com/envoy\n\ngo 1.18\n')
        (self.root / envoy / 'envoy.go').write_text('package envoy\n\nconst Ready = true\n')
        (package / 'replay_test.go').write_text(
            'package checks\n\nimport ("testing"; "example.com/envoy")\n'
            'func TestFixtureModelAgreesWithTheCode(t *testing.T) {\n'
            '  if !envoy.Ready { t.Fatal("replacement was not available") }\n'
            '}\n')
        test = {'name': 'replay', 'module': daemon, 'package': './checks',
                'run': '^TestFixtureModelAgreesWithTheCode$'}
        self.model['go_tests'] = [test]
        self.model['properties'].append({'name': 'replay', 'kind': 'hold', 'go_test': 'replay'})
        self.assertEqual(self.validate(), (0, ''))

        tools = {'QUINT': '/test/quint', 'QUINT_VERSION': '0.35.0', 'QUINT_EVALUATOR_VERSION': '0.8.0'}
        args = ['run', 'fixture', '--depth', 'ci', '--stage', 'go-tests', '--property', 'replay']
        with patch.dict(os.environ, GOMAXPROCS='1', GOFLAGS='-p=1', GOPROXY='off'):
            self.assertIn(envoy, models.paths_of(self.model, self.root))
            self.assertIn(envoy, models.go_test_dirs(self.root, test))
            with patch.object(models, 'go_test_dirs', return_value=set()):
                self.assertEqual(models.select_changed([self.model], [f'{envoy}/new-file'], self.root), [self.model])
            with patch.object(models, 'install_tools', return_value=tools), redirect_stdout(io.StringIO()) as stdout:
                self.assertEqual(models.main(args, root=self.root), 0, stdout.getvalue())
        self.assertIn('PASS fixture replay go-tests: Go tests passed: TestFixtureModelAgreesWithTheCode',
                      stdout.getvalue())

    def test_missing_directory_names_dir(self):
        self.model['dir'] = 'tests/models/missing'
        self.assert_refused('dir', 'does not exist')

    def test_nonapplying_patch_names_patch(self):
        # A valid unified diff of the fixture's model whose one hunk removes a line the model does
        # not hold, written here rather than derived from the fixture's own fault patch, so a change
        # to that fault does not change this test.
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


class WorkflowBudgetTest(unittest.TestCase):
    def test_deep_timeout_matches_workflow(self):
        path = models.ROOT / '.github/workflows/ci-job-formal-models.yaml'
        job = yaml.safe_load(path.read_text())['jobs']['formal-models']
        self.assertEqual(job['timeout-minutes'],
                         f"${{{{ inputs.depth == 'deep' && {models.DEEP_JOB_TIMEOUT_MINUTES} || 25 }}}}")
        self.assertEqual(job['env']['JOB_TIMEOUT_MINUTES'], job['timeout-minutes'])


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
        # Quint's own line when the invariant held and a declared observation went unreached.
        warned = '[warning] No violation found, but no trace reached bothEntered (469ms at 21322 traces/second).\n'
        self.assertEqual(self.verdict(warned).status, 'PASS')
        self.assertEqual(self.verdict(warned, dict(self.hold, kind='violate')).status, 'FAIL')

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


class QuintExhaustiveTest(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        work = Path(scratch.name)
        tools = {'QUINT': '/test/quint', 'QUINT_VERSION': '0.35.0', 'QUINT_EVALUATOR_VERSION': '0.8.0',
                 'APALACHE_VERSION': '0.62.4', 'JAVA_HOME': '/test/jre'}
        self.runner = models.Runner(work, work, tools, SimpleNamespace(depth='ci'), java=True)
        self.props = [{'kind': 'hold', 'name': name} for name in ('first', 'second', 'third')]
        self.model = {'id': 'example', 'dir': 'example', 'quint': {'main': 'model.qnt', 'module': 'example'},
                      'faults': []}
        self.ok = models.Output(QuintVerdictTest.tlc_ok)
        self.violation = models.Output(QuintVerdictTest.tlc_bad, 1)

    def run_exhaustive(self, outputs):
        depth = {'exhaustive': {'workers': 1, 'heap': '2G', 'timeout': '1m30s'}}
        with patch.object(models, 'capture', side_effect=outputs) as capture, redirect_stdout(io.StringIO()) as stdout:
            self.runner.quint(self.model, self.props, ('exhaustive',), depth, self.runner.work)
        flags = []
        for call in capture.call_args_list:
            command = call.args[0]
            self.assertEqual(command[:3], ['/test/quint', 'verify', '--backend=tlc'])
            self.assertEqual(call.kwargs['timeout'], 90)
            flags.append(command[command.index('--main') + 2:])
        return flags, stdout.getvalue().splitlines()

    def test_hold_invariants_pass_in_one_run(self):
        flags, lines = self.run_exhaustive([self.ok])
        self.assertEqual(flags, [['--invariants', 'first', 'second', 'third']])
        self.assertEqual([(r.property, r.verdict.status) for r in self.runner.results],
                         [('first', 'PASS'), ('second', 'PASS'), ('third', 'PASS')])
        self.assertEqual(lines, [r.line() for r in self.runner.results])

    def test_combined_violation_uses_single_run_verdicts(self):
        second = models.Output(self.violation.text + 'Second property trace\n', 1)
        flags, _ = self.run_exhaustive([self.violation, self.ok, second, models.Output('')])
        self.assertEqual(flags, [['--invariants', 'first', 'second', 'third'],
                                 ['--invariant=first'], ['--invariant=second'], ['--invariant=third']])
        self.assertEqual([(r.property, r.verdict.status) for r in self.runner.results],
                         [('first', 'PASS'), ('second', 'FAIL'), ('third', 'NORESULT')])
        self.assertEqual([r.verdict.counterexample for r in self.runner.results], [False, True, False])
        self.assertEqual(self.runner.results[1].verdict.trace, second.text)

    def test_unknown_combined_result_does_not_retry(self):
        for output in (models.Output(''),
                       models.Output(self.ok.text.replace('5 distinct', '0 distinct')),
                       models.Output(self.violation.text, 1, 'timed out')):
            with self.subTest(output=output):
                self.runner.results.clear()
                flags, _ = self.run_exhaustive([output])
                self.assertEqual(flags, [['--invariants', 'first', 'second', 'third']])
                self.assertEqual([r.verdict.status for r in self.runner.results], ['NORESULT'] * 3)

    def test_tlc_timeout_is_noresult_even_with_success_output(self):
        self.props.append({'kind': 'witness', 'name': 'reached'})
        hold = models.Output(self.ok.text, problem='timed out after 90s')
        witness = models.Output('Error: Invariant q_noObservation0 is violated.\n[observed] Observed reached\n',
                                problem='timed out after 90s')
        flags, lines = self.run_exhaustive([hold, witness])
        self.assertEqual(flags, [['--invariants', 'first', 'second', 'third'],
                                 ['--no-invariant', '--observation=reached']])
        self.assertEqual([r.verdict.status for r in self.runner.results], ['NORESULT'] * 4)
        verdict_lines = [line for line in lines if line.startswith('NORESULT ')]
        self.assertEqual(verdict_lines, [r.line() for r in self.runner.results])
        for line in verdict_lines:
            self.assertIn('timed out after 90s', line)
            self.assertIn('workers=1 heap=2G timeout=1m30s main=model.qnt module=example', line)

    def test_single_hold_violation_does_not_retry(self):
        self.props = self.props[:1]
        flags, _ = self.run_exhaustive([self.violation])
        self.assertEqual(flags, [['--invariants', 'first']])
        result, = self.runner.results
        self.assertEqual(result.verdict.status, 'FAIL')
        self.assertEqual(result.verdict.trace, self.violation.text)

    def test_other_exhaustive_checks_and_fault_run_separately(self):
        self.props += [{'kind': 'hold', 'name': 'temporal', 'temporal': True},
                       {'kind': 'violate', 'name': 'expected'},
                       {'kind': 'witness', 'name': 'reached'},
                       {'kind': 'hold', 'name': 'goChecked', 'go_test': 'replay'}]
        fault = {'name': 'planted', 'violates': 'first'}
        self.model['faults'] = [fault]
        observed = models.Output('Error: Invariant q_noObservation0 is violated.\n[observed] Observed reached\n', 1)
        with patch.object(self.runner, 'tree', return_value=nullcontext(self.runner.work / 'fault')) as tree:
            flags, _ = self.run_exhaustive([self.ok, self.violation, self.ok, self.violation, observed])
        tree.assert_called_once_with(self.model, fault)
        self.assertEqual(flags, [['--invariants', 'first', 'second', 'third'], ['--invariant=first'],
                                 ['--temporal=temporal'], ['--invariant=expected'],
                                 ['--no-invariant', '--observation=reached']])
        self.assertEqual([(r.property, r.fault, r.verdict.status) for r in self.runner.results],
                         [('first', '', 'PASS'), ('first', 'planted', 'PASS'), ('second', '', 'PASS'),
                          ('third', '', 'PASS'), ('temporal', '', 'PASS'), ('expected', '', 'PASS'),
                          ('reached', '', 'PASS')])


class SampledSearchTest(unittest.TestCase):
    """A sampled search that finds no trace decides nothing that TLC checks.

    Plan decision 10 (dispatch://INFRA-6551/artifact/legion-plan-md): the simulator here finds no
    trace of the expected violation, of the witness or of the planted fault, as when the shortest
    trace is longer than the simulated steps, and TLC finds each one.
    """

    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        work = Path(scratch.name)
        tools = {'QUINT': '/test/quint', 'QUINT_VERSION': '0.35.0', 'QUINT_EVALUATOR_VERSION': '0.8.0',
                 'APALACHE_VERSION': '0.62.4', 'JAVA_HOME': '/test/jre'}
        self.runner = models.Runner(work, work, tools, SimpleNamespace(depth='ci'), java=True)
        self.props = [{'kind': 'hold', 'name': 'first'}, {'kind': 'violate', 'name': 'expected'},
                      {'kind': 'witness', 'name': 'reached'}]
        self.model = {'id': 'example', 'dir': 'example', 'quint': {'main': 'model.qnt', 'module': 'example'},
                      'faults': [{'name': 'planted', 'violates': 'first'}]}
        self.simulate = {'seed': '0x51a7', 'samples': 100, 'steps': 12}
        self.exhaustive = {'workers': 1, 'heap': '2G'}

    def checker(self, args, cwd, env, timeout=None, split_stderr=False):
        tlc = 'verify' in args
        flags = args[args.index('--main') + 2:]
        if '--no-invariant' in flags:
            if tlc:
                return models.Output('Error: Invariant q_noObservation0 is violated.\n'
                                     '[observed] Observed reached (1ms).\n', 1)
            return models.Output('[not observed] No trace reached reached (5ms).\n', 1)
        names = {flag.partition('=')[2] for flag in flags if flag.startswith('--invariant=')}
        if '--invariants' in flags:
            names.update(flags[flags.index('--invariants') + 1:])
        faulted = 'fault' in Path(cwd).parts
        if tlc and ('expected' in names or (faulted and 'first' in names)):
            return models.Output(QuintVerdictTest.tlc_bad, 1)
        return models.Output(QuintVerdictTest.tlc_ok if tlc else QuintVerdictTest.ok)

    def run_quint(self, stages, depth):
        fault_tree = nullcontext(self.runner.work / 'fault')
        with patch.object(models, 'capture', side_effect=self.checker), \
                patch.object(self.runner, 'tree', return_value=fault_tree), redirect_stdout(io.StringIO()):
            self.runner.quint(self.model, self.props, stages, depth, self.runner.work)
        rows = {}
        for result in self.runner.results:
            rows.setdefault((result.property, result.fault), []).append(result.verdict.status)
        return rows, [result.line() for result in self.runner.results]

    def test_tlc_decides_what_the_simulator_did_not_find(self):
        rows, lines = self.run_quint(('simulate', 'exhaustive'),
                                     {'simulate': self.simulate, 'exhaustive': self.exhaustive})
        failing = {status for statuses in rows.values() for status in statuses} & {'FAIL', 'NORESULT', 'NOTRUN'}
        self.assertEqual(failing, set(), lines)
        for key in (('first', ''), ('expected', ''), ('reached', ''), ('first', 'planted')):
            with self.subTest(property=key[0], fault=key[1]):
                self.assertIn('PASS', rows.get(key, []), lines)

    def test_a_sampled_search_alone_passes_nothing_it_did_not_find(self):
        rows, lines = self.run_quint(('simulate',), {'simulate': self.simulate})
        for key in (('expected', ''), ('reached', ''), ('first', 'planted')):
            with self.subTest(property=key[0], fault=key[1]):
                self.assertTrue(rows.get(key), lines)
                self.assertNotIn('PASS', rows[key], lines)


class BackedSimulationTest(unittest.TestCase):
    sim_ok = models.Output(QuintVerdictTest.ok)
    tlc_ok = models.Output(QuintVerdictTest.tlc_ok)
    tlc_bad = models.Output(QuintVerdictTest.tlc_bad, 1)
    reached = models.Output('[observed] Observed reached (1ms).\n', 1)
    missed = models.Output('[not observed] No trace reached reached (3ms).\n', 1)

    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.work = Path(scratch.name)
        self.model = {'id': 'example', 'dir': 'example', 'quint': {'main': 'model.qnt', 'module': 'example'},
                      'faults': [{'name': 'planted', 'violates': 'mutex'}]}
        self.props = [QuintVerdictTest.hold, {'kind': 'violate', 'name': 'expected'},
                      {'kind': 'witness', 'name': 'reached'}]
        self.depth = {'simulate': {'seed': '0x51a7', 'samples': 100, 'steps': 12},
                      'exhaustive': {'workers': 1, 'heap': '2G', 'main': './model.qnt', 'module': 'example'}}

    def run_quint(self, outputs, *, java=True, stages=('simulate', 'exhaustive')):
        tools = {'QUINT': '/test/quint', 'QUINT_VERSION': '0.35.0', 'QUINT_EVALUATOR_VERSION': '0.8.0',
                 'APALACHE_VERSION': '0.62.4', 'JAVA_HOME': '/test/jre'}
        runner = models.Runner(self.work, self.work, tools, SimpleNamespace(depth='ci'), java=java)
        with patch.object(models, 'capture', side_effect=outputs) as capture, \
                patch.object(runner, 'tree', side_effect=lambda _, fault: nullcontext(self.work / fault['name'])), \
                redirect_stdout(io.StringIO()) as stdout:
            runner.quint(self.model, self.props, stages, self.depth, self.work)
        calls = []
        for call in capture.call_args_list:
            args, cwd, _ = call.args
            flags = args[args.index('--main') + 2:]
            calls.append((args[1], cwd.parent != self.work, flags))
        rows = [(r.check, r.property, r.fault, r.verdict.status) for r in runner.results]
        return calls, rows, stdout.getvalue().splitlines()

    def violation(self, name='mutex'):
        return models.Output(QuintVerdictTest.violated.replace('mutex', name), 1)

    def test_tlc_skips_found_witness_violation_and_caught_fault(self):
        calls, rows, _ = self.run_quint([self.sim_ok, self.violation(), self.violation('expected'),
                                        self.reached, self.tlc_ok])
        self.assertEqual(calls, [
            ('run', False, ['--invariant=mutex']), ('run', True, ['--invariant=mutex']),
            ('run', False, ['--invariant=expected']), ('run', False, ['--no-invariant', '--observation=reached']),
            ('verify', False, ['--invariants', 'mutex']),
        ])
        self.assertEqual(rows, [
            ('simulate', 'mutex', '', 'PASS'), ('simulate', 'mutex', 'planted', 'PASS'),
            ('simulate', 'expected', '', 'PASS'), ('simulate', 'reached', '', 'PASS'),
            ('exhaustive', 'mutex', '', 'PASS'),
        ])

    def test_notrun_reports_only_remaining_checks_and_job_placement(self):
        self.model['faults'].extend([{'name': 'missed', 'violates': 'mutex'},
                                     {'name': 'no-witness', 'violates': 'reached'}])
        calls, rows, lines = self.run_quint([self.sim_ok, self.violation(), self.sim_ok, self.violation('expected'),
                                            self.missed], java=False)
        self.assertTrue(all(command == 'run' for command, _, _ in calls))
        self.assertEqual(rows, [
            ('simulate', 'mutex', '', 'PASS'), ('simulate', 'mutex', 'planted', 'PASS'),
            ('simulate', 'expected', '', 'PASS'), ('exhaustive', 'mutex', '', 'NOTRUN'),
            ('exhaustive', 'mutex', 'missed', 'NOTRUN'), ('exhaustive', 'reached', '', 'NOTRUN'),
            ('exhaustive', 'reached', 'no-witness', 'NOTRUN'),
        ])
        self.assertEqual([line for line in lines if line.startswith('note:')], [
            'note: example mutex fault missed (simulate): no trace in 100 samples of 12 steps; TLC decides',
            'note: example reached simulate: no trace in 100 samples of 12 steps; TLC decides',
        ])
        for line in (line for line in lines if line.startswith('NOTRUN ')):
            self.assertIn("--node-selector 'cloud.google.com/compute-class=<a build class>' --runtime-class gvisor", line)
            self.assertIn('"Tools and Java" in tests/models/README.md', line)

    def test_simulated_hold_counterexample_still_fails(self):
        self.props = [QuintVerdictTest.hold]
        _, rows, _ = self.run_quint([self.violation(), self.tlc_ok, self.tlc_bad])
        self.assertIn(('simulate', 'mutex', '', 'FAIL'), rows)
        self.assertIn(('exhaustive', 'mutex', 'planted', 'PASS'), rows)

    def test_different_main_or_module_lets_tlc_decide_every_check(self):
        # A sampled miss still gives no verdict, but no simulated trace spares a TLC run.
        tlc_reached = models.Output('Error: Invariant q_noObservation0 is violated.\n' + self.reached.text, 1)
        for field, value in (('main', 'other.qnt'), ('module', 'other')):
            with self.subTest(field=field):
                old = self.depth['exhaustive']
                self.depth['exhaustive'] = dict(old, **{field: value})
                calls, rows, lines = self.run_quint([
                    self.sim_ok, self.violation(), self.violation('expected'), self.missed,
                    self.tlc_ok, self.tlc_bad, self.tlc_bad, tlc_reached,
                ])
                self.depth['exhaustive'] = old
                self.assertNotIn(('simulate', 'reached', '', 'FAIL'), rows)
                self.assertEqual([line for line in lines if line.startswith('note:')],
                                 ['note: example reached simulate: no trace in 100 samples of 12 steps; TLC decides'])
                self.assertEqual([row for row in rows if row[0] == 'exhaustive'], [
                    ('exhaustive', 'mutex', '', 'PASS'), ('exhaustive', 'mutex', 'planted', 'PASS'),
                    ('exhaustive', 'expected', '', 'PASS'), ('exhaustive', 'reached', '', 'PASS'),
                ])
                self.assertEqual([call for call in calls if call[0] == 'verify'], [
                    ('verify', False, ['--invariants', 'mutex']), ('verify', True, ['--invariant=mutex']),
                    ('verify', False, ['--invariant=expected']),
                    ('verify', False, ['--no-invariant', '--observation=reached']),
                ])

    def test_simulate_only_selection_does_not_defer_misses(self):
        _, rows, lines = self.run_quint([self.sim_ok, self.sim_ok, self.sim_ok, self.missed], stages=('simulate',))
        self.assertEqual(rows, [
            ('simulate', 'mutex', '', 'PASS'), ('simulate', 'mutex', 'planted', 'FAIL'),
            ('simulate', 'expected', '', 'FAIL'), ('simulate', 'reached', '', 'FAIL'),
        ])
        self.assertFalse(any(line.startswith('note:') for line in lines))

    def test_temporal_property_and_fault_run_in_tlc(self):
        self.props = [{'kind': 'hold', 'name': 'always', 'temporal': True}]
        self.model['faults'][0]['violates'] = 'always'
        violation = models.Output('Error: Temporal property q_temporalProps was violated.\n', 1)
        calls, rows, _ = self.run_quint([self.tlc_ok, violation])
        self.assertEqual(calls, [('verify', False, ['--temporal=always']), ('verify', True, ['--temporal=always'])])
        self.assertEqual(rows, [('exhaustive', 'always', '', 'PASS'), ('exhaustive', 'always', 'planted', 'PASS')])

    def test_tlc_checks_fault_when_simulation_found_the_unpatched_witness_only(self):
        self.props = [self.props[-1]]
        self.model['faults'] = [{'name': 'planted', 'violates': 'reached'}]
        tlc_missed = models.Output(self.tlc_ok.text + '[not observed] No reachable state satisfies reached (4ms).\n')
        calls, rows, _ = self.run_quint([self.reached, self.missed, tlc_missed])
        self.assertEqual([(command, faulted) for command, faulted, _ in calls],
                         [('run', False), ('run', True), ('verify', True)])
        self.assertEqual(rows, [('simulate', 'reached', '', 'PASS'), ('exhaustive', 'reached', 'planted', 'PASS')])

    def test_witness_reached_in_faulted_model_fails_without_tlc(self):
        self.props = [self.props[-1]]
        self.model['faults'] = [{'name': 'planted', 'violates': 'reached'}]
        calls, rows, _ = self.run_quint([self.reached, self.reached])
        self.assertEqual([(command, faulted) for command, faulted, _ in calls], [('run', False), ('run', True)])
        self.assertEqual(rows, [('simulate', 'reached', '', 'PASS'), ('simulate', 'reached', 'planted', 'FAIL')])

    def test_noresult_in_simulation_remains_a_failure(self):
        self.props = [self.props[-1]]
        for output in (models.Output(self.missed.text, problem='timed out after 600s'),
                       models.Output('', problem='checker output is not UTF-8'),
                       models.Output('Fetching Rust evaluator\n' + self.missed.text)):
            with self.subTest(output=output):
                _, rows, lines = self.run_quint([output], java=False)
                self.assertEqual(rows, [('simulate', 'reached', '', 'NORESULT'),
                                        ('exhaustive', 'reached', '', 'NOTRUN')])
                self.assertFalse(any(line.startswith('note:') for line in lines))


class TlcRunCountTest(unittest.TestCase):
    def test_fixture_run_count_depends_on_stages(self):
        fixture = next(m for m in models.load_manifest(models.ROOT)['models'] if m['id'] == 'fixture')
        for name in ('ci', 'deep'):
            with self.subTest(depth=name):
                depth = fixture['depths'][name]
                self.assertEqual(models.tlc_run_count(fixture, depth, models.STAGES['quint']), 1)
                self.assertEqual(models.tlc_run_count(fixture, depth, ('exhaustive',)), 3)
                self.assertEqual(models.tlc_run_count(fixture, depth, ('simulate',)), 0)
                self.assertEqual(models.tlc_run_count(fixture, {}, ('exhaustive',)), 0)

    def test_simulation_does_not_displace_temporal_faults(self):
        model = {
            'quint': {'main': 'model.qnt', 'module': 'example'},
            'properties': [{'kind': 'hold', 'name': 'always', 'temporal': True},
                           {'kind': 'witness', 'name': 'reached'}],
            'faults': [{'violates': 'always'}, {'violates': 'always'}, {'violates': 'reached'}],
        }
        depth = {'exhaustive': {'workers': 1, 'heap': '2G'},
                 'simulate': {'steps': 12, 'samples': 10000, 'seed': '0x51a7'}}
        self.assertEqual(models.tlc_run_count(model, depth, models.STAGES['quint']), 3)
        self.assertEqual(models.tlc_run_count(model, depth, ('exhaustive',)), 5)


class JobManifestTest(unittest.TestCase):
    def test_job_prints_manifest_with_packages_and_placement(self):
        sha = '0' * 40
        image = models.JOB_IMAGE
        with redirect_stdout(io.StringIO()) as stdout:
            status = models.main(['job', 'fixture', '--depth', 'ci', '--stage', 'exhaustive',
                                  '--image', image, '--commit', sha, '--node-selector', 'pool=build',
                                  '--node-selector', 'kubernetes.io/os=linux', '--runtime-class', 'gvisor',
                                  '--label', 'purpose=verify', '--label', 'visibility=public'])
        self.assertEqual(status, 0)
        job = json.loads(stdout.getvalue())
        self.assertEqual(job['metadata'], {'generateName': 'model-fixture-'})
        spec = job['spec']
        self.assertEqual((spec['backoffLimit'], spec['activeDeadlineSeconds'], spec['ttlSecondsAfterFinished']),
                         (0, 7200, 86400))
        template = spec['template']
        self.assertEqual(template['metadata']['labels'], {'app.kubernetes.io/name': 'formal-model',
                                                          'purpose': 'verify', 'visibility': 'public'})
        pod = template['spec']
        self.assertEqual(pod['nodeSelector'], {'pool': 'build', 'kubernetes.io/os': 'linux'})
        self.assertEqual(pod['runtimeClassName'], 'gvisor')
        self.assertEqual((pod['activeDeadlineSeconds'], pod['terminationGracePeriodSeconds']), (7200, 30))
        self.assertIs(pod['automountServiceAccountToken'], False)
        self.assertNotIn('serviceAccountName', pod)
        container, = pod['containers']
        self.assertEqual(container['image'], image)
        self.assertEqual(container['args'], [sha, 'fixture', 'ci'])
        self.assertEqual(container['resources']['requests'], {'cpu': '1', 'memory': '4097Mi'})
        setup = container['command'][2].splitlines()
        self.assertEqual(setup[:2], ['apt-get update',
                                     'apt-get install -y --no-install-recommends '
                                     'python3 python3-yaml git curl ca-certificates patch'])

    def test_job_deadline_increases_with_timeout(self):
        fixture = next(m for m in models.load_manifest(models.ROOT)['models'] if m['id'] == 'fixture')
        for timeout, expected in (('1h', 12600), ('1h1ms', 12601)):
            with self.subTest(timeout=timeout):
                fixture['depths']['ci']['exhaustive']['timeout'] = timeout
                spec = models.job_manifest(fixture, 'ci', models.JOB_IMAGE, '0' * 40)['spec']
                self.assertEqual(spec['activeDeadlineSeconds'], expected)
                self.assertEqual(spec['template']['spec']['activeDeadlineSeconds'], expected)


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

    def test_the_summary_names_each_verdict(self):
        rows = [
            models.Result('fixture', 'mutex', 'simulate', models.Verdict('PASS', 'invariant holds'), 'quint'),
            models.Result('fixture', 'bothEntered', 'simulate', models.Verdict('FAIL', 'no trace reached'),
                          'quint', property_kind='witness'),
            models.Result('fixture', 'mutex', 'exhaustive', models.Verdict('NOTRUN', 'Java is disabled'), 'tlc'),
            models.Result('airlock', 'lockAgrees', 'go-tests', models.Verdict('NORESULT', 'build failed'), 'Go'),
            models.Result('fixture', 'mutex', 'simulate', models.Verdict('PASS', 'counterexample found\nseed 1'),
                          'quint', fault='unguarded'),
            models.Result('fixture', 'mutex', 'exhaustive', models.Verdict('NOTRUN', 'Java is disabled'),
                          'tlc', fault='unguarded'),
        ]
        with tempfile.TemporaryDirectory() as scratch:
            path = Path(scratch) / 'summary.md'
            models.write_summary(path, rows)
            self.assertEqual(path.read_text().splitlines(), [
                '## Formal models', '',
                '- `fixture` / `mutex` (simulate): **PASS** — invariant holds',
                '- `fixture` / witness `bothEntered` (simulate): **FAIL** — no trace reached',
                '- `fixture` / `mutex` (exhaustive): **NOTRUN** — Java is disabled',
                '- `airlock` / `lockAgrees` (go-tests): **NORESULT** — build failed',
                '- `fixture` / `mutex` (simulate, fault `unguarded` caught): **PASS** — counterexample found seed 1',
                '- `fixture` / `mutex` (exhaustive, fault `unguarded`): **NOTRUN** — Java is disabled',
            ])


class ChangedSinceTest(unittest.TestCase):
    def setUp(self):
        data = json.loads((models.ROOT / models.MANIFEST).read_text())
        self.catalog = {m['id']: m for m in data['models']}
        compiled = {
            './modelreplay/fixturelock': {'packages/envoy/modelreplay',
                                          'packages/envoy/modelreplay/fixturelock'},
            './checks': {'products/app/checks', 'products/app/library'},
        }
        mock = patch.object(models, 'go_test_dirs', side_effect=lambda root, test: compiled[test['package']])
        mock.start()
        self.addCleanup(mock.stop)
        replacements = patch.object(models, 'go_module_replacements', return_value=set())
        replacements.start()
        self.addCleanup(replacements.stop)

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
        with patch.object(models, 'go_test_dirs', side_effect=RuntimeError('go list failed')), redirect_stderr(err):
            selected = models.select_changed([self.catalog['fixture']], ['unknown.go'])
        self.assertEqual(selected, [self.catalog['fixture']])
        self.assertIn('Selecting fixture: the Go packages its tests compile are unknown: go list failed', err.getvalue())


if __name__ == '__main__':
    unittest.main()
