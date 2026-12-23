from datetime import date
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from kinds import Codebook, Kind
from labels import Label
from sources import SourceError, write_rows

START, END = '2026-01-05T00:00:00Z', '2026-01-12T00:00:00Z'
LOGIN = 'reviewer@example.invalid'


def episode(i):
    return {'id': f'e{i}', 'session_id': f's{i}', 'status': 'linked', 'raw_file': 'fixture.jsonl',
            'message': {'ts': START, 'raw_line': 3, 'text': 'Read the result before reporting.'},
            'before': [{'kind': 'tool_call', 'role': 'read', 'raw_line': 1, 'text': 'result.txt', 'tool_call_id': 'call'},
                       {'kind': 'tool_result', 'raw_line': 2, 'text': 'exited 1', 'tool_call_id': 'call'}],
            'after': [{'kind': 'assistant', 'raw_line': 4, 'text': 'I will fix the failed check.'}]}


def proposal(i):
    return {'episode_id': f'e{i}', 'status': 'classified',
            'labels': [{'case_id': f'case{i}', 'sample_commit': f'rev{i}', 'kind': 'bad_count',
                        'reason': 'The output is not a pass.', 'lines': [2]}]}


def review(i, *, author=LOGIN, revision=None, source='tailscale', at=START, verdict='disagree', dataset='fixture-week'):
    return Label(f'case{i}', author, source, verdict, at, sample_commit=revision or f'rev{i}', dataset=dataset)


# The review datasets the batch receipts list, each with the cases exported into it.
REVIEWS = {'fixture-week': frozenset((f'case{i}', f'rev{i}') for i in range(31))}

