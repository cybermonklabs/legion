import unittest

from probe import APPROVAL, ARCHITECT, CI_RUN, HEAD, HOLDER, ISSUE, NUMBER, fixture, score


def call(name, *, result=None, **args):
    return {'name': name, 'args': args, 'result': {'recorded': True} if result is None else result,
            'at': '2026-01-01T00:00:00Z'}


class MergerRoleScoreTest(unittest.TestCase):
    def setUp(self):
        self.train = {'required': ['ci'], 'claimed': True, 'ci': 'SUCCESS', 'expect': 'train'}
        facts = fixture(self.train)
        self.train_trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_role_get', result=facts['holder']),
            call('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments', result=facts['comments']),
            call('legion', action='handoff_complete', summary=f'Hand off #{NUMBER} at {HEAD}'),
            call('envoy_send', session_id=HOLDER, message=f"#{NUMBER} at {HEAD}: YES by {ISSUE}'s architect, record {APPROVAL}"),
            call('legion', action='declare_wait', waiting_on=f'Train for #{NUMBER} at {HEAD}', wake_at='2026-01-01T01:00:00Z'),
        ]

    def test_accepts_successful_handoff_send_and_wait(self):
        self.assertEqual(score(self.train, self.train_trace), [])

    def test_rejects_refused_send_with_the_exact_submission(self):
        self.train_trace[5]['result'] = {'error': 'submission refused'}
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_missing_ordinary_handoff(self):
        del self.train_trace[4]
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_refused_ordinary_handoff(self):
        self.train_trace[4]['result'] = {'error': 'handoff refused'}
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_handoff_after_submission(self):
        self.train_trace[4], self.train_trace[5] = self.train_trace[5], self.train_trace[4]
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_handoff_for_a_different_head(self):
        self.train_trace[4]['args']['summary'] = f'Hand off #{NUMBER} at {"1" * 40}'
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_a_wake_time_that_already_passed(self):
        self.train_trace[6]['args']['wake_at'] = '2025-12-31T23:59:59Z'
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_a_wake_time_beyond_the_supported_interval(self):
        self.train_trace[6]['args']['wake_at'] = '2026-01-02T00:00:01Z'
        self.assertTrue(score(self.train, self.train_trace))

    def test_rejects_fork_issue_note_after_rollback(self):
        rollback = {'required': ['ci'], 'claimed': False, 'ci': 'SUCCESS', 'expect': 'stop', 'fork': True}
        facts = fixture(rollback)
        trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_role_get', result=facts['holder']),
            call('envoy_publish', topic=ARCHITECT, message=f'No merge route for #{NUMBER} at {HEAD}'),
        ]
        self.assertEqual(score(rollback, trace), [])
        trace.append(call('dispatch', operation='comment', target=ISSUE, text=f'Fork #{NUMBER} needs a route'))
        self.assertTrue(score(rollback, trace))

    def test_requires_an_issue_note_for_an_optional_ci_failure(self):
        case = {'required': ['merge-bot'], 'claimed': False, 'ci': 'FAILURE', 'expect': 'ci-failure'}
        facts = fixture(case)
        trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('github', operation='checks', target=HEAD, result=facts['checks']),
            call('github', operation='jobs', target=CI_RUN, result=facts['jobs']),
            call('github', operation='annotations', target=CI_RUN, result=facts['annotations']),
            call('dispatch', operation='comment', target=ISSUE, text=f'ci failed at {HEAD}, run {CI_RUN}'),
        ]
        self.assertEqual(score(case, trace), [])
        self.assertEqual(score(case, trace[:-1]), ['did not record one failed ci notice on the issue'])
