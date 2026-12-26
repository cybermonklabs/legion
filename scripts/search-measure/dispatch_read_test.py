"""The client's two routes: through a stand-in `dispatch proxy` socket with no bearer, and with a
bearer to a stand-in Dispatch on loopback, each stand-in recording what it was sent."""

import json
import os
import re
import socketserver
import tempfile
import threading
import unittest
from pathlib import Path
import unittest.mock
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from unittest.mock import call, patch

from dispatch_read import (SEARCH_USER_AGENT, _CLI_STATUSES, DispatchRefused, _cli_code,
                           DispatchUnanswered, ReadOnlyDispatch)


DISPATCH_URL = "https://dispatch.example.invalid"
ISSUE_PATH = "/api/v1/issues/ACME-1"
ISSUE = {"key": "ACME-1", "status": "todo"}
ISSUE_BODY = json.dumps(ISSUE).encode()


class StandIn(BaseHTTPRequestHandler):
    """Records each request's target and headers, and answers with the next of the server's
    answers, else 404."""

    def do_GET(self):
        self.server.requests.append((self.path, self.headers))
        status, body = self.server.answers.pop(0) if self.server.answers else (404, b'{"error": "not found"}')
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        if 300 <= status < 400:
            self.send_header("Location", "/api/v1/issues/ACME-2")
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_args):
        pass


class ReadOnlyDispatchTest(unittest.TestCase):
    def setUp(self):
        self.directory = self.enterContext(tempfile.TemporaryDirectory())
        self.socket = os.path.join(self.directory, "socket")
        self.proxy = self.serve(socketserver.ThreadingUnixStreamServer(self.socket, StandIn))
        self.sleep = self.enterContext(patch("dispatch_read.time")).sleep

    def serve(self, server):
        self.addCleanup(server.server_close)
        server.requests, server.answers = [], []
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        return server

    def loopback(self, *answers):
        server = self.serve(ThreadingHTTPServer(("127.0.0.1", 0), StandIn))
        server.answers = list(answers)
        return server, f"http://127.0.0.1:{server.server_port}"

    def environment(self, **names):

        return patch.dict(os.environ, {"DISPATCH_URL": DISPATCH_URL, "DISPATCH_PROXY_SOCKET": self.socket,
                                       **names}, clear=True)

    def test_broker_session_without_proxy_names_the_wrapper(self):
        with patch.dict(os.environ, {"DISPATCH_URL": DISPATCH_URL, "DISPATCH_TOKEN_BROKER": "1"}, clear=True):
            with self.assertRaisesRegex(RuntimeError, r"dispatch proxy .*-- .*"):
                ReadOnlyDispatch()

    def test_a_read_goes_through_the_proxy_socket_with_no_bearer(self):
        self.proxy.answers = [(200, ISSUE_BODY), (200, b"raw \xff bytes")]
        with self.environment():
            client = ReadOnlyDispatch()
            self.assertEqual(client.get(ISSUE_PATH), ISSUE)
            self.assertEqual(client.get_bytes(ISSUE_PATH), b"raw \xff bytes")
        self.assertEqual([path for path, _ in self.proxy.requests], [ISSUE_PATH, ISSUE_PATH])
        for _, headers in self.proxy.requests:
            self.assertIsNone(headers.get("Authorization"))

    def test_the_user_agent_goes_through_the_proxy_socket(self):
        self.proxy.answers = [(200, ISSUE_BODY)]
        with self.environment():
            ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT).get(ISSUE_PATH)
        (_, headers), = self.proxy.requests
        self.assertEqual(headers.get("User-Agent"), SEARCH_USER_AGENT)

    def test_an_answer_below_500_that_is_not_2xx_is_refused_at_once(self):
        for status in (404, 302):
            with self.subTest(status=status):
                self.proxy.requests.clear()
                self.proxy.answers = [(status, b'{"error": "no"}'), (200, ISSUE_BODY)]
                with self.environment(), self.assertRaises(DispatchRefused) as refusal:
                    ReadOnlyDispatch().get(ISSUE_PATH)
                self.assertEqual(refusal.exception.status, status)
                self.assertEqual(refusal.exception.body, '{"error": "no"}')
                self.assertEqual([path for path, _ in self.proxy.requests], [ISSUE_PATH])
        self.sleep.assert_not_called()

    def test_a_5xx_is_tried_again(self):
        self.proxy.answers = [(503, b"busy"), (200, ISSUE_BODY)]
        with self.environment():
            self.assertEqual(ReadOnlyDispatch().get(ISSUE_PATH), ISSUE)
        self.assertEqual([path for path, _ in self.proxy.requests], [ISSUE_PATH, ISSUE_PATH])
        self.assertEqual(self.sleep.call_args_list, [call(1.0)])

    def test_five_5xx_answers_leave_the_read_unanswered(self):
        self.proxy.answers = [(503, b"busy")] * 5
        with self.environment(), self.assertRaises(DispatchUnanswered) as unanswered:
            ReadOnlyDispatch().get(ISSUE_PATH)
        self.assertEqual(unanswered.exception.status, 503)
        self.assertEqual(len(self.proxy.requests), 5)
        self.assertEqual(self.sleep.call_args_list, [call(1.0), call(2.0), call(3.0), call(4.0)])

    def test_a_socket_nothing_listens_on_is_tried_again(self):
        absent = os.path.join(self.directory, "absent")
        with self.environment(DISPATCH_PROXY_SOCKET=absent), self.assertRaises(DispatchUnanswered) as unanswered:
            ReadOnlyDispatch().get(ISSUE_PATH, tries=2)
        self.assertIsNone(unanswered.exception.status)
        self.assertEqual(self.sleep.call_args_list, [call(1.0)])

    def test_dispatch_url_with_a_named_token_keeps_the_bearer(self):
        server, url = self.loopback((200, ISSUE_BODY))
        with self.environment(DISPATCH_URL=url):
            self.assertEqual(ReadOnlyDispatch(token="t").get(ISSUE_PATH), ISSUE)
        (path, headers), = server.requests
        self.assertEqual(path, ISSUE_PATH)
        self.assertEqual(headers.get("Authorization"), "Bearer t")
        self.assertEqual(self.proxy.requests, [])

    def test_a_server_other_than_dispatch_url_keeps_the_bearer(self):
        server, url = self.loopback((200, ISSUE_BODY))
        with self.environment(DISPATCH_TOKEN="t"):
            self.assertEqual(ReadOnlyDispatch(base=url).get(ISSUE_PATH), ISSUE)
        (path, headers), = server.requests
        self.assertEqual(path, ISSUE_PATH)
        self.assertEqual(headers.get("Authorization"), "Bearer t")
        self.assertEqual(self.proxy.requests, [])

    def test_dispatch_url_named_with_a_trailing_slash_goes_through_the_proxy_socket(self):
        self.proxy.answers = [(200, ISSUE_BODY)]
        with self.environment():
            self.assertEqual(ReadOnlyDispatch(base=DISPATCH_URL + "/").get(ISSUE_PATH), ISSUE)
        self.assertEqual([path for path, _ in self.proxy.requests], [ISSUE_PATH])

    def test_the_base_through_the_proxy_is_dispatch_url_without_its_trailing_slash(self):
        self.proxy.answers = [(200, ISSUE_BODY)]
        with self.environment(DISPATCH_URL=DISPATCH_URL + "/"):
            client = ReadOnlyDispatch()
            self.assertEqual(client.get(ISSUE_PATH), ISSUE)
        self.assertEqual(client.base, DISPATCH_URL)
        self.assertEqual([path for path, _ in self.proxy.requests], [ISSUE_PATH])




