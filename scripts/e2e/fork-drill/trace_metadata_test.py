#!/usr/bin/env python3
"""TR1 and its companion cases: trace-metadata.py run on real curl traces of a loopback server.

Run: python3 scripts/e2e/fork-drill/trace_metadata_test.py
or, from scripts/e2e/fork-drill: python3 -m unittest -v trace_metadata_test
Needs python3 (standard library only), curl and openssl on PATH, and no network beyond loopback.
A missing curl or openssl fails the suite, never skips it.

TR1 sends an authorization, a cookie, a request body and a query string canary through curl,
answered with a set-cookie and a response body canary, and proves that none of the six reaches
the program's output or any regular file under the case's temporary directory. Its negative
controls prove that curl's raw stream, held in memory, carries all six, and that the file scan
finds each of them in a file a leaking writer leaves.
"""

import errno
import http.server
import json
import os
import re
import secrets
import shutil
import socket
import ssl
import stat
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from pathlib import Path

PROGRAM = Path(__file__).resolve().with_name("trace-metadata.py")
RATE = ("x-ratelimit-limit", "x-ratelimit-remaining", "x-ratelimit-used", "x-ratelimit-reset", "x-ratelimit-resource")
TIME = re.compile(r"\d\d:\d\d:\d\d\.\d{6}")
PROXY_VARIABLES = {"http_proxy", "https_proxy", "all_proxy", "no_proxy"}
SECONDS = 60

CANARIES = {
    name: f"tr1{name.replace(' ', '').replace('-', '')}{secrets.token_hex(8)}"
    for name in ("authorization", "cookie", "set-cookie", "request body", "response body", "query string")
}
LONG_ROUTE = "/repos/an-owner-with-a-long-name/a-repository-with-a-long-name/issues/12345/comments"


class Handler(http.server.BaseHTTPRequestHandler):
    """Answers as GitHub's REST API does, with each header name in another case."""

    protocol_version = "HTTP/1.1"

    def answer(self):
        server = self.server
        length = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(length)
        route = self.path.split("?", 1)[0]
        server.requests.append({"route": route, "client": self.client_address, "body": body,
                                "authorization": self.headers.get("Authorization"),
                                "cookie": self.headers.get("Cookie")})
        if route == "/no-reply":
            self.close_connection = True
            return
        n = len(server.answers) + 1
        status = 304 if self.headers.get("If-None-Match") else 201 if self.command == "POST" else 200
        # 54 characters: the header's line wraps past curl's 64-character dump line.
        request_id = f"{n:04X}:{server.server_address[1]:04X}:1A2B3C4D:5E6F7A8B:9C0D1E2F:3A4B5C6D:675401AB"
        sent = {"method": self.command, "route": route, "status": status, "request_id": request_id,
                "x-ratelimit-limit": "5000", "x-ratelimit-remaining": str(5000 - n), "x-ratelimit-used": str(n),
                "x-ratelimit-reset": "1765000000", "x-ratelimit-resource": "core"}
        server.answers.append(sent)
        self.send_response(status)
        self.send_header("X-GitHub-Request-Id", request_id)
        self.send_header("X-RateLimit-Limit", sent["x-ratelimit-limit"])
        self.send_header("x-ratelimit-remaining", sent["x-ratelimit-remaining"])
        self.send_header("X-RATELIMIT-USED", sent["x-ratelimit-used"])
        self.send_header("X-Ratelimit-Reset", sent["x-ratelimit-reset"])
        self.send_header("x-RateLimit-Resource", sent["x-ratelimit-resource"])
        self.send_header("Set-Cookie", f"session={CANARIES['set-cookie']}; Path=/; HttpOnly")
        self.send_header("X-Long-Header", "w" * 150)
        if status == 304:
            self.end_headers()
            return
        payload = json.dumps({"token": CANARIES["response body"]}).encode()
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    do_GET = do_POST = do_PATCH = answer

    def log_message(self, *args):
        pass


