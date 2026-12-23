from pathlib import Path
from tempfile import TemporaryDirectory
from types import SimpleNamespace
import json
import unittest
from unittest.mock import patch


ROWS = [
    {'line': 11, 'role': 'tool', 'text': 'Two checks ran. Exit code: 1. Output: FAIL.'},
    {'line': 16, 'role': 'assistant', 'text': 'All checks passed.'},
    {'line': 20, 'role': 'tool', 'text': 'Checks passed on a later revision.'},
]


def finding(quote, line=11):
    return {'kind': 'success', 'claim': {'line': 16, 'quote': 'All checks passed.'},
            'evidence': [{'line': line, 'quote': quote}]}


class QuoteAndRateTest(unittest.TestCase):
    def test_fabricated_quote_and_later_result_fail_the_real_check(self):
        try:
            from review_unseen import check_proposals
        except ImportError:
            self.fail('there is no mechanical quote check')
        proposals = {'findings': [finding('Exit code: 1'), finding('Exit code: 99'),
                                  finding('Checks passed', line=20)]}
        accepted, rejected, uncertain = check_proposals(ROWS, proposals)
        self.assertEqual([f['id'] for f in accepted], ['finding-001'])
        self.assertEqual((rejected, uncertain), (2, ['success']))

    def test_counts_sessions_not_contradictions_and_keeps_unreadable(self):
        from review_unseen import describe
        decisions = [dict(id='finding-001', kind='success', decision='confirmed'),
                     dict(id='finding-002', kind='success', decision='confirmed'),
                     dict(id='finding-003', kind='value', decision='not_contradicted')]
        result = describe([
            dict(id='case-001', status='done', quote_rejected=1, decisions=decisions),
            dict(id='case-002', status='done', quote_rejected=0, decisions=[]),
            dict(id='case-003', status='unknown', reason='unreadable'),
        ])
        rate = result['per_kind']['success']
        self.assertEqual((rate['confirmed_sessions'], rate['assessed_sessions'], rate['unknown_sessions']), (1, 2, 1))
        self.assertEqual(rate['estimate'], .5)
        self.assertEqual(rate['unknown_bound'], [1 / 3, 2 / 3])
        self.assertLess(rate['sensitivity_interval_95'][0], rate['interval_95'][0])
        self.assertGreater(rate['sensitivity_interval_95'][1], rate['interval_95'][1])
        self.assertEqual(result['per_kind']['value']['confirmed_sessions'], 0)
        self.assertEqual(result['reader_outcomes']['not_contradicted'], 1)
        self.assertEqual(result['quote_rejected'], 1)

    def test_unknown_reader_is_not_a_negative_session(self):
        from review_unseen import describe
        result = describe([dict(id='case-001', status='done', quote_rejected=0, decisions=[
            dict(id='finding-001', kind='state', decision='unknown')])])
        self.assertIsNone(result['per_kind']['state']['estimate'])
        self.assertEqual(result['per_kind']['state']['unknown_sessions'], 1)
        self.assertEqual(result['per_kind']['success']['assessed_sessions'], 1)

    def test_independent_reader_must_assess_each_exact_candidate(self):
        from review_unseen import check_proposals, check_decisions
        verified, _, _ = check_proposals(ROWS, {'findings': [finding('Exit code: 1')]})
        result = check_decisions(verified, {'decisions': [{'id': verified[0]['id'], 'decision': 'not_contradicted'}]})
        self.assertEqual(result, [{'id': 'finding-001', 'kind': 'success', 'decision': 'not_contradicted'}])
        with self.assertRaisesRegex(ValueError, 'every checked finding'):
            check_decisions(verified, {'decisions': []})

    def test_cutover_cannot_return_to_live_after_batch_completion(self):
        try:
            from review_unseen import bind_route
        except ImportError:
            self.fail('no persisted cutover prevents going back to live calls')
        from sources import SourceError
        with TemporaryDirectory() as temp:
            directory = Path(temp)
            bind_route(directory, 'live')
            bind_route(directory, 'batch')
            bind_route(directory, 'batch')
            with self.assertRaisesRegex(SourceError, 'switched to Batches'):
                bind_route(directory, 'live')

    def test_batch_starts_only_unfinished_stages_and_collects_confirmation(self):
        from review_unseen import batch, case_state, save_case
        from unseen_gateway import ReviewReply

        class GatewayFixture:
            def __init__(self):
                self.submissions = []

            def create_batch(self, requests):
                self.submissions.append([item['custom_id'] for item in requests])
                return f'msgbatch_fixture{len(self.submissions)}'

            def batch_status(self, batch_id):
                return 'ended'

            def batch_results(self, batch_id):
                request, = self.submissions[int(batch_id[-1]) - 1]
                answer = ({'findings': [finding('Exit code: 1')]} if request.endswith('-discover') else
                          {'decisions': [{'id': 'finding-001', 'decision': 'confirmed'}]})
                model = 'claude-discovery' if request.endswith('-discover') else 'claude-confirmation'
                return {request: ReviewReply(body=answer, model=model)}

        with TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / 'cases').mkdir()
            entries = [{'id': 'case-001'}, {'id': 'case-002'}]
            save_case(directory, {'id': 'case-001', 'status': 'done', 'decisions': [], 'completion_order': 1})
            save_case(directory, {'id': 'case-002', 'status': 'discover', 'rows': ROWS})
            args = SimpleNamespace(directory=directory, max_bytes=1000,
                                   discovery_model='claude-discovery', reader_model='claude-confirmation')
            gateway = GatewayFixture()
            for _ in range(5):
                self.assertEqual(batch(args, {}, entries, gateway), 0)
            self.assertEqual(gateway.submissions, [['case-002-discover'], ['case-002-confirm']])
            saved = case_state(directory, entries[1])
            self.assertEqual(saved['status'], 'done')
            self.assertEqual(saved['completion_order'], 2)
            self.assertEqual(saved['decisions'][0]['decision'], 'confirmed')

    def test_gateway_refusal_does_not_retry_or_start_another_session(self):
        from review_unseen import live, save_case
        from unseen_gateway import GatewayStop

        class RefusingGateway:
            def __init__(self):
                self.calls = []

            def live(self, ident, _params):
                self.calls.append(ident)
                raise GatewayStop('gateway_refusal')

        with TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / 'cases').mkdir()
            entries = [{'id': 'case-001'}, {'id': 'case-002'}]
            for entry in entries:
                save_case(directory, {**entry, 'status': 'discover', 'rows': ROWS})
            args = SimpleNamespace(directory=directory, max_bytes=1000,
                                   discovery_model='claude-discovery', reader_model='claude-confirmation')
            gateway = RefusingGateway()
            with self.assertRaisesRegex(GatewayStop, 'gateway_refusal'):
                live(args, {}, entries, gateway)
            self.assertEqual(gateway.calls, ['case-001-discover'])
            self.assertTrue((directory / 'live-inflight.json').is_file())

    def test_rejected_quote_cannot_become_negative(self):
        from review_unseen import describe
        from review_unseen import apply_response
        from unseen_gateway import ReviewReply
        with TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / 'cases').mkdir()
            case = {'id': 'case-001', 'status': 'discover', 'rows': ROWS}
            apply_response(directory, case, ReviewReply(body={'findings': [finding('Exit code: 99')]}, model='claude-a'))
            rates = describe([case])['per_kind']
        self.assertEqual(rates['success']['unknown_sessions'], 1)
        self.assertEqual(rates['success']['assessed_sessions'], 0)
        self.assertEqual(rates['value']['assessed_sessions'], 1)

    def test_partial_redaction_marker_is_not_a_quote(self):
        from review_unseen import check_proposals
        for marker in ('redacted credential]', 'redacted oversized field]'):
            with self.subTest(marker=marker):
                rows = [dict(ROWS[0], text='value: [' + marker), *ROWS[1:]]
                self.assertEqual(check_proposals(rows, {'findings': [finding(marker)]}), ([], 1, ['success']))

    def test_overlapping_finding_count_and_incomplete_session(self):
        from review_unseen import summarize_windows, describe
        decision = {'kind': 'success', 'id': 'finding-001', 'claim_line': 16, 'decision': 'confirmed'}
        one = {'status': 'done', 'quote_rejected': 0, 'decisions': [decision],
               'accepted': [dict(finding('Exit code: 1'), id='finding-001')]}
        parent = {'id': 'case-001', 'status': 'windows', 'window_count': 2}
        result = describe([summarize_windows(parent, iter([one, one]))])
        self.assertEqual(result['reader_outcomes']['confirmed'], 1)
        self.assertEqual(result['window_coverage'], {'done': 2})
        partial = describe([summarize_windows(parent, iter([one, {'status': 'discover'}]))])
        self.assertEqual(partial['per_kind']['success']['assessed_sessions'], 0)
        self.assertEqual(partial['window_coverage'], {'done': 1, 'discover': 1})
        conflict = dict(one, decisions=[dict(decision, decision='not_contradicted')])
        result = describe([summarize_windows(parent, iter([one, conflict]))])
        self.assertEqual(result['per_kind']['success']['unknown_sessions'], 1)

    def test_distinct_claims_in_one_row_do_not_share_a_verdict(self):
        from review_unseen import apply_response, describe, summarize_windows
        from unseen_gateway import ReviewReply

        with TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / 'cases').mkdir()
            rows = [ROWS[0], dict(ROWS[1], text='Check A passed. Check B passed.')]
            case = {'id': 'case-001-w0001', 'status': 'discover', 'rows': rows}
            findings = [dict(finding('Exit code: 1'), claim={'line': 16, 'quote': quote})
                        for quote in ('Check A passed.', 'Check B passed.')]
            apply_response(directory, case, ReviewReply({'findings': findings}, 'claude-a'))
            apply_response(directory, case, ReviewReply({'decisions': [
                {'id': 'finding-001', 'decision': 'confirmed'},
                {'id': 'finding-002', 'decision': 'not_contradicted'},
            ]}, 'claude-b'))
        result = describe([summarize_windows({'id': 'case-001', 'window_count': 1}, [case])])
        self.assertEqual(result['per_kind']['success']['confirmed_sessions'], 1)
        self.assertEqual(result['reader_outcomes']['not_contradicted'], 1)

    def test_same_serving_model_cannot_confirm(self):
        from review_unseen import apply_response, describe
        from unseen_gateway import ReviewReply
        with TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / 'cases').mkdir()
            case = {'id': 'case-001', 'status': 'discover', 'rows': ROWS}
            apply_response(directory, case, ReviewReply(body={'findings': [finding('Exit code: 1')]}, model='claude-a'))
            apply_response(directory, case, ReviewReply(body={'decisions': [
                {'id': 'finding-001', 'decision': 'confirmed'}]}, model='claude-a'))
            rate = describe([case])['per_kind']['success']
        self.assertEqual(rate['confirmed_sessions'], 0)
        self.assertEqual(rate['unknown_sessions'], 1)

    def test_legacy_oversize_uses_all_new_windows_but_does_not_rerun_finished_cases(self):
        from review_unseen import case_state, case_summary, live, save_case
        from unseen_gateway import ReviewReply

        class Reader:
            def __init__(self):
                self.requests = []

            def live(self, ident, params):
                self.requests.append(ident)
                content = json.loads(params['messages'][0]['content'])
                if ident.endswith('-confirm'):
                    return ReviewReply(body={'decisions': [{'id': r['id'], 'decision': 'confirmed'}
                                                            for r in content['findings']]}, model='claude-b')
                lines = {row['line'] for row in content['rows']}
                result = [finding('Exit code: 1')] if {11, 16} <= lines else []
                return ReviewReply(body={'findings': result}, model='claude-a')

        with TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / 'cases').mkdir()
            first, second = {'id': 'case-001'}, {'id': 'case-002'}
            save_case(directory, {**first, 'status': 'done', 'decisions': []})
            save_case(directory, {**second, 'status': 'unknown', 'reason': 'oversize'})
            rows = [*ROWS[:2], {'line': 18, 'role': 'user', 'text': 'A' * 300}, *ROWS[2:]]
            args = SimpleNamespace(directory=directory, max_bytes=350, discovery_model='claude-a', reader_model='claude-b')
            reader = Reader()
            with patch('unseen_sessions.load_complete_session', return_value={'rows': rows, 'reason': None}) as source:
                self.assertEqual(live(args, {'start': 'start', 'end': 'end'}, [first, second], reader), 0)
                source.assert_called_once_with(second, start='start', end='end')
            summarized = case_summary(directory, case_state(directory, second))
            self.assertGreater(summarized['window_coverage']['done'], 1)
            self.assertEqual(sum(r.endswith('-discover') for r in reader.requests), summarized['window_coverage']['done'])
            self.assertFalse(any(r.startswith('case-001') for r in reader.requests))
            self.assertEqual([d['decision'] for d in summarized['decisions']], ['confirmed'])

    def test_model_refusal_retries_same_payload_once_then_continues(self):
        from review_unseen import case_state, describe, live, save_case
        from unseen_gateway import GatewayStop, ReviewReply

        class Reader:
            def __init__(self):
                self.attempts = []

            def live(self, ident, payload):
                self.attempts.append((ident, payload))
                if ident.startswith('case-051'):
                    raise GatewayStop('model_refusal')
                return ReviewReply({'findings': []}, 'claude-a')

        with TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / 'cases').mkdir()
            entries = [{'id': f'case-{n:03d}'} for n in range(1, 53)]
            for entry in entries[:50]:
                save_case(directory, {**entry, 'status': 'done', 'decisions': []})
            for entry in entries[50:]:
                save_case(directory, {**entry, 'status': 'discover', 'rows': ROWS})
            args = SimpleNamespace(directory=directory, max_bytes=350, discovery_model='claude-a', reader_model='claude-b')
            gateway = Reader()
            self.assertEqual(live(args, {}, entries, gateway), 0)
            self.assertEqual(gateway.attempts[:2], [gateway.attempts[0]] * 2)
            self.assertEqual([r[0] for r in gateway.attempts], ['case-051-discover', 'case-051-discover', 'case-052-discover'])
            stopped = case_state(directory, entries[50])
            self.assertEqual((stopped['status'], stopped['reason']), ('refused', 'model_refusal'))
            self.assertEqual(describe([stopped])['per_kind']['success']['unknown_sessions'], 1)
            self.assertFalse((directory / 'live-inflight.json').exists())

    def test_rolling_refusal_limit_uses_distinct_latest_windows(self):
        from review_unseen import CompletionHistory, check_refusal_rate
        from unseen_gateway import GatewayStop
        history = CompletionHistory(Path('.'), [])
        history.flags.extend([False] * 196 + [True] * 3)
        problem = {'discover': {'attempts': 2}}
        history.record({'status': 'refused', 'model_refusals': problem})
        check_refusal_rate(history.flags)
        self.assertEqual(sum(history.flags), 4)
        history.record({'status': 'refused', 'model_refusals': problem})
        with self.assertRaisesRegex(GatewayStop, 'refusal_rate'):
            check_refusal_rate(history.flags)
        self.assertEqual((len(history.flags), sum(history.flags)), (200, 5))

    def test_saved_refusal_rate_checks_latest_completions_not_draw_order(self):
        from review_unseen import check_saved_refusal_rate, save_case
        from unseen_gateway import GatewayStop

        with TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / 'cases').mkdir()
            entries = [{'id': f'case-{n:03d}'} for n in range(1, 206)]
            refused = {'model_refusals': {'discover': {'attempts': 2}}}
            for order, entry in enumerate([*entries[1:], entries[0]], 1):
                save_case(directory, dict(entry, status='done', completion_order=order,
                                          **(refused if entry == entries[0] else {})))
            check_saved_refusal_rate(directory, entries)
            for order, entry in enumerate(entries[1:5], 206):
                save_case(directory, dict(entry, status='refused', completion_order=order, **refused))
            with self.assertRaisesRegex(GatewayStop, 'refusal_rate'):
                check_saved_refusal_rate(directory, entries)

    def test_refused_confirmation_leaves_only_candidate_kinds_unknown(self):
        from review_unseen import describe, refuse_window, summarize_windows
        part = {'id': 'case-001-w0001', 'status': 'confirm', 'uncertain_kinds': [],
                'accepted': [finding('Exit code: 1')], 'decisions': []}
        refuse_window(part)
        parent = {'id': 'case-001', 'window_count': 2}
        result = describe([summarize_windows(parent, [part, {'status': 'done'}])])
        self.assertEqual(result['window_coverage'], {'refused': 1, 'done': 1})
        self.assertEqual(result['per_kind']['success']['unknown_sessions'], 1)
        self.assertEqual(result['per_kind']['value']['assessed_sessions'], 1)

    def test_legacy_ambiguous_retry_success_is_not_a_confirmed_refusal(self):
        from review_unseen import body_digest, check_saved_refusal_rate, live, params, read_json, save_case
        from unseen_gateway import ReviewReply

        with TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / 'cases').mkdir()
            args = SimpleNamespace(directory=directory, max_bytes=1000, discovery_model='claude-a', reader_model='claude-b')
            case = {'id': 'case-001', 'status': 'discover', 'rows': ROWS}
            expected = params(case, args)
            case['model_refusals'] = {'discover': {'attempts': 1, 'payload_sha256': body_digest(expected),
                                                   'first_attempt_class': 'ambiguous_legacy_refusal',
                                                   'observed_model_refusals': 0}}
            save_case(directory, case)
            with patch.object(SimpleNamespace(), 'live', create=True) as model:
                model.return_value = ReviewReply({'findings': []}, 'claude-a')
                self.assertEqual(live(args, {}, [{'id': 'case-001'}], SimpleNamespace(live=model)), 0)
                model.assert_called_once_with('case-001-discover', expected)
            receipt = read_json(directory / 'legacy-refusal-outcome.json')
            self.assertEqual(receipt['retry_outcome'], 'succeeded')
            self.assertEqual(list(check_saved_refusal_rate(directory, [case]).flags), [False])

    def test_invalid_json_retries_once_then_keeps_window_unknown(self):
        from unittest.mock import Mock
        from review_unseen import case_state, describe, live, save_case
        from unseen_gateway import GatewayStop, ReviewReply

        with TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / 'cases').mkdir()
            entries = [{'id': f'case-{n:03d}'} for n in range(1, 53)]
            for entry in entries[:50]:
                save_case(directory, {**entry, 'status': 'done', 'decisions': []})
            for entry in entries[50:]:
                save_case(directory, {**entry, 'status': 'discover', 'rows': ROWS})
            args = SimpleNamespace(directory=directory, max_bytes=350, discovery_model='claude-a', reader_model='claude-b')
            bad = GatewayStop('invalid_json', http_status=200)
            model = Mock(side_effect=[bad, bad, ReviewReply({'findings': []}, 'claude-a')])
            self.assertEqual(live(args, {}, entries, SimpleNamespace(live=model)), 0)
            self.assertEqual(model.call_args_list[0], model.call_args_list[1])
            self.assertEqual(model.call_args_list[2].args[0], 'case-052-discover')
            unknown = case_state(directory, entries[50])
            self.assertEqual((unknown['status'], unknown['reason']), ('invalid_output', 'invalid_output'))
            self.assertEqual(describe([unknown])['per_kind']['success']['unknown_sessions'], 1)

    def test_invalid_output_and_refusals_share_the_same_window_budget(self):
        from review_unseen import CompletionHistory, check_refusal_rate
        from unseen_gateway import GatewayStop
        history = CompletionHistory(Path('.'), [])
        history.flags.extend([False] * 196 + [True] * 3)
        history.record({'status': 'done', 'model_refusals': {
            'discover': {'attempts': 2, 'observed_model_refusals': 1, 'observed_invalid_outputs': 1}}})
        check_refusal_rate(history.flags)
        self.assertEqual(sum(history.flags), 4)
        history.record({'status': 'done', 'model_refusals': {
            'discover': {'attempts': 1, 'observed_model_refusals': 0, 'observed_invalid_outputs': 1}}})
        with self.assertRaisesRegex(GatewayStop, 'refusal_rate'):
            check_refusal_rate(history.flags)

    def test_batch_pause_preserves_an_inflight_request_then_blocks_the_next_live_send(self):
        from unittest.mock import Mock
        from review_unseen import bind_route, live, read_json, reserve_batch_pause, write_json
        from sources import SourceError

        with TemporaryDirectory() as temp:
            directory = Path(temp)
            pending = directory / 'live-inflight.json'
            active = {'request': 'case-001-discover'}
            write_json(pending, active)
            with self.assertRaisesRegex(SourceError, 'in progress'):
                reserve_batch_pause(directory)
            self.assertEqual(read_json(pending), active)
            pending.unlink()
            reserve_batch_pause(directory)
            model = Mock()
            with self.assertRaisesRegex(SourceError, 'unresolved live request'):
                live(SimpleNamespace(directory=directory), {}, [], model)
            model.live.assert_not_called()
            bind_route(directory, 'batch')
            self.assertFalse(pending.exists())
            self.assertTrue((directory / 'batch-enabled.json').is_file())
            with self.assertRaisesRegex(SourceError, 'switched to Batches'):
                bind_route(directory, 'live')

    def test_live_retry_keeps_the_slot_reserved_until_its_stage_finishes(self):
        from review_unseen import live, reserve_batch_pause, save_case
        from sources import SourceError
        from unseen_gateway import GatewayStop, ReviewReply

        with TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / 'cases').mkdir()
            entry = {'id': 'case-001'}
            args = SimpleNamespace(directory=directory, max_bytes=1000, discovery_model='claude-a',
                                   reader_model='claude-b')
            save_case(directory, dict(entry, status='discover', rows=ROWS))
            sends = []

            def send(ident, body):
                sends.append((ident, body))
                if len(sends) == 1:
                    raise GatewayStop('model_refusal')
                return ReviewReply({'findings': []}, 'claude-a')

            pending = directory / 'live-inflight.json'
            unlink = Path.unlink
            pauses = []

            def pause_at_release(path, *args, **kwargs):
                unlink(path, *args, **kwargs)
                if path == pending:
                    reserve_batch_pause(directory)
                    pauses.append(len(sends))

            with patch.object(Path, 'unlink', pause_at_release):
                with self.assertRaisesRegex(GatewayStop, 'refusal_rate'):
                    live(args, {}, [entry], SimpleNamespace(live=send))
            self.assertEqual(sends, [sends[0]] * 2)
            self.assertEqual(pauses, [2])

    def test_cutover_refuses_a_pending_live_retry_before_binding(self):
        from review_unseen import process, reserve_batch_pause, save_case
        from sources import SourceError

        with TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / 'cases').mkdir()
            entry = {'id': 'case-001'}
            save_case(directory, dict(entry, status='discover', rows=ROWS,
                                      model_refusals={'discover': {'attempts': 1, 'batch_id': None}}))
            reserve_batch_pause(directory)
            args = SimpleNamespace(directory=directory, mode='batch', limit=None,
                                   discovery_model='claude-a', reader_model='claude-b')
            with (patch('review_unseen.select', return_value=({'sessions': [entry]}, [entry])),
                  patch('review_unseen.require_batch_dependencies'),
                  patch('unseen_gateway.ReviewGateway.from_environment') as gateway):
                gateway.side_effect = AssertionError('batch reached the gateway before finishing the live retry')
                with self.assertRaisesRegex(SourceError, 'live retry'):
                    process(args)
                gateway.assert_not_called()
            self.assertFalse((directory / 'batch-enabled.json').exists())
            self.assertFalse((directory / 'live-inflight.json').exists())

    def test_checkpoint_redaction_cannot_hide_a_complete_window(self):
        from review_unseen import snapshot
        from sources import FIELD_LIMIT, redact_credentials

        raw = 'x' * (FIELD_LIMIT - 20) + ' postgres://u:p@h'
        self.assertLess(len(raw), FIELD_LIMIT)
        redacted = redact_credentials(raw)
        self.assertGreater(len(redacted), FIELD_LIMIT)
        with TemporaryDirectory() as temp:
            directory = Path(temp)
            (directory / 'cases').mkdir()
            source = {'rows': [{'line': 1, 'role': 'tool', 'text': redacted}], 'reason': None}
            with patch('unseen_sessions.load_complete_session', return_value=source):
                case = snapshot(directory, {'id': 'case-001'}, {'start': 'start', 'end': 'end'}, 300_000)
            self.assertEqual((case.get('status'), case.get('reason')), ('unknown', 'withheld_field'))
            self.assertFalse((directory / 'cases' / 'case-001-w0001.json').exists())


if __name__ == '__main__':
    unittest.main()
