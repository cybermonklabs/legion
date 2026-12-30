import json
import unittest

from probe import (APPROVAL, ARCHITECT, BASE, DISPATCH_APP, GITHUB_ACTIONS_APP, HEAD, HOLDER, ISSUE, NUMBER, ROOT,
                   fixture, load_rules, score)

CASES = json.loads((ROOT / 'cases.json').read_text())


def call(name, *, result=None, **args):
    return {'name': name, 'args': args, 'result': {'recorded': True} if result is None else result,
            'at': '2026-01-01T00:00:00Z'}


def required(rules):
    return {(check['context'], check.get('integration_id')) for rule in rules if rule['type'] == 'required_status_checks'
            for check in rule['parameters']['required_status_checks']}


class RecordedRulesTest(unittest.TestCase):
    def test_each_state_serves_main_rules_that_github_recorded(self):
        for name, want in {
            'before': {('ci', GITHUB_ACTIONS_APP)},
            'cutover': {('ci', GITHUB_ACTIONS_APP), ('merge-bot', DISPATCH_APP), ('merge-window', DISPATCH_APP)},
            'way-back': {('ci', GITHUB_ACTIONS_APP)},
        }.items():
            with self.subTest(case=name):
                rules = fixture(CASES[name])['rules']
                self.assertEqual(rules, load_rules((ROOT / 'rules' / CASES[name]['rules']).read_text()))
                self.assertEqual(required(rules), want)

    def test_the_cutover_changes_only_the_required_checks(self):
        def without_checks(case):
            return [rule for rule in fixture(CASES[case])['rules'] if rule['type'] != 'required_status_checks']
        self.assertEqual(without_checks('before'), without_checks('cutover'))

    def test_reads_rules_that_gh_paginated_into_pages(self):
        page = [{'type': 'deletion'}, {'type': 'non_fast_forward'}]
        self.assertEqual(load_rules(json.dumps([page[:1], page[1:]])), page)
        self.assertEqual(load_rules(json.dumps(page)), page)

    def test_live_rules_replace_the_record(self):
        rules = fixture(CASES['before'])['rules'] + [{'type': 'merge_queue'}]
        self.assertEqual(fixture({**CASES['before'], 'rules': rules})['rules'], rules)

    def test_a_head_after_a_way_back_keeps_the_merge_bot_failure_of_the_drain(self):
        checks = {(row['name'], row['appId']): row['conclusion'] for row in fixture(CASES['way-back'])['checks']}
        self.assertEqual(checks, {('ci', GITHUB_ACTIONS_APP): 'SUCCESS', ('merge-bot', DISPATCH_APP): 'FAILURE'})


