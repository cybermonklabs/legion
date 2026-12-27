from contextlib import nullcontext, redirect_stderr, redirect_stdout
import gc
import gzip
import hashlib
import io
import json
import os
import socket
import struct
from datetime import datetime, timedelta
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import subprocess
import tempfile
import unittest
from pathlib import Path
from threading import Thread
from urllib.parse import parse_qs, urlsplit
from unittest.mock import patch
import warnings


PROMPT = '# Work\n- Read the actual result.\n'
SKILL = '## Evidence\n- Quote the result once.\n'
SKILL_FILE = 'skill://evidence'
PROMPT_FILE = 'system-prompt:block-0'
TS = '2026-01-01T01:00:00Z'


def event(line, kind, **fields):
    return dict(line=line, ts=TS, kind=kind, **fields)


def planted():
    for name in ('reads', 'never-reads', 'missing-prompt', 'drops-skill'):
        events = []
        if name != 'missing-prompt':
            events.append(event(1, 'prompt', blocks=[PROMPT]))
        for turn in range(1, 9):
            if turn == 5 and name in ('reads', 'drops-skill'):
                events.append(event(turn * 10 - 1, 'skill', file=SKILL_FILE, text=SKILL))
            if turn == 6 and name == 'drops-skill':
                events.append(event(turn * 10 - 1, 'compaction', first_kept_line=55,
                                    retained_instruction_text='The assistant read an instruction.'))
            events.append(event(turn * 10, 'turn'))
        yield dict(host='fixture-host', session_id=name, raw_file=f'{name}.jsonl',
                   source='local-journal', complete=True, events=events)


def rows(path):
    return [json.loads(line) for line in path.read_text().splitlines()]


def module(test):
    try:
        import ledger
    except ModuleNotFoundError as exc:
        if exc.name != 'ledger':
            raise
        test.fail('ledger command does not yet exist')
    return ledger


