import json
import shutil
import tempfile
import unittest
from pathlib import Path

import proof

PARENT = 'a' * 40
CANDIDATE = 'c' * 40
NAMESPACE = 'pid:[4026531836]'
START = 10**12
SECOND = 10**9
PACKAGE = 'github.com/sjawhar/legion/daemon/internal/daemon'


def at(seconds):
    return START + round(seconds * SECOND)


def event(name, seconds, **with_):
    line = {'event': name, 'mono_ns': at(seconds), 'pid': 100}
    if with_:
        line['with'] = with_
    return line


def good_trace(revision, visible=3100):
    trace = [
        event('binary_timer_started', 0, timeout='1m0s'),
        event('binary_deadline', 60),
        event('cutoff', 45, before_deadline='15s'),
        event('namespace', 0.001, pid_namespace=NAMESPACE, visible_processes=visible),
        event('test_executable', 0.001, revision=revision, go='go1.27.5'),
        event('first_act_host_started', 0.002, op='workspace', bound_deadline_mono_ns=at(1.002)),
        event('store_lock_taken', 0.4, n=1),
        event('stopped_helper_watched', 0.401, pid=200),
        event('stopped_helper_stopped', 0.41, seen_by='waitid'),
        event('second_act_host_started', 0.42, op='workspace'),
        event('first_operation_ended', 1.003, bound_op='workspace', bound='1s', cause='bound'),
        event('end_process_started', 1.7),
        event('end_started', 1.75, session=200),
        event('stopped_helper_exited', 2.5, state='killed'),
        event('end_returned', 2.52, session=200, error=''),
        event('end_answered', 2.52),
        event('stopped_helper_reaped', 2.5301, unreaped_at_mono_ns=at(2.5299)),
        event('first_act_host_returned', 2.5302, error='bound'),
        event('store_lock_released', 2.5303, n=1),
        event('first_act_answered', 2.5304, error='bound'),
        event('store_lock_taken', 2.5305, n=2),
        event('store_lock_released', 2.534, n=2),
        event('second_act_answered', 2.54, error='<nil>'),
        event('namespace_at_end', 2.541, pid_namespace=NAMESPACE, visible_processes=visible),
    ]
    for round_ in range(3):
        for index, style in enumerate(proof.PASS_STYLES):
            trace.append(event('proc_pass', 2.6 + round_ * 0.1 + index * 0.01, style=style, entries=visible, ns=30_000_000))
    return trace


def go_log(package, tests, ends=None, output=()):
    ends = ends or {}
    lines = [{'Action': 'start', 'Package': package}]
    for test in tests:
        lines.append({'Action': 'run', 'Package': package, 'Test': test})
        lines.extend({'Action': 'output', 'Package': package, 'Test': test, 'Output': text} for text in output)
        lines.append({'Action': ends.get(test, 'pass'), 'Package': package, 'Test': test, 'Elapsed': 2.6})
    lines.append({'Action': 'pass', 'Package': package, 'Elapsed': 3.1})
    return lines


def sample(visible=3100):
    return {'pid_namespace': NAMESPACE, 'visible_processes': visible, 'load': [20.0, 18.0, 17.0], 'mono_ns': START - SECOND,
            'wall': '2027-01-02T12:00:00.000+00:00'}


def write_lines(path, lines):
    path.write_text(''.join(json.dumps(line) + '\n' for line in lines))


