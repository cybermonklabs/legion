from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from threading import Thread
import unittest


@contextmanager
def gateway(responder):
    calls = []

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self):
            calls.append((self.path, self.headers.get('Authorization'),
                          self.rfile.read(int(self.headers['Content-Length']))))
            responder(self)

        def log_message(self, *_):
            pass

    with ThreadingHTTPServer(('127.0.0.1', 0), Handler) as server:
        thread = Thread(target=server.serve_forever, kwargs={'poll_interval': 0.01})
        thread.start()
        try:
            yield f'http://127.0.0.1:{server.server_port}/v1/messages', calls
        finally:
            server.shutdown()
            thread.join()


class SourcesTest(unittest.TestCase):
    def test_stream_joins_sse_data_over_chunked_utf8_and_crlf(self):
        from sources import request_sse

        def respond(handler):
            handler.send_response(200)
            handler.send_header('Content-Type', 'text/event-stream; charset=utf-8')
            handler.send_header('Transfer-Encoding', 'chunked')
            handler.end_headers()
            chunks = (b': keepalive\r\nevent: provider\r\ndata: {"type": "delta",\r',
                      b'\ndata: "text": "\xe2', b'\x98\x83"}\r\n\r\ndata: [DONE]\r\n\r\n')
            for chunk in chunks:
                handler.wfile.write(f'{len(chunk):x}\r\n'.encode() + chunk + b'\r\n')
            handler.wfile.write(b'0\r\n\r\n')

        with gateway(respond) as (url, calls):
            events = list(request_sse(url, 'fixture-token', {'stream': True}))
        self.assertEqual(events, [{'type': 'delta', 'text': '☃'}])
        self.assertEqual(calls, [('/v1/messages', 'Bearer fixture-token', b'{"stream": true}')])

    def test_stream_rejects_redirect_and_does_not_repeat_credentials(self):
        from sources import SourceError, request_sse

        def redirect(handler):
            handler.send_response(307)
            handler.send_header('Location', '/redirect-target')
            handler.end_headers()

        with gateway(redirect) as (url, calls):
            with self.assertRaisesRegex(SourceError, 'HTTP 307'):
                list(request_sse(url, 'fixture-token', {'stream': True}))
        self.assertEqual([call[0] for call in calls], ['/v1/messages'])

    def test_stream_does_not_accept_an_undelimited_final_event(self):
        from sources import MergeIncomplete, request_sse

        def respond(handler):
            handler.send_response(200)
            handler.send_header('Content-Type', 'text/event-stream')
            handler.end_headers()
            handler.wfile.write(b'data: {"type": "message_stop", "private": "fixture-body"}\n')

        with gateway(respond) as (url, _):
            with self.assertRaisesRegex(MergeIncomplete, 'partial event') as captured:
                list(request_sse(url, 'fixture-token', {'stream': True}))
        self.assertNotIn('fixture-body', str(captured.exception))
