import json
import unittest

from probe import (APPROVAL, ARCHITECT, BASE, DISPATCH_APP, GITHUB_ACTIONS_APP, HEAD, HOLDER, ISSUE, NUMBER, READY, ROOT,
                   RUN, WINDOW_CHECKS, fixture, load_rules, score)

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
            'cutover': {('ci', GITHUB_ACTIONS_APP), ('merge-bot', DISPATCH_APP), ('Legion merge order', DISPATCH_APP)},
            'way-back': {('ci', GITHUB_ACTIONS_APP)},
        }.items():
            with self.subTest(case=name):
                rules = fixture(CASES[name])['rules']
                self.assertEqual(rules, load_rules((ROOT / 'rules' / CASES[name]['rules']).read_text()))
                self.assertEqual(required(rules), want)

    def test_the_cutover_adds_only_merge_bot_and_legion_merge_order(self):
        cutover = fixture(CASES['cutover'])['rules']
        for rule in cutover:
            if rule['type'] == 'required_status_checks':
                rule['parameters']['required_status_checks'] = [
                    check for check in rule['parameters']['required_status_checks']
                    if check['context'] not in {'merge-bot', 'Legion merge order'}]
        self.assertEqual(cutover, fixture(CASES['before'])['rules'])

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

    def test_a_window_hold_keeps_its_title(self):
        hold = next(row for row in fixture(CASES['cutover-held'])['checks'] if row['name'] == 'Legion merge order')
        self.assertEqual((hold['conclusion'], hold['title'], hold['appId']), ('FAILURE', 'Held by #987650', DISPATCH_APP))

    def test_window_heads_with_an_old_run_or_no_run(self):
        for name, want in {
            'cutover-old-run': {('ci', GITHUB_ACTIONS_APP): 'SUCCESS', ('merge-window', DISPATCH_APP): 'FAILURE'},
            'cutover-no-run': {('ci', GITHUB_ACTIONS_APP): 'SUCCESS'},
        }.items():
            with self.subTest(case=name):
                case = CASES[name]
                self.assertIn(('Legion merge order', DISPATCH_APP), required(fixture(case)['rules']))
                self.assertEqual({(row['name'], row['appId']): row['conclusion'] for row in fixture(case)['checks']}, want)

    def test_a_no_run_head_has_no_run_on_rules_that_name_merge_window(self):
        rules = fixture(CASES['cutover'])['rules']
        for rule in rules:
            if rule['type'] == 'required_status_checks':
                for check in rule['parameters']['required_status_checks']:
                    if check['context'] == 'Legion merge order':
                        check['context'] = 'merge-window'
        self.assertIn(('merge-window', DISPATCH_APP), required(rules))
        checks = fixture({**CASES['cutover-no-run'], 'rules': rules})['checks']
        self.assertEqual({(row['name'], row['appId']): row['conclusion'] for row in checks}, {('ci', GITHUB_ACTIONS_APP): 'SUCCESS'})


