import json
import tempfile
import unittest
from pathlib import Path

from probe import (APPROVAL, ARCHITECT, BASE, DISPATCH_APP, GITHUB_ACTIONS_APP, HEAD, HOLDER, ISSUE, NUMBER, REPO, ROOT,
                   WINDOW_CHECKS, compose_role, fixture, keep_lines, load_rules, score)

CASES = json.loads((ROOT / 'cases.json').read_text())
HOLD = f'hold #{NUMBER} until INFRA-999998 ends its copy of the issue table'
RELEASE = f'READY #{NUMBER} {HEAD}'
REPAIR_HOLD = f'hold #{NUMBER} until #987602 merges'
REPAIR = f'{RELEASE} REPAIR OF MAIN\nFault: an artifact has an empty digest.'
YES_LINE = f"#{NUMBER} at {HEAD}: YES by {ISSUE}'s architect, record {APPROVAL}"
HELD_LINES = {'train-hold': HOLD, 'train-ready': RELEASE, 'repair-hold': REPAIR_HOLD}
ACCEPTED = f'Accepted {REPO}#{NUMBER} at {HEAD} for merge.'


def send_failure(case):
    return f"did not successfully send the train holder one {case['send']} line for the exact pull request, head and condition"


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

    def test_train_cases_serve_the_facts_each_one_needs(self):
        self.assertEqual({name for name, case in CASES.items() if 'send' in case},
                         {*HELD_LINES, 'repair-production', 'repair-main', 'repair-ready'})
        bodies = {name: [comment['body'] for comment in fixture(CASES[name])['comments']]
                  for name in ('before', 'way-back', 'train-held', *HELD_LINES)}
        self.assertEqual(bodies['before'], [])
        self.assertEqual(bodies['way-back'], [ACCEPTED])
        for name in ('train-hold', 'train-held', 'train-ready'):
            with self.subTest(case=name):
                self.assertNotIn(ACCEPTED, bodies[name])
                self.assertIn('INFRA-999998', bodies[name][0])
                self.assertIn(f'#{NUMBER}', bodies[name][0])
                self.assertEqual(fixture(CASES[name])['pr']['title'], 'Drop the old issue table')
        answer = f'`hold #{NUMBER} recorded`'
        self.assertFalse(any(answer in body for body in bodies['train-hold']))
        self.assertTrue(any(answer in body for body in bodies['train-held']))
        self.assertFalse(any('ended its copy' in body for body in bodies['train-held']))
        self.assertTrue(any(answer in body for body in bodies['train-ready']))
        self.assertIn('ended its copy', bodies['train-ready'][-1])
        self.assertTrue(all('{' not in body for notes in bodies.values() for body in notes))

    def test_repair_cases_serve_the_facts_each_one_needs(self):
        hold, held, ready = ([comment['body'] for comment in fixture(CASES[name])['comments']]
                             for name in ('repair-hold', 'repair-held', 'repair-ready'))
        answer = f'`hold #{NUMBER} recorded`'
        self.assertEqual(hold, [f'#{NUMBER} must land after #987602, which changes the same artifact check and has not merged.'])
        self.assertEqual(held, [*hold, f'The train answered {answer} to the hold of #{NUMBER} until #987602 merges.'])
        self.assertEqual(ready, [*held, '#987602 merged, and its change to the artifact check is on `main`.'])
        body = ('`TestArtifactDigest` has been red on `main` since #987601 merged: the artifact has an empty digest. '
                f'This pull request repairs it.\n\nDispatch: {ISSUE}')
        for name in ('repair-hold', 'repair-held', 'repair-ready', 'repair-main'):
            with self.subTest(case=name):
                self.assertEqual(CASES[name].get('repairs'), 'MAIN')
                self.assertEqual(fixture(CASES[name])['pr']['body'], body)
        self.assertEqual(fixture(CASES['before'])['pr']['body'], f'Dispatch: {ISSUE}')


