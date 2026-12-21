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
            self.assertIn('| `common` | 3 | 3 |', report)
            self.assertIn('| `rare` | 2 | 2 |', report.split('## Fewer than three sessions')[1])
            self.assertIn('docs/example.md', report)
            self.assertIn('rev-abc', report)
            self.assertIn('suspect', report)
            self.assertIn('unreliable', report)
            for broken in (report.replace('| `common` | 3 | 3 |', '| `common` | 4 | 3 |'),
                           report.replace('episodes/000001.json', 'episodes/000099.json')):
                with self.subTest(broken=broken), self.assertRaises(ValueError):
                    verify_report(broken, path, START, END)
            self.assertEqual(verify_report(report, path, START, END), {'kinds': 2, 'links': 2})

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
            environment = {**os.environ, 'ANALYSIS_GATEWAY_URL': f'http://127.0.0.1:{gateway.server_port}',
                           'ANALYSIS_GATEWAY_IDENTITY_URL': '', 'ANALYSIS_GATEWAY_TOKEN_FILE': '',
                           'ANALYSIS_GATEWAY_TOKEN': 'fixture', 'ANALYSIS_PAGE_LABELS': '',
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