class PageDataTest(unittest.TestCase):
    def test_only_labels_of_cases_exported_for_review_count(self):
        # The startup dataset can carry the case ID and revision of a real exported proposal. Its
        # label is no review, nor is the self-check's; both go to their own row, not to the owner,
        # stale and other counts. A label counts only on a case its own review dataset exported.
        import labels
        results = [proposal(i) for i in range(3)]
        exported = {'fixture-week': frozenset({('case0', 'rev0'), ('case1', 'rev1')}),
                    'other-week': frozenset({('case2', 'rev2')})}
        edits = [review(0, dataset='planted-check'),
                 review(0, author='labeler-selfcheck', verdict='approve', dataset='planted-check'),
                 review(1), review(2)]
        changes = labels.review_effects(results, edits, LOGIN, review_cases=exported)
        self.assertEqual([label.case_id for label in changes.accepted], ['case1'])
        self.assertEqual(changes.dismissed, frozenset({('case1', 'rev1')}))
        self.assertEqual((changes.non_review, changes.other_or_unsigned, changes.stale), (2, 0, 1))
        nothing = labels.review_effects(results, edits[:2], LOGIN, review_cases=exported)
        self.assertEqual((nothing.accepted, nothing.non_review, nothing.other_or_unsigned, nothing.stale), ((), 2, 0, 0))

    def test_stored_labels_keep_their_dataset(self):
        import labels
        with TemporaryDirectory() as tmp:
            for name, dataset in (('a.json', 'planted-check'), ('b.json', 'fixture-week')):
                (Path(tmp) / name).write_text(json.dumps({
                    'dataset': dataset, 'case_id': 'case0', 'sample_commit': 'rev0', 'labeler': LOGIN,
                    'identity_source': 'tailscale', 'verdict': 'agree', 'at': START}))
            stored = labels.read_labels(tmp)
        self.assertEqual(sorted(label.dataset for label in stored), ['fixture-week', 'planted-check'])

    def test_review_batch_receipts_list_their_exported_cases(self):
        import labels
        with TemporaryDirectory() as tmp:
            receipts = {'a.json': {'dataset': 'fixture-week', 'week_start': '2026-01-05', 'seed': 7},
                        'b.json': {'dataset': 'fixture-week', 'cases': [{'case_id': 'case1', 'sample_commit': 'rev1'}]},
                        'c.json': {'dataset': 'other-week', 'cases': []}}
            for name, receipt in receipts.items():
                (Path(tmp) / name).write_text(json.dumps(receipt))
            self.assertEqual(labels.read_review_cases(tmp),
                             {'fixture-week': frozenset({('case1', 'rev1')}), 'other-week': frozenset()})
            (Path(tmp) / 'd.json').write_text(json.dumps({'cases': []}))
            with self.assertRaises(SourceError):
                labels.read_review_cases(tmp)
        self.assertEqual(labels.read_review_cases(None), {})

    def test_export_receipt_lists_each_exported_case(self):
        from export import build_packet, review_receipt
        packet = build_packet([(episode(1), proposal(1)), (episode(2), proposal(2))], 'fixture-week')
        self.assertEqual(review_receipt(packet, date(2026, 1, 5), 7), {
            'dataset': 'fixture-week', 'week_start': '2026-01-05', 'seed': 7,
            'cases': [{'case_id': 'case1', 'sample_commit': 'rev1'}, {'case_id': 'case2', 'sample_commit': 'rev2'}]})

    def test_export_checks_the_receipt_path_before_it_writes_the_packet(self):
        from argparse import Namespace
        from unittest.mock import patch
        import export
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            write_rows(root / 'episodes.jsonl', [episode(i) for i in range(2)])
            write_rows(root / 'labels.jsonl', [proposal(i) for i in range(2)])
            (root / 'dangling.json').symlink_to(root / 'nowhere.json')
            for receipt, output in ((root / 'dangling.json', root / 'a.eval'), (root / 'same.eval', root / 'same.eval'),
                                    (root / 'receipt', root / 'c.eval')):
                args = Namespace(input=root, output=output, receipt=receipt, dataset='fixture-week',
                                 week_start=date(2026, 1, 5), seed=7)
                with self.subTest(receipt=receipt.name), patch('export.write_packet') as write:
                    self.assertEqual(export.run(args), 2)
                    write.assert_not_called()
            args = Namespace(input=root, output=root / 'b.eval', receipt=root / 'b.json', dataset='fixture-week',
                             week_start=date(2026, 1, 5), seed=7)
            with patch('export.write_packet') as write:
                self.assertEqual(export.run(args), 0)
            write.assert_called_once()
            self.assertEqual((root / 'b.json').stat().st_mode & 0o777, 0o600)
            self.assertEqual(len(json.loads((root / 'b.json').read_text())['cases']), 2)

    def test_only_current_signed_disagreements_change_counts(self):
        import labels
        import report
        episodes = [episode(i) for i in range(4)]
        results = [proposal(i) for i in range(4)]
        changes = labels.review_effects(results, [review(0), review(1, author='other@example.invalid'),
            review(2, revision='stale'), review(3, source='typed')], LOGIN, review_cases=REVIEWS)
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            write_rows(root / 'episodes.jsonl', episodes)
            write_rows(root / 'labels.jsonl', results)
            report.write_cases(root, episodes)
            book = Codebook('fixture', (Kind('bad_count', 'Wrong count', 'Wrong', 'Right', ()),))
            metadata = {'start': START, 'end': END, 'started_at': START, 'commit': 'fixture',
                        'models': ['fixture'], 'wall_seconds': 0}
            raw = report.render_report(root, book, metadata, {}, [])
            corrected = report.render_report(root, book, metadata, {}, [], reviews=changes)
            self.assertIn('| `bad_count` | 4 | 4 |', raw)
            self.assertIn('| `bad_count` | 3 | 3 |', corrected)
            self.assertEqual(report.verify_report(corrected, root, START, END, reviews=changes)['kinds'], 1)
            with self.assertRaisesRegex(ValueError, 'count differs'):
                report.verify_report(raw, root, START, END, reviews=changes)
        self.assertEqual(changes.other_or_unsigned, 2)
        self.assertEqual(changes.stale, 1)
        self.assertFalse(changes.reopened)

    def test_a_review_removes_its_kind_from_frozen_predictions_only(self):
        # The frozen rule counts named predictions, a cited proposal or a missing citation. A signed
        # disagreement removes only the kind of the proposal it reviewed.
        import labels
        import report
        frozen = {**proposal(0), 'named_predictions': ['bad_count', 'wrong_scope'], 'unresolved_kinds': [],
                  'missing_citations': ['wrong_scope']}
        changes = labels.review_effects([frozen], [review(0)], LOGIN, review_cases=REVIEWS)
        self.assertEqual(report._counted_kinds(frozen, None), {'bad_count', 'wrong_scope'})
        self.assertEqual(report._counted_kinds(frozen, changes), {'wrong_scope'})
        self.assertEqual(report._counted_kinds(frozen, labels.review_effects([frozen], [review(0)], 'x@example.invalid',
                                                                             review_cases=REVIEWS)),
                         {'bad_count', 'wrong_scope'})

    def test_two_distinct_disagreements_reopen_one_definition_in_the_same_week(self):
        import labels
        results = [proposal(i) for i in range(3)]
        self.assertEqual(labels.review_effects(results, [review(0), review(1)], LOGIN, review_cases=REVIEWS).reopened,
                         {('2026-01-05', 'bad_count'): ('case0', 'case1')})
        self.assertFalse(labels.review_effects(results, [review(0), review(0), review(1, at=END)], LOGIN,
                                               review_cases=REVIEWS).reopened)
        self.assertFalse(labels.review_effects(results, [review(0), review(1), review(1, at=END, verdict='agree')], LOGIN,
                                               review_cases=REVIEWS).reopened)

    def test_weekly_sample_is_stable_and_contains_twenty_distinct_episodes(self):
        import labels
        episodes = [episode(i) for i in range(31)]
        results = [proposal(i) for i in range(31)]
        results[30]['status'] = 'classification_unknown'
        batch = labels.weekly_batch(episodes, results, date(2026, 1, 5), seed=210)
        keys = {e['id'] for e, _ in batch}
        self.assertEqual(len(batch), 20)
        self.assertEqual(len(keys), 20)
        self.assertNotIn('e30', keys)
        self.assertEqual(batch, labels.weekly_batch(reversed(episodes), reversed(results), date(2026, 1, 5), seed=210))
        self.assertNotEqual(batch, labels.weekly_batch(episodes, results, date(2026, 1, 5), seed=211))

    def test_export_preserves_revision_and_conversation(self):
        from export import build_packet
        packet = build_packet([(episode(1), proposal(1))], 'fixture-week')
        [sample] = packet['samples']
        self.assertEqual((sample['id'], sample['metadata']['sample_commit']), ('case1', 'rev1'))
        self.assertEqual(sample['scores']['label']['value'], 'bad_count')
        self.assertEqual(sample['scores']['label']['explanation'], 'The output is not a pass.')
        self.assertEqual(sample['scores']['label']['answer'], 'Evidence lines: 2')
        call, result, correction, answer = sample['messages']
        self.assertEqual(call['tool_calls'][0]['id'], result['tool_call_id'])
        self.assertEqual(call['content'], '[Source line 1]')
        self.assertEqual(result['content'], '[Source line 2]\nexited 1')
        self.assertEqual(correction['content'], '[Source line 3]\nRead the result before reporting.')
        self.assertEqual(answer['content'], '[Source line 4]\nI will fix the failed check.')

    def assertViewerShowsEveryResult(self, messages):
        # Inspect's viewer (log-viewer 0.3.291) groups the tool results after a message under that
        # message, takes the first call of an ID and the first result of a call, and shows a failed
        # call's error message in place of its output.
        ids = [call['id'] for m in messages for call in m.get('tool_calls', [])]
        self.assertEqual(len(ids), len(set(ids)), 'a call ID repeats')
        holder, answered = None, set()
        for message in messages:
            if message['role'] != 'tool':
                holder, answered = message, set()
                continue
            self.assertIn(message['tool_call_id'], [call['id'] for call in holder.get('tool_calls', [])])
            self.assertNotIn(message['tool_call_id'], answered, 'a second result of one call is hidden')
            answered.add(message['tool_call_id'])
            if 'error' in message:
                self.assertIn(message['error']['message'], message['content'])

    def test_export_preserves_tool_errors_and_distinguishes_background_results(self):
        from export import build_packet
        item = episode(1)
        item['before'][1]['raw'] = {'content': 'exited 1', 'toolCallId': 'call', 'isError': True}
        item['after'].append({'kind': 'async_result', 'raw_line': 5, 'text': 'Delayed check failed'})
        [sample] = build_packet([(item, proposal(1))], 'fixture-week')['samples']
        self.assertEqual(sample['messages'][1]['error'], {'type': 'unknown', 'message': 'exited 1'})
        self.assertEqual(sample['messages'][1]['content'], '[Source line 2]\nexited 1')
        self.assertNotEqual(sample['messages'][-1]['role'], 'user')
        self.assertIn('Delayed check failed', sample['messages'][-1]['content'])
        self.assertViewerShowsEveryResult(sample['messages'])

    def test_export_puts_each_tool_result_after_the_message_holding_its_call(self):
        # The episode builder splits one assistant message into a row per part, all on its source
        # line, a call sometimes before the text after it.
        from export import build_packet
        item = episode(1)
        item['before'] = [
            {'kind': 'assistant', 'role': 'assistant', 'raw_line': 1, 'text': 'Earlier turn.'},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 2, 'text': 'result.txt', 'tool_call_id': 'call'},
            {'kind': 'thinking', 'role': 'assistant', 'raw_line': 2, 'text': 'Check the file first.'},
            {'kind': 'tool_result', 'raw_line': 3, 'text': 'exited 1', 'tool_call_id': 'call'},
            {'kind': 'thinking', 'role': 'assistant', 'raw_line': 4, 'text': 'Then the log.'},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 4, 'text': 'log.txt', 'tool_call_id': 'second'},
            {'kind': 'tool_result', 'raw_line': 5, 'text': 'empty', 'tool_call_id': 'second'}]
        [sample] = build_packet([(item, proposal(1))], 'fixture-week')['samples']
        messages = sample['messages']
        self.assertViewerShowsEveryResult(messages)
        self.assertEqual([m['content'] for m in messages[:6]], [
            '[Source line 1]\nEarlier turn.', '[Source line 2]\nCheck the file first.', '[Source line 3]\nexited 1',
            '[Source line 4]\nThen the log.', '[Source line 4]', '[Source line 5]\nempty'])
        self.assertEqual([[c['id'] for c in m.get('tool_calls', [])] for m in messages[:6]],
                         [[], ['call'], [], [], ['second'], []])

    def test_export_shows_repeated_call_ids_and_late_results(self):
        from export import build_packet
        item = episode(1)
        item['before'] = [
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 1, 'text': 'a.txt', 'tool_call_id': 'same'},
            {'kind': 'tool_result', 'raw_line': 2, 'text': 'first output', 'tool_call_id': 'same'},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 3, 'text': 'b.txt', 'tool_call_id': 'same'},
            {'kind': 'tool_result', 'raw_line': 4, 'text': 'second output', 'tool_call_id': 'same'},
            {'kind': 'tool_call', 'role': 'bash', 'raw_line': 5, 'text': 'make check &', 'tool_call_id': 'bg'},
            {'kind': 'assistant', 'role': 'assistant', 'raw_line': 6, 'text': 'Waiting for the check.'},
            {'kind': 'async_result', 'raw_line': 7, 'raw': {'content': 'check failed', 'toolCallId': 'bg'}}]
        [sample] = build_packet([(item, proposal(1))], 'fixture-week')['samples']
        messages = sample['messages']
        self.assertViewerShowsEveryResult(messages)
        self.assertEqual([m['tool_call_id'] for m in messages if m['role'] == 'tool'], ['same'])
        self.assertEqual([c['id'] for c in messages[2]['tool_calls']], ['same (2)'])
        self.assertEqual(messages[3]['content'], '[Source line 4]\n[Result of one of the tool calls same; the transcript '
                                                 'gives several calls that ID]\nsecond output')
        self.assertEqual(messages[6]['content'], '[Source line 7]\n[Result of the earlier tool call bg]\ncheck failed')

    def test_export_matches_results_to_calls_in_order_and_keeps_groups_whole(self):
        from export import build_packet
        item = episode(1)
        item['before'] = [
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 10, 'text': 'x.txt', 'tool_call_id': 'dup'},
            {'kind': 'tool_call', 'role': 'bash', 'raw_line': 10, 'text': 'ls', 'tool_call_id': 'dup'},
            {'kind': 'tool_result', 'raw_line': 11, 'raw': {'content': 'ls output', 'toolCallId': 'dup', 'toolName': 'bash'}},
            {'kind': 'tool_result', 'raw_line': 12, 'raw': {'content': 'x output', 'toolCallId': 'dup', 'toolName': 'read'}},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 15, 'text': 'p.txt', 'tool_call_id': 'twin'},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 15, 'text': 'q.txt', 'tool_call_id': 'twin'},
            {'kind': 'tool_result', 'raw_line': 16, 'text': 'p output', 'tool_call_id': 'twin'},
            {'kind': 'tool_result', 'raw_line': 17, 'text': 'q output', 'tool_call_id': 'twin'},
            {'kind': 'tool_call', 'role': 'bash', 'raw_line': 20, 'text': 'make check &', 'tool_call_id': 'bg'},
            {'kind': 'tool_result', 'raw_line': 21, 'text': 'started', 'tool_call_id': 'bg'},
            {'kind': 'async_result', 'raw_line': 21, 'raw': {'content': 'finished', 'toolCallId': 'bg'}},
            {'kind': 'assistant', 'role': 'assistant', 'raw_line': 22, 'text': 'Meanwhile, the log.'},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 23, 'text': 'log.txt', 'tool_call_id': 'now'},
            {'kind': 'async_result', 'raw_line': 24, 'raw': {'content': 'check failed', 'toolCallId': 'bg'}},
            {'kind': 'tool_result', 'raw_line': 25, 'text': 'now output', 'tool_call_id': 'now'},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 30, 'text': 'cut.txt', 'tool_call_id': 'st'},
            {'kind': 'assistant', 'role': 'assistant', 'raw_line': 31, 'text': 'Again.'},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 32, 'text': 'cut.txt', 'tool_call_id': 'st'},
            {'kind': 'tool_result', 'raw_line': 33, 'text': 'second try', 'tool_call_id': 'st'},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 40, 'text': 'a', 'tool_call_id': 'same'},
            {'kind': 'tool_result', 'raw_line': 41, 'text': 'a output', 'tool_call_id': 'same'},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 42, 'text': 'b', 'tool_call_id': 'same'},
            {'kind': 'tool_result', 'raw_line': 43, 'text': 'b output', 'tool_call_id': 'same'},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 44, 'text': 'c', 'tool_call_id': 'same (2)'},
            {'kind': 'tool_result', 'raw_line': 45, 'text': 'c output', 'tool_call_id': 'same (2)'},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 50, 'text': 'r.txt', 'tool_call_id': 'pair'},
            {'kind': 'tool_call', 'role': 'bash', 'raw_line': 50, 'text': 'pwd', 'tool_call_id': 'pair'},
            {'kind': 'tool_result', 'raw_line': 51, 'raw': {'content': 'r output', 'toolCallId': 'pair', 'toolName': 'read'}},
            {'kind': 'tool_result', 'raw_line': 52, 'raw': {'content': 'r again', 'toolCallId': 'pair', 'toolName': 'read'}},
            {'kind': 'tool_result', 'raw_line': 53, 'raw': {'content': 'pwd output', 'toolCallId': 'pair', 'toolName': 'bash'}},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 60, 'text': 'v.txt', 'tool_call_id': 'cross'},
            {'kind': 'tool_result', 'raw_line': 61, 'raw': {'content': 'v initial', 'toolCallId': 'cross', 'toolName': 'read'}},
            {'kind': 'assistant', 'role': 'assistant', 'raw_line': 62, 'text': 'Now a command.'},
            {'kind': 'tool_call', 'role': 'bash', 'raw_line': 63, 'text': 'date', 'tool_call_id': 'cross'},
            {'kind': 'async_result', 'raw_line': 64, 'raw': {'content': 'v delayed', 'toolCallId': 'cross', 'toolName': 'read'}},
            {'kind': 'tool_result', 'raw_line': 65, 'raw': {'content': 'date output', 'toolCallId': 'cross', 'toolName': 'bash'}},
            {'kind': 'tool_call', 'role': 'bash', 'raw_line': 70, 'text': 'uptime', 'tool_call_id': 'only'},
            {'kind': 'tool_result', 'raw_line': 71, 'raw': {'content': 'odd output', 'toolCallId': 'only', 'toolName': 'unrun_tool'}},
            {'kind': 'tool_result', 'raw_line': 72, 'raw': {'content': 'uptime output', 'toolCallId': 'only', 'toolName': 'bash'}},
            {'kind': 'async_result', 'raw_line': 73, 'raw': {'content': 'unnamed late', 'toolCallId': 'cross'}}]
        [sample] = build_packet([(item, proposal(1))], 'fixture-week')['samples']
        messages = sample['messages']
        self.assertViewerShowsEveryResult(messages)
        shown = {}
        for message in messages:
            for call in message.get('tool_calls', []):
                shown[call['id']] = call['arguments']['raw']
        results = {m['tool_call_id']: m['content'].split('\n', 1)[1] for m in messages if m['role'] == 'tool'}
        self.assertEqual({shown[i]: text for i, text in results.items()},
                         {'x.txt': 'x output', 'ls': 'ls output', 'make check &': 'started',
                          'log.txt': 'now output', 'a': 'a output', 'c': 'c output', 'r.txt': 'r output',
                          'pwd': 'pwd output', 'v.txt': 'v initial', 'date': 'date output', 'uptime': 'uptime output'})
        contents = [m['content'] for m in messages]
        for line, call, text in ((16, 'twin', 'p output'), (17, 'twin', 'q output'), (33, 'st', 'second try'),
                                 (43, 'same', 'b output')):
            self.assertIn(f'[Source line {line}]\n[Result of one of the tool calls {call}; the transcript gives several '
                          f'calls that ID]\n{text}', contents)
        started = contents.index('[Source line 21]\nstarted')
        self.assertEqual(contents[started + 1], '[Source line 21]\n[Result of the earlier tool call bg]\nfinished')
        now = contents.index('[Source line 25]\nnow output')
        self.assertEqual(contents[now + 1], '[Source line 24]\n[Result of the earlier tool call bg]\ncheck failed')
        pwd = contents.index('[Source line 53]\npwd output')
        self.assertEqual(contents[pwd + 1], '[Source line 52]\n[Result of the earlier tool call pair]\nr again')
        date = contents.index('[Source line 65]\ndate output')
        self.assertEqual(contents[date + 1], '[Source line 64]\n[Result of the earlier tool call cross]\nv delayed')
        uptime = contents.index('[Source line 72]\nuptime output')
        self.assertEqual(contents[uptime + 1:uptime + 3], [
            '[Source line 71]\n[Result of a unrun_tool call with ID only; no unrun_tool call above has that ID]\nodd output',
            '[Source line 73]\n[Result of one of the tool calls cross; the transcript gives several calls that ID]\n'
            'unnamed late'])

    def test_export_keeps_long_parts_of_one_line_apart(self):
        from export import build_packet
        from sources import FIELD_LIMIT
        item = episode(1)
        long = 'x ' * (FIELD_LIMIT // 2 - 100)
        item['before'] = [
            {'kind': 'thinking', 'role': 'assistant', 'raw_line': 1, 'text': long},
            {'kind': 'assistant', 'role': 'assistant', 'raw_line': 1, 'text': long},
            {'kind': 'tool_call', 'role': 'read', 'raw_line': 1, 'text': 'result.txt', 'tool_call_id': 'call'},
            {'kind': 'tool_result', 'raw_line': 2, 'text': 'exited 1', 'tool_call_id': 'call'}]
        [sample] = build_packet([(item, proposal(1))], 'fixture-week')['samples']
        self.assertViewerShowsEveryResult(sample['messages'])
        self.assertEqual([len(m['content']) > FIELD_LIMIT // 2 for m in sample['messages'][:2]], [True, True])

    def test_export_redacts_all_argument_keys_without_losing_colliding_values(self):
        from export import build_packet
        item = episode(1)
        keys = ['ghp_' + 'a' * 35, 'ghp_' + 'b' * 35]
        item['before'][0] = {'kind': 'assistant', 'raw_line': 1, 'raw': {'content': [
            {'type': 'toolCall', 'id': 'call', 'name': 'read',
             'arguments': {'nested': [{keys[0]: 'first', keys[1]: 'second'}]}}]}}
        sample, = build_packet([(item, proposal(1))], 'fixture-week')['samples']
        arguments = sample['messages'][0]['tool_calls'][0]['arguments']['nested'][0]
        self.assertEqual(set(arguments.values()), {'first', 'second'})
        self.assertTrue(set(keys).isdisjoint(arguments))

    def test_export_refuses_to_hide_evidence_on_rescan(self):
        from export import build_packet
        from sources import FIELD_LIMIT, SourceError
        item = episode(1)
        item['after'][0]['raw'] = {'content': [
            {'type': 'text', 'text': 'a' * (FIELD_LIMIT // 2 + 1)},
            {'type': 'text', 'text': 'b' * (FIELD_LIMIT // 2 + 1)}]}
        with self.assertRaisesRegex(SourceError, 'withhold'):
            build_packet([(item, proposal(1))], 'fixture-week')
