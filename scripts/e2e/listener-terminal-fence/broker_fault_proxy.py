#!/usr/bin/env python3
"""Private fixture proxy. It never synthesizes a successful broker decision."""
import argparse
import hmac
import http.server
import json
import os
import ssl
import threading
import time
import urllib.error
import urllib.parse
import urllib.request


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--upstream', required=True)
    parser.add_argument('--bind', default='127.0.0.1')
    parser.add_argument('--port', type=int, default=4340)
    parser.add_argument('--cert', required=True)
    parser.add_argument('--key', required=True)
    args = parser.parse_args()
    upstream = urllib.parse.urlsplit(args.upstream)
    if upstream.scheme != 'https' or not upstream.hostname or not upstream.hostname.startswith('fence-proof-') or upstream.username or upstream.path not in ('', '/') or upstream.query or upstream.fragment:
        parser.error('upstream must be the HTTPS service of an isolated fence-proof- fixture')
    secret = os.environ['FENCE_FIXTURE_CONTROL_TOKEN']
    if not secret:
        parser.error('empty fixture control token')
    http = urllib.request.build_opener(NoRedirect(), urllib.request.ProxyHandler({}))
    lock = threading.Lock()
    modes, attempts, events = {}, {}, []

    class Handler(http.server.BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def output(self, status, payload):
            self.send_response(status)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(payload)))
            self.end_headers()
            try:
                self.wfile.write(payload)
            except (BrokenPipeError, ConnectionResetError):
                pass

        def do_POST(self):
            size = int(self.headers.get('Content-Length', '0'))
            if not 0 < size <= (1 << 20):
                self.output(413, b'{}')
                return
            body = self.rfile.read(size)
            if self.path == '/fixture-control':
                if not hmac.compare_digest(self.headers.get('Authorization', ''), 'Bearer ' + secret):
                    self.output(403, b'{}')
                    return
                data = json.loads(body)
                with lock:
                    if data.get('mode') in ('normal', 'hold-begin', 'drop-settle', 'refuse-begin'):
                        modes[data['registration_id']] = data['mode']
                    snapshot = list(events)
                self.output(200, json.dumps(snapshot).encode())
                return
            record = None
            mode = ''
            opening = False
            if self.path == '/v1/internal/delivery/admission':
                data = json.loads(body)
                op = data.get('operation')
                opening = op == 'open'
                if opening:
                    print('fixture admission open: http=%s nats=%s' % (
                        'present' if self.headers.get('Authorization') else 'missing',
                        'present' if self.headers.get('X-Envoy-Publisher-NATS-Token') else 'missing',
                    ), flush=True)
                promise = data.get('promise_id')
                write = data.get('write')
                with lock:
                    if op == 'begin' and write:
                        attempts[promise] = write
                    if op == 'settle':
                        write = attempts.get(promise)
                    if write and op in ('begin', 'settle'):
                        registration = write['registration_id']
                        mode = modes.get(registration, 'normal')
                        record = dict(op=op, attempt=promise, publisher=data['publisher_id'], write=write)
            if record and ((mode == 'drop-settle' and op == 'settle') or (mode == 'refuse-begin' and op == 'begin')):
                with lock:
                    events.append(dict(record, action=mode, status=503))
                self.output(503, b'{"code":"DATABASE_UNAVAILABLE"}')
                return
            # Preserve the mounted broker's real authentication and response.
            headers = {k: v for k, v in self.headers.items() if k.lower() in
                       ('authorization', 'content-type', 'x-envoy-publisher-nats-token')}
            req = urllib.request.Request(args.upstream.rstrip('/') + self.path, body, headers, method='POST')
            try:
                response = http.open(req, timeout=15)
            except urllib.error.HTTPError as e:
                response = e
            except (OSError, urllib.error.URLError):
                if opening:
                    print('fixture admission response: 502 upstream-transport', flush=True)
                self.output(502, b'{}')
                return
            with response:
                status, payload = response.status, response.read(1 << 20)
            if opening:
                try:
                    code = json.loads(payload).get('code', '') if status != 200 else 'accepted'
                except (ValueError, AttributeError):
                    code = ''
                if code not in ('accepted', 'DELIVERY_PUBLISHER_REFUSED', 'PUBLISHER_POD_UNAVAILABLE',
                                'DATABASE_UNAVAILABLE', 'DELIVERY_ADMISSION_CLOSED', 'INVALID_REQUEST',
                                'INVALID_TOKEN', 'UNAUTHORIZED', 'FORBIDDEN', 'IDENTITY_UNAVAILABLE',
                                'UNAUTHENTICATED', 'AUTH_REQUIRED'):
                    code = 'other'
                print('fixture admission response: %d %s' % (status, code), flush=True)
            if record:
                result = json.loads(payload) if status == 200 else {}
                with lock:
                    events.append(dict(record, action=mode, status=status, disposition=result.get('disposition', '')))
                if mode == 'hold-begin' and op == 'begin' and result.get('disposition') == 'admitted':
                    # The real journal insert committed. Until this response is
                    # returned the listener has no wire-write permit.
                    while True:
                        with lock:
                            if modes.get(registration) != 'hold-begin':
                                break
                        time.sleep(0.05)
            self.output(status, payload)

    class FixtureServer(http.server.ThreadingHTTPServer):
        def get_request(self):
            print('fixture proxy connection: accept started', flush=True)
            try:
                request = super().get_request()
            except ssl.SSLError:
                print('fixture proxy connection: TLS failed', flush=True)
                raise
            print('fixture proxy connection: TLS accepted', flush=True)
            return request

    server = FixtureServer((args.bind, args.port), Handler)
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.load_cert_chain(args.cert, args.key)
    server.socket = tls.wrap_socket(server.socket, server_side=True)
    server.serve_forever()


if __name__ == '__main__':
    main()
