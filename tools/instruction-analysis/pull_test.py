from dataclasses import asdict
from pathlib import Path
from tempfile import TemporaryDirectory
import json
import unittest

START = '2026-01-01T00:00:00Z'
END = '2026-01-02T00:00:00Z'
OWNER = 'owner@example.com'
AT = '2026-01-01T10:00:00Z'


def event(number, *, kind='comment.created', act=None, actor=OWNER, at=AT):
    return {'id': number, 'type': kind, 'actor': {'kind': 'user', 'id': actor, 'act': act},
            'created_at': at, 'issue_key': 'EX-1', 'payload': {'id': f'example-{number}',
            **({'answer': {'text': 'That did not answer the question.'}} if kind == 'ask.answered'
               else {'body': 'Read the complete output.'})}}


class PullTest(unittest.TestCase):
    def test_typed_positions_in_different_files_have_distinct_ids(self):
        from pull import collect_words
        first = dict(host='example-box', session_id='same-session', raw_file='before.jsonl',
                     raw_line=5, ts=AT, text='The first example is wrong.')
        second = dict(first, raw_file='after.jsonl', text='This next example is wrong too.')
        copy = dict(first, raw_file='before-copy.jsonl')
        words, counts = collect_words([], [first, second, copy], {}, START, END, OWNER, 'example-box')
        self.assertEqual({word.raw_file for word in words}, {'before.jsonl', 'after.jsonl'})
        self.assertEqual(counts['restart_copies'], 1)
        self.assertEqual(len({word.id for word in words}), 2)

    def test_equal_typed_messages_in_distinct_sessions_are_not_restart_copies(self):
        from pull import collect_words
        first = dict(host='example-box', session_id='session-a', raw_file='before.jsonl',
                     raw_line=5, ts=AT, text='The example is still wrong.')
        second = dict(first, session_id='session-b', raw_file='after.jsonl')
        words, counts = collect_words([], [first, second], {}, START, END, OWNER, 'example-box')
        self.assertEqual({word.session_id for word in words}, {'session-a', 'session-b'})
        self.assertEqual(counts['restart_copies'], 0)

    def test_does_not_assert_authorship_of_unchecked_short_typed_messages(self):
        from pull import collect_words
        typed = [dict(host='example-box', session_id='s3', raw_file='example.jsonl',
                      raw_line=9, ts=AT, text='Fix the test.')]
        words, counts = collect_words([], typed, {}, START, END, OWNER, 'example-box')
        self.assertEqual(words, [])
        self.assertEqual(counts['typed_authorship_unchecked'], 1)

    def test_personal_token_act_without_a_session_has_unknown_authorship(self):
        from pull import collect_words
        events = [event(1, kind='ask.answered', act={'token_id': 'personal-token'}), event(2)]
        words, counts = collect_words(events, [], {}, START, END, OWNER, 'example-box')
        self.assertEqual([word.id for word in words], ['dispatch:2'])
        self.assertEqual(counts['personal_token_authorship_unchecked'], 1)
        self.assertEqual(counts['agent_writes'], 0)

    def test_sender_scan_uses_a_long_line_after_a_short_heading(self):
        from pull import agent_written
        text = '# Goal\nRerun the example benchmark before you answer.'
        rows = [{'text': text, 'ts': AT}]
        def query(sql):
            self.assertIn('Rerun the example benchmark before you answer.', sql)
            return [{'needle': 1, 'at': '2026-01-01T09:59:00Z', 'call_id': 'sent'}]
        self.assertEqual({i: call['call_id'] for i, call in agent_written(rows, query).items()}, {0: 'sent'})

    def test_c_exclusions_and_account_only_negative_control(self):
        from pull import collect_words
        from labels import read_labels, owner_labels
        dispatch = [event(1, kind='ask.answered', act={'session': 's1'}),
                    event(2, act={'session': 's2'}), event(3),
                    event(4, actor='someone@example.com'), event(5, at=END)]
        typed = [dict(host='legion-example', session_id='s1', raw_file='example.jsonl',
                      raw_line=5, ts=AT, text='Continue fixture. Issue: EX-1. Phase: testing.'),
                 dict(host='example-box', session_id='s3', raw_file='example.jsonl',
                      raw_line=9, ts=AT, text='Open the example output and respond.')]
        words, counts = collect_words(dispatch, typed, {1: {'call_id': 'c1'}}, START, END,
                                      OWNER, 'example-box')
        self.assertEqual([word.id for word in words], ['dispatch:3'])
        self.assertEqual(counts['agent_writes'], 2)
        self.assertEqual(counts['agent_written_answers'], 1)
        self.assertEqual(counts['agent_written_comments'], 1)
        self.assertEqual(counts['daemon_notices'], 1)
        self.assertEqual(counts['agent_written_prompts'], 1)
        self.assertEqual(counts['other_people'], 1)
        self.assertEqual(counts['outside_window'], 1)
        stripped = [dict(e, actor=dict(e['actor'], act=None)) for e in dispatch]
        same_host = [dict(r, host='example-box') for r in typed]
        account_only, _ = collect_words(stripped, same_host, {}, START, END, OWNER, 'example-box')
        self.assertEqual(len(account_only), 5)
        with TemporaryDirectory() as path:
            file = Path(path) / 'labels.jsonl'
            file.write_text(json.dumps({'case_id': 'case-1', 'labeler': 'test@example.com',
                'identity_source': 'tailscale', 'verdict': 'agree', 'at': AT}) + '\n')
            labels = read_labels(file)
            self.assertEqual(len(labels), 1)
            self.assertEqual(owner_labels(labels, OWNER), [])

    def test_read_labels_drops_a_label_without_a_valid_time_zone_aware_time(self):
        from labels import read_labels
        rows = [{'case_id': f'case-{i}', 'labeler': 'test@example.com', 'identity_source': 'tailscale',
                 'verdict': 'agree', 'at': at} for i, at in enumerate(('not-a-date', '2026-01-01T10:00:00', AT))]
        with TemporaryDirectory() as path:
            file = Path(path) / 'labels.jsonl'
            file.write_text(''.join(json.dumps(row) + '\n' for row in rows))
            self.assertEqual([label.case_id for label in read_labels(file)], ['case-2'])

    def test_pages_by_id_and_does_not_stop_at_an_out_of_order_timestamp(self):
        from pull import dispatch_events
        paths = []
        def get(path):
            paths.append(path)
            return {1: [event(1, at=END), event(2)], 2: [event(3)]}[len(paths)]
        self.assertEqual([r['id'] for r in dispatch_events(get, END, limit=2)], [1, 2, 3])
        self.assertIn('after=2&limit=2&as_of=', paths[1])

    def test_empty_receipt_names_unread_sources(self):
        from pull import pull_words
        with TemporaryDirectory() as path:
            receipt = pull_words(START, END, Path(path), owner=OWNER, host='example-box',
                                 get=lambda _: [], query=lambda _: [])
            self.assertEqual(receipt.sources, {'dispatch': 'UNKNOWN', 'transcripts': 'UNKNOWN'})
            self.assertEqual(json.loads((Path(path) / 'pull-receipt.json').read_text()), asdict(receipt))

    def test_agent_sender_evidence_requires_a_call_in_the_preceding_day(self):
        from pull import agent_written
        rows = [{'text': 'Run the fixture benchmark before you answer.', 'ts': AT}]
        def query(sql):
            self.assertIn("2025-12-31 00:00:00", sql)
            self.assertIn("2026-01-02 00:00:00", sql)
            return [{'needle': 1, 'at': at, 'call_id': call} for at, call in
                    [('2025-12-31T09:59:59Z', 'too-early'), (AT, 'same-time'),
                     ('2026-01-01T10:01:00Z', 'too-late'), ('2026-01-01T09:59:00Z', 'matches')]]
        self.assertEqual({i: call['call_id'] for i, call in agent_written(rows, query).items()}, {0: 'matches'})

    def test_dispatch_replies_direct_messages_and_broadcast_copies_keep_dispatch_provenance(self):
        from pull import pull_words
        from sources import read_rows
        messages = [event(1, kind='comment.answered'), event(2, kind='message.answered'),
                    event(3, kind='message.created'), event(4, kind='message.created', actor='other@example.com')]
        for item in messages[2:]:
            item['payload']['target'] = 'session:target'
            item['payload']['body'] = f'Example direct delivery {item["id"]}.'
        messages[2]['payload']['broadcast_id'] = 'broadcast-fixture'
        rows = [dict(host='example-box', session_id='target', raw_file='example.jsonl',
                     raw_line=i, ts='2026-01-01T10:00:01Z', text=item['payload']['body'])
                for i, item in enumerate(messages[2:], 1)]
        def query(sql):
            if 'FROM loads' in sql:
                return [{'host': 'example-box', 'at': END}]
            if 'session_id, raw_file, raw_line' in sql:
                return rows
            return []
        with TemporaryDirectory() as d:
            path = Path(d)
            receipt = pull_words(START, END, path, owner=OWNER, host='example-box',
                                 get=lambda _: messages, query=query)
            words = list(read_rows(path / 'words.jsonl'))
            self.assertEqual([w['id'] for w in words], ['dispatch:1', 'dispatch:2', 'dispatch:3'])
            self.assertEqual(words[-1]['raw_line'], 1)
            self.assertEqual(receipt.exclusions['dispatch_rendered_rows'], 2)

    def test_reads_truncated_dispatch_words_and_does_not_keep_the_rendered_copy(self):
        from urllib.parse import parse_qs, urlsplit
        from pull import pull_words
        from sources import SourceError, read_rows
        direct = event(1, kind='message.created')
        direct['payload'].update(target='session:target', body='Example direct correction', body_truncated=True)
        comment = event(2)
        comment['payload'].update(body='Example comment correction', body_truncated=True)
        missing = event(3)
        missing['payload'].update(body='Example unread correction', body_truncated=True)
        direct_text = 'Example direct correction, with enough detail to use.'
        comment_text = 'Example comment correction, with additional evidence.'
        typed = dict(host='example-box', session_id='target', raw_file='example.jsonl',
                     raw_line=9, ts='2026-01-01T10:00:01Z', text=direct_text)

        def get(path):
            if path.startswith('/api/v1/events/log?'):
                return [direct, comment, missing]
            target = urlsplit(path)
            self.assertEqual(parse_qs(target.query), {'as_of': [AT]})
            if target.path == '/api/v1/comments/example-2':
                return {'comment': {'id': 'example-2', 'body': comment_text}, 'replies': []}
            if target.path == '/api/v1/comments/example-3':
                raise SourceError('fixture source denied this comment')
            self.fail(f'unexpected read: {path}')

        def query(sql):
            if 'FROM loads' in sql:
                return [{'host': 'example-box', 'at': END}]
            if 'session_id, raw_file, raw_line' in sql:
                return [typed]
            return []

        with TemporaryDirectory() as d:
            path = Path(d)
            receipt = pull_words(START, END, path, owner=OWNER, host='example-box', get=get, query=query)
            words = list(read_rows(path / 'words.jsonl'))
            self.assertEqual([(row['id'], row['text']) for row in words],
                             [('dispatch:1', direct_text), ('dispatch:2', comment_text)])
            self.assertEqual(receipt.exclusions['dispatch_rendered_rows'], 1)
            self.assertEqual(receipt.exclusions['dispatch_body_unknown'], 1)
            [error] = read_rows(path / 'dispatch-body-errors.jsonl')
            self.assertEqual(error['error'], 'fixture source denied this comment')

    def test_production_pull_counts_notices_and_single_prompts_and_marks_stale_load(self):
        from pull import pull_words
        from sources import read_rows
        typed = dict(host='example-box', session_id='s0', raw_file='example.jsonl',
                     raw_line=1, ts=AT, text='Please read the output.')
        def query(sql):
            if 'FROM loads' in sql:
                return [{'host': 'example-box', 'at': AT}]
            if 'GROUP BY session_id' in sql:
                return [{'session_id': 's0', 'n': 1}]
            if 'GROUP BY' in sql:
                return [{'host': 'legion-example', 'daemon': 1, 'n': 3},
                        {'host': 'other-example', 'daemon': 0, 'n': 4}]
            if 'session_id, raw_file, raw_line' in sql:
                return [typed]
            return []
        with TemporaryDirectory() as d:
            path = Path(d)
            receipt = pull_words(START, END, path, owner=OWNER, host='example-box',
                                 get=lambda _: [event(1), dict(event(2), actor={'kind': 'session', 'id': 'agent'})],
                                 query=query)
            self.assertTrue(receipt.sources['transcripts'].startswith('UNKNOWN'))
            self.assertEqual(receipt.exclusions['daemon_notices'], 1)
            self.assertEqual(receipt.exclusions['legion_host_other_typed_rows'], 2)
            self.assertEqual(receipt.exclusions['other_hosts'], 4)
            self.assertEqual(receipt.exclusions['other_actors'], 1)
            self.assertEqual(receipt.exclusions['kept_single_prompt_rows'], 1)
            [word] = [w for w in read_rows(path / 'words.jsonl') if w['source'] == 'typed']
            self.assertTrue(word['single_prompt'])

    def test_empty_cloud_label_prefix_is_not_an_access_refusal(self):
        from subprocess import CompletedProcess
        from unittest.mock import patch
        from labels import read_labels
        from sources import SourceError
        prefix = 'gs://example-test/labels'
        uri = f'{prefix}/**.json'
        command = ['gcloud', 'storage', 'cat', uri]
        header = 'ERROR: (gcloud.storage.cat) The following URLs matched no objects or files:\n'
        for stderr in ('ERROR: (gcloud.storage.cat) One or more URLs matched no objects.\n', f'{header}{uri}\n'):
            with self.subTest(stderr=stderr), patch('labels.subprocess.run', return_value=CompletedProcess(
                    command, 1, '', stderr)) as run:
                self.assertEqual(read_labels(prefix), [])
                self.assertEqual(run.call_args.args[0], command)
        for stderr in ('ERROR: (gcloud.storage.cat) HTTPError 403: access denied.\n',
                       f'{header}gs://example-test/elsewhere/**.json\n'):
            with self.subTest(stderr=stderr), patch('labels.subprocess.run', return_value=CompletedProcess(
                    command, 1, '', stderr)), self.assertRaises(SourceError):
                read_labels(prefix)
