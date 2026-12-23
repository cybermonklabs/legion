#!/usr/bin/env python3
"""fake-dispatch.py PLAN ANSWERS LOG EVENTS: Dispatch as run.sh's v1same_capture reads it, on
127.0.0.1, for test-v1same.sh. PLAN is a v1same plan's requests.tsv: a request's route is the entry
of the plan's row with its path. Each GET appends "start <n> <request>" to EVENTS as it arrives;
after 0.2 s it appends its access line to LOG, in the form Dispatch writes (msg="dispatch: request",
with route, path, user_agent, status, elapsed_ms and db_ms), then "end <n> <request>" to EVENTS, and
only then answers, since Dispatch writes its line before the answer's last byte. <request> is
"<path with query> trees=<the Dispatch-Trees header or 0> cred=<the Authorization or
X-Dispatch-User header>". ANSWERS (JSON) maps a request to a list of answers, the nth for its nth
arrival, the last for every later one: {status, body, elapsed_ms, db_ms, lines}, where lines (1 by
default) is how many access lines it writes. Any other request answers 200 with its request as the
body, elapsed_ms 1 and db_ms 1. Prints "PORT <n>" once it listens.
"""
import json
import sys
import threading
import time
import urllib.parse
from collections import Counter
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

plan, answers_path, log_path, events_path = sys.argv[1:]
routes = {}
for row in open(plan):
    fields = row.rstrip("\n").split("\t")
    routes[urllib.parse.urlsplit(fields[4]).path] = fields[1].removeprefix("GET ")
answers = json.load(open(answers_path))
lock = threading.Lock()
arrivals = Counter()
sequence = 0


def append(path, text):
    with open(path, "a") as f:
        f.write(text + "\n")


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        global sequence
        cred = self.headers.get("Authorization") or self.headers.get("X-Dispatch-User") or "-"
        request = f"{self.path} trees={self.headers.get('Dispatch-Trees', '0')} cred={cred}"
        with lock:
            sequence += 1
            n = sequence
            arrivals[request] += 1
            listed = answers.get(request, [])
            answer = listed[min(arrivals[request], len(listed)) - 1] if listed else {}
            append(events_path, f"start {n} {request}")
        time.sleep(0.2)
        status = answer.get("status", 200)
        body = answer.get("body", request).encode()
        line = (f'time={time.strftime("%Y-%m-%dT%H:%M:%S.000Z", time.gmtime())} level=INFO msg="dispatch: request" '
                f'method=GET route={routes.get(urllib.parse.urlsplit(self.path).path, "unmatched")} '
                f'path={urllib.parse.urlsplit(self.path).path} caller_kind=shared-token caller="" '
                f'host=127.0.0.1:{self.server.server_address[1]} address=127.0.0.1 peer=127.0.0.1 '
                f'user_agent={self.headers.get("User-Agent", "")} status={status} '
                f'elapsed_ms={answer.get("elapsed_ms", 1)} bytes={len(body)} db_ms={answer.get("db_ms", 1)} '
                f'db_calls=1 db_wait_ms=0 roster_wait_ms=0 github_calls=0')
        with lock:
            for _ in range(answer.get("lines", 1)):
                append(log_path, line)
            append(events_path, f"end {n} {request}")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
print(f"PORT {server.server_address[1]}", flush=True)
server.serve_forever()
