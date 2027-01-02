import http.server
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
import threading
import time


role = sys.argv[1]
prompt = f'WAKE IMAGE PREFLIGHT {role}'
reply = 'WORKER IMAGE MODEL OK'
received = []


def event(name, **fields):
    return f'event: {name}\ndata: {json.dumps({"type": name, **fields})}\n\n'


class Model(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        if self.path.split('?', 1)[0] != '/v1/messages':
            self.send_error(404)
            return
        request = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
        if prompt not in json.dumps(request['messages']):
            self.send_error(400, 'preflight prompt missing')
            return
        received.append((time.monotonic(), request['model']))
        response = ''.join((
            event('message_start', message={'type': 'message', 'id': 'msg_image_smoke', 'role': 'assistant',
                  'model': request['model'], 'content': [], 'stop_reason': None, 'stop_sequence': None,
                  'usage': {'input_tokens': 20, 'output_tokens': 0}}),
            event('content_block_start', index=0, content_block={'type': 'text', 'text': ''}),
            event('content_block_delta', index=0, delta={'type': 'text_delta', 'text': reply}),
            event('content_block_stop', index=0),
            event('message_delta', delta={'stop_reason': 'end_turn', 'stop_sequence': None}, usage={'output_tokens': 6}),
            event('message_stop'),
        )).encode()
        self.send_response(200)
        self.send_header('Content-Type', 'text/event-stream')
        self.send_header('Content-Length', str(len(response)))
        self.end_headers()
        self.wfile.write(response)


omp = Path('/opt/omp/bin/omp')
subprocess.run([omp, '--version'], timeout=10, check=True)
with http.server.ThreadingHTTPServer(('127.0.0.1', 0), Model) as server, tempfile.TemporaryDirectory() as work:
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        env = {**os.environ, 'OMP_PROFILE': 'legion', 'ANTHROPIC_API_KEY': 'image-smoke-fixture',
               'ANTHROPIC_BASE_URL': f'http://127.0.0.1:{server.server_port}'}
        started = time.monotonic()
        proc = subprocess.run([omp, '--print', '--no-session', '--model', 'anthropic/claude-haiku-4-5', prompt],
                              cwd=work, env=env, timeout=50, capture_output=True, text=True)
        print(proc.stdout, end='')
        print(proc.stderr, file=sys.stderr, end='')
        proc.check_returncode()
        if reply not in proc.stdout or len(received) != 1:
            raise RuntimeError(f'{role}: expected one matching model request and its reply, got {len(received)} requests')
        at, model = received[0]
        print(json.dumps({'role': role, 'model': model, 'requests': len(received), 'time_to_request_seconds': at - started}))
    finally:
        server.shutdown()
        thread.join()
