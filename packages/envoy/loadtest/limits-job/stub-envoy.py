#!/usr/bin/env python3
"""stub-envoy.py <roster.json>: an Envoy listener for c-v1-same, after INFRA-6776's. It binds
127.0.0.1 port 0 and prints `stub-envoy listening on 127.0.0.1:<port>` (docs/testing.md: a
server binds port 0 and its caller reads the port it reports). It answers the reads an issue read
makes of a listener (packages/envoy/internal/dispatch/envoy/client.go):

  GET /v1/sessions              every row of the roster file (listenerwire.SessionInfo)
  GET /v1/registry/<session>    that row, or 404
  GET /v1/interests/            []
and 404 to everything else. The roster holds each seeded claim's and route's session, live or
unresponsive, each at one fixed last_seen, so a read answers the same bytes at the base and at
the head: judgeClaim (api/issue_claim.go) names a gone session takeable at the read's own time,
so no row is gone, and an unresponsive row's last_seen is far enough back that its takeable_at
is fixed and already past."""
import http.server
import json
import sys
import urllib.parse

ROWS = json.load(open(sys.argv[1]))
BY_ID = {row["session_id"]: row for row in ROWS}


class Handler(http.server.BaseHTTPRequestHandler):
    def answer(self, status, value):
        body = json.dumps(value).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):  # noqa: N802
        path = urllib.parse.urlsplit(self.path).path
        if path == "/v1/sessions":
            return self.answer(200, ROWS)
        if path.startswith("/v1/registry/"):
            row = BY_ID.get(urllib.parse.unquote(path[len("/v1/registry/"):]))
            return self.answer(200, row) if row else self.answer(404, {"error": "not found"})
        if path == "/v1/interests/":
            return self.answer(200, [])
        return self.answer(404, {"error": "not found"})

    def log_message(self, *args):
        pass


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
print(f"stub-envoy listening on 127.0.0.1:{server.server_address[1]}", flush=True)
server.serve_forever()
