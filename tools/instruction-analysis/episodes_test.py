import http.server
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import threading
import unittest
from unittest.mock import patch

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

    def test_caps_before_context_but_keeps_large_next_turn_and_original_size(self):
        from episodes import build_episodes

        text = 'Read the failed output.'
        typed = Word('typed-1', '2026-01-01T00:00:05Z', text, 'typed',
                     'example-box', 's1', 'x.jsonl', 5)
        past = 'earlier output line\n' * 11_000
        followup = 'next action line\n' * 12_000
        cells = [row(4, 'tool_result', past), row(5, 'user', text), row(6, 'assistant', followup)]
        with TemporaryDirectory() as d:
            path = Path(d)
            receipt = build_episodes([typed], path, deliveries=[], session_rows=lambda _: cells,
                                     raw_session=lambda *_: None)
            [case] = read_rows(path / 'episodes.jsonl')
            self.assertEqual(case['before'][0]['text'], past[-200_000:])
            self.assertEqual(case['after'][0]['text'], followup)
            self.assertEqual(case['original_evidence_chars'], len(past) + len(text) + len(followup))
            self.assertEqual(case['before_window']['cut']['raw_line'], 4)
            self.assertEqual(receipt['before_context_cut'], 1)

    def test_raw_anchor_checks_redaction_without_scanning_discarded_history(self):
        from episodes import build_episodes
        from sources import redact_credentials

        token = 'ghp_' + 'q' * 36
        message = f'Correct the session with {token}'
        typed = Word('typed-1', '2026-01-01T00:00:02Z', redact_credentials(message), 'typed',
                     'legion-example', 's1', 'x.jsonl', 2)
        raw = [{'type': 'session', 'irrelevant': 'not evidence'},
               raw_message(2, 'user', message), raw_message(3, 'assistant', 'The full next turn.')]
        read = []

        def redact(record):
            read.append(record)
            return redact_credentials(record)

        with TemporaryDirectory() as d:
            path = Path(d)
            build_episodes([typed], path, deliveries=[], session_rows=lambda _: [],
                           raw_session=lambda *_: raw, redact=redact)
            [case] = read_rows(path / 'episodes.jsonl')
            self.assertEqual(case['source'], 'legion-postgres')
            self.assertEqual(case['after'][0]['raw']['content'][0]['text'], 'The full next turn.')
            self.assertNotIn(token, str(case))
            self.assertNotIn(raw[0], read)

    def test_independent_session_batches_read_concurrently_and_write_in_order(self):
        from threading import Barrier
        from episodes import build_episodes

        rendezvous = Barrier(2, timeout=4)
        words = [Word(f'typed:{i}', '2026-01-01T00:00:05Z', 'Check the result.', 'typed',
                      'example-box', f's{i:02d}', f'{i:02d}.jsonl', 5) for i in range(33)]

        def read(keys):
            rendezvous.wait()
            return [row(5, 'user', 'Check the result.', host=host, session=session, file=file)
                    for host, session, file in keys]

        with TemporaryDirectory() as d:
            path = Path(d)
            build_episodes(words, path, deliveries=[], session_rows=read, raw_session=lambda *_: None)
            self.assertEqual([item['id'] for item in read_rows(path / 'episodes.jsonl')], [word.id for word in words])

    def test_missing_oversized_field_is_counted_before_model_selection(self):
        from episodes import build_episodes

        text = 'Look at the failed tool result.'
        typed = Word('typed-1', '2026-01-01T00:00:05Z', text, 'typed',
                     'example-box', 's1', 'x.jsonl', 5)
        cells = [row(4, 'tool_result', 'a' * 270000), row(5, 'user', text)]
        with TemporaryDirectory() as d:
            path = Path(d)
            receipt = build_episodes([typed], path, deliveries=[], session_rows=lambda _: cells,
                                     raw_session=lambda *_: None)
            [case] = read_rows(path / 'episodes.jsonl')
            self.assertEqual(case['status'], 'redaction_context_unavailable')
            self.assertEqual(receipt['redaction_context_unavailable'], 1)
            self.assertEqual(case['before'][0]['text'], '[redacted oversized field]')

    def test_prefers_complete_normalized_calls_and_results_to_raw_journal(self):
        from episodes import build_episodes
        host = 'legion-example'
        typed = Word('typed-1', '2026-01-01T00:00:05Z', 'The check failed.', 'typed',
                     host, 's1', 'x.jsonl', 5)
        rows = [row(2, 'assistant', 'I will verify.', host=host),
                dict(row(3, 'tool_call', 'Check the output.', host=host), tool_call_id='check'),
                dict(row(4, 'tool_result', 'exit 1', host=host), tool_call_id='check'),
                row(5, 'user', typed.text, host=host),
                row(6, 'assistant', 'I will correct it.', host=host)]
        with TemporaryDirectory() as d:
            counts = build_episodes([typed], Path(d), deliveries=[], session_rows=lambda _: rows,
                                    raw_session=lambda *_: self.fail('complete episode did not need a raw read'))
            [case] = read_rows(Path(d) / 'episodes.jsonl')
            self.assertEqual((case['source'], case['status']), ('transcript-store', 'linked'))
            self.assertEqual(case['before'][-1]['text'], 'exit 1')
            self.assertEqual(counts['raw_journal_unread_episodes'], 1)
            self.assertEqual(counts['postgres_sessions_missing'], 0)

    def test_unread_raw_journal_does_not_make_an_incomplete_legion_case_linked(self):
        from episodes import build_episodes
        host = 'legion-example'
        typed = Word('typed-1', '2026-01-01T00:00:05Z', 'The check failed.', 'typed',
                     host, 's1', 'x.jsonl', 5)
        rows = [dict(row(4, 'tool_call', 'Check the output.', host=host), tool_call_id='check'),
                row(5, 'user', typed.text, host=host)]
        with TemporaryDirectory() as d:
            counts = build_episodes([typed], Path(d), deliveries=[], session_rows=lambda _: rows,
                                    raw_session=lambda *_: None)
            [case] = read_rows(Path(d) / 'episodes.jsonl')
            self.assertEqual(case['status'], 'incomplete_transcript')
            self.assertEqual(counts['raw_journal_unread_episodes'], 1)
            self.assertEqual(counts['incomplete_transcripts'], 1)
            self.assertEqual(counts['postgres_sessions_missing'], 1)

    def test_raw_fallback_reads_independent_files_concurrently(self):
        from threading import Barrier
        from episodes import build_episodes
        host = 'legion-example'
        barrier = Barrier(2, timeout=2)
        typed = [Word(f'typed:{i}', '2026-01-01T00:00:02Z', 'The check failed.', 'typed',
                      host, f's{i}', f'{i}.jsonl', 2) for i in range(2)]
        def read_raw(*_):
            barrier.wait()
            return [dict(type='session'), raw_message(2, 'user', 'The check failed.'),
                    raw_message(3, 'assistant', 'I will correct it.')]
        with TemporaryDirectory() as d:
            counts = build_episodes(typed, Path(d), deliveries=[], session_rows=lambda _: [],
                                    raw_session=read_raw)
            self.assertEqual([case['source'] for case in read_rows(Path(d) / 'episodes.jsonl')],
                             ['legion-postgres', 'legion-postgres'])
            self.assertEqual(counts['raw_journal_unread_episodes'], 0)

    def test_raw_async_result_stays_at_its_line_in_the_next_turn(self):
        from episodes import build_episodes
        rows = [row(2, 'user', 'Check the lock', host='legion-example'),
                row(3, 'assistant', 'Inspect the result', host='legion-example'),
                dict(row(3, 'tool_call', 'Check the lock.', host='legion-example'), tool_call_id='lock'),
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
                row(3, 'assistant', '[shaken tool result fixture]', host='legion-example')]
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
        rows = [card, row(3, 'assistant', '[shaken tool result fixture]', host='legion-example')]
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

    def test_keeps_complete_normalized_episode_without_requiring_raw_availability(self):
        from episodes import build_episodes
        rows = [row(2, 'user', 'Check the lock', host='legion-example'),
                row(3, 'assistant', 'Inspect the result', host='legion-example')]
        typed = Word('typed-1', rows[0]['ts'], 'Check the lock', 'typed',
                     'legion-example', 's1', 'x.jsonl', 2)
        with TemporaryDirectory() as d:
            counts = build_episodes([typed], Path(d), deliveries=[], session_rows=lambda _: rows,
                                    raw_session=lambda *_: self.fail('complete normalized evidence has no raw dependency'))
            [episode] = read_rows(Path(d) / 'episodes.jsonl')
            self.assertEqual(counts['postgres_sessions_missing'], 0)
            self.assertEqual(counts['raw_journal_unread_episodes'], 1)
            self.assertEqual(episode['raw_journal'], 'UNKNOWN')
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