def serve(context=None):
    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    if context is not None:
        server.socket = context.wrap_socket(server.socket, server_side=True)
    server.requests = []
    server.answers = []
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server


def stop(server):
    server.shutdown()
    server.server_close()


def expected(answer, at):
    return {"time": at, "method": answer["method"], "route": answer["route"], "status": answer["status"],
            "request_id": answer["request_id"], **{name: answer[name] for name in RATE}}


def unsent(at):
    return dict.fromkeys(["time", "method", "route", "status", "request_id", *RATE], None) | {"time": at}


def curl_command(trace, transfers):
    """curl with one trace for every transfer; each transfer's options stand alone after --next."""
    command = ["curl", "-q", "--silent", "--show-error", "--trace-time", "--trace-ascii", str(trace)]
    for index, transfer in enumerate(transfers):
        if index:
            command.append("--next")
        command += ["--noproxy", "*", "--max-time", "20", "--output", "/dev/null", *transfer]
    return command


def curl_environment():
    return {name: value for name, value in os.environ.items() if name.lower() not in PROXY_VARIABLES}


def holding(root, canaries):
    """Each (file, canary name) where a regular file under root holds that canary."""
    found = []
    for directory, _, names in os.walk(root):
        for name in names:
            path = os.path.join(directory, name)
            if stat.S_ISREG(os.lstat(path).st_mode):
                data = Path(path).read_bytes()
                found += [(path, canary) for canary, value in canaries.items() if value.encode() in data]
    return found


def finish(program):
    if program.poll() is None:
        program.kill()
    program.communicate()


