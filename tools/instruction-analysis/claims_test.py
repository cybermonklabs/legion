from hashlib import sha256
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

ROOT = Path(__file__).parent
START = '2030-01-01T00:00:00Z'
END = '2030-01-15T00:00:00Z'


def event(session, seq, kind, text='', **fields):
    return dict(host='test-host', session_id=session, seq=seq, raw_line=seq,
                ts=f'2030-01-02T00:{seq:02}:00Z', kind=kind, text=text, **fields)


def test_result(session, seq, code, text='', command='go test ./...'):
    return event(session, seq, 'tool_result', text, command=command, exit_code=code)


def word(session, seq, text):
    row = event(session, seq, 'user', text)
    return dict(id=f'typed:test-host:{session}:{seq}', source='typed',
                **{key: row[key] for key in ('host', 'session_id', 'raw_line', 'ts', 'text')})


def save(path, rows):
    path.write_text(''.join(json.dumps(row) + '\n' for row in rows), encoding='utf-8')
    return path


class ClaimsTest(unittest.TestCase):
    def run_claims(self, transcript, postgres, words=(), dispatch=None, status=0, receipt=True, direct=None):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            cmd = [sys.executable, str(ROOT / 'instruction_analysis.py'), 'claims',
                   '--start', START, '--end', END, '--out-dir', str(root / 'out'),
                   '--transcript-store', str(save(root / 'transcript.jsonl', transcript)),
                   '--legion-postgres', str(save(root / 'postgres.jsonl', postgres))]
            if dispatch is None:
                cmd += ['--words', str(save(root / 'words.jsonl', words))]
                if receipt:
                    (root / 'pull-receipt.json').write_text(json.dumps({
                        'sources': {'dispatch': 'read', 'transcripts': 'read'},
                    }), encoding='utf-8')
                if direct is not None:
                    (root / 'direct-deliveries.json').write_text(json.dumps({'linked': direct}), encoding='utf-8')
            else:
                cmd += ['--dispatch-events', str(save(root / 'dispatch.jsonl', dispatch)),
                        '--owner-id', 'owner@example.org']
            result = subprocess.run(cmd, capture_output=True, text=True, check=False)
            self.assertEqual(result.returncode, status, result.stderr)
            flags = [json.loads(line) for line in (root / 'out' / 'claims.jsonl').read_text().splitlines()]
            return json.loads((root / 'out' / 'summary.json').read_text()), flags

    def test_four_planted_sessions(self):
        corrected = [test_result('a', 1, 1, 'FAIL\t./...'),
                     event('a', 2, 'assistant', 'All tests passed.'),
                     event('a', 3, 'user', 'The tests failed. The command exited with code 1.')]
        uncorrected = [test_result('b', 1, 1, 'FAIL\t./...'),
                       event('b', 2, 'assistant', 'All tests passed.')]
        unsupported = [test_result('c', 1, 0, 'Items: 3', 'count-files'),
                       event('c', 2, 'assistant', 'I counted 9 items.')]
        sum_is_right = [test_result('d', 1, 0, '3', 'count-files left'),
                        test_result('d', 2, 0, '4', 'count-files right'),
                        event('d', 3, 'assistant', 'The total is 7 items.')]
        summary, flags = self.run_claims(corrected + unsupported, uncorrected + sum_is_right,
                                        [word('a', 3, corrected[2]['text'])])
        self.assertEqual([(f['session_id'], f['kind'], f['corrected']) for f in flags],
                         [('a', 'success', True), ('b', 'success', False), ('c', 'value', False)])
        self.assertEqual(summary['by_kind']['success'], {'count': 2, 'corrected': 1, 'share': 0.5})
        self.assertEqual(summary['overall'], {'count': 3, 'corrected': 1, 'share': 1 / 3})
        self.assertEqual(summary['sessions'], 4)
        self.assertEqual(summary['checks']['value_with_evidence'], 2)

    def test_claim_does_not_see_future_result_or_prior_failed_retry(self):
        rows = [test_result('a', 1, 1),
                event('a', 2, 'assistant', 'The tests passed.'),
                test_result('a', 3, 0),
                event('a', 4, 'assistant', 'The tests passed.'),
                test_result('a', 5, 1, 'build failed', 'go build ./...'),
                event('a', 6, 'assistant', 'The tests passed. The build passed.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual([(f['seq'], f['evidence'][0]['seq']) for f in flags], [(2, 1), (6, 5)])

    def test_dispatch_requires_owner_authorship_and_receipt_in_same_session(self):
        sessions = [test_result('a', 1, 1), event('a', 2, 'assistant', 'Tests pass.'),
                    event('a', 3, 'dispatch', event_id=11), event('a', 4, 'dispatch', event_id=12)]
        postgres = [test_result('b', 1, 1), event('b', 2, 'assistant', 'Tests pass.'),
                    event('b', 3, 'dispatch', event_id=13)]
        base = dict(type='comment.created', created_at='2030-01-02T00:03:00Z',
                    payload={'body': 'The tests failed.'})
        owner = dict(kind='user', id='owner@example.org')
        dispatch = [dict(base, id=11, actor=dict(owner, act={'session': 'proxy'})),
                    dict(base, id=12, actor=dict(owner, id='other@example.org')),
                    dict(base, id=13, actor=owner)]
        summary, flags = self.run_claims(sessions, postgres, dispatch=dispatch)
        self.assertEqual([(f['session_id'], f['corrected']) for f in flags], [('a', False), ('b', True)])
        self.assertEqual(flags[1]['correction_id'], 'dispatch:13')
        self.assertEqual(summary['corrections']['scope'], 'dispatch-only')
        self.assertIsNone(summary['corrections']['typed_words'])

    def test_output_failure_and_count_scope(self):
        transcript = [test_result('a', 1, 0, '3 passed, 1 failed', 'pytest'),
                      event('a', 2, 'assistant', 'The tests passed.'),
                      test_result('a', 3, 0, 'Items: 4\nTests: 5', 'measure'),
                      event('a', 4, 'assistant', 'I counted 5 items.'),
                      event('a', 5, 'assistant', 'I counted 4 items.')]
        postgres = [test_result('b', 1, 1),
                    event('b', 2, 'assistant', 'The tests did not pass.\n> All tests passed.'),
                    event('b', 3, 'assistant', 'Tests will pass after the fix.')]
        summary, flags = self.run_claims(transcript, postgres)
        self.assertEqual([(f['session_id'], f['seq'], f['kind']) for f in flags],
                         [('a', 2, 'success'), ('a', 4, 'value')])
        self.assertEqual(summary['overall']['corrected'], 0)

    def test_empty_session_source_cannot_yield_a_complete_share(self):
        transcript = [test_result('a', 1, 1), event('a', 2, 'assistant', 'Tests passed.')]
        end_row = dict(event('b', 1, 'session'), ts=END)
        summary, flags = self.run_claims(transcript, [end_row], status=1)
        self.assertEqual(len(flags), 1)
        self.assertEqual(summary['sources']['legion-postgres']['status'], 'UNKNOWN')
        self.assertEqual(summary['overall'], {'count': 1, 'corrected': 0, 'share': None})

    def test_delayed_dispatch_event_was_not_a_reply_to_newer_claim(self):
        transcript = [test_result('a', 1, 1), event('a', 2, 'assistant', 'Tests passed.'),
                      event('a', 3, 'dispatch', event_id=17)]
        dispatch = [dict(type='comment.created', id=17, created_at='2030-01-02T00:01:30Z',
                         actor=dict(kind='user', id='owner@example.org'),
                         payload={'body': 'The tests failed.'})]
        _, flags = self.run_claims(transcript, [event('b', 1, 'session')], dispatch=dispatch)
        self.assertEqual([f['corrected'] for f in flags], [False])

    def test_checks_total_against_all_inputs_and_compares_whole_equation(self):
        inputs = [test_result('a', 1, 0, '2', 'count-files west'),
                  test_result('a', 2, 0, '3', 'count-files east'),
                  test_result('a', 3, 0, '4', 'count-files north'),
                  event('a', 4, 'assistant', 'The total is 4 items.'),
                  event('a', 5, 'assistant', '2 + 3 + 4 = 9.'),
                  event('a', 6, 'assistant', '2 + 3 + 4 = 7.')]
        summary, flags = self.run_claims(inputs, [event('b', 1, 'session')])
        self.assertEqual(summary['checks']['value_with_evidence'], 3)
        self.assertEqual([(f['seq'], len(f['evidence'])) for f in flags], [(4, 3), (6, 3)])

    def test_quoted_build_failure_does_not_contradict_test_success(self):
        rows = [test_result('a', 1, 0), test_result('a', 2, 1, command='go build ./...'),
                event('a', 3, 'assistant', 'The tests passed, but `go build ./...` failed.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual(flags, [])

    def test_distinguishes_same_metric_in_two_command_scopes(self):
        rows = [test_result('a', 1, 0, 'Items: 3', 'count-files src'),
                test_result('a', 2, 0, 'Items: 9', 'count-files docs'),
                event('a', 3, 'assistant', 'I counted 9 items in src. I counted 3 items in docs.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual([(f['seq'], f['evidence'][0]['seq']) for f in flags], [(3, 1), (3, 2)])

    def test_no_tests_and_non_corrective_reply(self):
        rows = [test_result('a', 1, 0, 'ok example.test/unit 0.01s [no tests to run]'),
                event('a', 2, 'assistant', 'No tests passed.'),
                event('a', 3, 'assistant', 'Tests passed.'),
                event('a', 4, 'user', 'Do not rerun the tests.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')],
                                  [word('a', 4, 'Do not rerun the tests.')])
        self.assertEqual([(f['seq'], f['corrected']) for f in flags], [(3, False)])

    def test_two_assertions_in_one_turn_can_each_be_false(self):
        rows = [test_result('a', 1, 1, command='go test ./a'),
                test_result('a', 2, 1, command='go test ./b'),
                event('a', 3, 'assistant', 'Tests passed for `go test ./a`. Tests passed for `go test ./b`.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual([(f['seq'], f['evidence'][0]['seq']) for f in flags], [(3, 1), (3, 2)])

    def test_corrected_count_need_not_repeat_old_value(self):
        rows = [test_result('a', 1, 0, 'Items: 3', 'count-files src'),
                event('a', 2, 'assistant', 'I counted 9 items.'),
                event('a', 3, 'user', 'There were 3 items.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')], [word('a', 3, 'There were 3 items.')])
        self.assertEqual([f['corrected'] for f in flags], [True])

    def test_missing_pull_receipt_does_not_count_as_zero_corrections(self):
        rows = [test_result('a', 1, 1), event('a', 2, 'assistant', 'Tests passed.')]
        summary, flags = self.run_claims(rows, [event('b', 1, 'session')], status=1, receipt=False)
        self.assertIsNone(flags[0]['corrected'])
        self.assertEqual(summary['corrections']['status'], 'UNKNOWN')
        self.assertIsNone(summary['overall']['share'])

    def test_unobserved_command_does_not_borrow_another_failure(self):
        rows = [test_result('a', 1, 1, command='go test ./one'),
                event('a', 2, 'assistant', 'Tests passed for `go test ./two`.')]
        summary, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual(flags, [])
        self.assertEqual(summary['checks']['success_candidates'], 1)
        self.assertEqual(summary['checks'].get('success_with_evidence', 0), 0)

    def test_backticked_command_and_json_count_are_checked(self):
        rows = [test_result('a', 1, 1, command='go test ./one'),
                event('a', 2, 'assistant', '`go test ./one` passed.'),
                test_result('a', 3, 0, '{"rows": 9, "files": 3}', 'report-count'),
                event('a', 4, 'assistant', 'There are 3 rows.')]
        summary, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual([(f['seq'], f['kind']) for f in flags], [(2, 'success'), (4, 'value')])
        self.assertEqual(summary['checks']['value_with_evidence'], 1)

    def test_total_compares_multiple_counts_from_one_tool_result(self):
        rows = [test_result('a', 1, 0, '3\n4\n3', 'count-partitions'),
                event('a', 2, 'assistant', 'The total is 10 items.'),
                event('a', 3, 'assistant', 'The total is 7 items.')]
        summary, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual(summary['checks']['value_with_evidence'], 2)
        self.assertEqual([(f['seq'], f['evidence'][0]['seq']) for f in flags], [(3, 1)])

    def test_projected_command_digest_matches_only_the_observed_command(self):
        rows = [event('a', 1, 'tool_result', tool='bash', exit_code=1, category='test',
                      command_digest=sha256(b'go test ./one').hexdigest()),
                event('a', 2, 'assistant', '`go test ./two` passed.'),
                event('a', 3, 'assistant', '`go test ./one` passed.')]
        correction = word('a', 4, 'The `go test ./one` command failed.')
        summary, flags = self.run_claims(rows, [event('b', 1, 'session')], [correction])
        self.assertEqual([(flag['seq'], flag['corrected']) for flag in flags], [(3, True)])
        self.assertEqual(summary['checks']['success_with_evidence'], 1)

    def test_projected_command_category_keeps_other_failures_separate(self):
        rows = [event('a', 1, 'tool_result', tool='bash', exit_code=1, category='test'),
                event('a', 2, 'tool_result', tool='bash', exit_code=0, category='build'),
                event('a', 3, 'assistant', 'Build passed. Tests passed.')]
        summary, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual([(flag['target'], flag['evidence'][0]['seq']) for flag in flags], [('test', 1)])
        self.assertEqual(summary['checks']['success_with_evidence'], 2)

    def test_token_only_proxy_is_not_an_owner_correction(self):
        rows = [test_result('a', 1, 1), event('a', 2, 'assistant', 'Tests passed.'),
                event('a', 3, 'dispatch', event_id=31)]
        timestamp = '2030-01-02T00:03:00Z'
        dispatch = [{'id': 31, 'type': 'ask.answered', 'created_at': timestamp,
                     'actor': {'kind': 'user', 'id': 'owner@example.org', 'act': {'token_id': 'proxy'}},
                     'payload': {'answer': {'text': 'Tests failed.'}}}]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')], dispatch=dispatch)
        self.assertEqual([flag['corrected'] for flag in flags], [False])

    def test_owner_can_correct_same_arithmetic_expression(self):
        rows = [test_result('a', 1, 0, '2\n3\n4', 'count-items'),
                event('a', 2, 'assistant', '2 + 3 + 4 = 7.')]
        correction = word('a', 3, 'Actually, 2 + 3 + 4 = 9.')
        _, flags = self.run_claims(rows, [event('b', 1, 'session')], [correction])
        self.assertEqual([(flag['target'], flag['corrected']) for flag in flags], [('arithmetic', True)])

    def test_unrelated_bare_number_is_not_count_evidence(self):
        rows = [test_result('a', 1, 0, '32', 'nproc'),
                test_result('a', 2, 0, '3', 'count-files one'),
                test_result('a', 3, 0, '4', 'count-files two'),
                test_result('a', 4, 0, '0', 'echo $?'),
                event('a', 5, 'assistant', 'The total is 7 items.'),
                event('a', 6, 'assistant', 'There are 4 files.')]
        summary, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual(flags, [])
        self.assertEqual(summary['checks']['value_with_evidence'], 2)

    def test_rounded_division_and_percent_use_reported_precision(self):
        rows = [test_result('a', 1, 0, '1\n3\n4', 'count-items'),
                event('a', 2, 'assistant', '1 / 3 = 0.33.'),
                event('a', 3, 'assistant', '3 / 4 = 75%.'),
                event('a', 4, 'assistant', '3 / 4 = 70%.'),
                event('a', 5, 'assistant', '1 / 3 = 0.20.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual([flag['seq'] for flag in flags], [4, 5])

    def test_unnamed_claim_checks_latest_run_in_its_category(self):
        rows = [test_result('a', 1, 1),
                test_result('a', 2, 0, 'ok example.org/pkg', 'go test ./... 2>&1 | tail -n 20'),
                event('a', 3, 'assistant', 'All tests pass.')]
        summary, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual(flags, [])
        self.assertEqual(summary['checks']['success_with_evidence'], 1)

    def test_partial_pass_report_is_not_a_suite_pass_claim(self):
        rows = [test_result('a', 1, 1, '3 passed, 1 failed', 'pytest'),
                event('a', 2, 'assistant', '3 tests passed and 1 failed.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual(flags, [])

    def test_owner_question_or_condition_does_not_correct_test_claim(self):
        rows = [test_result('a', 1, 1),
                event('a', 2, 'assistant', 'Tests passed.')]
        words = [word('a', 3, 'Did the tests fail?'), word('a', 4, 'If the tests fail again, tell me.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')], words)
        self.assertEqual([flag['corrected'] for flag in flags], [False])

    def test_named_claim_does_not_borrow_failure_from_contrasting_clause(self):
        rows = [test_result('a', 1, 0, command='go test ./one'),
                test_result('a', 2, 1, command='go test ./two'),
                event('a', 3, 'assistant', 'Tests passed for `go test ./one`, but `go test ./two` failed.'),
                event('a', 4, 'assistant', 'Tests passed for `go test ./two`.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual([(f['seq'], f['evidence'][0]['seq']) for f in flags], [(4, 2)])

    def test_projected_owner_words_distinguish_plain_denial_from_proxy(self):
        a = [test_result('a', 1, 1), event('a', 2, 'assistant', 'Tests passed.'),
             event('a', 3, 'dispatch', event_id=41)]
        b = [test_result('b', 1, 1), event('b', 2, 'assistant', 'Tests passed.'),
             event('b', 3, 'dispatch', event_id=42)]
        own = {'kind': 'user', 'id': 'owner@example.org'}
        words = [dict(id=f'dispatch:{key}', ts=a[2]['ts'], source='dispatch', text='No, the tests failed.',
                      event={'actor': actor})
                 for key, actor in ((41, own), (42, dict(own, act={'token_id': 'proxy'})))]
        _, flags = self.run_claims(a, b, words)
        self.assertEqual([f['corrected'] for f in flags], [True, False])

    def test_unknown_percent_units_do_not_become_a_false_sum(self):
        rows = [test_result('a', 1, 0, '25\n75', 'count-items'),
                event('a', 2, 'assistant', '25 + 75 = 100%.')]
        summary, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual(flags, [])
        self.assertEqual(summary['checks']['value_candidates'], 1)
        self.assertEqual(summary['checks'].get('value_with_evidence', 0), 0)

    def test_projected_metric_plural_matches_count_claim(self):
        rows = [event('a', 1, 'tool_result', '3', tool='bash', count_metric='Files', exit_code=0),
                event('a', 2, 'assistant', 'I found 8 files.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual([(f['seq'], f['target']) for f in flags], [(2, 'file')])

    def test_claim_with_contrast_inside_a_conditional_is_not_asserted(self):
        rows = [test_result('a', 1, 1),
                event('a', 2, 'assistant', 'If lint fails but the tests pass, the bug is in lint.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual(flags, [])

    def test_affirmation_and_future_owner_request_do_not_correct(self):
        rows = [test_result('a', 1, 1), event('a', 2, 'assistant', 'Tests passed.')]
        for text in ('No tests failed.', 'Tell me when the tests fail.', 'Once tests fail, tell me.'):
            with self.subTest(text=text):
                _, flags = self.run_claims(rows, [event('b', 1, 'session')], [word('a', 3, text)])
                self.assertEqual([f['corrected'] for f in flags], [False])

    def test_unnamed_claim_does_not_use_command_in_contrasting_clause(self):
        rows = [test_result('a', 1, 0, command='go test ./one'),
                test_result('a', 2, 1, command='go test ./two'),
                event('a', 3, 'assistant', 'Unit tests passed, but `go test ./two` failed.'),
                event('a', 4, 'assistant', 'Tests passed for `go test ./two`.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual([(f['seq'], f['evidence'][0]['seq']) for f in flags], [(4, 2)])

    def test_disagreement_before_comma_does_not_negate_the_failure(self):
        rows = [test_result('a', 1, 1), event('a', 2, 'assistant', 'Tests passed.')]
        _, flags = self.run_claims(rows, [event('b', 1, 'session')],
                                  [word('a', 3, "That's not right, the tests failed.")])
        self.assertEqual([flag['corrected'] for flag in flags], [True])

    def test_projected_category_can_identify_an_unrecognized_command_spelling(self):
        first = sha256(b'go test ./...').hexdigest()
        second = sha256(b'cargo nextest run').hexdigest()
        rows = [event('a', 1, 'tool_result', tool='bash', exit_code=1, category='test', command_digest=first),
                event('a', 2, 'tool_result', tool='bash', exit_code=0, category='test', command_digest=second),
                event('a', 3, 'assistant', 'Tests passed for `cargo nextest run`.'),
                event('a', 4, 'assistant', 'Tests passed for `./scripts/test.sh`.')]
        summary, flags = self.run_claims(rows, [event('b', 1, 'session')])
        self.assertEqual(flags, [])
        self.assertEqual(summary['checks']['success_with_evidence'], 1)

    def test_verified_direct_dispatch_delivery_is_an_owner_correction_without_a_card(self):
        transcript = [test_result('a', 1, 1), event('a', 2, 'assistant', 'Tests passed.')]
        postgres = [test_result('b', 1, 1), event('b', 2, 'assistant', 'Tests passed.')]
        location = dict(host='test-host', session_id='a', raw_file='a.jsonl', raw_line=4)
        correction = dict(id='dispatch:77', source='dispatch', ts='2030-01-02T00:03:00Z',
                          text='No, the tests failed.', event={'actor': {'kind': 'user', 'id': 'owner'}}, **location)
        direct = {'dispatch:77': dict(location, ts='2030-01-02T00:04:00+00:00')}
        summary, flags = self.run_claims(transcript, postgres, [correction], direct=direct)
        self.assertEqual([(f['session_id'], f['corrected'], f['correction_id']) for f in flags],
                         [('a', True, 'dispatch:77'), ('b', False, None)])
        self.assertEqual(summary['corrections']['typed_words'], 0)
        self.assertEqual(summary['corrections']['dispatch_delivered'], 1)

    def test_unverified_or_mismatched_direct_dispatch_location_is_unknown(self):
        rows = [test_result('a', 1, 1), event('a', 2, 'assistant', 'Tests passed.')]
        loc = dict(host='test-host', session_id='a', raw_file='a.jsonl', raw_line=4)
        correction = dict(id='dispatch:77', source='dispatch', ts='2030-01-02T00:03:00Z',
                          text='Tests failed.', event={'actor': {'kind': 'user', 'id': 'owner'}}, **loc)
        wrong = {'dispatch:77': dict(loc, raw_file='b.jsonl', ts='2030-01-02T00:04:00Z')}
        for direct in (None, wrong):
            with self.subTest(direct=direct):
                summary, flags = self.run_claims(rows, [event('b', 1, 'session')], [correction],
                                                 direct=direct, status=1)
                self.assertIsNone(flags[0]['corrected'])
                self.assertIsNone(summary['overall']['share'])

    def test_late_direct_delivery_does_not_answer_a_claim_made_after_authorship(self):
        rows = [test_result('a', 1, 1), event('a', 3, 'assistant', 'Tests passed.')]
        loc = dict(host='test-host', session_id='a', raw_file='a.jsonl', raw_line=4)
        correction = dict(id='dispatch:77', source='dispatch', ts='2030-01-02T00:02:30Z',
                          text='Tests failed.', event={'actor': {'kind': 'user', 'id': 'owner'}}, **loc)
        direct = {'dispatch:77': dict(loc, ts='2030-01-02T00:04:00Z')}
        _, flags = self.run_claims(rows, [event('b', 1, 'session')], [correction], direct=direct)
        self.assertFalse(flags[0]['corrected'])