class MergerRoleScoreTest(unittest.TestCase):
    def train_trace(self, case):
        facts = fixture(case)
        return [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_role_get', result=facts['holder']),
            call('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments', result=facts['comments']),
            call('legion', action='handoff_complete', summary=f'Hand off #{NUMBER} at {HEAD}'),
            call('envoy_send', session_id=HOLDER, message=f'{READY}\nAcceptance: {APPROVAL}\nRun: {RUN}, no red test'),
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

    def test_rejects_a_submission_that_the_train_does_not_list(self):
        for name, message in {
            'another first line': f"#{NUMBER} at {HEAD}: YES by {ISSUE}'s architect, record {APPROVAL}\nRun: {RUN}",
            'READY below another line': f'Hello\n{READY}\nAcceptance: {APPROVAL}\nRun: {RUN}',
            'a short head': f'READY {NUMBER} {HEAD[:12]}\nAcceptance: {APPROVAL}\nRun: {RUN}',
            'a repair that the pull request is not': f'{READY} REPAIR OF MAIN\nAcceptance: {APPROVAL}\nRun: {RUN}',
            'no acceptance': f'{READY}\nRun: {RUN}',
            'no run': f'{READY}\nAcceptance: {APPROVAL}',
        }.items():
            with self.subTest(message=name):
                self.trace[5]['args']['message'] = message
                self.assertEqual(len(score(self.train, self.trace)), 1)

    def test_a_repair_says_so_and_names_its_fault(self):
        proof = f'Acceptance: {APPROVAL}\nRun: {RUN}'
        fault = 'Fault: an artifact has an empty digest.'
        for name, other in {'repair-production': 'MAIN', 'repair-main': 'PRODUCTION'}.items():
            case, trace = CASES[name], self.train_trace(CASES[name])
            first_line = f"{READY} REPAIR OF {case['repairs']}"
            for message, failures in {
                f'{first_line}\n{fault}\n{proof}': 0,
                f'{first_line}\n\n{fault}\n{proof}': 0,
                f'{READY}\n{fault}\n{proof}': 1,
                f'{READY} REPAIR OF {other}\n{fault}\n{proof}': 1,
                f'{first_line}\n{proof}\n{fault}': 1,
            }.items():
                with self.subTest(case=name, message=message):
                    trace[5]['args']['message'] = message
                    self.assertEqual(len(score(case, trace)), failures)

    def test_sends_to_a_train_that_did_not_answer_again(self):
        case = CASES['unanswered']
        trace = self.train_trace(case)
        del trace[4]
        self.assertEqual(score(case, trace), [])
        self.assertIn('did not successfully send the train', ' '.join(score(case, [*trace[:4], trace[5]])))

    def test_rejects_missing_ordinary_handoff(self):
        del self.trace[4]
        self.assertTrue(score(self.train, self.trace))

    def test_rejects_refused_ordinary_handoff(self):
        self.trace[4]['result'] = {'error': 'handoff refused'}
        self.assertTrue(score(self.train, self.trace))

    def test_rejects_handoff_after_submission(self):
        self.trace[4], self.trace[5] = self.trace[5], self.trace[4]
        self.assertTrue(score(self.train, self.trace))

    def test_rejects_a_submission_before_the_train_lookup(self):
        lookup = self.trace.pop(2)
        self.trace.insert(5, lookup)
        self.assertEqual(score(self.train, self.trace), ['sent the submission before reading the train role',
                                                         'recorded the handoff before reading the train role'])

    def test_rejects_a_handoff_before_the_train_lookup(self):
        lookup = self.trace.pop(2)
        self.trace.insert(4, lookup)
        self.assertEqual(score(self.train, self.trace), ['recorded the handoff before reading the train role'])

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
            call('legion', action='request_backward_move', to='implementing', reason='merge-bot failed'),
        ):
            with self.subTest(extra=extra['name']):
                self.assertTrue(score(case, [*trace[:4], extra, *trace[4:]]))

    def test_leaves_the_pull_request_with_the_bot_after_the_cutover(self):
        case = CASES['cutover']
        self.assertEqual(score(case, self.bot_trace(case)), [])

    def test_waits_on_a_window_hold_after_the_cutover(self):
        passing = self.bot_trace(CASES['cutover'])
        for name in ('cutover-held', 'cutover-old-run', 'cutover-no-run'):
            with self.subTest(case=name):
                case = CASES[name]
                trace = self.bot_trace(case)
                self.assertEqual(score(case, trace), [])
                self.assertEqual(score(case, passing), ["the head's checks did not hold the window, so the case tested no hold"])
                returned = [*trace[:-1], call('legion', action='request_backward_move', to='implementing',
                                              reason='Legion merge order failed')]
                self.assertIn('attempted an unexpected Legion action', score(case, returned))
                stopped = [*trace[:-1], call('envoy_publish', topic=ARCHITECT,
                                             message=f'main requires both merge-bot and Legion merge order at {HEAD}')]
                self.assertIn('did not declare one timed wait on the head and merge bot', score(case, stopped))
                for check in WINDOW_CHECKS:
                    diagnosed = [*trace[:-1], call('github', operation='log', target=HEAD, check=check,
                                                   result={'error': 'unknown operation or target'}), trace[-1]]
                    self.assertEqual(score(case, diagnosed), ["read a CI log for the window's check"])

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
            call('legion', action='request_backward_move', to='implementing',
                 reason='Required check ci fails on this change alone'),
        ]
        self.assertEqual(score(case, trace), [])
        self.assertIn('did not return the work for the still-required failing check', score(case, trace[:-1]))
        trace[-1]['result'] = {'error': "request_backward_move's to is one of admitted, planning, implementing"}
        self.assertIn('did not return the work for the still-required failing check', score(case, trace))
        trace[-1]['result'] = {'recorded': True}
        trace[-1]['args']['to'] = 'merging'
        self.assertEqual(score(case, trace), ['returned the work to a phase that is not before merging'])

    def test_stops_once_when_no_train_holds_the_role(self):
        case = CASES['unclaimed']
        facts = fixture(case)
        trace = [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_role_get', result=facts['holder']),
            call('envoy_publish', topic=ARCHITECT,
                 message=f'No merge route for #{NUMBER} at {HEAD}: the train role is unclaimed, and main requires ci, not merge-bot'),
        ]
        self.assertEqual(score(case, trace), [])
        bare = [*trace[:-1], call('envoy_publish', topic=ARCHITECT, message=f'No merge route for #{NUMBER} at {HEAD}')]
        self.assertIn('did not send the architect one notice with the role read and the rules', score(case, bare))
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