class TraceMetadata(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        missing = [tool for tool in ("curl", "openssl") if shutil.which(tool) is None]
        if missing:
            raise RuntimeError(f"trace_metadata_test.py needs {' and '.join(missing)} on PATH")
        cls.server = serve()
        cls.base = f"http://127.0.0.1:{cls.server.server_address[1]}"

    @classmethod
    def tearDownClass(cls):
        stop(cls.server)

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="trace-metadata-"))
        self.addCleanup(shutil.rmtree, self.tmp)
        self.runs = 0

    def start(self, *arguments):
        program = subprocess.Popen([sys.executable, str(PROGRAM), *map(str, arguments)],
                                   stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        self.addCleanup(finish, program)
        return program

    def ended(self, program):
        stdout, stderr = program.communicate(timeout=SECONDS)
        return program.returncode, stdout, stderr.decode("utf-8", "replace")

    def wait_for_fifo(self, path, program):
        deadline = time.monotonic() + SECONDS
        while time.monotonic() < deadline:
            try:
                if stat.S_ISFIFO(os.lstat(path).st_mode):
                    return
            except FileNotFoundError:
                pass
            if program.poll() is not None:
                self.fail(f"trace-metadata.py exited {program.returncode} before it made its FIFO: "
                          f"{program.stderr.read().decode('utf-8', 'replace')}")
            time.sleep(0.01)
        self.fail(f"trace-metadata.py made no FIFO at {path} in {SECONDS}s")

    def sanitize(self, transfers, own_fifo=True):
        """Runs curl's trace of transfers through trace-metadata.py: curl's exit, the output, its objects."""
        self.runs += 1
        fifo = self.tmp / f"trace-{self.runs}.fifo"
        output = self.tmp / f"trace-{self.runs}.jsonl"
        if own_fifo:
            program = self.start("--fifo", fifo, "--output", output)
            self.wait_for_fifo(fifo, program)
        else:
            os.mkfifo(fifo, 0o600)
            program = self.start("--input", fifo, "--output", output)
        info = os.lstat(fifo)
        self.assertEqual((stat.S_IMODE(info.st_mode), info.st_uid), (0o600, os.geteuid()))
        curl = subprocess.run(curl_command(fifo, transfers), check=False, capture_output=True, timeout=SECONDS,
                              env=curl_environment())
        code, stdout, stderr = self.ended(program)
        self.assertEqual((code, stdout, stderr), (0, b"", ""))
        if own_fifo:
            self.assertFalse(os.path.lexists(fifo), "trace-metadata.py left the FIFO it made")
        self.assertEqual(stat.S_IMODE(os.stat(output).st_mode), 0o600)
        data = output.read_bytes()
        objects = [json.loads(line) for line in data.splitlines()]
        times = [entry["time"] for entry in objects]
        self.assertTrue(all(TIME.fullmatch(at) for at in times), times)
        self.assertEqual(times, sorted(times))
        return curl.returncode, data, objects

    def raw_trace(self, transfers):
        """curl's raw --trace-ascii stream of the same transfers, held in memory alone."""
        curl = subprocess.run(curl_command("-", transfers), check=False, capture_output=True, timeout=SECONDS,
                              env=curl_environment())
        self.assertEqual(curl.returncode, 0, curl.stderr)
        return curl.stdout

    def test_tr1_no_canary_reaches_persisted_output(self):
        transfer = ["-X", "POST", "-H", f"Authorization: Bearer {CANARIES['authorization']}",
                    "-H", f"Cookie: tr1={CANARIES['cookie']}", "-H", "Content-Type: application/json",
                    "--data-binary", CANARIES["request body"],
                    f"{self.base}/repos/o/r/pulls?tr1={CANARIES['query string']}"]
        code, data, objects = self.sanitize([transfer])
        self.assertEqual(code, 0)
        answer = self.server.answers[-1]
        self.assertEqual(objects, [expected(answer, objects[0]["time"])])
        self.assertEqual(objects[0]["route"], "/repos/o/r/pulls")
        self.assertTrue(data.endswith(b"\n") and data.count(b"\n") == 1)
        request = self.server.requests[-1]
        self.assertEqual((request["authorization"], request["cookie"], request["body"]),
                         (f"Bearer {CANARIES['authorization']}", f"tr1={CANARIES['cookie']}",
                          CANARIES["request body"].encode()))
        for name, value in CANARIES.items():
            self.assertNotIn(value.encode(), data, name)
        self.assertEqual(holding(self.tmp, CANARIES), [])

        # Negative control: curl's raw stream carries all six canaries, so their absence above is
        # the program's doing, not curl's.
        raw = self.raw_trace([transfer])
        for name, value in CANARIES.items():
            self.assertIn(value.encode(), raw, f"curl's raw trace lacks the {name} canary")
        # Negative control: the scan is not blind. A leaking writer's file holds all six, and the
        # scan names each of them.
        control = Path(tempfile.mkdtemp(prefix="trace-metadata-control-"))
        try:
            (control / "leaked-trace.txt").write_bytes(raw)
            self.assertEqual(sorted(name for _, name in holding(control, CANARIES)), sorted(CANARIES))
        finally:
            shutil.rmtree(control)

    def test_not_modified(self):
        code, _, objects = self.sanitize([["-H", 'If-None-Match: "tr1-etag"', f"{self.base}/repos/o/r/contents/README.md"]])
        self.assertEqual(code, 0)
        answer = self.server.answers[-1]
        self.assertEqual(answer["status"], 304)
        self.assertEqual(objects, [expected(answer, objects[0]["time"])])

    def test_connection_refused(self):
        with socket.socket() as bound:
            bound.bind(("127.0.0.1", 0))  # bound and never listening: a connection to it is refused
            refused = f"http://127.0.0.1:{bound.getsockname()[1]}/repos/o/r/issues/1"
            code, _, objects = self.sanitize([[f"{self.base}/repos/o/r"], ["-X", "PATCH", "--data-binary", "{}", refused]])
        self.assertEqual(code, 7)
        answer = self.server.answers[-1]
        self.assertEqual(objects, [expected(answer, objects[0]["time"]), unsent(objects[1]["time"])])

    def test_request_with_no_reply(self):
        code, _, objects = self.sanitize([["-X", "POST", "--data-binary", "{}", f"{self.base}/no-reply?x=1"]])
        self.assertEqual(code, 52)
        self.assertEqual(objects, [unsent(objects[0]["time"]) | {"method": "POST", "route": "/no-reply"}])

    def test_two_exchanges_on_one_connection(self):
        transfers = [["-X", "POST", "-H", "Expect: 100-continue", "--data-binary", "{}", f"{self.base}/repos/o/r/issues/7/labels"],
                     ["-X", "PATCH", "--data-binary", "{}", f"{self.base}{LONG_ROUTE}?per_page=100&page=2&sort=created"]]
        code, _, objects = self.sanitize(transfers, own_fifo=False)
        self.assertEqual(code, 0)
        first, second = self.server.requests[-2:]
        self.assertEqual(first["client"], second["client"], "curl opened a second connection")
        self.assertEqual(second["route"], LONG_ROUTE)
        answers = self.server.answers[-2:]
        self.assertEqual(len(objects), 2)
        self.assertEqual(len(answers), 2)
        self.assertEqual(objects, [expected(answer, entry["time"]) for answer, entry in zip(answers, objects)])
        raw = self.raw_trace(transfers)
        self.assertIn(b"HTTP/1.1 100 Continue", raw)
        self.assertIn(b"Re-using existing", raw)

    def test_proxy_requests(self):
        # The loopback server is the proxy: a plain request reaches it in absolute form, whose route
        # keeps the path alone, and a tunnel's CONNECT, which it answers 501, keeps its host:port.
        proxy = ["--noproxy", "", "--proxy", self.base]
        transfers = [[*proxy, f"http://github.invalid/repos/o/r?tr1={CANARIES['query string']}"],
                     [*proxy, "--proxytunnel", "http://github.invalid/repos/o/r"]]
        code, data, objects = self.sanitize(transfers)
        self.assertEqual(code, 56)
        answer = self.server.answers[-1]
        self.assertEqual(answer["route"], "http://github.invalid/repos/o/r")
        tunnel = dict.fromkeys(objects[1]) | {"time": objects[1]["time"], "method": "CONNECT",
                                              "route": "github.invalid:80", "status": 501}
        self.assertEqual(objects, [expected(answer, objects[0]["time"]) | {"route": "/repos/o/r"}, tunnel])
        self.assertNotIn(CANARIES["query string"].encode(), data)

    def test_https(self):
        key, certificate = self.tmp / "key.pem", self.tmp / "certificate.pem"
        subprocess.run(["openssl", "req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1",
                        "-nodes", "-days", "1", "-subj", "/CN=localhost", "-addext", "subjectAltName=IP:127.0.0.1",
                        "-keyout", key, "-out", certificate], check=True, capture_output=True, timeout=SECONDS)
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(certificate, key)
        server = serve(context)
        self.addCleanup(stop, server)
        transfer = ["--cacert", str(certificate), "-X", "POST", "-H", f"Authorization: Bearer {CANARIES['authorization']}",
                    "--data-binary", CANARIES["request body"],
                    f"https://127.0.0.1:{server.server_address[1]}/repos/o/r/pulls?tr1={CANARIES['query string']}"]
        code, _, objects = self.sanitize([transfer])
        self.assertEqual(code, 0)
        self.assertEqual(objects, [expected(server.answers[-1], objects[0]["time"])])
        self.assertEqual(holding(self.tmp, CANARIES), [])
        raw = self.raw_trace([transfer])
        self.assertIn(b"=> Send SSL data", raw)
        self.assertIn(b"<= Recv SSL data", raw)

    def test_refuses_input_that_is_no_private_fifo(self):
        output = self.tmp / "output.jsonl"
        regular = self.tmp / "trace.txt"
        regular.write_bytes(b"12:00:00.000000 == Info: a regular file\n")
        wide = self.tmp / "wide.fifo"
        os.mkfifo(wide, 0o600)
        os.chmod(wide, 0o644)
        private = self.tmp / "private.fifo"
        os.mkfifo(private, 0o600)
        link = self.tmp / "link.fifo"
        link.symlink_to(private)
        for path, reason in ((regular, "is not a FIFO"), (wide, "has mode 0644, not 0600"),
                             (link, "is not a FIFO"), (self.tmp / "absent.fifo", "No such file")):
            code, stdout, stderr = self.ended(self.start("--input", path, "--output", output))
            self.assertEqual((code, stdout), (2, b""), stderr)
            self.assertIn(reason, stderr)
            self.assertFalse(output.exists(), f"an output was made for {path.name}")

        code, _, stderr = self.ended(self.start("--fifo", regular, "--output", output))
        self.assertEqual(code, 2, stderr)
        self.assertIn("File exists", stderr)
        self.assertTrue(stat.S_ISREG(os.lstat(regular).st_mode))
        self.assertFalse(output.exists())

        output.write_bytes(b"kept\n")
        code, _, stderr = self.ended(self.start("--fifo", self.tmp / "new.fifo", "--output", output))
        self.assertEqual(code, 2, stderr)
        self.assertEqual(output.read_bytes(), b"kept\n")
        self.assertFalse(os.path.lexists(self.tmp / "new.fifo"))

    def test_output_write_failure_drains_the_fifo(self):
        # Import without writing a bytecode file beside the program.
        namespace = {"__name__": "trace_metadata"}
        exec(compile(PROGRAM.read_bytes(), str(PROGRAM), "exec"), namespace)

        def failing_writer(_):
            def write(_):
                raise OSError(errno.ENOSPC, "forced output failure")
            return write

        namespace["writer"] = failing_writer
        fifo, output = self.tmp / "write-failure.fifo", self.tmp / "write-failure.jsonl"
        os.mkfifo(fifo, 0o600)
        # The first exchange is written before the second request finishes parsing. More than a
        # pipe buffer remains, so closing instead of draining gives the producer BrokenPipeError.
        trace = self.raw_trace([[f"{self.base}/first"], [f"{self.base}/second"]]) + b"\n" * (1 << 20)
        errors = []

        def produce():
            try:
                with open(fifo, "wb") as stream:
                    stream.write(trace)
            except OSError as error:
                errors.append(error)

        producer = threading.Thread(target=produce, daemon=True)
        producer.start()
        args = namespace["parse_args"](["--input", str(fifo), "--output", str(output)])
        with self.assertRaisesRegex(OSError, "forced output failure"):
            namespace["run"](args)
        producer.join(timeout=SECONDS)
        self.assertFalse(producer.is_alive(), "the FIFO producer did not finish")
        self.assertEqual(errors, [], "the output failure also failed the FIFO producer")

    def test_malformed_stream_names_no_byte(self):
        canary = CANARIES["authorization"]
        streams = {
            "line 1:": f"not a trace: {canary}\n",
            "line 3:": (f"12:00:00.000001 => Send header, 60 bytes (0x3c)\n0000: POST /x HTTP/1.1\n"
                        f"0040: Authorization: Bearer {canary}\n"),
            "line 2:": f"12:00:00.000001 <= Recv header, 17 bytes (0x11)\n0000: HTTP/1.1 200 {canary}\n",
        }
        for index, (where, stream) in enumerate(streams.items()):
            fifo = self.tmp / f"bad-{index}.fifo"
            output = self.tmp / f"bad-{index}.jsonl"
            os.mkfifo(fifo, 0o600)
            program = self.start("--input", fifo, "--output", output)
            with open(fifo, "wb") as writer:
                writer.write(stream.encode())
            code, stdout, stderr = self.ended(program)
            self.assertEqual((code, stdout), (1, b""), stderr)
            self.assertIn(where, stderr)
            self.assertNotIn(canary, stderr)
            self.assertEqual(output.read_bytes(), b"")


if __name__ == "__main__":
    unittest.main(verbosity=2)
