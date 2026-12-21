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
    def test_c_exclusions_and_account_only_negative_control(self):
        from pull import collect_words
        from labels import read_labels, owner_labels
        dispatch = [event(1, kind='ask.answered', act={'session': 's1'}),
                    event(2, act={'session': 's2'}), event(3),
                    event(4, actor='someone@example.com'), event(5, at=END)]
        typed = [dict(host='legion-example', session_id='s1', raw_file='example.jsonl',
                      raw_line=5, ts=AT, text='Continue EX-1 with the next phase.'),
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
        self.assertEqual(sum(e['actor']['id'] == OWNER for e in dispatch[:3]) + len(typed), 5)
        with TemporaryDirectory() as path:
            file = Path(path) / 'labels.jsonl'
            file.write_text(json.dumps({'case_id': 'case-1', 'labeler': 'test@example.com',
                'identity_source': 'tailscale', 'verdict': 'agree', 'at': AT}) + '\n')
            labels = read_labels(file)
            self.assertEqual(len(labels), 1)
            self.assertEqual(owner_labels(labels, OWNER), [])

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
