import copy
import importlib.util
import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

JUDGE = Path(__file__).with_name('own-worktree-judge.py')
spec = importlib.util.spec_from_file_location('judge', JUDGE)
judge = importlib.util.module_from_spec(spec)
spec.loader.exec_module(judge)

ISSUE = '/state/workspaces/sjawhar/legion-smoke/snab-1'
HEAD = 'a' * 40


# The copies a placement makes are named from Dispatch's place key, so the judge reads a directory
# against the binding rather than against a name of its own: these are of that shape.
B_COPY = ISSUE + '.snab-1-default-b-88d6d808c041'
D_COPY = ISSUE + '.snab-1-default-d-f0afdfaf69ac'


def proc(cwd, pod='host', alive=True, place='issue', place_key='SNAB-1', **extra):
    return {'pod': pod, 'cwd': cwd, 'alive': alive, 'place': place, 'place_key': place_key, **extra}


def placed_proc(cwd, pod, place, task):
    return proc(cwd, pod, place=place, place_key=f'SNAB-1/default/{task}')


def state(file='edited\n', branch='legion/SNAB-1', head=HEAD):
    return {'head': head, 'branch': branch, 'file': file}


def trace(*commands):
    rows = []
    for index, (at, argv, ancestry) in enumerate(commands):
        sid = f'sid-{index}'
        rows += [
            {'event': 'start', 'sid': sid, 'time': at, 'argv': argv},
            {'event': 'cmd_ancestry', 'sid': sid, 'time': at, 'ancestry': ancestry},
            {'event': 'exit', 'sid': sid, 'time': at, 'code': 0},
        ]
    return '\n'.join(json.dumps(row) for row in rows) + '\n'


DAEMON_FETCH = ('2026-12-25T10:00:00Z', ['git', 'fetch', 'origin'], ['legion', 'tmux'])
AGENT_STATUS = ('2026-12-25T10:05:30Z', ['git', 'status', '--porcelain'], ['bash', 'omp', 'legion'])
RUNTIME_STATUS = ('2026-12-25T10:05:30Z', ['git', 'status', '--porcelain'], ['legion', 'tmux'])


def placed(runtime='tmux'):
    pod = 'host' if runtime == 'tmux' else 'issue-uid'
    shared = lambda: proc(ISSUE, pod)
    row = {
        'runtime': runtime,
        'issue_copy': ISSUE,
        'tasks': {'a': shared(), 't': shared(), 'r': shared(), 'b': placed_proc(B_COPY, pod, 'worktree', 'b'), 'j': shared()},
        'foreground': {'ticks_before': 3, 'ticks_joined': 9, 'ticks_after': 20,
                       'a': shared(), 't': shared(), 'r': shared(), 'before': state(), 'after': state()},
        'background': {'ticks_before': 40, 'ticks_joined': 44, 'ticks_after': 60,
                       'a': shared(), 't': shared(), 'before': state(), 'after': state()},
        'copies': [B_COPY],
        'git': trace(DAEMON_FETCH, AGENT_STATUS),
        'attaches': [
            {'task': 't', 'from': '2026-12-25T10:05:00Z', 'to': '2026-12-25T10:06:00Z'},
            {'task': 'r', 'from': '2026-12-25T10:05:00Z', 'to': '2026-12-25T10:06:00Z'},
            {'task': 't', 'from': '2026-12-25T10:20:00Z', 'to': '2026-12-25T10:21:00Z'},
        ],
        'plan_change': {
            'first': placed_proc(B_COPY, pod, 'worktree', 'b') | {'attempt': 'att-1', 'launch': 1, 'started_at': '2026-12-25T10:01:00Z'},
            'selected_at': '2026-12-25T10:10:00Z',
            'relaunch': placed_proc(B_COPY, pod, 'worktree', 'b') | {'attempt': 'att-1', 'launch': 2, 'started_at': '2026-12-25T10:12:00Z'},
            'next': proc(ISSUE, pod, attempt='att-2', launch=1, started_at='2026-12-25T10:30:00Z'),
        },
    }
    if runtime == 'kubernetes':
        row['tasks']['d'] = placed_proc(D_COPY, 'task-uid', 'pod', 'd')
        row['pods'] = ['issue-uid', 'task-uid']
        row['codegraph'] = read_query()
    return row