def build(directory):
    runs = []
    for role, label in [('parent', 'parent'), ('candidate', 'candidate-1'), ('candidate', 'candidate-2'), ('candidate', 'candidate-3')]:
        revision = PARENT if role == 'parent' else CANDIDATE
        write_lines(directory / f'{label}.json', go_log(PACKAGE, [proof.TEST]))
        write_lines(directory / f'{label}.trace.jsonl', good_trace(revision))
        runs.append({'label': label, 'argv': proof.EXACT, 'exit': 0, 'elapsed_s': 9.0, 'before': sample(), 'after': sample(),
                     'log': f'{label}.json', 'stderr': f'{label}.stderr', 'worktree': role, 'kind': 'stopped_helper',
                     'tests': [proof.TEST], 'trace': f'{label}.trace.jsonl'})
    for label, package, tests in proof.ACCOMPANYING:
        output = ()
        if package == './cmd/legion':
            output = [f'    pane_host_end_test.go:188: the installed command says "legion (devel) commit {CANDIDATE}", sha256 00\n']
        write_lines(directory / f'{label}.json', go_log(package, tests, output=output))
        argv = ['go', 'test', '-p', '2', '-count=1', '-timeout=3m', '-json', '-run', '^(' + '|'.join(tests) + ')$', package]
        runs.append({'label': label, 'argv': argv, 'exit': 0, 'elapsed_s': 20.0, 'before': sample(), 'after': sample(),
                     'log': f'{label}.json', 'stderr': f'{label}.stderr', 'worktree': 'candidate', 'kind': 'accompanying', 'tests': tests})
    manifest = {'check': proof.CHECK, 'driver': 1, 'exact': proof.EXACT, 'go': 'go version go1.27.5 linux/amd64',
                'worktrees': {'parent': {'head': PARENT, 'changed': []}, 'candidate': {'head': CANDIDATE, 'changed': []}},
                'installed_command': {'version': f'legion (devel) commit {CANDIDATE}', 'revision': CANDIDATE, 'sha256': '00'},
                'idle_processes': {'pgid': 1, 'members': 3007, 'visible_before': 90, 'visible_full': 3100}, 'runs': runs}
    (directory / 'manifest.json').write_text(json.dumps(manifest, indent=2) + '\n')


def read_lines(path):
    return [json.loads(line) for line in path.read_text().splitlines() if line.strip()]


LOAD = {'hold': True, 'idle_processes': 25000, 'cpus': 16, 'burners_per_cpu': 1.0, 'burners': 16, 'burner_nice': 0, 'test_nice': 19}


def held(trace, visible=25100):
    return trace + [event('held', 0.002, until='x.release'),
                    event('released', 0.003, pid_namespace=NAMESPACE, visible_processes=visible, run_ns=100, wait_ns=0, loadavg='20.0 18.0 17.0')]


def loaded(directory, change=lambda label, load: load):
    path = directory / 'manifest.json'
    manifest = json.loads(path.read_text())
    for run in manifest['runs']:
        if run['kind'] == 'stopped_helper':
            run['load'] = change(run['label'], dict(LOAD))
            run['marks'] = {'burners': {'mono_ns': at(0.42)}, 'burners_stopped': {'mono_ns': at(50)}}
            trace = directory / run['trace']
            write_lines(trace, held(read_lines(trace)))
    path.write_text(json.dumps(manifest))