class LoadedLedgerTest(unittest.TestCase):
    def check_plants(self, ledger, root):
        ledger.build_ledger(planted(), root, start='2026-01-01', end='2026-01-02')
        catalog = {p['text']: p for p in rows(root / 'catalog.jsonl')}
        turns = {(t['session_id'], t['turn']): t for t in rows(root / 'turns.jsonl')}
        lookup = {(p['session_id'], p['turn'], p['passage_id']): p
                  for p in rows(root / 'passages.jsonl')}
        observations = [r for r in rows(root / 'observations.jsonl') if r['turn'] in (3, 5, 8)]
        prompt = catalog['- Read the actual result.']
        skill = catalog['- Quote the result once.']
        self.assertEqual(prompt['file'], PROMPT_FILE)
        self.assertEqual(skill['file'], SKILL_FILE)
        self.assertEqual(prompt['version'], hashlib.sha256(PROMPT.encode()).hexdigest())
        self.assertEqual(skill['version'], hashlib.sha256(SKILL.encode()).hexdigest())
        self.assertEqual(prompt['first_observed'], TS)
        self.assertIsNone(skill['git_commit'])
        expected = {
            'reads': (['loaded'] * 3, ['not_loaded', 'loaded', 'loaded']),
            'never-reads': (['loaded'] * 3, ['not_loaded'] * 3),
            'missing-prompt': (['unknown'] * 3, ['unknown'] * 3),
            'drops-skill': (['loaded'] * 3, ['not_loaded', 'loaded', 'not_loaded']),
        }
        expected_origins = {}
        documents = (
            ('prompt', PROMPT, ('# Work', '- Read the actual result.')),
            ('skill', SKILL, ('## Evidence', '- Quote the result once.')),
        )
        for session, pair in expected.items():
            for (scope, text, passages), states in zip(documents, pair):
                version = hashlib.sha256(text.encode()).hexdigest()
                for turn, state in zip((3, 5, 8), states):
                    if state == 'loaded':
                        for passage in passages:
                            expected_origins[session, turn, catalog[passage]['passage_id']] = [(scope, version)]
        for session, pair in expected.items():
            for passage, states in zip((prompt, skill), pair):
                for turn, expected_state in zip((3, 5, 8), states):
                    with self.subTest(session=session, turn=turn, scope=passage['scope']):
                        actual = lookup.get((session, turn, passage['passage_id']))
                        state = actual['state'] if actual else turns[session, turn][passage['scope'] + '_default']
                        self.assertEqual(state, expected_state)
                        if state == 'loaded':
                            self.assertEqual(actual['content_hash'], hashlib.sha256(passage['text'].encode()).hexdigest())
        keys = [(r['session_id'], r['turn'], r['passage_id']) for r in observations]
        self.assertCountEqual(keys, expected_origins)
        for key, row in zip(keys, observations):
            self.assertEqual([(o['scope'], o['version']) for o in row['origins']], expected_origins[key], key)

    def test_four_planted_sessions(self):
        ledger = module(self)
        with tempfile.TemporaryDirectory() as tmp:
            self.check_plants(ledger, Path(tmp))

    def test_c_loaded_negative_control_is_rejected(self):
        ledger = module(self)
        with tempfile.TemporaryDirectory() as tmp:
            build = ledger.build_ledger

            def without_compaction(sessions, *args, **kwargs):
                return build((dict(s, events=[e for e in s['events'] if e['kind'] != 'compaction'])
                              for s in sessions), *args, **kwargs)

            control = LoadedLedgerTest()
            control.subTest = lambda **_: nullcontext()
            with patch.object(ledger, 'build_ledger', without_compaction):
                with self.assertRaisesRegex(AssertionError, 'loaded.*not_loaded'):
                    control.check_plants(ledger, Path(tmp))

    def test_c_loaded_wrong_per_turn_version_is_rejected(self):
        ledger = module(self)
        build = ledger.build_ledger

        def with_wrong_version(sessions, root, **kwargs):
            receipt = build(sessions, root, **kwargs)
            path = root / 'observations.jsonl'
            observations = rows(path)
            for row in observations:
                if row['session_id'] == 'drops-skill' and row['turn'] == 5:
                    for origin in row['origins']:
                        if origin['scope'] == 'skill':
                            origin['version'] = 'wrong-version'
            path.write_text(''.join(json.dumps(row) + '\n' for row in observations))
            return receipt

        with tempfile.TemporaryDirectory() as tmp, patch.object(ledger, 'build_ledger', with_wrong_version):
            with self.assertRaisesRegex(AssertionError, 'wrong-version'):
                self.check_plants(ledger, Path(tmp))

    def test_captured_turn_never_inherits_overridden_base_prompt(self):
        ledger = module(self)
        one = next(planted())
        one['events'] = [event(1, 'prompt', blocks=[PROMPT]), event(2, 'turn'),
                         event(3, 'turn', experiment_unresolved=True),
                         event(4, 'turn', experiment_unresolved=True), event(5, 'turn')]
        override = dict(host=one['host'], session_id=one['session_id'], raw_file=one['raw_file'],
                        raw_line=4, blocks=['# Work\n- Verify the alternate result.\n'])
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger.build_ledger([one], root, start='2026-01-01', end='2026-01-02', exposures=[override])
            catalog = {p['passage_id']: p['text'] for p in rows(root / 'catalog.jsonl')}
            records = rows(root / 'passages.jsonl')
            by_turn = {i: {catalog[p['passage_id']] for p in records
                           if p['turn'] == i and p['state'] == 'loaded'} for i in range(1, 5)}
            self.assertIn('- Read the actual result.', by_turn[1])
            self.assertFalse(by_turn[2])
            self.assertIn('- Verify the alternate result.', by_turn[3])
            self.assertNotIn('- Read the actual result.', by_turn[3])
            self.assertIn('- Read the actual result.', by_turn[4])
            self.assertEqual(rows(root / 'turns.jsonl')[1]['prompt_default'], 'unknown')

    def test_store_only_does_not_imply_complete_history(self):
        ledger = module(self)
        one = next(planted())
        one['complete'] = False
        one['events'] = [event(1, 'prompt', blocks=[PROMPT], digest='first'), event(2, 'turn'),
                         event(3, 'turn'), event(4, 'digest', digest='missing'), event(5, 'turn')]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger.build_ledger([one], root, start='2026-01-01', end='2026-01-02')
            self.assertEqual({p['turn'] for p in rows(root / 'passages.jsonl') if p['state'] == 'loaded'}, {1})
            self.assertEqual({t['prompt_default'] for t in rows(root / 'turns.jsonl')}, {'unknown'})

    def test_passages_respect_document_wrappers_and_fenced_examples(self):
        ledger = module(self)
        block = '# Preamble\n<file path="/example/AGENTS.md">\n# Local\n- Do X.\n  ```sh\n  # literal comment\n  ```\n- Do Y.\n</file>\n<memories>\nExample memory.\n</memories>\n'
        items = ledger.prompt_documents([block])
        self.assertEqual([file for file, _ in items], [PROMPT_FILE, '/example/AGENTS.md', 'memory:block-0'])
        parts = list(ledger.split_passages(items[1][1]))
        self.assertEqual([text for _, text in parts], ['# Local', '- Do X.\n  ```sh\n  # literal comment\n  ```', '- Do Y.'])

    def test_repeat_path_versions_and_replay_boundary(self):
        ledger = module(self)
        one = next(planted())
        one['events'] = [event(1, 'prompt', blocks=[PROMPT]),
                         event(2, 'skill', file=SKILL_FILE, text=SKILL),
                         event(3, 'turn'),
                         event(4, 'skill', file=SKILL_FILE, text='## Evidence\n- Quote the new result.\n'),
                         event(5, 'turn'),
                         event(6, 'compaction', first_kept_line=4, retained_instruction_text=''),
                         event(7, 'turn')]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger.build_ledger([one], root, start='2026-01-01', end='2026-01-02')
            catalog = {p['passage_id']: p['text'] for p in rows(root / 'catalog.jsonl')}
            writes = rows(root / 'passages.jsonl')
            active = lambda i: {catalog[p['passage_id']] for p in writes
                                if p['turn'] == i and p['state'] == 'loaded'}
            self.assertIn('- Quote the result once.', active(1))
            self.assertIn('- Quote the result once.', active(2))
            self.assertIn('- Quote the new result.', active(2))
            self.assertNotIn('- Quote the result once.', active(3))
            self.assertIn('- Quote the new result.', active(3))

    def test_unreadable_compaction_does_not_erase_earlier_skill_gap(self):
        ledger = module(self)
        for known_skill_kept in (False, True):
            with self.subTest(known_skill_kept=known_skill_kept), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                one = next(planted())
                one['events'] = [event(1, 'prompt', blocks=[PROMPT]), event(2, 'skill_gap')]
                if known_skill_kept:
                    one['events'].append(event(3, 'skill', file=SKILL_FILE, text=SKILL))
                one['events'].extend([event(4, 'compaction', first_kept_line=3), event(5, 'turn')])
                ledger.build_ledger([one], root, start='2026-01-01', end='2026-01-02')
                [turn] = rows(root / 'turns.jsonl')
                self.assertEqual(turn['skill_default'], 'unknown')
                self.assertEqual(turn['skill_text_observed'], known_skill_kept)

    def test_nonempty_compaction_preserves_skill_gap_until_known_loss(self):
        ledger = module(self)
        one = next(planted())
        one['events'] = [
            event(1, 'prompt', blocks=[PROMPT]), event(2, 'skill_gap'),
            event(3, 'skill', file=SKILL_FILE, text=SKILL), event(4, 'turn'),
            event(5, 'compaction', first_kept_line=4, retained_instruction_text=SKILL),
            event(6, 'turn'), event(7, 'compaction', first_kept_line=6, retained_instruction_text=''),
            event(8, 'turn'),
        ]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger.build_ledger([one], root, start='2026-01-01', end='2026-01-02')
            self.assertEqual([(t['skill_default'], t['skill_text_observed']) for t in rows(root / 'turns.jsonl')],
                             [('unknown', True), ('unknown', True), ('not_loaded', False)])

    def test_writer_rejects_clickhouse_error_even_with_http_success(self):
        ledger = module(self)
        seen = []

        targets = []
        class Writer(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_POST(self):
                targets.append(self.path)
                payload = self.rfile.read(int(self.headers['Content-Length']))
                seen.append((parse_qs(urlsplit(self.path).query), self.headers['Authorization'],
                             self.headers.get('X-ClickHouse-User'), self.headers.get('X-ClickHouse-Key'),
                             self.headers.get('Content-Encoding'), payload))
                self.send_response(200)
                self.end_headers()
                if self.headers['Authorization'] == 'Bearer fixture-refused':
                    self.wfile.write(b'Code: 497. DB::Exception: ACCESS_DENIED')

        with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(('127.0.0.1', 0), Writer) as server:
            worker = Thread(target=server.serve_forever)
            worker.start()
            try:
                root = Path(tmp)
                ledger.build_ledger(planted(), root, start='2026-01-01', end='2026-01-02')
                path = root / 'passages.jsonl'
                endpoint = f'http://127.0.0.1:{server.server_port}/v2/passages-write/'
                token_file = root / 'transcript-store-token'
                token_file.write_text('fixture-refused\n')
                with self.assertRaisesRegex(ledger.SourceError, 'did not confirm'):
                    ledger.load_passages(path, endpoint, token_file)
                token_file.write_text('fixture-job-token\n')
                receipt = ledger.load_passages(path, endpoint, token_file)
                self.assertEqual(receipt['inserted_bytes'], path.stat().st_size)
                query, auth, user, key, encoding, actual = seen[-1]
                self.assertEqual(query['query'], ['INSERT INTO transcripts.passages FORMAT JSONEachRow'])
                self.assertEqual(query['wait_end_of_query'], ['1'])
                self.assertEqual((auth, user, key, actual),
                                 ('Bearer fixture-job-token', None, None, path.read_bytes()))
                self.assertIsNone(encoding)
                with self.assertRaisesRegex(ledger.SourceError, 'Only passages.jsonl'):
                    ledger.load_passages(root / 'catalog.jsonl', endpoint, token_file)
                with self.assertRaisesRegex(ledger.SourceError, '/v2/passages-write/'):
                    ledger.load_passages(path, endpoint.replace('/passages-write/', '/'), token_file)
                self.assertEqual(len(seen), 2)
                compressed = root / 'compressed'
                ledger.build_ledger(planted(), compressed, start='2026-01-01', end='2026-01-02', compress=True)
                compressed_path = compressed / 'passages.jsonl.gz'
                ledger.load_passages(compressed_path, endpoint, token_file)
                self.assertEqual(seen[-1][-2:], ('gzip', compressed_path.read_bytes()))
                with patch.dict(os.environ, {'http_proxy': endpoint, 'no_proxy': '', 'NO_PROXY': ''}):
                    ledger.load_passages(path, endpoint, token_file)
                self.assertEqual(urlsplit(targets[-1]).netloc, '')
                self.assertEqual(urlsplit(targets[-1]).path, '/v2/passages-write/')
            finally:
                server.shutdown()
                worker.join()

    def test_a_refusal_names_the_clickhouse_error_code_whatever_the_http_status(self):
        ledger = module(self)
        plan = []

        class Writer(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_POST(self):
                self.rfile.read(int(self.headers['Content-Length']))
                status, code, body = plan.pop(0)
                self.send_response(status)
                if code is not None:
                    self.send_header('X-ClickHouse-Exception-Code', code)
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        refused = 'Passage writer refused the insert'
        unconfirmed = 'Passage writer did not confirm the insert'
        exception = b'Code: 252. DB::Exception: Too many parts'
        cases = [
            # A server that raises the same error again, whatever status carries it.
            ((503, '252', b''), f'{refused} (HTTP 503, ClickHouse error 252)'),
            ((500, '252', b''), f'{refused} (HTTP 500, ClickHouse error 252)'),
            ((200, '252', b''), f'{unconfirmed} (ClickHouse error 252)'),
            ((403, '497', b''), f'{refused} (HTTP 403, ClickHouse error 497)'),
            ((200, ' 252 ', b''), f'{unconfirmed} (ClickHouse error 252)'),
            # The code only in the body, which is where ClickHouse writes it in full.
            ((500, None, exception), f'{refused} (HTTP 500, ClickHouse error 252)'),
            ((503, None, exception), f'{refused} (HTTP 503, ClickHouse error 252)'),
            ((200, None, exception), f'{unconfirmed} (ClickHouse error 252)'),
            # An answer that is not a bare confirmation is refused, code or no code.
            ((200, 'Code: 252', b''), unconfirmed),
            ((200, 'not a number', b''), unconfirmed),
            ((200, None, b'anything at all'), unconfirmed),
            ((503, None, b''), f'{refused} (HTTP 503)'),
            ((502, '', b''), f'{refused} (HTTP 502)'),
            ((500, None, b'upstream said no'), f'{refused} (HTTP 500)'),
            # A gateway's own prose names no ClickHouse code, whatever number follows "Code:".
            ((502, None, b'<html>Bad Gateway Code: 502</html>'), f'{refused} (HTTP 502)'),
            ((500, None, b'Code: 252 is a part count, not an error'), f'{refused} (HTTP 500)'),
            # Every exception class ClickHouse raises names its code the same way.
            ((500, None, b'Code: 210. DB::NetException: Connection reset by peer'),
             f'{refused} (HTTP 500, ClickHouse error 210)'),
            ((500, None, b'Code: 999. Coordination::Exception: Session expired'),
             f'{refused} (HTTP 500, ClickHouse error 999)'),
            ((500, None, b'0\t0\nCode: 252. DB::Exception: Too many parts.\nStack trace:\n0. x'),
             f'{refused} (HTTP 500, ClickHouse error 252)'),
        ]
        with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(('127.0.0.1', 0), Writer) as server:
            worker = Thread(target=server.serve_forever)
            worker.start()
            try:
                root = Path(tmp)
                ledger.build_ledger(planted(), root, start='2026-01-01', end='2026-01-02')
                path = root / 'passages.jsonl'
                endpoint = f'http://127.0.0.1:{server.server_port}/v2/passages-write/'
                token_file = root / 'transcript-store-token'
                token_file.write_text('fixture-job-token\n')
                for answer, message in cases:
                    with self.subTest(answer=answer):
                        plan.append(answer)
                        with self.assertRaises(ledger.SourceError) as refused:
                            ledger.load_passages(path, endpoint, token_file)
                        self.assertEqual(str(refused.exception), message)
                        self.assertEqual(plan, [])
            finally:
                server.shutdown()
                worker.join()

    def test_a_refused_insert_closes_the_refusal_response(self):
        ledger = module(self)

        class Writer(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_POST(self):
                self.rfile.read(int(self.headers['Content-Length']))
                body = b'Code: 497. DB::Exception: ACCESS_DENIED'
                self.send_response(403)
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(('127.0.0.1', 0), Writer) as server:
            worker = Thread(target=server.serve_forever)
            worker.start()
            try:
                root = Path(tmp)
                ledger.build_ledger(planted(), root, start='2026-01-01', end='2026-01-02')
                token_file = root / 'transcript-store-token'
                token_file.write_text('fixture-job-token\n')
                endpoint = f'http://127.0.0.1:{server.server_port}/v2/passages-write/'
                gc.collect()
                with warnings.catch_warnings(record=True) as caught:
                    warnings.simplefilter('always', ResourceWarning)
                    with self.assertRaises(ledger.SourceError) as refused:
                        ledger.load_passages(root / 'passages.jsonl', endpoint, token_file)
                    self.assertTrue(refused.exception.__context__.fp.closed)
                    del refused
                    gc.collect()
                self.assertEqual([str(w.message) for w in caught if w.category is ResourceWarning], [])
            finally:
                server.shutdown()
                worker.join()

    def test_a_broken_answer_body_is_a_refusal_not_a_crash(self):
        ledger = module(self)
        statuses = []

        class Writer(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_POST(self):
                self.rfile.read(int(self.headers['Content-Length']))
                self.send_response(statuses.pop(0))
                self.send_header('Transfer-Encoding', 'chunked')
                self.end_headers()
                self.wfile.write(b'40\r\nCode: 252')
                self.close_connection = True

        with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(('127.0.0.1', 0), Writer) as server:
            worker = Thread(target=server.serve_forever)
            worker.start()
            try:
                root = Path(tmp)
                ledger.build_ledger(planted(), root, start='2026-01-01', end='2026-01-02')
                token_file = root / 'transcript-store-token'
                token_file.write_text('fixture-job-token\n')
                endpoint = f'http://127.0.0.1:{server.server_port}/v2/passages-write/'
                for status, message in ((403, 'Passage writer refused the insert (HTTP 403)'),
                                        (200, 'Passage writer did not confirm the insert')):
                    with self.subTest(status=status):
                        statuses.append(status)
                        with self.assertRaises(ledger.SourceError) as refused:
                            ledger.load_passages(root / 'passages.jsonl', endpoint, token_file)
                        self.assertEqual(str(refused.exception), message)
            finally:
                server.shutdown()
                worker.join()

    def test_a_reset_answer_is_not_a_confirmation(self):
        ledger = module(self)

        class Writer(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_POST(self):
                self.rfile.read(int(self.headers['Content-Length']))
                self.send_response(200)
                self.send_header('Content-Length', '100')
                self.end_headers()
                self.wfile.write(b'partial')
                self.wfile.flush()
                self.connection.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack('ii', 1, 0))
                self.connection.close()

        with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(('127.0.0.1', 0), Writer) as server:
            worker = Thread(target=server.serve_forever)
            worker.start()
            try:
                root = Path(tmp)
                ledger.build_ledger(planted(), root, start='2026-01-01', end='2026-01-02')
                token_file = root / 'transcript-store-token'
                token_file.write_text('fixture-job-token\n')
                endpoint = f'http://127.0.0.1:{server.server_port}/v2/passages-write/'
                with self.assertRaises(ledger.SourceError) as refused:
                    ledger.load_passages(root / 'passages.jsonl', endpoint, token_file)
                self.assertEqual(str(refused.exception), 'Passage writer did not confirm the insert')
            finally:
                server.shutdown()
                worker.join()

    def test_load_checks_every_file_and_writes_turns_before_passages(self):
        ledger = module(self)
        seen = []
        refuse_turns = []
        passages_query = 'INSERT INTO transcripts.passages FORMAT JSONEachRow'
        turns_query = 'INSERT INTO transcripts.passage_turns FORMAT JSONEachRow'

        class Writer(BaseHTTPRequestHandler):
            def log_message(self, *_):
                pass

            def do_POST(self):
                payload = self.rfile.read(int(self.headers['Content-Length']))
                query = parse_qs(urlsplit(self.path).query)['query'][0]
                seen.append((query, self.headers.get('Content-Encoding'), payload))
                self.send_response(403 if refuse_turns and query == turns_query else 200)
                self.end_headers()

        def load(*options):
            with redirect_stdout(io.StringIO()) as out, redirect_stderr(io.StringIO()) as err:
                status = instruction_analysis.main(['ledger', 'load', *options, '--endpoint', endpoint,
                                                    '--token-file', str(token_file)])
            return status, out.getvalue(), err.getvalue()

        def write_build(directory, rows, passages=None):
            directory.mkdir()
            path = directory / 'turns.jsonl'
            path.write_text(''.join(json.dumps(row) + '\n' for row in rows))
            files = {'turns.jsonl': ledger.artifact_digest(path)}
            if passages:
                (directory / 'passages.jsonl.gz').write_bytes(passages.read_bytes())
                files['passages.jsonl'] = dict(ledger.artifact_digest(directory / 'passages.jsonl.gz'),
                                               compression='gzip')
            (directory / 'receipt.json').write_text(json.dumps({'files': files}))
            return path

        with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(('127.0.0.1', 0), Writer) as server:
            worker = Thread(target=server.serve_forever)
            worker.start()
            try:
                import instruction_analysis

                root = Path(tmp)
                endpoint = f'http://127.0.0.1:{server.server_port}/v2/passages-write/'
                token_file = root / 'transcript-store-token'
                token_file.write_text('fixture-job-token\n')
                ledger.build_ledger(planted(), root / 'build', start='2026-01-01', end='2026-01-02', compress=True)
                passages, turns = root / 'build' / 'passages.jsonl.gz', root / 'build' / 'turns.jsonl.gz'
                with gzip.open(turns, 'rt') as stream:
                    built = [json.loads(line) for line in stream]
                with gzip.open(passages, 'rt') as stream:
                    build_time = json.loads(stream.readline())['written_at']

                # A combined load sends nothing until both files pass, then the turns first.
                bad = root / 'bad'
                bad_turns = write_build(bad, built)
                bad_turns.write_text(bad_turns.read_text() + '\n{}')
                status, _, err = load('--passages', str(passages), '--turns', str(bad_turns))
                self.assertEqual((status, seen), (1, []))
                self.assertIn('does not match its completion receipt: turns.jsonl', err)
                refuse_turns.append(True)
                status, _, err = load('--passages', str(passages), '--turns', str(turns))
                self.assertEqual((status, [query for query, _, _ in seen]), (1, [turns_query]))
                self.assertEqual(err, 'ledger: Passage writer refused the insert (HTTP 403)\n')
                refuse_turns.clear()
                seen.clear()
                status, out, _ = load('--passages', str(passages), '--turns', str(turns))
                self.assertEqual(status, 0)
                self.assertEqual([query for query, _, _ in seen], [turns_query, passages_query])
                self.assertEqual(seen[0][1], 'gzip')
                sent = [json.loads(line) for line in gzip.decompress(seen[0][2]).splitlines()]
                self.assertEqual(json.loads(out), {'inserted_bytes': passages.stat().st_size,
                                                   'inserted_turn_rows': len(built),
                                                   'inserted_turn_bytes': len(seen[0][2])})
                self.assertEqual([list(row) for row in sent], [list(ledger.TURN_COLUMNS)] * len(built))
                sample = 'reads'
                self.assertEqual({row['turn']: row['raw_line'] for row in sent if row['session_id'] == sample},
                                 {row['turn']: row['raw_line'] for row in built if row['session_id'] == sample})
                self.assertEqual({(row['source'], row['written_at']) for row in sent}, {('local-journal', build_time)})

                # A planted turn-number shift: two numbers for one line, or one number for two lines.
                for case, edit in (('repeated number', lambda rows: rows[1].update(turn=rows[0]['turn'])),
                                   ('number ahead of its line', lambda rows: rows[1].update(raw_line=rows[0]['raw_line'])),
                                   ('unknown source', lambda rows: rows[0].update(source='fixture-journal'))):
                    with self.subTest(case=case):
                        rows = [dict(row) for row in built]
                        edit(rows)
                        before = len(seen)
                        status, _, err = load('--turns', str(write_build(root / case.replace(' ', '-'), rows)))
                        self.assertEqual((status, len(seen)), (1, before))
                        self.assertIn('ledger: ', err)

                # An older build wrote no write time on its turns, and some by the store's count.
                old = [{key: value for key, value in row.items() if key != 'written_at'} for row in built]
                for row in old:
                    if row['session_id'] == 'never-reads':
                        row['source'] = 'transcript-store'
                status, _, err = load('--turns', str(write_build(root / 'old-alone', old)))
                self.assertEqual(err, "ledger: Turn rows without a write time need their build's passages.jsonl\n")
                seen.clear()
                status, out, _ = load('--turns', str(write_build(root / 'old', old, passages)))
                self.assertEqual(status, 0)
                sent = [json.loads(line) for line in gzip.decompress(seen[0][2]).splitlines()]
                self.assertEqual({row['written_at'] for row in sent}, {build_time})
                self.assertEqual({row['source'] for row in sent}, {'local-journal', 'transcript-store'})
                self.assertEqual(json.loads(out)['inserted_turn_rows'], len(built))
                status, _, err = load()
                self.assertEqual((status, err), (1, 'ledger: ledger load needs --passages, --turns or both\n'))
            finally:
                server.shutdown()
                worker.join()

    def test_git_provenance_matches_exact_observed_text_not_current_file(self):
        ledger = module(self)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            origin = 'https://example.invalid/owner/example'

            def git(*args):
                return subprocess.check_output(['git', '-C', root, *args], text=True,
                                               stderr=subprocess.DEVNULL).strip()

            git('init', '-q', '-b', 'main')
            git('remote', 'add', 'origin', origin + '.git')
            (root / 'instructions.md').write_text(PROMPT)
            git('add', 'instructions.md')
            git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'add instruction')
            commit = git('rev-parse', 'HEAD')
            ts = git('show', '-s', '--format=%cI', commit)
            (root / 'instructions.md').write_text(SKILL)
            history = ledger.GitHistory([dict(origin=origin, checkout=root, source_prefix='/example')])
            self.assertEqual(history.match('/example/instructions.md', ledger.digest(PROMPT), ts), (commit, ts))
            self.assertEqual(history.match('/example/instructions.md', ledger.digest(SKILL), ts), (None, None))
            with self.assertRaisesRegex(ledger.SourceError, 'Do not use dotfiles Git'):
                ledger.GitHistory([dict(origin='https://example.invalid/owner/dotfiles.git',
                                        checkout=root, source_prefix='/example')])

            observed_at = (datetime.fromisoformat(ts) + timedelta(hours=1)).isoformat()
            skill_version = PROMPT + '- This edit has no commit.\n'
            one = next(planted())
            one['events'] = [
                event(1, 'prompt', blocks=[f'<file path="/example/instructions.md">\n{PROMPT}</file>']),
                event(2, 'skill', file='/example/instructions.md', text=skill_version),
                event(3, 'turn'), event(4, 'reset'), event(5, 'prompt_gap'), event(6, 'turn'),
            ]
            for entry in one['events']:
                entry['ts'] = observed_at
            out = root / 'ledger'
            ledger.build_ledger([one], out, start=ts, end=(datetime.fromisoformat(ts) + timedelta(days=1)).isoformat(),
                                git_history=history)
            ledger.verify_artifacts(out, ['observations.jsonl', 'passages.jsonl'])
            pid = next(row['passage_id'] for row in rows(out / 'catalog.jsonl')
                       if row['text'] == '- Read the actual result.')
            observations = rows(out / 'observations.jsonl')
            self.assertEqual({row['turn'] for row in observations}, {1})
            [observation] = [row for row in observations if row['passage_id'] == pid]
            self.assertEqual({o['scope']: (o['git_commit'], o.get('git_commit_at')) for o in observation['origins']},
                             {'prompt': (commit, ts), 'skill': (None, None)})
            [passage] = [row for row in rows(out / 'passages.jsonl') if row['passage_id'] == pid]
            self.assertEqual(passage['state'], 'loaded')
            self.assertIsNone(passage['git_commit'])

    def test_digest_only_receiver_uses_exact_agreeing_text_but_not_an_ambiguous_donor(self):
        ledger = module(self)
        one = next(planted())
        one['events'] = [event(1, 'digest', digest='matching'), event(2, 'turn'),
                         event(3, 'digest', digest='conflicting'), event(4, 'turn'),
                         event(5, 'digest', digest='missing'), event(6, 'turn')]
        donors = [dict(digest='matching', blocks=[PROMPT]), dict(digest='matching', blocks=[PROMPT]),
                  dict(digest='conflicting', blocks=[PROMPT]), dict(digest='conflicting', blocks=[SKILL])]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger.build_ledger([one], root, start='2026-01-01', end='2026-01-02', digest_donors=donors)
            matches = rows(root / 'observations.jsonl')
            self.assertEqual({row['turn'] for row in matches}, {1})
            self.assertEqual({origin['evidence'] for row in matches for origin in row['origins']}, {'digest-match'})
            self.assertEqual([row['prompt_default'] for row in rows(root / 'turns.jsonl')],
                             ['not_loaded', 'unknown', 'unknown'])

    def test_full_document_version_stays_attached_to_each_observation(self):
        ledger = module(self)
        one = next(planted())
        new = PROMPT + '- Verify the count next.\\n'
        one['events'] = [event(1, 'prompt', blocks=[PROMPT]), event(2, 'turn'),
                         event(3, 'prompt', blocks=[new]), event(4, 'turn')]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger.build_ledger([one], root, start='2026-01-01', end='2026-01-02')
            pid = next(row['passage_id'] for row in rows(root / 'catalog.jsonl')
                       if row['text'] == '- Read the actual result.')
            versions = {row['turn']: row['origins'][0]['version'] for row in rows(root / 'observations.jsonl')
                        if row['passage_id'] == pid}
            self.assertEqual(versions, {1: hashlib.sha256(PROMPT.encode()).hexdigest(),
                                        2: hashlib.sha256(new.encode()).hexdigest()})

    def test_corrupt_prompt_update_does_not_carry_base_forward(self):
        ledger = module(self)
        one = next(planted())
        one['events'] = [event(1, 'prompt', blocks=[PROMPT]), event(2, 'turn'),
                         event(3, 'prompt_gap'), event(4, 'turn')]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger.build_ledger([one], root, start='2026-01-01', end='2026-01-02')
            self.assertEqual([t['prompt_default'] for t in rows(root / 'turns.jsonl')], ['not_loaded', 'unknown'])
            self.assertTrue(all(r['turn'] == 1 for r in rows(root / 'observations.jsonl')))

    def test_compressed_ledger_is_verified_and_reads_the_same_turn_states(self):
        ledger = module(self)
        names = ['catalog.jsonl', 'turns.jsonl', 'passages.jsonl', 'observations.jsonl']
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger.build_ledger(planted(), root, start='2026-01-01', end='2026-01-02', compress=True)
            receipt = ledger.verify_artifacts(root, names)
            self.assertEqual(receipt['files']['passages.jsonl']['compression'], 'gzip')
            self.assertEqual(len(list(ledger.read_artifact_rows(root, 'turns.jsonl', receipt))), 32)
            expected = {row['state'] for row in ledger.read_artifact_rows(root, 'passages.jsonl', receipt)}
            self.assertEqual(expected, {'loaded', 'not_loaded', 'unknown'})
            with (root / 'passages.jsonl.gz').open('ab') as stream:
                stream.write(b'corrupt trailing data')
            with self.assertRaisesRegex(ledger.SourceError, 'does not match its completion receipt'):
                ledger.verify_artifacts(root, names)

    def test_replay_restores_the_base_prompt_of_the_active_branch(self):
        ledger = module(self)
        one = next(planted())
        one['events'] = [
            event(1, 'prompt', blocks=[PROMPT], entry_id='first', parent_id=None),
            event(2, 'turn', entry_id='common', parent_id='first'),
            event(3, 'prompt', blocks=['# Other branch\n- Follow the second rule.\n'],
                  entry_id='second', parent_id='common'),
            event(4, 'turn', entry_id='abandoned', parent_id='second'),
            event(5, 'turn', entry_id='active', parent_id='common'),
        ]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger.build_ledger([one], root, start='2026-01-01', end='2026-01-02')
            catalog = {row['passage_id']: row['text'] for row in rows(root / 'catalog.jsonl')}
            actual = {catalog[row['passage_id']] for row in rows(root / 'passages.jsonl')
                      if row['turn'] == 3 and row['state'] == 'loaded'}
            self.assertEqual(actual, {'# Work', '- Read the actual result.'})

    def test_unresolved_parent_does_not_inherit_prompt_from_known_other_branch(self):
        ledger = module(self)
        for source in ('local-journal', 'legion-postgres'):
            with self.subTest(source=source), tempfile.TemporaryDirectory() as tmp:
                root = Path(tmp)
                one = dict(next(planted()), source=source, complete=False)
                one['events'] = [
                    event(1, 'prompt', blocks=[PROMPT], entry_id='root', parent_id=None),
                    event(2, 'link', entry_id='original', parent_id='root'),
                    event(4, 'prompt', blocks=['# Other branch\n'], entry_id='other', parent_id='root'),
                    event(6, 'turn', entry_id='unresolved', parent_id='missing'),
                    event(7, 'link', entry_id='known-child', parent_id='other'),
                    event(8, 'turn', entry_id='restored', parent_id='known-child'),
                ]
                ledger.build_ledger([one], root, start='2026-01-01', end='2026-01-02')
                turns = rows(root / 'turns.jsonl')
                self.assertEqual([(t['prompt_default'], t['prompt_text_observed']) for t in turns],
                                 [('unknown', False), ('unknown', True)])
                self.assertEqual({r['turn'] for r in rows(root / 'observations.jsonl')}, {2})

    def test_store_only_session_gets_no_numbered_rows(self):
        ledger = module(self)
        journal = next(planted())
        store = dict(next(planted()), session_id='store-only', raw_file='store-only.jsonl',
                     source='transcript-store', complete=False,
                     source_stats={'raw_error': 'inventoried local journal is missing'})
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            receipt = ledger.build_ledger([journal, store], root / 'mixed', start='2026-01-01', end='2026-01-02')
            self.assertEqual({t['session_id'] for t in rows(root / 'mixed' / 'turns.jsonl')}, {journal['session_id']})
            self.assertEqual({p['session_id'] for p in rows(root / 'mixed' / 'passages.jsonl')}, {journal['session_id']})
            self.assertEqual((receipt['sessions'], receipt['sessions_without_journal'],
                              receipt['sessions_without_output_turns']), (2, 1, 1))
            self.assertEqual(receipt['source_gaps']['raw_error'], {'inventoried local journal is missing': 1})
            for case, sessions, message in (
                    ('all unread', [store], 'no session was read from its journal'),
                    ('one read, outside the window', [dict(journal, events=[dict(e, ts='2025-12-31T01:00:00Z')
                                                                            for e in journal['events']],
                                                           source_stats={'raw_error': 'raw journal of a read session'}),
                                                      store],
                     '1 of 2 sessions were not read from their journal')):
                with self.subTest(case=case), self.assertRaises(ledger.SourceError) as refused:
                    ledger.build_ledger(sessions, root / case.replace(' ', '-'), start='2026-01-01', end='2026-01-02')
                self.assertEqual(str(refused.exception), f'No eligible assistant turns: {message} '
                                                         '(inventoried local journal is missing (1))')

    def test_git_revert_keeps_latest_matching_edit_before_observation(self):
        ledger = module(self)
        history = ledger.GitHistory([])
        same = ledger.digest(PROMPT)
        first = ('2026-01-01T00:00:00Z', 'a' * 40)
        restored = ('2026-01-03T00:00:00Z', 'b' * 40)
        with patch.object(history, 'versions', return_value={same: [first, restored]}):
            self.assertEqual(history.match('/fixture/AGENTS.md', same, '2026-01-02T00:00:00Z'),
                             (first[1], first[0]))
            self.assertEqual(history.match('/fixture/AGENTS.md', same, '2026-01-04T00:00:00Z'),
                             (restored[1], restored[0]))

    def test_clear_drops_skill_without_changing_the_recorded_base(self):
        ledger = module(self)
        one = next(planted())
        one['events'] = [
            event(1, 'prompt', blocks=[PROMPT]), event(2, 'skill', file=SKILL_FILE, text=SKILL),
            event(3, 'turn'), event(4, 'reset'), event(5, 'turn'),
        ]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger.build_ledger([one], root, start='2026-01-01', end='2026-01-02')
            turns = rows(root / 'turns.jsonl')
            self.assertTrue(turns[0]['skill_text_observed'])
            self.assertEqual((turns[1]['skill_text_observed'], turns[1]['skill_default'],
                              turns[1]['prompt_text_observed']), (False, 'not_loaded', True))

    def test_turn_rows_carry_the_ledger_write_time_and_their_journal_line(self):
        ledger = module(self)
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger.build_ledger(planted(), root, start='2026-01-01', end='2026-01-02')
            stamps = {p['written_at'] for p in rows(root / 'passages.jsonl')}
            turns = rows(root / 'turns.jsonl')
            self.assertEqual({t['written_at'] for t in turns}, stamps)
            self.assertEqual(len(stamps), 1)
            projected = list(ledger.turn_rows(turns))
            self.assertEqual([tuple(r) for r in projected], [ledger.TURN_COLUMNS] * len(turns))
            self.assertEqual([(r['session_id'], r['turn'], r['raw_line']) for r in projected],
                             [(t['session_id'], t['turn'], t['raw_line']) for t in turns])

    def test_shake_invalidates_only_the_named_skill_on_later_branches(self):
        ledger = module(self)
        one = next(planted())
        one['events'] = [
            event(1, 'prompt', blocks=[PROMPT], entry_id='p', parent_id=None),
            event(2, 'skill', file=SKILL_FILE, text=SKILL, entry_id='a', parent_id='p'),
            event(3, 'skill', file='skill://other', text='- Keep this.', entry_id='b', parent_id='a'),
            event(4, 'skill', file='skill://second-patched', text='- Remove this.', entry_id='c', parent_id='b'),
            event(5, 'turn', entry_id='before', parent_id='c'),
            event(6, 'link', entry_id='patch', parent_id='before'),
            event(6, 'skill_patch', target_line=2),
            event(6, 'skill_patch', target_line=4),
            event(7, 'turn', entry_id='after', parent_id='c'),
        ]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            exported = dict(one['events'][0], host=one['host'], session_id=one['session_id'], raw_file=one['raw_file'])
            ledger.build_ledger([one], root, start='2026-01-01', end='2026-01-02', recorded_prompts=[exported])
            catalog = {r['passage_id']: r['file'] for r in rows(root / 'catalog.jsonl')}
            loaded = rows(root / 'observations.jsonl')
            self.assertIn(SKILL_FILE, {catalog[r['passage_id']] for r in loaded if r['turn'] == 1})
            self.assertEqual({catalog[r['passage_id']] for r in loaded if r['turn'] == 2},
                             {PROMPT_FILE, 'skill://other'})
            self.assertEqual(rows(root / 'turns.jsonl')[1]['skill_default'], 'unknown')

    def test_unreadable_history_cannot_revive_older_evidence_but_allows_a_new_delivery(self):
        ledger = module(self)
        one = dict(next(planted()), complete=False, source='local-journal')
        one['events'] = [
            event(1, 'prompt', blocks=[PROMPT], entry_id='p', parent_id=None),
            event(2, 'skill', file=SKILL_FILE, text=SKILL, entry_id='s', parent_id='p'),
            event(3, 'turn', entry_id='before', parent_id='s'),
            event(4, 'history_gap'),
            event(5, 'turn', entry_id='after', parent_id='s'),
            event(6, 'skill', file=SKILL_FILE, text=SKILL, entry_id='new', parent_id='after'),
            event(7, 'turn', entry_id='again', parent_id='new'),
        ]
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            ledger.build_ledger([one], root, start='2026-01-01', end='2026-01-02')
            turns = rows(root / 'turns.jsonl')
            self.assertEqual([t['skill_text_observed'] for t in turns], [True, False, True])
            self.assertEqual(turns[1]['skill_default'], 'unknown')


if __name__ == '__main__':
    unittest.main()