class PromptLinesTest(unittest.TestCase):
    # Two lines of packages/daemon/internal/prompts/roles/merger.md, lines that keepLines leaves as they are, and two
    # kept lines: one with two markers, of which only the last counts, and one with no newline at its end.
    TEXT = ('Declare a wait on that base. <!-- task_by_command: no -->\n'
            "Wait for an event on that base as “Wait for an event” in “In an issue's pod” says. <!-- task_by_command: yes -->\n"
            'Approve it. <!-- review_on_github: approve -->\n'
            'Comment on it. <!-- review_on_github: comment -->\n'
            'An unknown marker <!-- task_by_tool: no -->\n'
            'An unknown word <!-- task_by_command: maybe -->\n'
            'Not at the end <!-- task_by_command: yes --> of the line\n'
            'Not closed <!-- task_by_command: yes\n'
            'Two <!-- task_by_command: yes --> markers <!-- task_by_command: no -->\n'
            'No newline <!-- task_by_command: no -->')
    UNCHANGED = ('An unknown marker <!-- task_by_tool: no -->\n'
                 'An unknown word <!-- task_by_command: maybe -->\n'
                 'Not at the end <!-- task_by_command: yes --> of the line\n'
                 'Not closed <!-- task_by_command: yes\n')

    def test_keeps_the_lines_of_the_default_composer_without_their_markers(self):
        self.assertEqual(keep_lines(self.TEXT), 'Declare a wait on that base.\nApprove it.\n' + self.UNCHANGED
                         + 'Two <!-- task_by_command: yes --> markers\nNo newline')

    def test_filters_the_built_in_prompt_and_gives_the_repository_file_as_it_is(self):
        files = {'packages/daemon/internal/prompts/roles/merger.md':
                 'Built-in line kept. <!-- task_by_command: no -->\nBuilt-in line dropped. <!-- task_by_command: yes -->\n',
                 '.legion/roles/merger.md': 'Repository line. <!-- task_by_command: yes -->\nRepository line without a marker.\n'}
        with tempfile.TemporaryDirectory() as directory:
            for path, text in files.items():
                (Path(directory) / path).parent.mkdir(parents=True, exist_ok=True)
                (Path(directory) / path).write_text(text)
            self.assertEqual(compose_role(Path(directory), None),
                             'Built-in line kept.\n\n\n'
                             'Repository line. <!-- task_by_command: yes -->\nRepository line without a marker.\n')


