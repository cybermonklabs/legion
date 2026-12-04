"""Admit, make and measure the GET requests of a split replay export.

`serve DIR REQUESTS BASE HEADERS` is one process for the whole export. Every process of the export
sends it its GETs over a TCP connection of its own on 127.0.0.1 (lib/dispatch-export.sh, get), and
it admits each, makes it on a kept-alive connection to BASE and logs it to REQUESTS, so a request
starts no process. Admission and completion share one condition, and a request keeps its place in
flight until its result has updated the state, so the next caller sees a drop before it can start.

The protocol is one line for each request and one for each answer. `get<TAB><path><TAB><body file>`
is answered with the 3-digit HTTP status, `000` for a transport failure, once the body is in the
file; `finish` is answered `ok<TAB><message>`, and the process then exits. Any request the guard
refuses is answered `error<TAB><message>`. Once DIR/port holds the port, the guard listens.
"""

import array
import datetime
import http.client
import math
import os
from pathlib import Path
import socket
import socketserver
import statistics
import sys
import threading
import time
import urllib.parse

BASELINE_REQUESTS = 500
WINDOW_REQUESTS = 200
DROP_WINDOW = 3600
HTTP_RETRIES = 3
TRANSPORT_RETRIES = 12
RETRY_SECONDS = 10
# curl's --max-time before the guard made the requests itself, here for each read and write.
TIMEOUT_SECONDS = 120


def timestamp():
    return datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="milliseconds")


class GuardError(Exception):
    pass


