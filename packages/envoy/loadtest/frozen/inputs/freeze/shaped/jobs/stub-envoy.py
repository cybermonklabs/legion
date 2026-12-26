#!/usr/bin/env python3
"""stub-envoy.py <port> <delay ms>: an Envoy listener for a timing run that answers the roster read
(GET /v1/sessions) and the interests read (GET /v1/interests/) with no session, each after the
delay, and every other request with 404. It counts each roster answer in its log line."""
import http.server
import sys
import time

PORT, DELAY = int(sys.argv[1]), int(sys.argv[2]) / 1000.0


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):  # noqa: N802
        path = self.path.split("?", 1)[0]
        if path in ("/v1/sessions", "/v1/interests/"):
            time.sleep(DELAY)
            body = b"[]"
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
            print(f"stub-envoy answered {path} after {DELAY * 1000:.0f} ms", flush=True)
            return
        self.send_response(404)
        self.send_header("Content-Length", "0")
        self.end_headers()

    def log_message(self, *args):
        pass


http.server.ThreadingHTTPServer(("127.0.0.1", PORT), Handler).serve_forever()