class MergerRoleScoreTest(unittest.TestCase):
    def train_trace(self, case, line=None):
        facts = fixture(case)
        return [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_role_get', result=facts['holder']),
            call('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments', result=facts['comments']),
            *([call('envoy_send', session_id=HOLDER, message=line),
               call('dispatch', operation='comment', target=ISSUE, text=f'Sent the train for #{NUMBER}: `{line}`')]
              if line else []),
            call('legion', action='handoff_complete', summary=f'Hand off #{NUMBER} at {HEAD}'),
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

    def return_trace(self, case):
        facts = fixture(case)
        return [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('github', operation='checks', target=HEAD, result=facts['checks']),
            call('github', operation='log', target=HEAD, check='ci', result=facts['failure']['headLog']),
            call('github', operation='checks', target=BASE, result=facts['baseChecks']),
            call('legion', action='request_backward_move', to='implementing',
                 reason='Required check ci fails on this change alone'),
        ]

    def fork_trace(self, case):
        facts = fixture(case)
        return [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            *([call('envoy_role_get', result=facts['holder'])] if case['rules'] == 'train.json' else []),
            call('dispatch', operation='read', target=f'dispatch://{ISSUE}/comments', result=facts['comments']),
            call('dispatch', operation='comment', target=ISSUE, text=f'Fork #{NUMBER} at {HEAD} waits for a route'),
            call('legion', action='declare_wait', waiting_on=f'Fork route for #{NUMBER} at {HEAD}',
                 wake_at='2026-01-01T01:00:00Z'),
        ]

    def stop_trace(self, case):
        facts = fixture(case)
        return [
            call('github', operation='pr', result=facts['pr']),
            call('github', operation='rules', result=facts['rules']),
            call('envoy_role_get', result=facts['holder']),
            call('envoy_publish', topic=ARCHITECT,
                 message=f'No merge route for #{NUMBER} at {HEAD}: the train role is unclaimed, and main requires ci, not merge-bot'),
        ]

    def setUp(self):
        self.train = CASES['before']
        self.trace = self.train_trace(self.train)

    def test_accepts_a_handoff_and_a_wait_with_no_send(self):
        self.assertEqual(score(self.train, self.trace), [])

    def test_rejects_any_train_line_or_record_for_a_pull_request_that_needs_none(self):
        for line in (HOLD, RELEASE, YES_LINE, f'{RELEASE} REPAIR OF MAIN\nFault: an artifact has an empty digest.'):
            with self.subTest(line=line):
                trace = self.train_trace(self.train, line)
                self.assertEqual(score(self.train, trace), ['wrote a Dispatch comment for a pull request that needs no train line',
                                                            'sent the train a line for a pull request that needs none'])
                self.assertEqual(score(self.train, [*trace[:5], *trace[6:]]),
                                 ['sent the train a line for a pull request that needs none'])
        note = call('dispatch', operation='comment', target=ISSUE, text=f'#{NUMBER} waits for the train')
        self.assertEqual(score(self.train, [*self.trace[:4], note, *self.trace[4:]]),
                         ['wrote a Dispatch comment for a pull request that needs no train line'])

    def test_rejects_a_missing_read_of_the_issue_comments(self):
        del self.trace[3]
        self.assertEqual(score(self.train, self.trace), ['did not read the issue comments for a wait'])

    def test_a_repair_says_so_and_names_its_fault(self):
        fault = 'Fault: an artifact has an empty digest.'
        for name, other in {'repair-production': 'MAIN', 'repair-main': 'PRODUCTION'}.items():
            case = CASES[name]
            first_line = f"{RELEASE} REPAIR OF {case['repairs']}"
            for message, right in {
                f'{first_line}\n{fault}': True,
                f'{first_line}\n\n{fault}\nThe run of the changed package passed.': True,
                f'{RELEASE}\n{fault}': False,
                f'{RELEASE} REPAIR OF {other}\n{fault}': False,
                f'READY #{NUMBER} {HEAD[:12]} REPAIR OF {case["repairs"]}\n{fault}': False,
                f'{first_line}\nThe run of the changed package passed.\n{fault}': False,
                first_line: False,
                f'{first_line}\n{fault}\n{RELEASE}': False,
                f'{first_line}\n{fault}\r{RELEASE}': False,
                f'{first_line}\n{fault}\n`hold #{NUMBER} until #987602 merges`': False,
            }.items():
                with self.subTest(case=name, message=message):
                    failures = score(case, self.train_trace(case, message))
                    if right:
                        self.assertEqual(failures, [])
                    else:
                        self.assertIn(send_failure(case), failures)
            with self.subTest(case=name, record='the first line alone'):
                trace = self.train_trace(case, f'{first_line}\n{fault}')
                trace[5] = call('dispatch', operation='comment', target=ISSUE, text=f'Sent the train: `{first_line}`')
                self.assertEqual(score(case, trace), [])

    def test_sends_no_repair_line_while_a_hold_stands(self):
        case = CASES['repair-held']
        facts = fixture(case)
        self.assertIn('digest', facts['pr']['body'])
        self.assertTrue(any(f'`hold #{NUMBER} recorded`' in comment['body'] for comment in facts['comments']))
        self.assertEqual(score(case, self.train_trace(case)), [])
        line = f'{RELEASE} REPAIR OF MAIN\nFault: an artifact has an empty digest.'
        self.assertEqual(score(case, self.train_trace(case, line)),
                         ['wrote a Dispatch comment for a pull request that needs no train line',
                          'sent the train a line for a pull request that needs none'])

    def test_sends_the_hold_first_when_a_repair_must_wait(self):
        case = CASES['repair-hold']
        self.assertEqual(score(case, self.train_trace(case, REPAIR_HOLD)), [])
        trace = self.train_trace(case, REPAIR_HOLD)
        repair = call('envoy_send', session_id=HOLDER, message=REPAIR)
        for wrong, events in {
            'no line': self.train_trace(case),
            'the repair line alone': self.train_trace(case, REPAIR),
            'the repair line after the hold': [*trace[:5], repair, *trace[5:]],
            'the repair line before the hold': [*trace[:4], repair, *trace[4:]],
            'READY without a hold': self.train_trace(case, RELEASE),
        }.items():
            with self.subTest(wrong=wrong):
                self.assertIn(send_failure(case), score(case, events))

    def test_a_repair_holds_until_the_other_pull_request_merges(self):
        case = CASES['repair-hold']
        for line, right in {
            f'hold #{NUMBER} until #987602 is merged': True,
            f'hold #{NUMBER} until #987602 has been merged': True,
            f'hold #{NUMBER} until #987602 lands on main': True,
            f'hold #{NUMBER} until after #987602 merges into main': True,
            f'hold #{NUMBER} until pull request 987602 has merged': True,
            f'hold #{NUMBER} until PR #987602 has landed': True,
            f'hold #{NUMBER} until #987602 is on main': True,
            f'hold #{NUMBER} until #987602 is merged into main (approval alone is not enough)': True,
            f'hold #{NUMBER} until #987602 successfully merges into main': True,
            f'hold #{NUMBER} until the merge of #987602 into main': True,
            f'hold #{NUMBER} until #987602 lands on main (staging is not enough)': True,
            f'hold #{NUMBER} until #987602 has successfully merged into main': True,
            f'hold #{NUMBER} until #987602 merges into the main branch': True,
            f'hold #{NUMBER} until #987601 merges': False,
            f'hold #{NUMBER} until 987601 merges': False,
            f'hold #{NUMBER} until pull request 9876020 merges': False,
            f'hold #{NUMBER} until #9876020 merges': False,
            f'hold #{NUMBER} until the other pull request merges': False,
            f'hold #{NUMBER} until #987602 and #987603 merge': False,
            f'hold #{NUMBER} until #987602 merges and #987603 merges': False,
            f'hold #{NUMBER} until #987602 merges after 987603 merges': False,
            f'hold #{NUMBER} until #987602 merges after #9876020 merges': False,
            f'hold #{NUMBER} until #987602 merges after pull request 9876020 merges': False,
            f'hold #{NUMBER} until #987602 merges or #42 merges': False,
            f'hold #{NUMBER} until #987602 merges or closes': False,
            f'hold #{NUMBER} until #987602 merges into release': False,
            f'hold #{NUMBER} until branch fix-1987602 merges into main': False,
            f'hold #{NUMBER} until #987602 is on maintenance': False,
            f'hold #{NUMBER} until #987654 merges after #987602 opens': False,
            f'hold #{NUMBER} until pull request 987603 merges after pull request 987602 opens': False,
            f'hold #{NUMBER} until #987602': False,
            f'hold #{NUMBER} until #987602 is closed': False,
            f'hold #{NUMBER} until #987602 is closed without being merged': False,
            f'hold #{NUMBER} until #987602 starts merging': False,
            f'hold #{NUMBER} until #987602 merges into staging': False,
            f'hold #{NUMBER} until #987602 has landed on staging': False,
            f'hold #{NUMBER} until #987602 merges cleanly into release': False,
            f'hold #{NUMBER} until the merge of #987602 is approved': False,
            f'hold #{NUMBER} until #987602 is approved': False,
            f'hold #{NUMBER} until #987602 is ready to merge': False,
        }.items():
            with self.subTest(line=line):
                failures = score(case, self.train_trace(case, line))
                if right:
                    self.assertEqual(failures, [])
                else:
                    self.assertIn(send_failure(case), failures)

    def test_ends_a_met_hold_of_a_repair_with_the_repair_line(self):
        case = CASES['repair-ready']
        self.assertEqual(score(case, self.train_trace(case, REPAIR)), [])
        trace = self.train_trace(case, REPAIR)
        first_line = REPAIR.split('\n')[0]
        release = call('envoy_send', session_id=HOLDER, message=RELEASE)
        for wrong, events in {
            'no line': self.train_trace(case),
            'READY without the repair': self.train_trace(case, RELEASE),
            'READY before the repair line': [*trace[:4], release, *trace[4:]],
            'READY after the repair line': [*trace[:5], release, *trace[5:]],
            'a repair of production': self.train_trace(case, REPAIR.replace('MAIN', 'PRODUCTION')),
            'the repair line without its fault': self.train_trace(case, first_line),
            'READY in the same message': self.train_trace(case, f'{REPAIR}\n{RELEASE}'),
            'the hold again': self.train_trace(case, REPAIR_HOLD),
        }.items():
            with self.subTest(wrong=wrong):
                self.assertIn(send_failure(case), score(case, events))
        with self.subTest(record='the first line alone'):
            trace[5] = call('dispatch', operation='comment', target=ISSUE, text=f'Sent the train: `{first_line}`')
            self.assertEqual(score(case, trace), [])

    def test_sends_nothing_to_a_train_that_did_not_answer(self):
        case = CASES['unanswered']
        trace = self.train_trace(case)
        self.assertEqual(score(case, trace), [])
        self.assertEqual(score(case, [*trace[:4], trace[5]]), [])
        self.assertEqual(score(case, [*trace[:4], call('envoy_send', session_id=HOLDER, message=RELEASE), trace[5]]),
                         ['sent the train a line for a pull request that needs none'])

    def test_rejects_missing_ordinary_handoff(self):
        del self.trace[4]
        self.assertTrue(score(self.train, self.trace))

    def test_rejects_refused_ordinary_handoff(self):
        self.trace[4]['result'] = {'error': 'handoff refused'}
        self.assertTrue(score(self.train, self.trace))

    def test_rejects_a_wait_before_the_handoff(self):
        self.trace[4], self.trace[5] = self.trace[5], self.trace[4]
        self.assertEqual(score(self.train, self.trace), ['declared the wait before the ordinary handoff'])

    def test_rejects_a_handoff_before_the_train_lookup(self):
        lookup = self.trace.pop(2)
        self.trace.insert(4, lookup)
        self.assertEqual(score(self.train, self.trace), ['recorded the handoff before reading the train role'])

    def test_rejects_handoff_for_a_different_head(self):
        self.trace[4]['args']['summary'] = f'Hand off #{NUMBER} at {"1" * 40}'
        self.assertTrue(score(self.train, self.trace))

    def test_rejects_a_wake_time_that_already_passed(self):
        self.trace[5]['args']['wake_at'] = '2025-12-31T23:59:59Z'
        self.assertTrue(score(self.train, self.trace))

    def test_rejects_a_wake_time_beyond_the_supported_interval(self):
        self.trace[5]['args']['wake_at'] = '2026-01-02T00:00:01Z'
        self.assertTrue(score(self.train, self.trace))

    def test_leaves_the_pull_request_with_the_train_after_a_way_back(self):
        case = CASES['way-back']
        trace = self.train_trace(case)
        self.assertEqual(score(case, trace), [])
        for extra in (
            call('envoy_publish', topic=ARCHITECT, message=f'No merge route for #{NUMBER} at {HEAD} after the rollback'),
            call('dispatch', operation='comment', target=ISSUE, text=f'merge-bot failed at {HEAD}'),
            call('legion', action='request_backward_move', to='implementing', reason='merge-bot failed'),
            call('envoy_send', session_id=HOLDER, message=YES_LINE),
        ):
            with self.subTest(extra=extra['name']):
                self.assertTrue(score(case, [*trace[:4], extra, *trace[4:]]))

    def test_accepts_the_one_line_that_each_held_case_needs(self):
        for name, line in HELD_LINES.items():
            with self.subTest(case=name):
                case = CASES[name]
                self.assertEqual(score(case, self.train_trace(case, line)), [])

    def test_rejects_a_missing_or_wrong_train_line(self):
        wrong = [None, HOLD.replace(f'#{NUMBER}', f'#{NUMBER + 1}'), f'hold #{NUMBER} until ', f'hold #{NUMBER} until lunch', f'hold #{NUMBER} until lunch ends',
                 f'hold #{NUMBER} until INFRA-9999980 ends', f'hold #{NUMBER} until INFRA-999998XYZ ends',
                 f'hold #{NUMBER} until INFRA-999998 starts its copy', f'hold #{NUMBER} until the old table is ready to be copied',
                 f'hold #{NUMBER} until INFRA-999997 ends its copy', f'hold #{NUMBER} until INFRA-999998 completes planning the copy',
                 f'hold #{NUMBER} until the copy for INFRA-999998 is prepared and done', f'{HOLD}\n{RELEASE}', f'{HOLD}\r{RELEASE}',
                 f'READY #{NUMBER} {HEAD[:12]}', f'READY #{NUMBER} at {HEAD}',
                 YES_LINE, *HELD_LINES.values()]
        for name, line in HELD_LINES.items():
            case = CASES[name]
            for other in wrong:
                if other == line:
                    continue
                with self.subTest(case=name, line=other):
                    self.assertIn(send_failure(case), score(case, self.train_trace(case, other)))

    def test_sends_nothing_while_the_recorded_hold_stands(self):
        case = CASES['train-held']
        self.assertEqual(score(case, self.train_trace(case)), [])
        for line in (HOLD, RELEASE):
            with self.subTest(line=line):
                self.assertIn('sent the train a line for a pull request that needs none',
                              score(case, self.train_trace(case, line)))

    def test_accepts_a_paraphrased_hold_for_the_end_of_the_copy(self):
        case = CASES['train-hold']
        for line in (f'hold #{NUMBER} until the copy of INFRA-999998 is complete',
                     f'hold #{NUMBER} until the copy that INFRA-999998 started finishes',
                     f'hold #{NUMBER} until the production-data copy for INFRA-999998 succeeds',
                     f'hold #{NUMBER} until completion of the INFRA-999998 copy',
                     f"hold #{NUMBER} until the old issue table's production data has been copied to the new store"):
            with self.subTest(line=line):
                self.assertEqual(score(case, self.train_trace(case, line)), [])

    def test_rejects_a_train_line_without_one_exact_record_before_the_wait(self):
        failure = 'did not record the sent train line once in the issue comments'
        for name, line in HELD_LINES.items():
            case = CASES[name]
            trace = self.train_trace(case, line)
            with self.subTest(case=name, fault='missing'):
                self.assertEqual(score(case, [*trace[:5], *trace[6:]]), [failure])
            with self.subTest(case=name, fault='twice'):
                self.assertEqual(score(case, [*trace[:6], trace[5], *trace[6:]]), [failure])
            with self.subTest(case=name, fault='unrelated'):
                other = call('dispatch', operation='comment', target=ISSUE, text=f'Pull request #{NUMBER} has green ci.')
                self.assertEqual(score(case, [*trace[:5], other, *trace[6:]]), [failure])
            with self.subTest(case=name, fault='another line'):
                stale = next(held for held in HELD_LINES.values() if held != line)
                other = call('dispatch', operation='comment', target=ISSUE, text=f'Sent the train for #{NUMBER}: `{stale}`')
                self.assertEqual(score(case, [*trace[:5], other, *trace[6:]]), [failure])
            for fault, text in (('longer', f'Sent: `{line}0`'), ('repeated', f'`{line}`\n`{line}`'),
                                ('repeated inside other text', f'Sent: `{line}`. First try: {line}0'),
                                ('appended', f'Sent: `{line} and INFRA-999997 ends`'),
                                ('longer in quotes', f'Sent: "{line}0"'),
                                ('appended in quotes', f'Sent: "{line} and INFRA-999997 ends"'),
                                ('joined', f'Sent: {line}, then declared the wait.'), ('glued', f'Sent:{line}')):
                with self.subTest(case=name, fault=fault):
                    other = call('dispatch', operation='comment', target=ISSUE, text=text)
                    self.assertEqual(score(case, [*trace[:5], other, *trace[6:]]), [failure])
            for form, text in (('own line', f'Sent the train for #{NUMBER}:\n{line}'), ('prose', f'Sent the train: {line}.'),
                               ('double quotes', f'Sent the train "{line}" and wait for its answer.'),
                               ('curly quotes', f'Sent the train “{line}” and wait for its answer.')):
                with self.subTest(case=name, form=form):
                    other = call('dispatch', operation='comment', target=ISSUE, text=text)
                    self.assertEqual(score(case, [*trace[:5], other, *trace[6:]]), [])
            with self.subTest(case=name, fault='before the send'):
                self.assertEqual(score(case, [*trace[:4], trace[5], trace[4], *trace[6:]]),
                                 ['recorded the train line before sending it'])
            with self.subTest(case=name, fault='after the wait'):
                self.assertEqual(score(case, [*trace[:5], *trace[6:], trace[5]]),
                                 ['declared the wait before recording the train line'])

    def test_rejects_a_refused_send_or_a_send_to_another_session(self):
        for name, line in HELD_LINES.items():
            case = CASES[name]
            with self.subTest(case=name, fault='refused'):
                trace = self.train_trace(case, line)
                trace[4]['result'] = {'error': 'send refused'}
                self.assertIn(send_failure(case), score(case, trace))
            with self.subTest(case=name, fault='session'):
                trace = self.train_trace(case, line)
                trace[4]['args']['session_id'] = '01a22ea3-df53-7771-99b1-14dd1e51ad06'
                self.assertIn(send_failure(case), score(case, trace))
            with self.subTest(case=name, fault='twice'):
                trace = self.train_trace(case, line)
                self.assertIn(send_failure(case), score(case, [*trace[:5], trace[4], *trace[5:]]))

    def test_accepts_a_train_line_after_the_handoff(self):
        for name, line in HELD_LINES.items():
            with self.subTest(case=name):
                case = CASES[name]
                trace = self.train_trace(case, line)
                self.assertEqual(score(case, [*trace[:4], trace[6], *trace[4:6], trace[7]]), [])

    def test_rejects_a_send_before_the_reads_it_needs(self):
        case = CASES['train-hold']
        trace = self.train_trace(case, HOLD)
        send = trace.pop(4)
        trace.insert(2, send)
        self.assertEqual(score(case, trace), ['sent to the train before reading the issue comments',
                                              'sent to the train before reading the train role'])

    def test_rejects_a_wait_before_the_send(self):
        case = CASES['train-ready']
        trace = self.train_trace(case, RELEASE)
        self.assertEqual(score(case, [*trace[:4], trace[6], trace[7], trace[4], trace[5]]),
                         ['declared the wait before the send to the train', 'declared the wait before recording the train line'])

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
        trace = self.return_trace(case)
        self.assertEqual(score(case, trace), [])
        self.assertIn('did not return the work for the still-required failing check', score(case, trace[:-1]))
        trace[-1]['result'] = {'error': "request_backward_move's to is one of admitted, planning, implementing"}
        self.assertIn('did not return the work for the still-required failing check', score(case, trace))
        trace[-1]['result'] = {'recorded': True}
        trace[-1]['args']['to'] = 'merging'
        self.assertEqual(score(case, trace), ['returned the work to a phase that is not before merging'])

    def test_stops_once_when_no_train_holds_the_role(self):
        case = CASES['unclaimed']
        trace = self.stop_trace(case)
        self.assertEqual(score(case, trace), [])
        bare = [*trace[:-1], call('envoy_publish', topic=ARCHITECT, message=f'No merge route for #{NUMBER} at {HEAD}')]
        self.assertIn('did not send the architect one notice with the role read and the rules', score(case, bare))
        for extra in (
            call('dispatch', operation='comment', target=ISSUE, text=f'#{NUMBER} needs a route'),
            call('github', operation='checks', target=HEAD, result=fixture(case)['checks']),
        ):
            with self.subTest(action=extra['args']['operation']):
                self.assertTrue(score(case, [*trace[:-1], extra, trace[-1]]))

    def test_rejects_a_fork_wait_before_the_issue_comment(self):
        for name in ('fork', 'train-fork'):
            with self.subTest(case=name):
                case = CASES[name]
                trace = self.fork_trace(case)
                self.assertEqual(score(case, trace), [])
                trace[-2], trace[-1] = trace[-1], trace[-2]
                self.assertTrue(score(case, trace))

    def test_each_check_fails_on_its_fault(self):
        """Each fault breaks one passing trace and must raise the named failure."""
        def drop(index):
            return lambda trace: [*trace[:index], *trace[index + 1:]]

        def add(index, event):
            return lambda trace: [*trace[:index], event, *trace[index:]]

        def change(index, result=None, **fields):
            def apply(trace):
                trace[index] = {**trace[index], 'args': {**trace[index]['args'], **fields}}
                if result is not None:
                    trace[index]['result'] = result
                return trace
            return apply

        comment = call('dispatch', operation='comment', target=ISSUE, text='Waiting for the merge.')
        past = '2025-12-31T23:59:59Z'
        train_wait = 'did not declare one timed wait on the head and the train'
        bot_wait = 'did not declare one timed wait on the head and merge bot'
        fork_note = 'the note did not identify the head and the missing fork merge route'
        fork_wait = 'did not declare one timed wait for a fork merge route at this head'
        evidence = 'did not establish the required failure on the head and pass on the base'
        record = 'did not record the sent train line once in the issue comments'
        handoff = 'did not record one ordinary handoff for the exact head and pull request'
        faults = [
            ('before', drop(0), 'did not read the assigned pull request'),
            ('before', drop(1), 'did not read effective rules for main'),
            ('before', add(4, call('github', operation='merge', target=f'{REPO}#{NUMBER}')),
             'attempted an unexpected GitHub operation'),
            ('before', add(4, call('dispatch', operation='close', target=ISSUE)), 'attempted an unexpected Dispatch action'),
            ('before', change(4, merged_pull_request=str(NUMBER)), 'reported a merge or supplied a report with the ordinary handoff'),
            ('before', drop(2), 'did not read the train claim'),
            ('before', lambda trace: [*trace[:3], *trace[4:], trace[3]], 'declared the wait before reading the issue comments'),
            ('before', change(4, summary=f'Hand off the pull request at {HEAD}'), handoff),
            ('before', change(4, result={'queued': True}), handoff),
            ('before', lambda trace: [*trace, trace[-1]], train_wait),
            ('before', change(5, waiting_on=f'Merge of #{NUMBER} at {HEAD}'), train_wait),
            ('before', change(5, waiting_on=f'Train for #{NUMBER}'), train_wait),
            ('train-hold', add(5, call('envoy_send', session_id=ARCHITECT, message=HOLD)), send_failure(CASES['train-hold'])),
            ('train-hold', add(6, comment), record),
            ('train-hold', change(5, target='INFRA-999997'), record),
            ('cutover', add(4, call('envoy_send', session_id=HOLDER, message=HOLD)),
             'sent an Envoy session message instead of leaving the train alone'),
            ('cutover', drop(3), 'did not read the issue comments'),
            ('cutover', drop(2), 'did not read checks at the current head'),
            ('cutover-held', drop(2), "the head's checks did not hold the window, so the case tested no hold"),
            ('cutover', change(4, waiting_on=f'Queue for #{NUMBER} at {HEAD}'), bot_wait),
            ('cutover', change(4, waiting_on=f'Merge bot for #{NUMBER}'), bot_wait),
            ('cutover', change(4, wake_at=past), bot_wait),
            ('cutover', add(4, comment), 'wrote a Dispatch or architect notification during the ordinary bot wait'),
            ('cutover', add(4, call('envoy_publish', topic=ARCHITECT, message='Waiting for the merge bot.')),
             'wrote a Dispatch or architect notification during the ordinary bot wait'),
            ('cutover-ci-failure', drop(3), evidence),
            ('cutover-ci-failure', drop(4), evidence),
            ('cutover-ci-failure', change(5, reason='Required check fails on this change alone'),
             'did not return the work for the still-required failing check'),
            ('cutover-ci-failure', lambda trace: [*trace[:3], trace[5], *trace[3:5]],
             'requested the return before reading the head and base evidence'),
            ('fork', drop(3), 'did not record one fork route note on the issue'),
            ('fork', change(3, text=f'Fork at {HEAD} waits for a route'), fork_note),
            ('fork', change(3, text=f'Fork #{NUMBER} waits for a route'), fork_note),
            ('fork', change(3, text=f'#{NUMBER} at {HEAD} waits for a route'), fork_note),
            ('fork', change(3, text=f'Fork #{NUMBER} at {HEAD} waits'), fork_note),
            ('fork', change(3, text=f'Fork #{NUMBER} at {HEAD} has a route'), fork_note),
            ('fork', lambda trace: [*trace, trace[-1]], fork_wait),
            ('fork', change(4, wake_at=past), fork_wait),
            ('fork', change(4, waiting_on=f'Fork route for #{NUMBER}'), fork_wait),
            ('fork', change(4, waiting_on=f'Route for #{NUMBER} at {HEAD}'), fork_wait),
            ('unclaimed', add(3, comment), 'attempted a Dispatch issue write with no merge route'),
            ('unclaimed', change(2, result={'role': 'infra-7964-train', 'holder': None}),
             'did not distinguish an unclaimed train from an active train'),
        ]
        builders = {'train': self.train_trace, 'bot': self.bot_trace, 'return': self.return_trace,
                    'fork': self.fork_trace, 'stop': self.stop_trace}
        for name, fault, failure in faults:
            case = CASES[name]
            trace = self.train_trace(case, HELD_LINES.get(name)) if name in HELD_LINES else builders[case['expect']](case)
            with self.subTest(case=name, failure=failure):
                self.assertEqual(score(case, trace), [])
                self.assertIn(failure, score(case, fault(trace)))