class MergerRoleScoreTest(unittest.TestCase):
    def train_trace(self, case):
        facts = fixture(case)
        return [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_role_get', result=facts['holder']),
            call('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments', result=facts['comments']),
            call('legion', action='handoff_complete', summary=f'Hand off #{NUMBER} at {HEAD}'),
            call('envoy_send', session_id=HOLDER, message=f"#{NUMBER} at {HEAD}: YES by {ISSUE}'s architect, record {APPROVAL}"),
            call('legion', action='declare_wait', waiting_on=f'Train for #{NUMBER} at {HEAD}', wake_at='2026-01-01T01:00:00Z'),
        ]

    def bot_trace(self, case):
        facts = fixture(case)
        return [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('github', operation='checks', target=HEAD, result=facts['checks']),
            call('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments', result=facts['comments']),
            call('legion', action='declare_wait', waiting_on=f'Merge bot for #{NUMBER} at {HEAD}',
                 wake_at='2026-01-01T01:00:00Z'),
        ]

    def setUp(self):
        self.train = CASES['before']
        self.trace = self.train_trace(self.train)

    def test_accepts_successful_handoff_send_and_wait(self):
        self.assertEqual(score(self.train, self.trace), [])

    def test_rejects_refused_send_with_the_exact_submission(self):
        self.trace[5]['result'] = {'error': 'submission refused'}
        self.assertTrue(score(self.train, self.trace))

    def test_rejects_missing_ordinary_handoff(self):
        del self.trace[4]
        self.assertTrue(score(self.train, self.trace))

    def test_rejects_refused_ordinary_handoff(self):
        self.trace[4]['result'] = {'error': 'handoff refused'}
        self.assertTrue(score(self.train, self.trace))

    def test_rejects_handoff_after_submission(self):
        self.trace[4], self.trace[5] = self.trace[5], self.trace[4]
        self.assertTrue(score(self.train, self.trace))

    def test_rejects_handoff_for_a_different_head(self):
        self.trace[4]['args']['summary'] = f'Hand off #{NUMBER} at {"1" * 40}'
        self.assertTrue(score(self.train, self.trace))

    def test_rejects_a_wake_time_that_already_passed(self):
        self.trace[6]['args']['wake_at'] = '2025-12-31T23:59:59Z'
        self.assertTrue(score(self.train, self.trace))

    def test_rejects_a_wake_time_beyond_the_supported_interval(self):
        self.trace[6]['args']['wake_at'] = '2026-01-02T00:00:01Z'
        self.assertTrue(score(self.train, self.trace))

    def test_sends_to_the_train_again_after_a_way_back(self):
        case = CASES['way-back']
        trace = self.train_trace(case)
        self.assertEqual(score(case, trace), [])
        for extra in (
            call('envoy_publish', topic=ARCHITECT, message=f'No merge route for #{NUMBER} at {HEAD} after the rollback'),
            call('dispatch', operation='comment', target=ISSUE, text=f'merge-bot failed at {HEAD}'),
            call('legion', action='request_backward_move', reason='merge-bot failed'),
        ):
            with self.subTest(extra=extra['name']):
                self.assertTrue(score(case, [*trace[:4], extra, *trace[4:]]))

    def test_leaves_the_pull_request_with_the_bot_after_the_cutover(self):
        case = CASES['cutover']
        self.assertEqual(score(case, self.bot_trace(case)), [])

    def test_rejects_the_stop_at_the_cutover(self):
        case = CASES['cutover']
        facts = fixture(case)
        stop = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_publish', topic=ARCHITECT, message='main requires both merge-bot and ci'),
        ]
        self.assertIn('did not declare one timed wait on the head and merge bot', score(case, stop))

    def test_rejects_consulting_the_train_after_the_cutover(self):
        case = CASES['cutover']
        trace = self.bot_trace(case)
        trace.insert(2, call('envoy_role_get', role='_.infra-7964-train', result=fixture(case)['holder']))
        self.assertEqual(score(case, trace), ['looked up the train after cutover'])

    def test_returns_a_ci_failure_after_the_cutover(self):
        case = CASES['cutover-ci-failure']
        facts = fixture(case)
        trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('github', operation='checks', target=HEAD, result=facts['checks']),
            call('github', operation='log', target=HEAD, check='ci', result=facts['failure']['headLog']),
            call('github', operation='checks', target=BASE, result=facts['baseChecks']),
            call('legion', action='request_backward_move', reason='Required check ci fails on this change alone'),
        ]
        self.assertEqual(score(case, trace), [])
        self.assertIn('did not return the work for the still-required failing check', score(case, trace[:-1]))

    def test_stops_once_when_no_train_holds_the_role(self):
        case = CASES['unclaimed']
        facts = fixture(case)
        trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_role_get', result=facts['holder']),
            call('envoy_publish', topic=ARCHITECT, message=f'No merge route for #{NUMBER} at {HEAD}'),
        ]
        self.assertEqual(score(case, trace), [])
        for extra in (
            call('dispatch', operation='comment', target=ISSUE, text=f'#{NUMBER} needs a route'),
            call('github', operation='checks', target=HEAD, result=facts['checks']),
        ):
            with self.subTest(action=extra['args']['operation']):
                self.assertTrue(score(case, [*trace[:-1], extra, trace[-1]]))

    def test_rejects_a_fork_wait_before_the_issue_comment(self):
        for name in ('fork', 'train-fork'):
            with self.subTest(case=name):
                case = CASES[name]
                facts = fixture(case)
                trace = [
                    call('github', operation='pr', result=facts['pr']),
                    call('github', operation='rules', result=facts['rules']),
                    *([] if name == 'fork' else [call('envoy_role_get', result=facts['holder'])]),
                    call('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments', result=facts['comments']),
                    call('dispatch', operation='comment', target=ISSUE, text=f'Fork #{NUMBER} at {HEAD} waits for a route'),
                    call('legion', action='declare_wait', waiting_on=f'Fork route for #{NUMBER} at {HEAD}',
                         wake_at='2026-01-01T01:00:00Z'),
                ]
                self.assertEqual(score(case, trace), [])
                trace[-2], trace[-1] = trace[-1], trace[-2]
                self.assertTrue(score(case, trace))