class Google:
    """The metadata server's token of the pod and the IAM Credentials API's generateAccessToken, as
    one server on this machine: each token it mints is `sql-token-<n>`, expiring at `EXPIRE_TIME`."""

    def __init__(self, case):
        self.minted = []
        google = self

        class Handler(http.server.BaseHTTPRequestHandler):
            def log_message(self, *args):
                pass

            def answer(self, status, body):
                data = json.dumps(body).encode()
                self.send_response(status)
                self.send_header('Content-Type', 'application/json')
                self.send_header('Content-Length', str(len(data)))
                self.end_headers()
                self.wfile.write(data)

            def do_GET(self):
                if (self.path == '/computeMetadata/v1/instance/service-accounts/default/token'
                        and self.headers.get('Metadata-Flavor') == 'Google'):
                    self.answer(200, {'access_token': POD_TOKEN, 'expires_in': 3599})
                else:
                    self.answer(404, {})

            def do_POST(self):
                body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
                google.minted.append((self.path, self.headers.get('Authorization'), body))
                self.answer(200, {'accessToken': f'sql-token-{len(google.minted)}', 'expireTime': EXPIRE_TIME})

        server = http.server.HTTPServer(('127.0.0.1', 0), Handler)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        case.addCleanup(server.server_close)
        case.addCleanup(server.shutdown)
        host = f'127.0.0.1:{server.server_address[1]}'
        for patcher in (patch.dict('os.environ', {'GCE_METADATA_HOST': host}),
                        patch('sources.IAM_CREDENTIALS', f'http://{host}/v1/projects/-/serviceAccounts/')):
            patcher.start()
            case.addCleanup(patcher.stop)