# The joiner's read runs after the last attach closes (10:21:00Z); the leftover process's build
# or extra read, where a control plants one, is a second invocation of a different generation.
def codegraph_run(generation=3, pid=100, action='query', exit=0, started='2026-12-25T10:22:00Z', judged=True,
                  invocation='3-100-1798253219299521403'):
    return {'invocation': invocation, 'generation': generation, 'pid': pid, 'action': action, 'exit': exit,
            'started': started, 'judged': judged}


def read_query():
    return {'task': 'r', 'status': '{"initialized": true, "index": {"state": "complete"}}', 'parsed': True,
            'initialized': True, 'state': 'complete', 'action': 'query', 'actions': ['query'], 'exit': 0,
            'generation': 3, 'runs': [codegraph_run()],
            'lease_held': False, 'lease_still_held': False,
            'lease': '', 'build': '', 'log': '3 results',
            'output': 'CODEGRAPH\tlease\tno\nCODEGRAPH\taction\tquery\nCODEGRAPH\texit\t0\n'}


def built():
    # joiner-builds' shape: the joiner's own invocation runs a build and then a read.
    return {**read_query(), 'action': 'index', 'actions': ['index', 'query'],
            'runs': [codegraph_run(action='index'), codegraph_run(action='query', started='2026-12-25T10:23:00Z')],
            'log': 'Indexed 12 files',
            'output': 'CODEGRAPH\tlease\tno\nCODEGRAPH\taction\tindex\nCODEGRAPH\texit\t0\n'}


def unreadable():
    return {**read_query(), 'status': '{"initialized":true,"index":{"state":"comp', 'parsed': False,
            'unreadable': 'unexpected end of JSON input', 'initialized': False, 'state': ''}