class Guard:
    def __init__(self, log, requests, cooldown, *, clock=time.monotonic, sleep=time.sleep):
        if not math.isfinite(cooldown) or cooldown <= 0:
            raise GuardError("DISPATCH_REPLAY_DROP_SECONDS must be a positive number of seconds")
        self.log = log
        self.requests = requests
        self.cooldown = cooldown
        self.clock = clock
        self.sleep = sleep
        self.condition = threading.Condition()
        self.in_flight = 0
        # Before the baseline every time of the run, after it the last WINDOW_REQUESTS.
        self.times = []
        self.elapsed = array.array("d")
        self.baseline = None
        self.first = None
        self.last = None
        self.resume = 0
        self.drops = []
        self.stay = False
        self.error = None

    def say(self, message):
        print(f"{timestamp()} replay load guard: {message}", file=self.log, flush=True)

    def admit(self):
        with self.condition:
            while True:
                if self.error:
                    raise GuardError(self.error)
                if self.resume and self.clock() >= self.resume:
                    self.resume = 0
                    self.say("return to 4 requests in flight")
                # At one, every earlier request must end first. A request still open when the
                # cooldown ends is one of the four, so it does not hold up the return.
                if self.in_flight < (1 if self.resume or self.stay else 4):
                    self.in_flight += 1
                    return
                # A cooldown ends by the clock, which notifies no one.
                self.condition.wait(0.05 if self.resume else None)

    def release(self):
        with self.condition:
            self.in_flight -= 1
            self.condition.notify_all()

    def baseline_line(self, partial=False):
        times = self.times
        self.say(f"baseline: median={statistics.median(times):.6f}s requests={len(times)} "
                 f"limit=4 in flight first={self.first} last={self.last}" +
                 (f" (fewer than {BASELINE_REQUESTS})" if partial else ""))

    def observe(self, path, status, elapsed, started, error):
        ended = timestamp()
        with self.condition:
            try:
                self.requests.write(f"{ended}\t{status}\t{elapsed:.6f}\t{path}\n")
                self.elapsed.append(elapsed)
                self.first = self.first or started
                self.last = ended
                self.times.append(elapsed)
                if self.baseline is None and len(self.times) == BASELINE_REQUESTS:
                    self.baseline = statistics.median(self.times)
                    self.baseline_line()
                if self.baseline is not None:
                    del self.times[:-WINDOW_REQUESTS]

                if not self.stay and not self.resume:
                    cause = None
                    if retryable_http(status):
                        cause = f"HTTP {status} GET {path}"
                    elif self.baseline is not None:
                        recent = statistics.median(self.times)
                        if recent > 2 * self.baseline:
                            cause = (f"last {WINDOW_REQUESTS} requests median={recent:.6f}s "
                                     f"baseline={self.baseline:.6f}s")
                    if cause is not None:
                        now = self.clock()
                        self.drops = [drop for drop in self.drops if now - drop < DROP_WINDOW]
                        self.drops.append(now)
                        self.resume = now + self.cooldown
                        self.say(f"drop to 1 request in flight for {self.cooldown:g}s: {cause}")
                        if len(self.drops) >= 3:
                            self.stay = True
                            self.resume = 0
                            self.say("stay at 1 request in flight: 3 drops in a rolling hour")
                if error and not self.error:
                    # Some GET callers expect a refusal. Even if one handles this error as a
                    # refusal, the other workers and the final export must still stop.
                    self.error = error
                    self.say(error)
            finally:
                self.in_flight -= 1
                self.condition.notify_all()

    def run(self, path, attempt):
        """Makes the request through attempt, which returns its status, its seconds and a
        transport failure (None for none), and retries it; prints nothing."""
        http_retries = transport_retries = 0
        while True:
            self.admit()
            started = timestamp()
            try:
                status, elapsed, failure = attempt()
            except BaseException:
                self.release()
                raise
            error = None
            if retryable_http(status):
                if http_retries == HTTP_RETRIES:
                    error = f"GET {path} answered {status} after {HTTP_RETRIES} retries"
                http_retries += 1
            elif failure:
                if transport_retries == TRANSPORT_RETRIES:
                    error = f"GET {path} failed with {failure} after {TRANSPORT_RETRIES} retries"
                transport_retries += 1
            self.observe(path, status, elapsed, started, error)
            if error:
                raise GuardError(error)
            if not retryable_http(status) and not failure:
                return status
            # Retry through admission too; a transient error cannot retry at full concurrency.
            self.sleep(RETRY_SECONDS)

    def finish(self):
        with self.condition:
            if self.elapsed and self.baseline is None:
                self.baseline_line(partial=True)
            median = f"{statistics.median(self.elapsed):.6f}s" if self.elapsed else "n/a"
            summary = f"finished: requests={len(self.elapsed)} median={median}"
            self.say(summary)
            if self.error:
                raise GuardError(self.error)
            return summary


def retryable_http(status):
    return status == "429" or status.startswith("5")


class Connection:
    """The kept-alive connection to the export's server of one client of the guard."""

    def __init__(self, base, headers):
        kind = http.client.HTTPSConnection if base.scheme == "https" else http.client.HTTPConnection
        # http.client opens the connection again for the next request after a response that
        # closes it, as the server does to a connection a minute old.
        self.http = kind(base.hostname, base.port, timeout=TIMEOUT_SECONDS)
        self.prefix = base.path
        self.headers = headers

    def get(self, path, body_file):
        # As curl's time_total: from sending the request, connecting first where there is no
        # open connection, to reading the whole body.
        started = time.monotonic()
        try:
            self.http.request("GET", self.prefix + path, headers=self.headers)
            response = self.http.getresponse()
            body = response.read()
        except (OSError, http.client.HTTPException) as error:
            # The body file keeps the last answer, as curl's could.
            self.http.close()
            return "000", time.monotonic() - started, f"{type(error).__name__}: {error}"
        elapsed = time.monotonic() - started
        try:
            Path(body_file).write_bytes(body)
        except OSError as error:
            raise GuardError(f"cannot write the body of GET {path}: {error}") from error
        return str(response.status), elapsed, None

    def close(self):
        self.http.close()


