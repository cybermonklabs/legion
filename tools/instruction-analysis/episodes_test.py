from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from pull import Word
from sources import read_rows


def row(line, kind, text='', *, file='x.jsonl', host='example-box', session='s1'):
    return dict(host=host, session_id=session, raw_file=file, raw_line=line, seq=line,
                ts=f'2026-01-01T00:00:{line:02d}Z', kind=kind, role=kind, text=text)


class EpisodesTest(unittest.TestCase):
    def test_keeps_the_tool_result_and_only_one_next_agent_turn(self):
        from episodes import build_episodes
        typed = Word('typed-1', '2026-01-01T00:00:02Z', 'First', 'typed', 'example-box', 's1', 'x.jsonl', 2)
        answer = Word('dispatch:17', '2026-01-01T00:00:05Z', 'Correct the result', 'dispatch')
        rows = [row(1, 'assistant', 'Not in the second episode'), row(2, 'user', 'First'),
                row(3, 'assistant', 'Run a check'), row(4, 'tool_result', 'exit: 1'),
                row(5, 'system', 'envoy:\n  id: dispatch-17\n  dispatch:\n    type: comment.created'),
                row(6, 'assistant', 'I will correct it'), row(7, 'tool_result', 'corrected'),
                row(8, 'assistant', 'Not part of the next turn')]
        rows[4]['role'] = 'custom:envoy-message'
        with TemporaryDirectory() as d:
            counts = build_episodes([typed, answer], Path(d), deliveries=[rows[4]],
                                    session_rows=lambda _: rows, raw_session=lambda *_: None)
            self.assertEqual(counts['unlinked_messages'], 0)
            episodes = list(read_rows(Path(d) / 'episodes.jsonl'))
            self.assertEqual(len(episodes), 2)
            second = next(e for e in episodes if e['id'] == answer.id)
            self.assertEqual([r['raw_line'] for r in second['before']], [3, 4])
            self.assertEqual([r['raw_line'] for r in second['after']], [6, 7])
            self.assertEqual(second['before'][1]['text'], 'exit: 1')
            self.assertEqual(second['message']['raw_line'], 5)
            self.assertEqual(second['source'], 'transcript-store')

    def test_raw_parts_require_contiguous_offsets(self):
        from episodes import join_parts
        from sources import SourceError
        with self.assertRaises(SourceError):
            join_parts([{'kind': 0, 'start_offset': 0, 'content': 'hello'},
                        {'kind': 1, 'start_offset': 6, 'content': 'missing byte'}])
        self.assertEqual(join_parts([{'kind': 0, 'start_offset': 0, 'content': 'é'},
                                     {'kind': 1, 'start_offset': 2, 'content': 'a'}]), 'éa')

    def test_unlinked_message_stays_auditable_but_is_not_a_clean_case(self):
        from episodes import build_episodes
        answer = Word('dispatch:17', '2026-01-01T00:00:05Z', 'Correct the result', 'dispatch')
        with TemporaryDirectory() as d:
            counts = build_episodes([answer], Path(d), deliveries=[], session_rows=lambda _: [],
                                    raw_session=lambda *_: None)
            self.assertEqual(counts['unlinked_messages'], 1)
            [item] = read_rows(Path(d) / 'episodes.jsonl')
            self.assertEqual(item['status'], 'unlinked')

    def test_previous_human_message_before_window_still_bounds_context(self):
        from episodes import build_episodes
        answer = Word('dispatch:17', '2026-01-01T00:00:05Z', 'Correct the result', 'dispatch')
        earlier = row(2, 'system', 'envoy:\n  id: dispatch-12\n  dispatch:\n    type: comment.created')
        current = row(5, 'system', 'envoy:\n  id: dispatch-17\n  dispatch:\n    type: comment.created')
        earlier['role'] = current['role'] = 'custom:envoy-message'
        rows = [row(1, 'assistant', 'Not part of this episode'), earlier,
                row(3, 'assistant', 'Relevant turn'), current]
        with TemporaryDirectory() as d:
            build_episodes([answer], Path(d), deliveries=[current], session_rows=lambda _: rows,
                           raw_session=lambda *_: None, prior_dispatch={'dispatch:12'})
            [item] = read_rows(Path(d) / 'episodes.jsonl')
            self.assertEqual([r['raw_line'] for r in item['before']], [3])

    def test_named_ask_author_wins_over_earlier_delivery_to_bystander(self):
        from episodes import build_episodes
        answer = Word('dispatch:17', '2026-01-01T00:00:01Z', 'Correct the result', 'dispatch',
                      event={'payload': {'author': {'kind': 'session', 'id': 'author'}}})
        early = row(3, 'system', 'envoy:\n  id: dispatch-17', session='bystander')
        late = row(5, 'system', 'envoy:\n  id: dispatch-17', session='author')
        early['role'] = late['role'] = 'custom:envoy-message'
        rows = [row(2, 'assistant', 'Wrong session', session='bystander'), early,
                row(4, 'assistant', 'Turn being corrected', session='author'), late]
        with TemporaryDirectory() as d:
            build_episodes([answer], Path(d), deliveries=[early, late], session_rows=lambda _: rows,
                           raw_session=lambda *_: None)
            [item] = read_rows(Path(d) / 'episodes.jsonl')
            self.assertEqual(item['session_id'], 'author')
            self.assertEqual([r['text'] for r in item['before']], ['Turn being corrected'])
