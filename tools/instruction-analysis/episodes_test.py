from pathlib import Path
from tempfile import TemporaryDirectory
import unittest

from pull import Word
from sources import read_rows


def row(line, kind, text='', *, file='x.jsonl', host='example-box', session='s1'):
    return dict(host=host, session_id=session, raw_file=file, raw_line=line, seq=line,
                ts=f'2026-01-01T00:00:{line:02d}Z', kind=kind, role=kind, text=text)


def raw_message(line, role, text):
    return dict(type='message', timestamp=f'2026-01-01T00:00:{line:02d}Z',
                message=dict(role=role, content=[dict(type='text', text=text)]))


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

    def test_raw_async_result_stays_at_its_line_in_the_next_turn(self):
        from episodes import build_episodes
        rows = [row(2, 'user', 'Check the lock', host='legion-example'),
                row(3, 'assistant', 'Inspect the result', host='legion-example'),
                row(5, 'assistant', 'Start another turn', host='legion-example')]
        typed = Word('typed-1', rows[0]['ts'], 'Check the lock', 'typed',
                     'legion-example', 's1', 'x.jsonl', 2)
        raw = [
            dict(type='session', id='s1'),
            raw_message(2, 'user', 'Check the lock'),
            raw_message(3, 'assistant', 'Inspect the result'),
            dict(type='custom_message', customType='async-result', id='result-1',
                 timestamp='2026-01-01T00:00:04Z', display=True, content='Lock check exited 1'),
            raw_message(5, 'assistant', 'Start another turn'),
        ]
        with TemporaryDirectory() as d:
            build_episodes([typed], Path(d), deliveries=[], session_rows=lambda _: rows,
                           raw_session=lambda *_: raw)
            [episode] = read_rows(Path(d) / 'episodes.jsonl')
            self.assertEqual(episode['source'], 'legion-postgres')
            self.assertEqual([(r['raw_line'], r['kind'], r['turn']) for r in episode['after']],
                             [(3, 'assistant', 1), (4, 'async_result', 1)])
            self.assertEqual(episode['after'][1]['raw']['content'], 'Lock check exited 1')

    def test_rejects_same_length_raw_session_with_a_different_user_turn(self):
        from episodes import build_episodes
        from sources import SourceError
        rows = [row(2, 'user', 'Check the lock', host='legion-example'),
                row(3, 'assistant', 'Inspect the result', host='legion-example')]
        raw = [
            dict(type='session', id='s1'),
            raw_message(2, 'user', 'Check the lock'),
            raw_message(3, 'assistant', 'Inspect the result'),
        ]
        for identity, source in [('typed-1', 'typed'), ('dispatch:17', 'dispatch')]:
            word = Word(identity, rows[0]['ts'], 'Check the lock', source,
                        'legion-example', 's1', 'x.jsonl', 2)
            with self.subTest(source=source), TemporaryDirectory() as d:
                build_episodes([word], Path(d), deliveries=[], session_rows=lambda _: rows,
                               raw_session=lambda *_: raw)
                [episode] = read_rows(Path(d) / 'episodes.jsonl')
                self.assertEqual(episode['source'], 'legion-postgres')
            wrong = [raw[0], raw_message(2, 'user', 'Check the cache'), raw[2]]
            with self.subTest(source=source), TemporaryDirectory() as d, self.assertRaises(SourceError):
                build_episodes([word], Path(d), deliveries=[], session_rows=lambda _: rows,
                               raw_session=lambda *_: wrong)

    def test_rejects_same_length_raw_session_with_a_different_dispatch_card(self):
        from episodes import build_episodes
        from sources import SourceError
        card = row(2, 'system', 'envoy:\n  id: dispatch-17\n  dispatch:\n    type: comment.created',
                   host='legion-example')
        card['role'] = 'custom:envoy-message'
        answer = Word('dispatch:17', card['ts'], 'Correct the result', 'dispatch')
        rows = [card, row(3, 'assistant', 'I will correct it', host='legion-example')]
        raw = [
            dict(type='session', id='s1'),
            dict(type='custom_message', customType='envoy-message', id='card-1',
                 timestamp=card['ts'], display=True, content=[dict(type='text', text=card['text'])]),
            raw_message(3, 'assistant', 'I will correct it'),
        ]
        with TemporaryDirectory() as d:
            build_episodes([answer], Path(d), deliveries=[card], session_rows=lambda _: rows,
                           raw_session=lambda *_: raw)
            [episode] = read_rows(Path(d) / 'episodes.jsonl')
            self.assertEqual(episode['source'], 'legion-postgres')
        wrong_card = 'envoy:\n  id: dispatch-18\n  dispatch:\n    type: comment.created'
        wrong = [raw[0], dict(raw[1], content=[dict(type='text', text=wrong_card)]), raw[2]]
        with TemporaryDirectory() as d, self.assertRaises(SourceError):
            build_episodes([answer], Path(d), deliveries=[card], session_rows=lambda _: rows,
                           raw_session=lambda *_: wrong)

    def test_uses_normalized_episode_when_raw_session_is_missing(self):
        from episodes import build_episodes
        rows = [row(2, 'user', 'Check the lock', host='legion-example'),
                row(3, 'assistant', 'Inspect the result', host='legion-example')]
        typed = Word('typed-1', rows[0]['ts'], 'Check the lock', 'typed',
                     'legion-example', 's1', 'x.jsonl', 2)
        with TemporaryDirectory() as d:
            counts = build_episodes([typed], Path(d), deliveries=[], session_rows=lambda _: rows,
                                    raw_session=lambda *_: None)
            [episode] = read_rows(Path(d) / 'episodes.jsonl')
            self.assertEqual(counts['postgres_sessions_missing'], 1)
            self.assertEqual(episode['source'], 'transcript-store')
            self.assertEqual([r['text'] for r in episode['after']], ['Inspect the result'])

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

    def test_unattributable_earlier_user_row_does_not_bound_context(self):
        from episodes import build_episodes
        typed = Word('typed-1', '2026-01-01T00:00:06Z', 'Check the revised result', 'typed',
                     'example-box', 's1', 'x.jsonl', 6)
        rows = [row(1, 'assistant', 'Outside the episode'),
                row(2, 'user', 'Check the original result'),
                row(3, 'assistant', 'Keep this evidence'),
                row(4, 'user', 'OK'),
                row(5, 'assistant', 'Keep this evidence too'),
                row(6, 'user', 'Check the revised result')]
        with TemporaryDirectory() as d:
            build_episodes([typed], Path(d), deliveries=[], session_rows=lambda _: rows,
                           raw_session=lambda *_: None, typed_host='example-box', query=lambda _: [])
            [episode] = read_rows(Path(d) / 'episodes.jsonl')
            self.assertEqual([r['raw_line'] for r in episode['before']], [3, 5])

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