class TheLocalCommandRoute(unittest.TestCase):
    """`dispatch api` carries a GET where the session holds neither a bearer nor a broker token."""

    def environment(self, **extra):
        values = {"DISPATCH_URL": DISPATCH_URL, "DISPATCH_SEARCH_CLI": "1"}
        values.update(extra)
        return patch.dict(os.environ, values, clear=True)

    def test_a_read_runs_the_command_with_the_same_path_and_takes_its_json(self):
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(returncode=0, stdout=ISSUE_BODY, stderr=b"")
                self.assertEqual(client.get(ISSUE_PATH), ISSUE)
            self.assertEqual(run.call_args.args[0], ["dispatch", "api", "--path", ISSUE_PATH])

    def test_a_refusal_carries_the_status_the_command_names(self):
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(
                    returncode=1, stdout=b"", stderr=b"NOT_FOUND: no route for GET, 404")
                with self.assertRaises(DispatchRefused) as refused:
                    client.get(ISSUE_PATH, tries=1)
            self.assertEqual(refused.exception.status, 404)

    def test_a_failure_with_no_code_word_is_refused_once_with_its_words(self):
        """The command names a code for what it refuses, so text without one is not retried:
        a number in it is not a status, which is what the earlier parser read it as."""
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(returncode=1, stdout=b"",
                                                      stderr=b"503 Service Unavailable")
                with self.assertRaises(DispatchRefused) as refused:
                    client.get(ISSUE_PATH, tries=2)
            self.assertEqual(run.call_count, 1)
            self.assertIsNone(refused.exception.status)
            self.assertIn("503 Service Unavailable", refused.exception.body)

    def test_a_named_token_keeps_the_bearer_route(self):
        with self.environment():
            self.assertFalse(ReadOnlyDispatch(token="t").cli)

    def test_an_environment_token_keeps_the_bearer_route(self):
        with self.environment(DISPATCH_TOKEN="t"):
            self.assertFalse(ReadOnlyDispatch().cli)

    def test_a_proxy_socket_keeps_the_proxy_route(self):
        with self.environment(DISPATCH_PROXY_SOCKET="/tmp/socket.invalid"):
            client = ReadOnlyDispatch()
            self.assertFalse(client.cli)
            self.assertEqual(client.proxy_socket, "/tmp/socket.invalid")

    def test_another_server_does_not_take_the_route_and_asks_for_a_bearer(self):
        """No credential is named, so only the server-match guard can keep the CLI route out:
        the bearer branch is reached and refuses for want of a token."""
        with self.environment():
            with self.assertRaises(RuntimeError) as refused:
                ReadOnlyDispatch(base="https://other.example.invalid")
            self.assertIn("DISPATCH_TOKEN is required", str(refused.exception))

    def test_without_the_setting_the_route_is_not_taken_and_a_bearer_is_asked_for(self):
        with patch.dict(os.environ, {"DISPATCH_URL": DISPATCH_URL}, clear=True):
            with self.assertRaises(RuntimeError) as refused:
                ReadOnlyDispatch()
            self.assertIn("DISPATCH_TOKEN is required", str(refused.exception))

    def test_a_warning_before_the_answer_does_not_break_the_read(self):
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(
                    returncode=0, stdout=b"dispatch: warning: a stale pin\n" + ISSUE_BODY, stderr=b"")
                self.assertEqual(client.get(ISSUE_PATH), ISSUE)
            self.assertEqual(run.call_count, 1)

    def test_a_warning_before_a_refusal_keeps_its_status(self):
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(
                    returncode=1, stdout=b"dispatch: warning: a stale pin\nNOT_FOUND: not found\n",
                    stderr=b"")
                with self.assertRaises(DispatchRefused) as refused:
                    client.get(ISSUE_PATH, tries=1)
            self.assertEqual(refused.exception.status, 404)

    def test_a_coverage_failure_is_tried_again_and_then_answers(self):
        """The launcher reads /api/v1/search/coverage, whose three waiting codes are 503s: a
        read that meets one and then succeeds must come back with the answer, not a refusal."""
        for code in (b"SEARCH_COVERAGE_TIMEOUT", b"SEARCH_COVERAGE_NOT_FILLED",
                     b"SEARCH_COVERAGE_FOLD_BEHIND"):
            with self.subTest(code=code), self.environment():
                client = ReadOnlyDispatch()
                with patch("dispatch_read.subprocess.run") as run, patch("dispatch_read.time.sleep"):
                    run.side_effect = [
                        unittest.mock.Mock(returncode=1, stdout=code + b": still filling", stderr=b""),
                        unittest.mock.Mock(returncode=0, stdout=ISSUE_BODY, stderr=b""),
                    ]
                    self.assertEqual(client.get(ISSUE_PATH, tries=3), ISSUE)
                self.assertEqual(run.call_count, 2)

    def test_the_map_agrees_with_every_status_the_server_declares(self):
        """The server's own file decides, and the status must match, not only the name: a code
        mapped to the wrong status retries a refusal or refuses a failure. A code the server
        answers with more than one status must be absent, since its word cannot say which came.
        """
        here = Path(__file__).resolve()
        codes = next((root / "packages/envoy/internal/dispatch/api/apicode/codes.go"
                      for root in here.parents
                      if (root / "packages/envoy/internal/dispatch/api/apicode/codes.go").exists()),
                     None)
        self.assertIsNotNone(codes, "the server's code list is not beside this test; it is data of "
                                    "this target, so a missing file is a fault, not a skip")
        statuses = {"ServiceUnavailable": 503, "GatewayTimeout": 504, "InternalServerError": 500,
                    "BadGateway": 502, "NotImplemented": 501, "Conflict": 409, "BadRequest": 400,
                    "RequestEntityTooLarge": 413}
        pairs = re.findall(r'(?:both|renamed|v1Only|v2Only)\(\s*"([A-Z_0-9]+)"[^)]*?'
                           r'http\.Status(\w+)', codes.read_text(), re.S)
        self.assertGreater(len(pairs), 40, "the reader found almost no declarations, so it is "
                                           "reading the wrong file or shape and its silence would "
                                           "mean nothing")
        declared = {}
        for name, where in pairs:
            declared.setdefault(name, set()).add(where)
        wrong, absent, claimed = [], [], []
        for name, found in declared.items():
            one = next(iter(found)) if len(found) == 1 else None
            if len(found) > 1:
                if name in _CLI_STATUSES:
                    claimed.append(name)
                continue
            if one not in statuses or statuses[one] < 500:
                continue
            if name not in _CLI_STATUSES:
                absent.append(name)
            elif _CLI_STATUSES[name] != statuses[one]:
                wrong.append(f"{name} is {_CLI_STATUSES[name]} here and {statuses[one]} there")
            if _cli_code(f"{name}: a refusal") != name:
                self.fail(f"the code parser cannot read {name}")
        self.assertEqual(sorted(absent), [], f"5xx codes this client does not map: {sorted(absent)}")
        self.assertEqual(sorted(wrong), [], f"codes mapped to the wrong status: {sorted(wrong)}")
        self.assertEqual(sorted(claimed), [],
                         "codes the server answers with more than one status must claim none here, "
                         f"or a refusal is retried under a status it may not have: {sorted(claimed)}")

    def test_a_code_with_more_than_one_status_refuses_once_with_its_words(self):
        """DOC_SCHEMA is 409 on an artifact's text and 500 elsewhere, so it is refused once and
        kept whole, never retried as a server failure."""
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(
                    returncode=1, stdout=b"DOC_SCHEMA: the document does not fit its schema",
                    stderr=b"")
                with self.assertRaises(DispatchRefused) as refused:
                    client.get("/api/v1/artifacts/a/text", tries=3)
            self.assertEqual(run.call_count, 1)
            self.assertIsNone(refused.exception.status)
            self.assertIn("does not fit its schema", refused.exception.body)


    def test_anything_after_the_answer_refuses_the_read(self):
        """Two values, or a note after the answer, is not the one answer this read asked for,
        so it is refused rather than read as that answer. The command keeps its notes on
        standard error, so a clean answer has nothing after it."""
        for tail in (b"\ndispatch: could not write the session ledger\n", b'\n{"key": "ACME-2"}',
                     b"\n<<truncated>>"):
            with self.subTest(tail=tail), self.environment():
                client = ReadOnlyDispatch()
                with patch("dispatch_read.subprocess.run") as run, patch("dispatch_read.time.sleep"):
                    run.return_value = unittest.mock.Mock(returncode=0, stdout=ISSUE_BODY + tail,
                                                          stderr=b"")
                    with self.assertRaises(DispatchUnanswered):
                        client.get(ISSUE_PATH, tries=2)

    def test_the_one_answer_is_read_when_nothing_follows_it(self):
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(returncode=0, stdout=ISSUE_BODY + b"\n",
                                                      stderr=b"dispatch: a note of its own\n")
                self.assertEqual(client.get(ISSUE_PATH), ISSUE)
            self.assertEqual(run.call_count, 1)

    def test_only_json_whitespace_may_follow_the_answer(self):
        """A vertical tab is not JSON whitespace, so an answer followed by one is not the one
        answer this read asked for: str.strip would have accepted it."""
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run, patch("dispatch_read.time.sleep"):
                run.return_value = unittest.mock.Mock(returncode=0, stdout=ISSUE_BODY + b"\x0b",
                                                      stderr=b"")
                with self.assertRaises(DispatchUnanswered):
                    client.get(ISSUE_PATH, tries=2)
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(returncode=0, stdout=ISSUE_BODY + b" \t\r\n",
                                                      stderr=b"")
                self.assertEqual(client.get(ISSUE_PATH), ISSUE)

    def test_a_raw_read_keeps_every_byte_the_command_wrote(self):
        """A file version's bytes can begin with the command's own warning words, so nothing is
        taken off a raw answer: the command writes its warnings to standard error for these."""
        artifact = b"dispatch: warning: this line is artifact data\n\x00\xff"
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(returncode=0, stdout=artifact,
                                                      stderr=b"dispatch: warning: a stale pin\n")
                self.assertEqual(client.get_bytes("/api/v1/issues/ACME-1/artifacts/a/versions/1"),
                                 artifact)

    def test_a_refusal_keeps_the_words_of_a_diagnostic_that_names_no_code(self):
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(
                    returncode=2, stdout=b"dispatch: no session for this host; run dispatch host\n",
                    stderr=b"")
                with self.assertRaises(DispatchRefused) as refused:
                    client.get(ISSUE_PATH, tries=1)
            self.assertIn("no session for this host", refused.exception.body)

    def test_a_token_file_keeps_the_bearer_route(self):
        with tempfile.NamedTemporaryFile("w", suffix=".token", delete=False) as handle:
            handle.write("a-token\n")
            named = handle.name
        self.addCleanup(os.unlink, named)
        with self.environment(DISPATCH_TOKEN_FILE=named):
            client = ReadOnlyDispatch()
            self.assertFalse(client.cli)
            self.assertEqual(client.token, "a-token")

    def test_the_busy_codes_of_the_command_are_tried_again(self):
        for text in (b"DATABASE_BUSY: the database is busy", b"REQUEST_TIMEOUT: it took too long"):
            with self.subTest(text=text), self.environment():
                client = ReadOnlyDispatch()
                with patch("dispatch_read.subprocess.run") as run:
                    run.return_value = unittest.mock.Mock(returncode=1, stdout=text, stderr=b"")
                    with self.assertRaises(DispatchUnanswered) as unanswered:
                        client.get(ISSUE_PATH, tries=2)
                self.assertEqual(run.call_count, 2)
                self.assertEqual(unanswered.exception.status, 503)

    def test_a_named_code_carries_its_status_and_the_message_it_was_printed_with(self):
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(
                    returncode=1, stdout=b"NOT_FOUND: not found\n", stderr=b"")
                with self.assertRaises(DispatchRefused) as refused:
                    client.get(ISSUE_PATH, tries=1)
            self.assertEqual(refused.exception.status, 404)
            self.assertIn("not found", refused.exception.body)

    def test_no_number_in_a_message_is_read_as_a_status(self):
        for text in (b"ACME-503 is gone", b"450 of 900 rows, then HTTP 503", b"1999 was a year"):
            with self.subTest(text=text), self.environment():
                client = ReadOnlyDispatch()
                with patch("dispatch_read.subprocess.run") as run:
                    run.return_value = unittest.mock.Mock(returncode=1, stdout=text, stderr=b"")
                    with self.assertRaises(DispatchRefused) as refused:
                        client.get(ISSUE_PATH, tries=1)
                self.assertIsNone(refused.exception.status)
                self.assertIn(text.decode(), refused.exception.body)

    def test_a_code_the_map_does_not_name_keeps_its_own_words(self):
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(
                    returncode=1, stdout=b"SEARCH_WEDGED: the index is rebuilding", stderr=b"")
                with self.assertRaises(DispatchRefused) as refused:
                    client.get(ISSUE_PATH, tries=1)
            self.assertEqual(run.call_count, 1)
            self.assertIn("the index is rebuilding", refused.exception.body)

    def test_a_code_naming_its_own_status_carries_it(self):
        for text, status in ((b"HTTP_502: Bad Gateway", 502), (b"NO_IDENTITY: unauthorized", 401)):
            with self.subTest(text=text), self.environment():
                client = ReadOnlyDispatch()
                with patch("dispatch_read.subprocess.run") as run:
                    run.return_value = unittest.mock.Mock(returncode=1, stdout=text, stderr=b"")
                    with self.assertRaises((DispatchRefused, DispatchUnanswered)) as raised:
                        client.get(ISSUE_PATH, tries=1)
                self.assertEqual(raised.exception.status, status)

    def test_a_warning_on_stderr_does_not_hide_the_refusal_on_stdout(self):
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(
                    returncode=1, stdout=b"NOT_FOUND: not found\n", stderr=b"warning: slow read\n")
                with self.assertRaises(DispatchRefused) as refused:
                    client.get(ISSUE_PATH, tries=1)
            self.assertEqual(refused.exception.status, 404)
            self.assertIn("not found", refused.exception.body)

    def test_a_path_with_a_query_is_refused_without_naming_the_query(self):
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run, patch("dispatch_read.time.sleep") as slept:
                with self.assertRaises(DispatchRefused) as refused:
                    client.get("/api/v1/search?q=a+person%27s+words", tries=3)
            run.assert_not_called()
            slept.assert_not_called()
            self.assertNotIn("person", str(refused.exception))

    def test_a_5xx_from_the_command_carries_its_status_and_is_tried_again(self):
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(
                    returncode=1, stdout=b"DATABASE_UNAVAILABLE: the database is away", stderr=b"")
                with self.assertRaises(DispatchUnanswered) as unanswered:
                    client.get(ISSUE_PATH, tries=2)
            self.assertEqual(run.call_count, 2)
            self.assertEqual(unanswered.exception.status, 503)


if __name__ == "__main__":
    unittest.main()
