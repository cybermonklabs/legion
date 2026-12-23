from dataclasses import asdict
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
from threading import Thread
import unittest

from kinds import Codebook, Kind
from sources import write_json, write_rows

START, END = '2026-01-01T00:00:00Z', '2026-01-02T00:00:00Z'


def episode(index, at='2026-01-01T12:00:00Z'):
    return {'id': f'message:{index}', 'session_id': f'session:{index}', 'status': 'linked',
            'message': {'ts': at, 'raw_line': 2, 'text': f'Example message {index}.'},
            'before': [{'raw_line': 1, 'text': 'Example output.'}], 'after': []}


def label(e, kind):
    return {'episode_id': e['id'], 'status': 'classified', 'labels': [{'kind': kind}]}


class ReportTest(unittest.TestCase):
    def test_prepare_keeps_normalized_evidence_and_marks_raw_and_stale_sources_unknown(self):
        from types import SimpleNamespace
        from unittest.mock import patch
        import report
        from pull import PullReceipt

        cases = [dict(episode(i), source='transcript-store') for i in range(101)]
        book = Codebook('fixture-book', (Kind('failed_check', 'Check failed', 'Error', 'Success', ()),))
        args = SimpleNamespace(start=START, end=END, workers=1)

        def pull(_, __, output):
            write_rows(output / 'words.jsonl', [])
            write_json(output / 'prior-dispatch.json', [])
            write_json(output / 'direct-deliveries.json', {})
            return PullReceipt({'dispatch': 'read', 'transcripts': 'read'}, {}, len(cases), {}, {})

        def episodes(_, output, **kwargs):
            write_rows(output / 'episodes.jsonl', cases)
            write_json(output / 'episode-loads.json', {'legion-example': START})
            return {'postgres_sessions_read': 0, 'postgres_sessions_missing': 3, 'stale_transcript_hosts': 1,
                    'raw_journal_unread_episodes': 101}

        with (TemporaryDirectory() as d, patch.dict(os.environ, {'ANALYSIS_SOURCE_COMMIT': 'fixture'}),
              patch.object(report, 'pull_words', pull), patch.object(report, 'build_episodes', episodes),
              patch.object(report, 'freeze_codebook', return_value=book)):
            path = Path(d)
            gateway = SimpleNamespace(reader=lambda *_: None)
            report._prepare(args, path, gateway, None)
            self.assertEqual(len(json.loads((path / 'held-out.json').read_text())), 100)
            inputs = json.loads((path / 'run-inputs.json').read_text())
            self.assertEqual(inputs['source_coverage']['raw_legion_postgres'], 'UNKNOWN')
            self.assertEqual(inputs['source_coverage']['stale_transcript_hosts'], {'legion-example': START})
            write_rows(path / 'labels.jsonl', [label(case, 'no_failure') for case in cases])
            text = report.render_report(path, book, {**inputs, 'wall_seconds': 1, 'models': ['fixture']},
                                        inputs['exclusions'], [])
            self.assertIn('Legion PostgreSQL raw journal: UNKNOWN', text)
            self.assertIn('Raw-only fields are UNKNOWN in 101 episodes.', text)
            self.assertIn('`legion-example`', text)

    def test_preparation_resumes_without_pulling_or_rebuilding_the_saved_episodes(self):
        from types import SimpleNamespace
        from unittest.mock import patch
        import report
        from pull import PullReceipt
        from sources import SourceError

        cases = [dict(episode(i), source='transcript-store') for i in range(105)]
        book = Codebook('fixture-book', (Kind('failed_check', 'Check failed', 'Error', 'Success', ()),))
        args = SimpleNamespace(start=START, end=END, workers=1, resume_prepare=False)
        gateway = SimpleNamespace(reader=lambda *_: None)

        def pull(_, __, output):
            write_rows(output / 'words.jsonl', [])
            write_json(output / 'prior-dispatch.json', [])
            write_json(output / 'direct-deliveries.json', {})
            return PullReceipt({'dispatch': 'read', 'transcripts': 'read'}, {}, len(cases), {}, {})

        def episodes(_, output, **kwargs):
            write_rows(output / 'episodes.jsonl', cases)
            write_json(output / 'episode-loads.json', {})
            return {'postgres_sessions_read': 0, 'postgres_sessions_missing': 0, 'raw_journal_unread_episodes': 0}

        with (TemporaryDirectory() as d, patch.dict(os.environ, {'ANALYSIS_SOURCE_COMMIT': 'fixture'}),
              patch.object(report, 'pull_words', side_effect=pull) as pull_once,
              patch.object(report, 'build_episodes', side_effect=episodes) as episodes_once,
              patch.object(report, 'freeze_codebook', side_effect=[SourceError('truncated'), book]) as freeze):
            path = Path(d)
            with self.assertRaisesRegex(SourceError, 'truncated'):
                report._prepare(args, path, gateway, None)
            holdout = (path / 'held-out.json').read_bytes()
            args.resume_prepare = True
            report._prepare(args, path, gateway, None)
            self.assertEqual(pull_once.call_count, 1)
            self.assertEqual(episodes_once.call_count, 1)
            self.assertEqual(freeze.call_args_list[0].args[0], freeze.call_args_list[1].args[0])
            self.assertEqual((path / 'held-out.json').read_bytes(), holdout)
            with (path / 'episodes.jsonl').open('ab') as stream:
                stream.write(b'\n')
            with self.assertRaisesRegex(SourceError, 'episode bytes changed'):
                report._prepare(args, path, gateway, None)
            self.assertEqual(freeze.call_count, 2)

    def test_recount_refuses_duplicate_episode_identity(self):
        from report import verify_report
        with TemporaryDirectory() as d:
            path = Path(d)
            first = episode(1)
            duplicate = dict(episode(2), id=first['id'])
            write_rows(path / 'episodes.jsonl', [first, duplicate])
            write_rows(path / 'labels.jsonl', [label(first, 'failed_check')])
            apparent_report = '## Fewer than three sessions\n| `failed_check` | 1 | 1 | — |'
            with self.assertRaisesRegex(ValueError, 'duplicate episode ID'):
                verify_report(apparent_report, path, START, END)

    def test_c_report_threshold_link_and_count_controls(self):
        from report import render_report, verify_report, write_cases
        with TemporaryDirectory() as temp:
            path = Path(temp)
            episodes = [episode(i) for i in range(5)] + [episode(5, at=END)]
            labels = [label(e, 'common' if i < 3 or i == 5 else 'rare') for i, e in enumerate(episodes)]
            book = Codebook('book-test', tuple(Kind(name, name, 'test', 'other', ()) for name in ('common', 'rare')))
            audit = [{'episode_id': episodes[0]['id'], 'kinds': [], 'status': 'read'},
                     {'episode_id': episodes[4]['id'], 'kinds': ['rare'], 'status': 'read'}]
            passages = {'common': [{'file': 'docs/example.md', 'version': 'rev-abc',
                                    'passage': 'Example passage', 'evidence': 'suspect'}]}
            write_rows(path / 'labels.jsonl', labels)
            write_rows(path / 'episodes.jsonl', episodes)
            write_cases(path, episodes)
            report = render_report(path, book, {'start': START, 'end': END, 'commit': 'synthetic',
                'wall_seconds': 1.25, 'started_at': START, 'models': ['model-test']},
                {'agent_writes': 2}, audit, passages)
            self.assertIn('Owner messages: 5. Classified: 5.', report)
            self.assertIn('| `common` | 3 | 3 |', report)
            self.assertIn('| `rare` | 2 | 2 |', report.split('## Fewer than three sessions')[1])
            self.assertIn('docs/example.md', report)
            self.assertIn('rev-abc', report)
            self.assertIn('suspect', report)
            self.assertIn('unreliable', report)
            for broken in (report.replace('| `common` | 3 | 3 |', '| `common` | 4 | 3 |'),
                           report.replace('episodes/000001.json', 'episodes/000099.json'),
                           report.replace('Owner messages: 5.', 'Owner messages: 6.'),
                           report.replace('Classified: 5.', 'Classified: 6.')):
                with self.subTest(broken=broken), self.assertRaises(ValueError):
                    verify_report(broken, path, START, END)
            self.assertEqual(verify_report(report, path, START, END), {'kinds': 2, 'links': 2})

    def test_one_broadcast_counts_once_across_its_recipient_sessions(self):
        from report import render_report, verify_report, write_cases
        cases = [episode(i) for i in range(3)]
        for e in cases[:2]:
            e['message']['event'] = {'type': 'message.created', 'payload': {'broadcast_id': 'fixture-broadcast'}}
        with TemporaryDirectory() as d:
            path = Path(d)
            write_rows(path / 'episodes.jsonl', cases)
            write_rows(path / 'labels.jsonl', [label(e, 'failed_check') for e in cases])
            write_cases(path, cases)
            book = Codebook('fixture-book', (Kind('failed_check', 'Check failed', 'Error', 'Success', ()),))
            meta = {'start': START, 'end': END, 'commit': 'fixture', 'started_at': START,
                    'wall_seconds': 1.25, 'models': ['model-test']}
            text = render_report(path, book, meta, {}, [])
            self.assertIn('| `failed_check` | 2 | 3 |', text)
            wrong = text.replace('| `failed_check` | 2 | 3 |', '| `failed_check` | 3 | 3 |')
            with self.assertRaisesRegex(ValueError, 'count differs'):
                verify_report(wrong, path, START, END)
            self.assertEqual(verify_report(text, path, START, END), {'kinds': 1, 'links': 2})

    def test_outside_codebook_correction_is_reported_separately(self):
        from report import render_report, verify_report, write_cases
        case = episode(1)
        with TemporaryDirectory() as d:
            path = Path(d)
            write_rows(path / 'episodes.jsonl', [case])
            write_rows(path / 'labels.jsonl', [dict(label(case, 'outside_codebook'), labels=[
                {'kind': 'outside_codebook', 'reason': 'The reply used the wrong target.'}])])
            write_cases(path, [case])
            book = Codebook('fixture-book', (Kind('failed_check', 'Check failed', 'Error', 'Success', ()),))
            meta = {'start': START, 'end': END, 'commit': 'fixture', 'started_at': START,
                    'wall_seconds': 1.25, 'models': ['model-test']}
            text = render_report(path, book, meta, {}, [])
            self.assertIn('The reply used the wrong target.', text.split('## Corrections outside the codebook')[1])
            self.assertNotIn('| `outside_codebook` |', text)
            self.assertEqual(verify_report(text, path, START, END), {'kinds': 0, 'links': 0})

    def test_frozen_predictions_remain_counts_without_proposing_uncited_labels(self):
        from report import render_report, verify_report
        a, b = episode(1), episode(2)
        with TemporaryDirectory() as d:
            path = Path(d)
            write_rows(path / 'episodes.jsonl', [a, b])
            frozen = {**label(a, 'failed_check'), 'labels': [], 'named_predictions': ['failed_check'],
                      'unresolved_kinds': [], 'missing_citations': ['failed_check']}
            open_case = {**label(b, 'failed_check'), 'labels': [], 'named_predictions': [],
                         'unresolved_kinds': ['failed_check'], 'missing_citations': []}
            write_rows(path / 'labels.jsonl', [frozen, open_case])
            book = Codebook('fixture-book', (Kind('failed_check', 'Check failed', 'Error', 'Success', ()),))
            meta = {'start': START, 'end': END, 'commit': 'fixture', 'started_at': START,
                    'wall_seconds': 1.25, 'models': ['model-test'], 'classifier': 'frozen-opus'}
            text = render_report(path, book, meta, {}, [])
            self.assertIn('| `failed_check` | 1 | 1 |', text)
            self.assertEqual(verify_report(text, path, START, END), {'kinds': 1, 'links': 0})
            write_rows(path / 'labels.jsonl', [{**frozen, 'missing_citations': []}, open_case], replace=True)
            with self.assertRaisesRegex(ValueError, 'frozen decisions'):
                verify_report(text, path, START, END)
            for omitted in ('named_predictions', 'unresolved_kinds', 'missing_citations'):
                with self.subTest(omitted=omitted):
                    partial = {key: value for key, value in frozen.items() if key != omitted}
                    write_rows(path / 'labels.jsonl', [partial, open_case], replace=True)
                    with self.assertRaisesRegex(ValueError, 'incomplete frozen'):
                        verify_report(text, path, START, END)

    def test_staged_comparison_cannot_also_audit_the_result(self):
        from argparse import ArgumentParser
        from unittest.mock import patch
        from models import JEV
        from report import _run, configure
        parser = ArgumentParser()
        configure(parser)
        with TemporaryDirectory() as d:
            result = Path(d) / 'jev-results.jsonl'
            args = parser.parse_args(['--phase', 'finish', '--classifier', 'staged-opus',
                                      '--start', START, '--end', END, '--output', d,
                                      '--comparison-results', str(result)])
            with patch.dict(os.environ, {'ANALYSIS_GATEWAY_URL': 'https://gateway.example.com',
                                         'ANALYSIS_GATEWAY_TOKEN': 'fixture',
                                         'ANALYSIS_GATEWAY_TOKEN_FILE': '', 'ANALYSIS_GATEWAY_IDENTITY_URL': '',
                                         'ANALYSIS_ADJUDICATOR_MODEL': 'openai/fixture-reader',
                                         'ANALYSIS_AUDIT_MODEL': f'openai/{JEV}', 'ANALYSIS_PAGE_LABELS': ''}):
                with self.assertRaisesRegex(ValueError, 'audit reader must not have built'):
                    _run(args)

    def test_comparison_provenance_uses_keyed_outcomes_not_file_order(self):
        from report import _staged_comparison
        from classify import jev_key
        questions = {'fixture': {}}
        a, b = ({'key': jev_key(state, questions), 'model': 'fixture', 'probabilities': {'fixture': p}}
                for state, p in ((1, .7), (2, .2)))
        with TemporaryDirectory() as d:
            path = Path(d) / 'comparison.jsonl'
            write_rows(path, [a, b])
            replay, digest = _staged_comparison(path, 'fixture')
            self.assertEqual(replay(1, questions), ('fixture', {'fixture': .7}))
            write_rows(path, [b, {**a, 'latency_s': 42}], replace=True)
            _, same = _staged_comparison(path, 'fixture')
            self.assertEqual(same, digest)
            write_rows(path, [b, {**a, 'probabilities': {'fixture': .4}}], replace=True)
            _, changed = _staged_comparison(path, 'fixture')
            self.assertNotEqual(changed, digest)

    def test_refused_classifier_has_its_own_exclusion_count(self):
        from report import _classifier_unread_counts
        result = _classifier_unread_counts([
            {'status': 'classifier_unread', 'error': 'malformed_response'},
            {'status': 'classifier_unread', 'error': 'model refusal'},
            {'status': 'classifier_unread', 'error': 'model refusal'},
            {'status': 'classification_unknown', 'error': 'model refusal'},
        ])
        self.assertEqual(result, {'classifier_unread_malformed_response': 1,
                                  'classifier_unread_model_refusal': 2})

    def test_episode_outputs_leave_no_recognized_credentials(self):
        from kinds import episode_state
        from report import write_cases
        fixture = episode(1)
        token = 'ghp_' + 't' * 36
        bare = 'b' * 32
        password = 'fixture-database-password'
        fixture['before'][0]['raw'] = {'text': f'{token}\nBearer {bare}\n'
                                              f'postgresql://fixture:{password}@example.invalid/test\n'
                                              'The tool exited 1.'}
        with TemporaryDirectory() as d:
            path = Path(d)
            write_rows(path / 'episodes.jsonl', [fixture])
            write_cases(path, [fixture])
            write_rows(path / 'jev-requests.jsonl', [{'state': episode_state(fixture)}])
            for artifact in ('episodes.jsonl', 'episodes/000001.json', 'jev-requests.jsonl'):
                with self.subTest(artifact=artifact):
                    text = (path / artifact).read_text()
                    self.assertIn('The tool exited 1.', text)
                    self.assertNotIn(token, text)
                    self.assertNotIn(bare, text)
                    self.assertNotIn(password, text)

    def test_record_field_names_cannot_leak_credentials_or_merge_values(self):
        from sources import redact_credentials

        first, second = ('ghp_' + mark * 36 for mark in 'ab')
        result = redact_credentials({first: 'first', '[redacted credential]': 'literal key', second: 'second'})
        self.assertEqual(list(result.values()), ['first', 'literal key', 'second'])
        self.assertNotIn(first, result)
        self.assertNotIn(second, result)
        self.assertEqual(result['[redacted credential]'], 'literal key')

    def test_report_recounts_shortened_before_windows(self):
        from report import render_report, verify_report

        def example_window(number, cut):
            case = episode(number)
            case['before_window'] = {'original_chars': 240000 if cut else 23, 'retained_chars': 23,
                                     'cut': {'raw_line': 1} if cut else None}
            return case

        book = Codebook('fixture-book', (Kind('failed_check', 'Check failed', 'Error', 'Success', ()),))
        meta = {'start': START, 'end': END, 'commit': 'fixture', 'started_at': START,
                'wall_seconds': 1.25, 'models': ['fixture']}
        cases = [example_window(1, True), example_window(2, False)]
        with TemporaryDirectory() as d:
            path = Path(d)
            write_rows(path / 'episodes.jsonl', cases)
            write_rows(path / 'labels.jsonl', [label(case, 'no_failure') for case in cases])
            text = render_report(path, book, meta, {'before_context_cut': 1}, [])
            expected = 'Before-context shortened to the last 200,000 characters in 1 episodes.'
            self.assertIn(expected, text)
            self.assertEqual(verify_report(text, path, START, END), {'kinds': 0, 'links': 0})
            with self.assertRaisesRegex(ValueError, 'before-context count'):
                verify_report(text.replace(expected, expected.replace('in 1', 'in 2')), path, START, END)

    def test_field_redaction_masks_credentials_on_adjacent_lines(self):
        from sources import redact_credentials

        body = ('tool output remains available\n' * 40000
                + 'authorization: Bearer\n' + 'q' * 48 + '\n'
                + 'ordinary output after the credential\n' * 12000)
        safe = redact_credentials(body)
        self.assertNotIn('q' * 48, safe)
        self.assertIn('tool output remains available', safe)
        self.assertIn('ordinary output after the credential', safe)
        self.assertEqual(safe.count('\n'), body.count('\n'))

    def test_redaction_owns_complete_lines_and_reads_across_the_cut(self):
        from sources import redact_credentials, redact_field

        width, overlap = 512, 64
        # Core width is 256. The second half of the credential belongs
        # to the next chunk. The input has a preserved line on each side.
        before, after = 'innocent log line\n' * 13, 'other useful context\n' * 30
        separator = 'authorization: Bearer\n'
        secret = 'q' * 48
        body = before + separator + secret + '\n' + after
        self.assertLessEqual(len(before + separator), width - 4 * overlap)
        self.assertGreater(len(before + separator + secret), width - 4 * overlap)
        scans = []

        def scan(value):
            scans.append(value)
            return redact_credentials(value)

        safe = redact_field(body, scan, limit=width, overlap=overlap)
        self.assertGreater(len(scans), 1)
        self.assertTrue(all(len(value) <= width for value in scans))
        self.assertIn(separator + secret, scans[1])
        self.assertNotIn(secret, safe)
        self.assertTrue(safe.startswith(before))
        self.assertTrue(safe.endswith(after))
        self.assertEqual(safe.count('\n'), body.count('\n'))

    def test_oversized_uncuttable_field_is_withheld(self):
        from sources import redact_field

        body = 'a' * 600 + '\n'
        self.assertEqual(
            redact_field(body, lambda _: self.fail('oversized regex scan'), limit=512, overlap=64),
            '[redacted oversized field]\n')

    def test_finish_cli_reads_replayed_jev_and_runs_an_independent_audit(self):
        from classify import jev_key, questions_for
        from kinds import episode_state
        from report import write_cases
        planted_requests = []

        class GatewayFixture(BaseHTTPRequestHandler):
            def do_POST(self):
                request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
                model = request['model']
                if self.path != '/v1/responses' or request.get('store') is not False:
                    self.send_error(400, 'expected non-storing Responses API')
                    return
                if model == 'audit-fixture':
                    answer = {'kinds': ['failed_check']}
                elif model == 'review-fixture':
                    state = json.loads(request['input'].split('Case data in JSON:\n', 1)[1])
                    name = 'failed_check' if state['already_yes'] else 'no_failure'
                    citation = 2
                    if state['episode']['human_message']['text'] == 'Example message 0.':
                        planted_requests.append(model)
                        if len(planted_requests) == 1:
                            self.send_error(429, 'test rate limit')
                            return
                        if len(planted_requests) == 2:
                            citation = 999
                    answer = {'judgments': {name: {'applies': True, 'reason': 'The message explains the result.',
                                                  'lines': [citation]}}}
                else:
                    self.send_error(400, 'unexpected reader')
                    return
                body = json.dumps({'id': 'model-fixture', 'model': model, 'status': 'completed',
                                   'output': [{'type': 'message', 'content': [
                                       {'type': 'output_text', 'text': json.dumps(answer)}]}]}).encode()
                self.send_response(200)
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_):
                pass

        with TemporaryDirectory() as d, ThreadingHTTPServer(('127.0.0.1', 0), GatewayFixture) as gateway:
            path = Path(d)
            records = [episode(i) for i in range(100)]
            book = Codebook('fixture-book', (Kind('failed_check', 'Check failed', 'Exit status nonzero',
                                                 'Successful check', ()),))
            questions = questions_for(book)
            write_rows(path / 'episodes.jsonl', records)
            write_cases(path, records)
            write_json(path / 'held-out.json', [e['id'] for e in records])
            write_json(path / 'codebook.json', asdict(book))
            write_json(path / 'run-inputs.json', {'start': START, 'end': END, 'commit': 'fixture',
                                                'started_at': START, 'exclusions': {'agent_writes': 2}})
            write_rows(path / 'jev-results.jsonl',
                       ({'key': jev_key(episode_state(e), questions), 'model': 'jev-1.14.0',
                         'probabilities': {'failed_check': 0.99 if i < 3 else 0.01}}
                        for i, e in enumerate(records)))
            worker = Thread(target=gateway.serve_forever, daemon=True)
            worker.start()
            # Without page labels, the finish reads no review-batch receipts, even where the
            # environment names a missing receipt store.
            environment = {**os.environ, 'ANALYSIS_GATEWAY_URL': f'http://127.0.0.1:{gateway.server_port}',
                           'ANALYSIS_GATEWAY_IDENTITY_URL': '', 'ANALYSIS_GATEWAY_TOKEN_FILE': '',
                           'ANALYSIS_GATEWAY_TOKEN': 'fixture', 'ANALYSIS_PAGE_LABELS': '',
                           'ANALYSIS_REVIEW_BATCHES': str(path / 'missing-review-batches'),
                           'ANALYSIS_ADJUDICATOR_MODEL': 'openai/review-fixture',
                           'ANALYSIS_AUDIT_MODEL': 'openai/audit-fixture', 'NO_PROXY': '127.0.0.1'}
            command = [sys.executable, '-B', str(Path(__file__).with_name('instruction_analysis.py')),
                       'diagnose', '--phase', 'finish', '--start', START, '--end', END,
                       '--output', str(path), '--link-base', 'https://results.example.com/fixture/']
            try:
                result = subprocess.run(command, env=environment, capture_output=True, text=True, timeout=60)
                before = (path / 'model-calls.jsonl').read_bytes()
                repeated = subprocess.run(command, env=environment, capture_output=True, text=True, timeout=60)
                self.assertEqual((path / 'model-calls.jsonl').read_bytes(), before)
                self.assertEqual(repeated.returncode, 0, repeated.stderr)
                (path / 'run-receipt.json').unlink()
                changed = subprocess.run([*command, '--classifier', 'gateway-opus'], env=environment,
                                         capture_output=True, text=True, timeout=60)
                self.assertEqual(changed.returncode, 2, changed.stdout)
                self.assertIn('cannot resume a diagnosis using another classifier', changed.stderr)
                self.assertEqual((path / 'model-calls.jsonl').read_bytes(), before)
                switched_provider = {**environment, 'ANALYSIS_AUDIT_MODEL': 'anthropic/audit-fixture'}
                changed = subprocess.run(command, env=switched_provider, capture_output=True, text=True, timeout=60)
                self.assertEqual(changed.returncode, 2, changed.stdout)
                self.assertIn('cannot resume an audit using another model', changed.stderr)
                self.assertEqual((path / 'model-calls.jsonl').read_bytes(), before)
            finally:
                gateway.shutdown()
                worker.join()
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(len(planted_requests), 3)
            self.assertIn('100 owner messages; 1 kinds; 2 episode links checked', result.stdout)
            report = (path / 'diagnosis-v0.md').read_text()
            self.assertIn('| `failed_check` | 3 | 3 |', report)
            self.assertIn('https://results.example.com/fixture/episodes/000001.json', report)
            self.assertIn('| `failed_check` | 97 | 100 | unreliable |', report)

    def test_finish_can_use_gateway_opus_instead_of_jev(self):
        from report import write_cases
        seen = []
        aliased_audit = True

        class GatewayFixture(BaseHTTPRequestHandler):
            def do_POST(self):
                request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
                model = request['model']
                seen.append(model)
                if self.path == '/v1/messages' and model == 'claude-opus-5-5':
                    case = json.loads(request['messages'][0]['content'].split('Case data in JSON:\n', 1)[1])
                    text = case['episode']['human_message']['text']
                    question = case['questions']['failed_check']
                    if not text.startswith('Example message ') or question['type'] != 'noul' or question['criteria'] != {
                        'true': 'Nonzero exit', 'false': 'Successful check',
                    }:
                        self.send_error(400, 'episode or frozen criteria missing')
                        return
                    probability = 0.96 if text == 'Example message 0.' else 0.91
                    reply = {'id': 'answer', 'model': 'served-opus-fixture', 'stop_reason': 'end_turn',
                             'content': [{'type': 'text', 'text': json.dumps(
                                 {'probabilities': {'failed_check': probability}})}]}
                elif self.path == '/v1/responses' and request['store'] is False:
                    case = json.loads(request['input'].split('Case data in JSON:\n', 1)[1])
                    served = model
                    if model == 'audit-fixture':
                        text = case['episode']['human_message']['text']
                        if aliased_audit and text == 'Example message 0.':
                            served = 'served-opus-fixture'
                        answer = {'kinds': [] if text == 'Example message 0.' else ['failed_check']}
                    else:
                        answer = {'judgments': {'failed_check': {'reason': 'The message corrected the result.',
                                                                'lines': [2]}}}
                    reply = {'id': 'answer', 'model': served, 'status': 'completed',
                             'output': [{'type': 'message', 'content': [
                                 {'type': 'output_text', 'text': json.dumps(answer)}]}]}
                else:
                    self.send_error(400, 'unexpected request')
                    return
                body = json.dumps(reply).encode()
                self.send_response(200)
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)

            def log_message(self, *_):
                pass

        with TemporaryDirectory() as d, ThreadingHTTPServer(('127.0.0.1', 0), GatewayFixture) as gateway:
            path = Path(d)
            records = [episode(i) for i in range(101)]
            book = Codebook('fixture-book', (Kind('failed_check', 'Check failed', 'Nonzero exit',
                                                 'Successful check', ()),))
            write_rows(path / 'episodes.jsonl', records)
            write_cases(path, records)
            write_json(path / 'held-out.json', [e['id'] for e in records[:100]])
            write_json(path / 'codebook.json', asdict(book))
            write_json(path / 'run-inputs.json', {'start': START, 'end': END, 'commit': 'fixture',
                                                'started_at': START, 'exclusions': {}})
            worker = Thread(target=gateway.serve_forever, daemon=True)
            worker.start()
            environment = {**os.environ, 'ANALYSIS_GATEWAY_URL': f'http://127.0.0.1:{gateway.server_port}',
                           'ANALYSIS_GATEWAY_IDENTITY_URL': '', 'ANALYSIS_GATEWAY_TOKEN_FILE': '',
                           'ANALYSIS_GATEWAY_TOKEN': 'fixture', 'ANALYSIS_PAGE_LABELS': '',
                           'ANALYSIS_ADJUDICATOR_MODEL': 'openai/review-fixture',
                           'TYPESAFE_API_KEY': '', 'TYPESAFE_API_KEY_FILE': '',
                           'TYPESAFE_BASE_URL': f'http://127.0.0.1:{gateway.server_port}',
                           'ANALYSIS_AUDIT_MODEL': 'openai/audit-fixture', 'NO_PROXY': '127.0.0.1'}
            command = [sys.executable, '-B', str(Path(__file__).with_name('instruction_analysis.py')),
                       'diagnose', '--phase', 'finish', '--start', START, '--end', END,
                       '--output', str(path), '--classifier', 'gateway-opus']
            try:
                aliased = subprocess.run(command, env=environment, capture_output=True, text=True, timeout=90)
                self.assertEqual(aliased.returncode, 2, aliased.stdout)
                self.assertIn('some model judgments are UNKNOWN', aliased.stderr)
                refused = [json.loads(line) for line in (path / 'audit.jsonl').read_text().splitlines()]
                self.assertEqual([row['error'] for row in refused if row['status'] == 'audit_unknown'],
                                 ['audit model was used to build the labels'])
                aliased_audit = False
                result = subprocess.run(command, env=environment, capture_output=True, text=True, timeout=90)
            finally:
                gateway.shutdown()
                worker.join()
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(seen.count('claude-opus-5-5'), 101)
            self.assertEqual(seen.count('audit-fixture'), 101)
            results = [json.loads(line) for line in (path / 'labels.jsonl').read_text().splitlines()]
            self.assertEqual(len(results), 101)
            self.assertEqual(results[0]['probabilities'], {'failed_check': 0.96})
            self.assertEqual(results[0]['labels'][0]['judge'], 'served-opus-fixture')
            self.assertEqual(results[-1]['probabilities'], {'failed_check': 0.91})
            self.assertEqual(results[0]['classifier_model'], 'served-opus-fixture')
            self.assertEqual(results[0]['labels'][0]['classifier_model'], 'served-opus-fixture')
            audited = [json.loads(line) for line in (path / 'audit.jsonl').read_text().splitlines()]
            self.assertEqual({row['episode_id'] for row in audited}, {e['id'] for e in records[:100]})
            self.assertEqual(audited[0]['served_model'], 'audit-fixture')
            receipt = json.loads((path / 'run-receipt.json').read_text())
            self.assertEqual(receipt['classifier'], 'gateway-opus')
            self.assertIn('served-opus-fixture', receipt['models'])
            text = (path / 'diagnosis-v0.md').read_text()
            self.assertIn('Classifier: Claude Opus 5.5 (gateway fallback; model-estimated probabilities).', text)
            self.assertIn('Exact kind-set agreement: 99 of 100 comparable messages', text)
            self.assertNotIn('jev-1.14.0', text)