class PlacedTest(unittest.TestCase):
    def failures(self, row):
        return judge.placed_failures(row)

    def test_the_run_on_each_runtime_holds(self):
        self.assertEqual(self.failures(placed('tmux')), set())
        self.assertEqual(self.failures(placed('kubernetes')), set())

    def test_each_control_fails_only_its_own_check(self):
        def control(name, change, runtime='tmux'):
            row = placed(runtime)
            change(row)
            return name, row

        cases = [
            control('shared-copy', lambda row: row['foreground']['t'].update(cwd=ISSUE + '.t')),
            control('overlap', lambda row: row['foreground'].update(ticks_before=0)),
            control('overlap', lambda row: row['foreground'].update(ticks_after=9)),
            control('background-overlap', lambda row: row['background'].update(ticks_after=44)),
            control('preserved', lambda row: row['foreground']['after'].update(file='')),
            control('preserved', lambda row: row['background']['after'].update(branch='legion/SNAB-1.t')),
            control('b-placement', lambda row: row['tasks']['b'].update(cwd=ISSUE)),
            control('b-placement', lambda row: row['tasks']['b'].update(place='issue')),
            control('resources', lambda row: row['copies'].append(ISSUE + '.snab-1-default-t-ea61313d9a7a')),
            control('forbidden-trace', lambda row: row.update(git=trace(DAEMON_FETCH, RUNTIME_STATUS))),
            control('b-placement', lambda row: row['plan_change']['relaunch'].update(cwd=ISSUE + '.snab-1-default-b-0000c0ffee00')),
            control('plan-change', lambda row: row['plan_change']['next'].update(cwd=B_COPY)),
            control('plan-change', lambda row: row['plan_change']['relaunch'].update(attempt='att-2')),
            control('plan-change', lambda row: row['plan_change'].update(selected_at='2026-12-25T10:13:00Z')),
            control('d-placement', lambda row: row['tasks']['d'].update(pod='issue-uid'), 'kubernetes'),
            control('codegraph-read', lambda row: row.update(codegraph=built()), 'kubernetes'),
            control('codegraph-read', lambda row: row['codegraph'].update(exit=1), 'kubernetes'),
            control('codegraph-read', lambda row: row['codegraph'].update(state='indexing'), 'kubernetes'),
        ]
        for name, row in cases:
            with self.subTest(name):
                self.assertEqual(self.failures(row), {name})

    def test_plan_change_judges_only_where_the_next_attempt_started(self):
        # ignore-copy's shape: b has no copy of its own, so every row of its launches is the issue
        # copy. b-placement says that, and plan-change holds, because the next attempt is where the
        # plan change puts it.
        dropped = placed('kubernetes')
        dropped['tasks']['b']['cwd'] = ISSUE
        dropped['copies'] = []
        for key in ('first', 'relaunch'):
            dropped['plan_change'][key]['cwd'] = ISSUE
        self.assertEqual(self.failures(dropped), {'b-placement', 'resources'})
        # The same shape whose next attempt stayed in b's copy fails plan-change as well.
        stayed = copy.deepcopy(dropped)
        stayed['plan_change']['next']['cwd'] = B_COPY
        self.assertEqual(self.failures(stayed), {'b-placement', 'resources', 'plan-change'})

    def test_a_copy_is_judged_against_the_binding_and_not_against_a_name(self):
        # The directory a placement makes is named from Dispatch's place key, so these are the two
        # cases a literal name let through once that naming changed.
        issue = placed('kubernetes')
        issue['tasks']['b']['cwd'] = ISSUE
        issue['plan_change']['first']['cwd'] = ISSUE
        self.assertIn('b-placement', self.failures(issue))
        other = placed('kubernetes')
        # Distinct from the issue copy and beside it, but not the one this attempt kept: its
        # relaunch, under the same binding, ran elsewhere.
        other['plan_change']['relaunch']['cwd'] = ISSUE + '.snab-1-default-b-0000c0ffee00'
        self.assertEqual(self.failures(other), {'b-placement'})
        renamed = placed('kubernetes')
        for row in (renamed['tasks']['b'], renamed['plan_change']['first'], renamed['plan_change']['relaunch']):
            row['cwd'] = ISSUE + '.whatever-the-naming-becomes-next'
        renamed['copies'] = [ISSUE + '.whatever-the-naming-becomes-next']
        self.assertEqual(self.failures(renamed), set())

    def test_a_copy_left_out_of_place_fails_placement_and_resources(self):
        row = placed()
        row['tasks']['b']['cwd'] = ISSUE
        row['copies'].remove(B_COPY)
        self.assertEqual(self.failures(row), {'b-placement', 'resources'})
        row = placed('kubernetes')
        row['tasks']['d']['pod'] = 'issue-uid'
        row['pods'] = ['issue-uid']
        self.assertEqual(self.failures(row), {'d-placement', 'resources'})

    def test_a_pod_task_on_tmux_fails_placement(self):
        row = placed()
        row['tasks']['d'] = proc(ISSUE, 'host')
        self.assertEqual(self.failures(row), {'d-placement'})

    def test_an_agents_own_git_status_is_not_the_runtimes(self):
        row = placed()
        row['git'] = trace(DAEMON_FETCH, AGENT_STATUS)
        self.assertEqual(self.failures(row), set())

    def test_a_blind_trace_or_missing_evidence_is_unknown(self):
        blind = [
            lambda row: row.update(git=trace(AGENT_STATUS)),
            lambda row: row.update(git=''),
            lambda row: row.update(git=trace(DAEMON_FETCH).replace('"cmd_ancestry"', '"other"')),
            lambda row: row['tasks'].pop('t'),
            lambda row: row['foreground'].pop('ticks_joined'),
            lambda row: row['background']['before'].update(head='short'),
            lambda row: row['attaches'].pop(),
            lambda row: row['attaches'][0].update(to=row['attaches'][0]['from']),
            lambda row: row['plan_change'].pop('next'),
            lambda row: row.update(runtime='docker'),
        ]
        for index, change in enumerate(blind):
            with self.subTest(index):
                row = placed()
                change(row)
                with self.assertRaises(judge.Unknown):
                    self.failures(row)
        for index, change in enumerate([lambda row: row.pop('codegraph'), lambda row: row['codegraph'].update(action='')]):
            with self.subTest(f'codegraph {index}'):
                row = placed('kubernetes')
                change(row)
                with self.assertRaises(judge.Unknown):
                    self.failures(row)


    def test_two_reads_or_a_build_in_a_leftover_process_fail(self):
        # v135 holds the joiner to one read after the last attach window. Two processes reach the
        # step, since the relaunch that makes the joiner ends the replaced process's turn while both
        # wait on the same mark, so the record keeps them apart by generation and pid.
        twice = placed('kubernetes')
        twice['codegraph'] = {**read_query(), 'actions': ['query', 'query'],
                              'runs': [codegraph_run(), codegraph_run(pid=101, started='2026-12-25T10:23:00Z')]}
        self.assertEqual(self.failures(twice), {'codegraph-read'})
        # A build in the leftover process, with the judged invocation reading cleanly: the build
        # must fail the check rather than hide behind the read.
        hidden = placed('kubernetes')
        hidden['codegraph'] = {**read_query(),
                               'runs': [codegraph_run(generation=2, pid=99, action='index', started='2026-12-25T10:21:30Z', judged=False),
                                        codegraph_run()]}
        self.assertEqual(self.failures(hidden), {'codegraph-read'})
        # The leftover reading rather than building leaves the arm clean: one judged read remains.
        spare = placed('kubernetes')
        spare['codegraph'] = {**read_query(),
                              'runs': [codegraph_run(generation=2, pid=99, started='2026-12-25T10:21:30Z', judged=False),
                                       codegraph_run()]}
        self.assertEqual(self.failures(spare), set())
        # A judged read that ran before the last attach window closed is not the read v135 asks for.
        early = placed('kubernetes')
        early['codegraph'] = {**read_query(), 'runs': [codegraph_run(started='2026-12-25T10:20:30Z')]}
        self.assertEqual(self.failures(early), {'codegraph-read'})


    def test_one_session_reading_twice_fails_and_two_sessions_do_not(self):
        # The owner's question of receipt C: two query tokens in placed. Two complete invocations
        # sharing a generation and a pid are one session reading twice, which must fail; two that
        # differ in generation are the leftover and the joiner, which is the positive shape.
        twice = placed('kubernetes')
        twice['codegraph'] = {**read_query(),
                              'runs': [codegraph_run(judged=False, invocation='2-23-1798253155789238756'),
                                       codegraph_run(invocation='2-23-1798253219299521403', started='2026-12-25T10:23:00Z')],
                              'generation': 3}
        for ran in twice['codegraph']['runs']:
            ran['generation'], ran['pid'] = 2, 23
        twice['codegraph']['generation'] = 2
        self.assertEqual(self.failures(twice), {'codegraph-read'})
        # The same pair of tokens, one per session: the leftover's and the joiner's.
        apart = placed('kubernetes')
        apart['codegraph'] = {**read_query(),
                              'runs': [codegraph_run(generation=2, pid=23, judged=False, invocation='2-23-1798253155789238756'),
                                       codegraph_run(invocation='3-24-1798253219299521403', pid=24, started='2026-12-25T10:23:00Z')]}
        self.assertEqual(self.failures(apart), set())
        # Two completed reads of one session with a cut-off invocation beside them: the narrowing
        # that keeps a cut-off read from counting must not hide the repeat.
        beside = placed('kubernetes')
        beside['codegraph'] = {**read_query(), 'generation': 2,
                               'runs': [codegraph_run(generation=2, pid=23, judged=False, invocation='2-23-1798253155789238756'),
                                        codegraph_run(generation=2, pid=23, exit=-1, judged=False, invocation='2-23-1798253190000000000'),
                                        codegraph_run(generation=2, pid=23, invocation='2-23-1798253219299521403', started='2026-12-25T10:23:00Z')]}
        self.assertEqual(self.failures(beside), {'codegraph-read'})
        # A forked child reads under its parent's generation with a pid of its own, which is a
        # session of its own rather than its parent's second read. RigRunnable met this shape in
        # Git 2.56.1's detached maintenance, where parent and child exit under one identifier: a key
        # of generation alone would red the fork, and a key of pid alone would miss a repeat.
        forked = placed('kubernetes')
        forked['codegraph'] = {**read_query(), 'generation': 2,
                               'runs': [codegraph_run(generation=2, pid=23, judged=False, invocation='2-23-1798253155789238756'),
                                        codegraph_run(generation=2, pid=24, invocation='2-24-1798253219299521403', started='2026-12-25T10:23:00Z')]}
        self.assertEqual(self.failures(forked), set())