class TheProofDriver(unittest.TestCase):
    def setUp(self):
        self.directory = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.directory)
        build(self.directory)

    def manifest(self, change):
        path = self.directory / 'manifest.json'
        manifest = json.loads(path.read_text())
        change(manifest)
        path.write_text(json.dumps(manifest))

    def lines(self, name, change):
        path = self.directory / name
        write_lines(path, change(read_lines(path)))

    def refused(self, because):
        with self.assertRaises(proof.Refusal) as refused:
            proof.check(self.directory)
        self.assertIn(because, str(refused.exception))
        self.assertEqual(proof.check_and_report(self.directory), 1)

    def test_a_good_proof_passes(self):
        report = proof.check(self.directory)
        self.assertEqual(sorted(report['runs']), ['candidate-1', 'candidate-2', 'candidate-3', 'parent'])
        self.assertEqual({run['result'] for run in report['runs'].values()}, {'PASS'})
        self.assertAlmostEqual(report['runs']['candidate-1']['expiry_to_acquisition_s'], 1.5275)
        self.assertEqual(report['parent_control'], 'not shown: the parent took the store lock back before the cutoff')
        self.assertEqual(proof.check_and_report(self.directory), 0)

    def test_an_omitted_result_is_refused(self):
        self.lines('candidate-2.json', lambda lines: [line for line in lines if not (line.get('Test') == proof.TEST and line['Action'] == 'pass')])
        self.refused('candidate-2: TestAStoppedHelperHoldsTheStoreLockOnlyToItsBound has no result: an omitted result')

    def test_an_omitted_accompanying_result_is_refused(self):
        self.lines('accompanying-paneuser.json', lambda lines: [line for line in lines if not (
            line.get('Test') == 'TestHostReapsWhatItStartedWhereTheEndOfAHelperFails' and line['Action'] == 'pass')])
        self.refused('accompanying-paneuser: TestHostReapsWhatItStartedWhereTheEndOfAHelperFails has no result: an omitted result')

    def test_too_few_runs_are_refused(self):
        self.manifest(lambda manifest: manifest['runs'].pop(3))
        self.refused("the wrong number of runs: {'parent': 1, 'candidate': 2}")

    def test_too_many_runs_are_refused(self):
        self.manifest(lambda manifest: manifest['runs'].append(dict(manifest['runs'][1], label='candidate-4')))
        self.refused("the wrong number of runs: {'parent': 1, 'candidate': 4}")

    def test_incomplete_observer_events_are_refused(self):
        self.lines('candidate-1.trace.jsonl', lambda trace: [line for line in trace if line['event'] != 'stopped_helper_reaped'])
        self.refused("candidate-1: the observer's events are incomplete: missing ['stopped_helper_reaped']")

    def test_a_missing_trace_is_refused(self):
        (self.directory / 'candidate-2.trace.jsonl').unlink()
        self.refused('candidate-2: the test wrote no trace to candidate-2.trace.jsonl')

    def test_one_skip_is_refused(self):
        self.lines('candidate-3.json', lambda lines: [dict(line, Action='skip') if line.get('Test') == proof.TEST and line['Action'] == 'pass' else line
                                                      for line in lines])
        self.refused('candidate-3: TestAStoppedHelperHoldsTheStoreLockOnlyToItsBound was skipped')

    def test_a_timeout_is_refused(self):
        def timed_out(lines):
            kept = [line for line in lines if line['Action'] not in ('pass', 'fail')]
            return kept + [{'Action': 'output', 'Package': PACKAGE, 'Output': 'panic: test timed out after 1m0s\n'},
                           {'Action': 'fail', 'Package': PACKAGE, 'Test': proof.TEST, 'Elapsed': 60.0},
                           {'Action': 'fail', 'Package': PACKAGE, 'Elapsed': 60.1}]
        self.lines('candidate-3.json', timed_out)
        self.refused('candidate-3: the test binary timed out')

    def test_an_empty_sample_is_refused(self):
        self.lines('candidate-2.json', lambda lines: [
            {'Action': 'start', 'Package': PACKAGE}, {'Action': 'output', 'Package': PACKAGE, 'Output': 'testing: warning: no tests to run\n'},
            {'Action': 'pass', 'Package': PACKAGE, 'Elapsed': 0.1}])
        self.refused('candidate-2: an empty sample: no test ran')

    def test_an_otherwise_good_trace_with_a_late_second_take_is_refused(self):
        def late(trace):
            for line in trace:
                if line['event'] in ('store_lock_released', 'store_lock_taken') and line['with']['n'] == 2 or \
                        line['event'] == 'store_lock_released' and line['with']['n'] == 1:
                    line['mono_ns'] += 50 * SECOND
            return trace
        self.lines('candidate-1.trace.jsonl', late)
        self.refused("candidate-1: an otherwise good trace with ['the second act took the store lock', 'the second act let go of it'] after the cutoff")

    def test_a_helper_reaped_only_after_the_cutoff_is_refused(self):
        def zombie(trace):
            for line in trace:
                if line['event'] == 'stopped_helper_reaped':
                    line['mono_ns'] += 50 * SECOND
            return trace
        self.lines('candidate-2.trace.jsonl', zombie)
        self.refused("candidate-2: an otherwise good trace with ['the stopped helper was reaped'] after the cutoff")

    def test_another_test_executable_revision_is_refused(self):
        self.lines('candidate-1.trace.jsonl', lambda trace: [dict(line, **{'with': dict(line['with'], revision='')}) if line['event'] == 'test_executable' else line
                                                             for line in trace])
        self.refused(f"candidate-1: the test executable says revision '', want {CANDIDATE}")

    def test_an_installed_command_of_no_recorded_revision_is_refused(self):
        self.lines('accompanying-legion.json', lambda lines: [line for line in lines if 'installed command' not in line.get('Output', '')])
        self.refused(f'accompanying-legion: no record that the installed command is at {CANDIDATE}')

    def test_runs_in_two_namespaces_are_refused(self):
        self.lines('candidate-3.trace.jsonl', lambda trace: [dict(line, **{'with': dict(line['with'], pid_namespace='pid:[1]')}) if line['event'] == 'namespace' else line
                                                             for line in trace])
        self.refused("the runs were not in one process namespace: ['pid:[1]', 'pid:[4026531836]']")

    def test_runs_of_no_comparable_process_count_are_refused(self):
        self.lines('candidate-3.trace.jsonl', lambda trace: [dict(line, **{'with': dict(line['with'], visible_processes=90)}) if line['event'] == 'namespace' else line
                                                             for line in trace])
        self.refused('the runs saw process counts [3100, 3100, 3100, 90], which are not comparable')

    def test_a_command_other_than_the_exact_one_is_refused(self):
        self.manifest(lambda manifest: manifest['runs'][2].update(argv=[word for word in proof.EXACT if word != '-count=1']))
        self.refused('candidate-2: ran')

    def test_a_parent_that_misses_the_cutoff_shows_the_control(self):
        self.lines('parent.json', lambda lines: [dict(line, Action='fail') if line.get('Test') == proof.TEST and line['Action'] == 'pass' else line
                                                 for line in lines])

        def missed(trace):
            kept = [line for line in trace if line['event'] in ('binary_deadline', 'cutoff') or line['mono_ns'] <= at(1.75) and line['event'] != 'proc_pass']
            return kept + [event('missed_at_cutoff', 45.0001, store_lock_held=True, takes=1, releases=0)]
        self.lines('parent.trace.jsonl', missed)
        report = proof.check(self.directory)
        self.assertEqual(report['runs']['parent']['result'], 'FAIL')
        self.assertEqual(report['parent_control'], 'shown: the parent missed the cutoff')

    def test_a_parent_failure_with_no_missed_event_is_refused(self):
        self.lines('parent.json', lambda lines: [dict(line, Action='fail') if line.get('Test') == proof.TEST and line['Action'] == 'pass' else line
                                                 for line in lines])
        self.refused('parent: the parent failed with no missed event at the cutoff')

    def test_a_good_held_proof_under_load_passes(self):
        loaded(self.directory)
        report = proof.check(self.directory)
        self.assertEqual(report['runs']['parent']['visible_processes'], 25100)
        self.assertEqual(report['load'], LOAD)

    def test_runs_of_different_load_settings_are_refused(self):
        loaded(self.directory, lambda label, load: dict(load, burners=32) if label == 'parent' else load)
        self.refused('the runs did not share one load setting')

    def test_burners_that_stopped_before_the_outcome_are_refused(self):
        loaded(self.directory)
        path = self.directory / 'manifest.json'
        manifest = json.loads(path.read_text())
        next(run for run in manifest['runs'] if run['label'] == 'candidate-2')['marks']['burners_stopped'] = {'mono_ns': at(2.0)}
        path.write_text(json.dumps(manifest))
        self.refused("candidate-2: the burners ran from +0.420s to +2.000s, not from before the stopped helper's bound ended at +1.003s "
                     'to the outcome at +2.541s')

    def test_a_held_run_that_was_never_released_is_refused(self):
        loaded(self.directory)
        self.lines('candidate-1.trace.jsonl', lambda trace: [line for line in trace if line['event'] != 'released'])
        self.refused("candidate-1: the observer's events are incomplete: missing ['released']")

    def test_a_release_before_the_idle_processes_were_in_place_is_refused(self):
        loaded(self.directory)
        self.lines('candidate-3.trace.jsonl', lambda trace: [dict(line, **{'with': dict(line['with'], visible_processes=3000)})
                                                             if line['event'] == 'released' else line for line in trace])
        self.refused('candidate-3: the test was released with 3000 visible processes, fewer than the 25000 idle processes the run names')

    def test_product_files_in_a_worktree_are_refused(self):
        self.assertTrue(proof.test_file('packages/daemon/internal/daemon/paneacts_bound_test.go'))
        self.assertTrue(proof.test_file('packages/daemon/internal/paneuser/paneusertest/trace.go'))
        self.assertFalse(proof.test_file('packages/daemon/internal/paneuser/end_linux.go'))
        self.assertFalse(proof.test_file('packages/daemon/internal/latest/x.go'))


if __name__ == '__main__':
    unittest.main()