EXPIRE_TIME, EXPIRES = '2026-12-25T13:00:00.000000000Z', 1798203600.0
ACCOUNT = 'reader@example.iam.gserviceaccount.com'
POD_TOKEN = 'pod-token'


class LegionLoginTest(unittest.TestCase):
    def test_each_psql_gets_a_token_of_the_account_in_its_password_file_until_five_minutes_before_expiry(self):
        from episodes import LegionSessions
        from sources import PgTokenLogin

        google = Google(self)
        now = [EXPIRES - 3600]
        with TemporaryDirectory() as d:
            passfile = Path(d) / 'pgpass'
            sessions = LegionSessions({'example-host': 'infra'}, PgTokenLogin(ACCOUNT, passfile, clock=lambda: now[0]))
            self.assertEqual(sessions.env('example-host')['PGSERVICE'], 'infra')
            self.assertEqual((passfile.read_text(), passfile.stat().st_mode & 0o777), ('*:*:*:*:sql-token-1\n', 0o600))
            self.assertEqual(google.minted, [(f'/v1/projects/-/serviceAccounts/{ACCOUNT}:generateAccessToken',
                                              'Bearer ' + POD_TOKEN,
                                              {'scope': ['https://www.googleapis.com/auth/sqlservice.login']})])
            now[0] = EXPIRES - 301
            sessions.env('example-host')
            self.assertEqual(passfile.read_text(), '*:*:*:*:sql-token-1\n')
            now[0] = EXPIRES - 300
            sessions.env('example-host')
            self.assertEqual(passfile.read_text(), '*:*:*:*:sql-token-2\n')

    def test_a_service_file_route_with_no_login_writes_no_password_file(self):
        from episodes import LegionSessions

        self.assertEqual(LegionSessions({'example-host': 'infra'}).env('example-host')['PGSERVICE'], 'infra')