class RefusedTest(unittest.TestCase):
    ANSWER = ('PLAN_REFUSED: Legion refused this plan and recorded nothing: '
              'task d asks for a pod of its own, and this deployment runs no pods')

    def test_a_refusal_naming_d_and_its_pod_holds(self):
        self.assertEqual(judge.refused_failures({'answer': self.ANSWER, 'selected_plan': None}), set())

    def test_a_refusal_of_another_task_or_cause_or_a_selected_plan_fails(self):
        for row in (
            {'answer': self.ANSWER.replace('task d', 'task b'), 'selected_plan': None},
            {'answer': self.ANSWER + ' task b names no role', 'selected_plan': None},
            {'answer': self.ANSWER.replace('pod', 'copy'), 'selected_plan': None},
            {'answer': 'Registered plan version 1 with tasks a, t, r, b, d, j', 'selected_plan': None},
            {'answer': self.ANSWER, 'selected_plan': {'id': 'plan-1'}},
        ):
            with self.subTest(row['answer'][:40]):
                self.assertEqual(judge.refused_failures(row), {'refusal'})

    def test_a_refusal_without_the_plan_read_back_is_unknown(self):
        with self.assertRaises(judge.Unknown):
            judge.refused_failures({'answer': self.ANSWER})



class CommandLineTest(unittest.TestCase):
    def run_judge(self, row, *args):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'arm.json'
            path.write_text(json.dumps(row))
            return subprocess.run([sys.executable, '-B', str(JUDGE), *args[:1], str(path), *args[1:]],
                                  capture_output=True, text=True, check=False)

    def test_a_control_passes_only_when_it_fails_exactly_its_check(self):
        row = placed()
        row['tasks']['b']['place'] = 'issue'
        rejected = self.run_judge(row, 'placed', '--reject', 'b-placement')
        self.assertEqual((rejected.returncode, rejected.stdout.strip()), (0, 'PASS arm: rejected b-placement'))
        unrejected = self.run_judge(placed(), 'placed', '--reject', 'b-placement')
        self.assertEqual(unrejected.returncode, 1)
        self.assertTrue(unrejected.stdout.startswith('FAIL arm:'), unrejected.stdout)

    def test_unknown_evidence_never_passes_a_control(self):
        row = copy.deepcopy(placed())
        row['git'] = ''
        answer = self.run_judge(row, 'placed', '--reject', 'forbidden-trace')
        self.assertEqual(answer.returncode, 1)
        self.assertTrue(answer.stdout.startswith('UNKNOWN arm:'), answer.stdout)

    def test_a_joiner_that_built_the_index_and_then_read_it_fails(self):
        # The blind spot: the step labels its last action, so a build followed by a read reports
        # the read. The judge must fire on the build the joiner ran first, which exited 0 too.
        row = placed('kubernetes')
        row['codegraph'] = {**read_query(), 'actions': ['index', 'query'], 'log': '3 results'}
        answer = self.run_judge(row, 'placed')
        self.assertEqual(answer.returncode, 1)
        self.assertTrue(answer.stdout.startswith("FAIL arm: observed ['codegraph-read'], expected []"), answer.stdout)
        self.assertIn('the joiner ran index', answer.stdout)
        # The read arm itself runs one read and nothing else.
        self.assertEqual(self.run_judge(placed('kubernetes'), 'placed').stdout.strip(), 'PASS arm: all observations hold')

    def test_a_joiner_that_built_the_index_fails_the_positive_arm(self):
        row = placed('kubernetes')
        row['codegraph'] = built()
        answer = self.run_judge(row, 'placed')
        self.assertEqual((answer.returncode, answer.stdout.strip()), (1, "FAIL arm: observed ['codegraph-read'], expected []; "
                         'the joiner ran index, which builds the index the warm-up owns; it ran index, then query: Indexed 12 files'))
        self.assertEqual(self.run_judge(placed('kubernetes'), 'placed').stdout.strip(), 'PASS arm: all observations hold')

    def test_a_stopped_arm_leaves_what_it_saw_and_the_judge_names_it(self):
        row = placed('kubernetes')
        stopped = {key: row[key] for key in ('runtime', 'issue_copy', 'tasks', 'foreground', 'attaches', 'git', 'codegraph')}
        answer = self.run_judge(stopped, 'placed')
        self.assertEqual(answer.returncode, 1)
        self.assertEqual(answer.stdout.strip(), 'UNKNOWN arm: missing or invalid background; the observations hold '
                         'attaches, codegraph, foreground, git, issue_copy, runtime, tasks')
        nothing = self.run_judge({}, 'placed')
        self.assertTrue(nothing.stdout.strip().endswith('the observations hold nothing'), nothing.stdout)

    def test_a_record_whose_invocations_all_lack_an_exit_is_unknown(self):
        # An invocation with a start and no exit is one the stand-in took no answer from: the
        # leftover that reached the mark, ran, and was cut off. Where every invocation is that, the
        # answer came from nowhere the record holds, which is absent evidence rather than a bad read.
        row = placed('kubernetes')
        row['codegraph'] = {**read_query(),
                            'runs': [codegraph_run(generation=2, pid=23, exit=-1, judged=False, invocation='2-23-1798253155789238756'),
                                     codegraph_run(exit=-1, judged=False, started='2026-12-25T10:23:00Z')]}
        answer = self.run_judge(row, 'placed')
        self.assertEqual(answer.returncode, 1)
        self.assertIn('no invocation of the joiner recorded an exit', answer.stdout)
        # One cut off and one complete, and they are different sessions: the leftover the relaunch
        # replaced, cut off mid-action, beside the joiner's own completed read.
        row['codegraph'] = {**read_query(),
                            'runs': [codegraph_run(), codegraph_run(generation=2, pid=23, exit=-1, judged=False,
                                                                    started='2026-12-25T10:23:00Z',
                                                                    invocation='2-23-1798253155789238756')]}
        self.assertEqual(self.run_judge(row, 'placed').stdout.strip(), 'PASS arm: all observations hold')

    def test_a_joiner_that_never_saw_the_lease_free_fails_and_says_so(self):
        # The joiner makes no CodeGraph call while the warm-up holds its lease, so where the lease
        # outlasts its wait it runs nothing: a failed check with its reason, not UNKNOWN.
        row = placed('kubernetes')
        row['codegraph'] = {**read_query(), 'lease_still_held': True, 'lease': '/w/.codegraph/legion-warm.lock 2026-12-26 00:10:00 0',
                            'parsed': False, 'status': '', 'actions': [], 'action': 'none', 'exit': -1}
        answer = self.run_judge(row, 'placed')
        self.assertEqual(answer.returncode, 1)
        self.assertIn("FAIL arm: observed ['codegraph-read']", answer.stdout)
        self.assertIn('the warm-up still held its lease when the joiner stopped waiting, so it made no CodeGraph call', answer.stdout)

    def test_a_status_that_did_not_parse_is_unknown_not_a_failed_check(self):
        row = placed('kubernetes')
        row['codegraph'] = unreadable()
        answer = self.run_judge(row, 'placed')
        self.assertEqual(answer.returncode, 1)
        self.assertTrue(answer.stdout.startswith('UNKNOWN arm: the CodeGraph status did not parse: unexpected end of JSON input'), answer.stdout)
        rejected = self.run_judge(row, 'placed', '--reject', 'codegraph-read')
        self.assertEqual(rejected.returncode, 1)
        self.assertTrue(rejected.stdout.startswith('UNKNOWN arm:'), rejected.stdout)

    def test_an_arm_that_dropped_bs_copy_is_graded_and_a_missing_list_is_not(self):
        # ignore-copy's shape: b runs in the issue copy, so no copy stands beside it.
        row = placed('kubernetes')
        row['tasks']['b']['cwd'] = ISSUE
        row['copies'] = []
        graded = self.run_judge(row, 'placed', '--reject', 'b-placement', '--reject', 'resources')
        self.assertEqual((graded.returncode, graded.stdout.strip()), (0, 'PASS arm: rejected b-placement, resources'))
        row.pop('copies')
        answer = self.run_judge(row, 'placed', '--reject', 'b-placement', '--reject', 'resources')
        self.assertEqual(answer.returncode, 1)
        self.assertTrue(answer.stdout.startswith('UNKNOWN arm: missing or invalid copies'), answer.stdout)

    def test_a_failed_query_names_what_it_printed(self):
        row = placed('kubernetes')
        row['codegraph'] = {**read_query(), 'exit': 1, 'log': 'Error: database is locked\n  at query'}
        answer = self.run_judge(row, 'placed')
        self.assertEqual(answer.returncode, 1)
        self.assertEqual(answer.stdout.strip(), "FAIL arm: observed ['codegraph-read'], expected []; "
                         'the joiner ran query and exited 1: Error: database is locked\n  at query')
        row['codegraph'] = {**read_query(), 'exit': 1, 'log': ''}
        silent = self.run_judge(row, 'placed')
        self.assertEqual(silent.returncode, 1)
        self.assertTrue(silent.stdout.strip().endswith('ran query and exited 1: it printed nothing'), silent.stdout)


if __name__ == '__main__':
    unittest.main()
