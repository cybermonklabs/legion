"""Exercise the probe's real gh and Dispatch transports without external access."""
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
import subprocess
import sys
from threading import Thread


def run_live(probe, root, candidate, repo, *, attempt=False):
    transport = root / 'transport.json'
    gh = root / 'gh'
    gh.write_text(f'#!{sys.executable}\n' + '''
import json
import os
from pathlib import Path
import sys
args = sys.argv[1:]
if args[0] != 'api' or '--include' not in args:
    raise SystemExit('expected GitHub HTTP request with response headers')
key = ' '.join((args[args.index('--method') + 1], args[args.index('-H') + 2]))
if os.environ['GH_TOKEN'] == 'fixture-app-jwt' and key != 'GET /app' and not key.startswith('GET /app/hook/deliveries/'):
    raise SystemExit('an App JWT cannot read a repository')
row = json.loads(Path(os.environ['PROBE_TEST_TRANSPORT']).read_text())[key]
if any(marker in key for marker in ('/rulesets', '/rules/branches/', '/protection')) and os.environ['GH_TOKEN'] != 'fixture-rules-reader':
    row = dict(row, status=403, body={'message': 'Resource not accessible by integration'})
if key.startswith('PUT ') and json.load(sys.stdin) != row['request']:
    raise SystemExit('the attempted merge did not carry the exact pinned head')
print(f'HTTP/2.0 {row["status"]} Fixture')
if row.get('request_id'):
    print(f'x-github-request-id: {row["request_id"]}')
print()
print(json.dumps(row['body']))
''')
    gh.chmod(0o700)
    index_path = root / 'evidence.json'
    index = json.loads(index_path.read_text())
    stage = json.loads((root / 'self_check-staging.json').read_text())['dispatch']
    delivery = json.loads((root / 'delivery-bot-status.json').read_text())
    answers = json.loads(transport.read_text())
    answers[f'GET {delivery["path"]}'] = delivery
    answers['GET /app'] = delivery['app']
    if attempt:
        phase = json.loads((root / 'self_check-absent.json').read_text())
        snap = phase['before']
        for response in [snap[k] for k in ('pull', 'check_runs', 'statuses', 'reviews', 'rules', 'classic_protection')] + snap['applicable_rulesets'] + [phase['operation']]:
            answers[f'{response["method"]} {response["path"]}'] = response
    transport.write_text(json.dumps(answers))
    responses = {'/api/v2/merge-window/decisions': {'events': []},
                 '/api/v2/merge-bot/groups': {'groups': []},
                 '/api/v2/merge-bot/staging': {'stagings': stage['staging']},
                 '/api/v2/merge-bot/journal': {'entries': stage['journal']}}

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            path, sep, query = self.path.partition('?')
            if self.headers.get('Authorization') != 'Bearer fixture-token' or path not in responses or not sep:
                self.send_error(400)
                return
            self.send_response(200)
            self.end_headers()
            self.wfile.write(json.dumps(responses[path]).encode())

        def log_message(self, *args):
            pass

    with ThreadingHTTPServer(('127.0.0.1', 0), Handler) as server:
        thread = Thread(target=server.serve_forever, daemon=True)
        thread.start()
        try:
            url = f'http://127.0.0.1:{server.server_port}'
            manifest = json.loads(candidate.read_text())
            manifest['routes']['bot']['url'] = index['deployments']['bot']['url'] = url
            index['arms']['self_check']['staging']['capture'] = 'http-staging'
            index['routes']['bot']['status']['consumed']['capture'] = 'http-status'
            candidate.write_text(json.dumps(manifest))
            index_path.write_text(json.dumps(index))
            env = dict(os.environ, PATH=str(root) + os.pathsep + os.environ['PATH'],
                       PROBE_TEST_TRANSPORT=str(transport), GITHUB_PROBE_DISPATCH_TOKEN='fixture-token',
                       GITHUB_PROBE_RULES_TOKEN='fixture-rules-reader', GITHUB_PROBE_DISPOSABLE_REPO=repo,
                       GITHUB_PROBE_ACTOR=manifest['actors']['merge'], NO_PROXY='localhost,127.0.0.1',
                       PYTHONDONTWRITEBYTECODE='1', GH_TOKEN='fixture-installation')
            cmd = ['bash', probe, '--repo', repo, '--candidate', candidate, '--record', root]
            rec = subprocess.run(cmd + ['--capture', 'http-staging', '--route', 'bot'],
                                 capture_output=True, text=True, check=False, env=env)
            if rec.returncode:
                return rec
            rec = subprocess.run(cmd + ['--capture', 'http-status', '--route', 'bot', '--delivery', str(delivery['body']['id'])],
                                 capture_output=True, text=True, check=False, env=dict(env, GH_TOKEN='fixture-app-jwt'))
            if rec.returncode:
                return rec
            if attempt:
                rec = subprocess.run(cmd + ['--capture', 'http-attempt', '--pull', '1', '--route', 'bot', '--attempt', 'merge'],
                                     capture_output=True, text=True, check=False, env=env)
                if rec.returncode:
                    return rec
                observed = json.loads((root / 'http-attempt.json').read_text())
                assert observed['operation']['status'] == 405 and 'after_attempt_policy' in observed
            return subprocess.run(cmd, capture_output=True, text=True, check=False, env=env)
        finally:
            server.shutdown()
            thread.join()
