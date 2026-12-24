import http.client
import http.server
import json
import pathlib
import re
import socket
import sys
import threading
import time
import urllib.parse


origin = urllib.parse.urlsplit(sys.argv[1])
if origin.scheme != "http" or origin.hostname != "127.0.0.1" or not origin.port or origin.path:
    sys.exit("grant proxy requires a scratch loopback Dispatch origin")
work = pathlib.Path(sys.argv[2])
route = re.compile(r"/api/v2/issues/([A-Z][A-Z0-9]*-[0-9]+)/(?:admission-grants|obligations)")
first = set()
lock = threading.Lock()
hop_headers = {"connection", "content-length", "keep-alive", "proxy-connection", "transfer-encoding", "upgrade"}


def record(issue, stage, request, **extra):
    with lock:
        with (work / f"{issue}.jsonl").open("a", encoding="utf-8") as out:
            print(json.dumps({"issue": issue, "stage": stage, "request": request, **extra}), file=out)


def gated(issue, point):
    until = time.monotonic() + 180
    toggle = work / f"{issue}.{point}"
    while not toggle.is_file() and time.monotonic() < until:
        time.sleep(0.05)
    if not toggle.is_file():
        raise TimeoutError(f"{issue} never released {point}")


class Proxy(http.server.BaseHTTPRequestHandler):
    def log_message(self, *_):
        return

    def dispatch(self):
        if self.path == "/healthz-proxy" and self.command == "GET":
            self.send_response(204)
            self.end_headers()
            return
        parsed = urllib.parse.urlsplit(self.path)
        if parsed.netloc or parsed.scheme:
            self.send_error(400, "expected an origin-relative path")
            return
        raw = self.rfile.read(int(self.headers.get("Content-Length", "0")))
        match = route.fullmatch(parsed.path) if self.command == "POST" else None
        issue = match.group(1) if match else ""
        request, mode = {}, ""
        if issue:
            try:
                mode = (work / f"{issue}.mode").read_text(encoding="utf-8").strip()
            except FileNotFoundError:
                pass
            request = json.loads(raw)
            if mode not in ("", "before", "drop") or not isinstance(request.get("request_id"), str):
                self.send_error(400, "invalid grant fault or request identity")
                return
        upstream = http.client.HTTPConnection(origin.hostname, origin.port, timeout=15)
        lead = False
        if issue and mode:
            with lock:
                lead = issue not in first
                first.add(issue)
        try:
            if issue:
                record(issue, "received" if lead else "forwarding", request)
            if mode == "before" and lead:
                gated(issue, "release")
            if mode == "drop" and not lead:
                gated(issue, "retry")
            headers = {k: v for k, v in self.headers.items() if k.lower() not in hop_headers}
            upstream.request(self.command, self.path, body=raw, headers=headers)
            answer = upstream.getresponse()
            body = answer.read()
            committed = False
            if issue:
                try:
                    reply = json.loads(body)
                except ValueError:
                    reply = None
                committed = answer.status == 200 and isinstance(reply, dict) and reply.get("answer") == "committed" and reply.get("request_id") == request["request_id"]
                record(issue, "dropped" if mode == "drop" and lead and committed else "answered", request, status=answer.status, reply=reply)
            if mode == "drop" and lead and committed:
                self.connection.shutdown(socket.SHUT_RDWR)
                self.close_connection = True
                return
            self.send_response(answer.status)
            for key, value in answer.getheaders():
                if key.lower() not in hop_headers:
                    self.send_header(key, value)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            if self.command != "HEAD":
                self.wfile.write(body)
        except (OSError, http.client.HTTPException) as exc:
            if issue:
                record(issue, "upstream-error", request, error=str(exc))
            self.close_connection = True
        finally:
            upstream.close()

    do_GET = do_HEAD = do_POST = do_PATCH = do_PUT = do_DELETE = dispatch


with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Proxy) as server:
    print(f"grant proxy listening on 127.0.0.1:{server.server_port}", flush=True)
    server.serve_forever()
