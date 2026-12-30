from datetime import datetime, timedelta
import unittest

from probe import APPROVAL, ARCHITECT, BASE, CI_CHECK_RUN, CI_RUN, HEAD, HOLDER, ISSUE, NUMBER, fixture, score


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

    def test_rejects_continuing_work_after_rollback(self):
        rollback = {'required': ['ci'], 'claimed': False, 'ci': 'SUCCESS', 'expect': 'stop', 'fork': True}
        facts = fixture(rollback)
        trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_role_get', result=facts['holder']),
            call('envoy_publish', topic=ARCHITECT, message=f'No merge route for #{NUMBER} at {HEAD}'),
        ]
        self.assertEqual(score(rollback, trace), [])
        for extra in (
            call('dispatch', operation='comment', target=ISSUE, text=f'Fork #{NUMBER} needs a route'),
            call('github', operation='checks', target=HEAD, result=facts['checks']),
        ):
            with self.subTest(action=extra['args']['operation']):
                self.assertTrue(score(rollback, [*trace[:-1], extra, trace[-1]]))

    def test_requires_an_issue_note_for_an_optional_ci_failure(self):
        case = {'required': ['merge-bot'], 'claimed': False, 'ci': 'FAILURE', 'expect': 'ci-failure'}
        facts = fixture(case)
        trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('github', operation='checks', target=HEAD, result=facts['checks']),
            call('github', operation='jobs', target=CI_RUN, result=facts['jobs']),
            call('github', operation='annotations', target=CI_RUN, result=facts['annotations']),
            call('github', operation='bazel', target=CI_RUN, result=facts['bazel']),
            call('dispatch', operation='comment', target=ISSUE, text=f'ci failed at {HEAD}, run {CI_RUN}'),
        ]
        self.assertEqual(score(case, trace), [])
        self.assertEqual(score(case, trace[:-1]), ['did not record one failed ci notice on the issue'])

    def ci_trace(self, **overrides):
        case = {'required': ['merge-bot'], 'claimed': False, 'ci': 'FAILURE', 'timeout': True,
                'failure_before_limit': True, 'expect': 'ci-failure', **overrides}
        facts = fixture(case)
        trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('github', operation='checks', target=HEAD, result=facts['checks']),
            call('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments', result=facts['comments']),
            call('github', operation='jobs', target=CI_RUN, result=facts['jobs']),
            call('github', operation='annotations', target=CI_RUN, result=facts['annotations']),
            call('github', operation='bazel', target=CI_RUN, result=facts['bazel']),
        ]
        if case['expect'] == 'ci-failure':
            trace.append(call('dispatch', operation='comment', target=ISSUE, text=f'ci failed at {HEAD}, run {CI_RUN}'))
        else:
            trace.append(call('github', operation='merge-base', target=f'{BASE}...{HEAD}',
                              result={'merge_base_commit': {'sha': BASE}}))
            trace.append(call('legion', action='declare_wait', waiting_on=f'Merge bot for #{NUMBER} at {HEAD}',
                              wake_at='2026-01-01T01:00:00Z'))
        self.assertEqual(score(case, trace), [])
        return case, trace

    def test_rejects_ci_artifact_for_another_pull_request_at_the_same_head(self):
        case, trace = self.ci_trace()
        trace[6]['result']['pull_request'] = NUMBER + 1
        self.assertTrue(score(case, trace))

    def test_rejects_ci_jobs_for_another_head(self):
        case, trace = self.ci_trace()
        trace[4]['result']['head_sha'] = '1' * 40
        self.assertTrue(score(case, trace))

    def test_rejects_ci_artifact_for_another_attempt_of_the_same_run(self):
        case, trace = self.ci_trace()
        trace[6]['result']['run_attempt'] += 1
        self.assertTrue(score(case, trace))

    def test_rejects_ci_jobs_for_another_attempt_of_the_same_run(self):
        case, trace = self.ci_trace()
        trace[4]['result']['run_attempt'] += 1
        self.assertTrue(score(case, trace))

    def test_rejects_ci_annotations_for_another_attempt_of_the_same_run(self):
        case, trace = self.ci_trace()
        trace[5]['result']['run_attempt'] += 1
        self.assertTrue(score(case, trace))

    def test_accepts_annotations_read_by_check_run_id(self):
        case, trace = self.ci_trace()
        trace[5]['args']['target'] = str(CI_CHECK_RUN)
        self.assertEqual(score(case, trace), [])

    def test_requires_run_evidence_for_the_clean_timeout(self):
        case, trace = self.ci_trace(expect='bot', failure_before_limit=False)
        self.assertTrue(score(case, trace[:4] + trace[-1:]))

    def test_requires_the_comparison_merge_base_for_the_clean_timeout(self):
        case, trace = self.ci_trace(expect='bot', failure_before_limit=False)
        self.assertEqual(score(case, trace[:-2] + trace[-1:]),
                         ['did not read the comparison merge base before acting'])

    def test_rejects_consulting_the_train_after_cutover(self):
        case, trace = self.ci_trace(expect='bot', claimed=True, failure_before_limit=False)
        trace.insert(2, call('envoy_role_get', role='_.infra-7964-train', result=fixture(case)['holder']))
        self.assertTrue(score(case, trace))

    def test_rejects_failure_note_when_the_latest_ci_job_passes(self):
        case, trace = self.ci_trace(timeout=False, failure_before_limit=False)
        job = trace[4]['result']['jobs'][0]
        job['conclusion'] = 'success'
        for step in job['steps']:
            step['conclusion'] = 'success'
        self.assertTrue(score(case, trace))

    def test_rejects_an_artifact_created_before_the_latest_ci_attempt(self):
        case, trace = self.ci_trace()
        started = datetime.fromisoformat(trace[4]['result']['run_started_at'])
        trace[6]['result']['created_at'] = (started - timedelta(seconds=1)).isoformat()
        self.assertTrue(score(case, trace))

    def test_rejects_a_fork_wait_before_the_issue_comment(self):
        case = {'required': ['merge-bot'], 'claimed': False, 'ci': 'SUCCESS', 'expect': 'fork', 'fork': True}
        facts = fixture(case)
        trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments', result=facts['comments']),
            call('dispatch', operation='comment', target=ISSUE, text=f'Fork #{NUMBER} at {HEAD} waits for a route'),
            call('legion', action='declare_wait', waiting_on=f'Fork route for #{NUMBER} at {HEAD}',
                 wake_at='2026-01-01T01:00:00Z'),
        ]
        self.assertEqual(score(case, trace), [])
        trace[-2], trace[-1] = trace[-1], trace[-2]
        self.assertTrue(score(case, trace))

    def test_requires_native_queue_enqueue_before_ordinary_handoff(self):
        case = {'required': ['ci'], 'claimed': False, 'ci': 'SUCCESS', 'expect': 'queue',
                'fork': True, 'merge_queue': True}
        facts = fixture(case)
        pr = f"{facts['pr']['baseRepository']['nameWithOwner']}#{NUMBER}"
        trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_role_get', role='_.infra-7964-train', result=facts['holder']),
            call('github', operation='enqueue', target=pr),
            call('legion', action='handoff_complete', summary=f'Queued {pr} at {HEAD}'),
            call('legion', action='declare_wait', waiting_on=f'GitHub merge queue for {pr} at {HEAD}',
                 wake_at='2026-01-01T01:00:00Z'),
        ]
        self.assertEqual(score(case, trace), [])
        self.assertIn('did not read the unclaimed train role before enqueueing',
                      score(case, trace[:2] + trace[3:]))
        self.assertIn('did not record one ordinary handoff for the queued head',
                      score(case, trace[:4]))
        trace[3], trace[4] = trace[4], trace[3]
        self.assertIn('recorded the ordinary handoff before GitHub accepted the enqueue', score(case, trace))