class Server(socketserver.ThreadingTCPServer):
    # Finish ends the process at once, with the threads of requests that stopped workers left open.
    daemon_threads = True
    block_on_close = False
    request_queue_size = 64

    def __init__(self, guard, base, headers):
        super().__init__(("127.0.0.1", 0), Client)
        self.guard = guard
        self.base = base
        self.headers = headers
        self.finished = threading.Event()
        self.status = 1


class Client(socketserver.StreamRequestHandler):
    """One process of the export, which sends one line for each request and reads one answer."""

    def setup(self):
        self.request.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        super().setup()

    def handle(self):
        connection = Connection(self.server.base, self.server.headers)
        try:
            for line in self.rfile:
                fields = line.decode("utf-8", "surrogateescape").rstrip("\n").split("\t")
                if fields == ["finish"]:
                    self.finish_export()
                    return
                self.answer(self.get(connection, fields))
        except ConnectionError:
            pass  # The process went away, as a stopped worker does.
        finally:
            connection.close()

    def answer(self, line):
        self.wfile.write(line.replace("\n", " ").encode("utf-8", "surrogateescape") + b"\n")

    def get(self, connection, fields):
        if len(fields) != 3 or fields[0] != "get":
            return "error\tno request: send get<TAB><path><TAB><body file> or finish"
        _, path, body = fields
        if not (path.startswith("/") and path.isascii() and path.isprintable() and " " not in path):
            return (f"error\tGET {path!r}: a path starts with / and holds no space and no byte "
                    "outside printable ASCII")
        try:
            return self.server.guard.run(path, lambda: connection.get(path, body))
        except GuardError as error:
            return f"error\t{error}"

    def finish_export(self):
        try:
            summary = self.server.guard.finish()
        except GuardError as error:
            self.answer(f"error\t{error}")
        else:
            self.server.status = 0
            self.answer(f"ok\t{summary}")
        self.server.finished.set()


def read_headers(path):
    """The headers of every request, a line "Name: value" each. The token is among them, so no
    message quotes a line."""
    headers = {}
    for number, line in enumerate(Path(path).read_text(encoding="utf-8").splitlines(), 1):
        if not line.strip():
            continue
        name, colon, value = line.partition(":")
        if not colon or not name.strip():
            raise GuardError(f"line {number} of the header file {path} is no header")
        headers[name.strip()] = value.strip()
    return headers


def serve(directory, requests_path, base_url, header_file):
    try:
        cooldown = float(os.environ.get("DISPATCH_REPLAY_DROP_SECONDS", "600"))
    except ValueError as e:
        raise GuardError("DISPATCH_REPLAY_DROP_SECONDS must be a positive number of seconds") from e
    base = urllib.parse.urlsplit(base_url)
    # A port that is no number raises ValueError here, not at the first request.
    if base.scheme not in ("http", "https") or not base.hostname or base.port == 0:
        raise GuardError(f"the API root {base_url} is no http or https URL")
    headers = read_headers(header_file)
    # One line a write: a run that is stopped keeps every request it logged, whole.
    requests = open(requests_path, "a", encoding="utf-8", buffering=1)
    server = Server(Guard(sys.stderr, requests, cooldown), base, headers)
    port = Path(directory) / "port"
    written = port.with_name("port.tmp")
    written.write_text(f"{server.server_address[1]}\n", encoding="utf-8")
    written.rename(port)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    server.finished.wait()
    return server.status


def main():
    try:
        if len(sys.argv) != 6 or sys.argv[1] != "serve":
            raise GuardError("usage: dispatch_replay_guard.py serve DIR REQUESTS BASE HEADERS")
        status = serve(*sys.argv[2:])
    except (GuardError, OSError, ValueError) as e:
        print(f"replay load guard: {e}", file=sys.stderr, flush=True)
        return 1
    sys.stderr.flush()
    # A request a stopped worker left open must not outlive the export, nor log after finish.
    os._exit(status)


if __name__ == "__main__":
    sys.exit(main())
