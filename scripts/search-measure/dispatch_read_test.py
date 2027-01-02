"""The client's two routes: through a stand-in `dispatch proxy` socket with no bearer, and with a
bearer to a stand-in Dispatch on loopback, each stand-in recording what it was sent."""

import http.client
import io
import json
import os
import re
import socketserver
import tempfile
import threading
import unittest
import urllib.error
from pathlib import Path
import unittest.mock
from http.server import ThreadingHTTPServer
from unittest.mock import call, patch
from urllib.parse import quote

from dispatch_read import (SEARCH_USER_AGENT, _CLI_RETRY_CODES, _CLI_STATUSES, AnswerMalformed, DispatchRefused,
                           _cli_code, DispatchUnanswered, ReadOnlyDispatch, pmap, program_wrong, read_items)
from stand_in_dispatch import _ROUTES, QuietHandler, V2Reads, problem, serving


DISPATCH_URL = "https://dispatch.example.invalid"
ISSUE_PATH = "/api/v2/issues/ACME-1"
ISSUE = {"key": "ACME-1", "status": "todo"}
ISSUE_BODY = json.dumps(ISSUE).encode()
SEARCH_RECORDS = "/api/internal/search-records"


class StandIn(QuietHandler):
    """Records each request's target and headers, and answers with the next of the server's
    answers, a status, a body and any Link values, else 404."""

    def do_GET(self):
        self.server.requests.append((self.path, self.headers))
        status, body, *links = (self.server.answers.pop(0) if self.server.answers
                                else (404, b'{"error": "not found"}'))
        self.respond(status, body, links=links, location="/api/v2/issues/ACME-2" if 300 <= status < 400 else None)


def loopback(test, *answers):
    """A stand-in on a loopback port that answers with answers in turn until test ends, and its URL."""
    server = ThreadingHTTPServer(("127.0.0.1", 0), StandIn)
    server.requests, server.answers = [], list(answers)
    return serving(test, server), f"http://127.0.0.1:{server.server_port}"


class ReadOnlyDispatchTest(unittest.TestCase):
    def setUp(self):
        self.directory = self.enterContext(tempfile.TemporaryDirectory())
        self.socket = os.path.join(self.directory, "socket")
        self.proxy = socketserver.ThreadingUnixStreamServer(self.socket, StandIn)
        self.proxy.requests, self.proxy.answers = [], []
        serving(self, self.proxy)
        self.sleep = self.enterContext(patch("dispatch_read.time")).sleep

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

    def test_healthz_goes_straight_to_dispatch_url_with_no_bearer_beside_the_proxy(self):
        server, url = loopback(self, (200, b'{"commit": "abc"}'))
        self.proxy.answers = [(200, ISSUE_BODY)]
        with self.environment(DISPATCH_URL=url):
            client = ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
            self.assertEqual(client.get("/healthz"), {"commit": "abc"})
            self.assertEqual(client.get(ISSUE_PATH), ISSUE)
        [(path, headers)] = server.requests
        self.assertEqual((path, headers.get("Authorization"), headers.get("User-Agent")),
                         ("/healthz", None, SEARCH_USER_AGENT))
        self.assertEqual([path for path, _ in self.proxy.requests], [ISSUE_PATH])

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

    def test_a_refusal_carries_the_code_of_its_whole_body(self):
        for status, code, wrong in ((404, "ISSUE_NOT_FOUND", False), (404, "NO_ROUTE", True),
                                    (410, "API_ROUTE_ENDED", True), (410, "ARTIFACT_DELETED", False),
                                    (400, "INVALID_PROJECT", False), (400, "QUERY_KEY_UNKNOWN", True)):
            with self.subTest(code=code):
                body = json.dumps({"detail": "d" * 500} | problem(status, code) | {"detail": "d" * 500}).encode()
                self.proxy.answers = [(status, body)]
                with self.environment(), self.assertRaises(DispatchRefused) as refusal:
                    ReadOnlyDispatch().get(ISSUE_PATH)
                self.assertNotIn(code, refusal.exception.body)
                self.assertEqual((refusal.exception.code, program_wrong(refusal.exception)), (code, wrong))
        for body in (b"", b"<html>404</html>", b"[404]", b'{"code": 404}'):
            with self.subTest(body=body):
                self.proxy.answers = [(404, body)]
                with self.environment(), self.assertRaises(DispatchRefused) as refusal:
                    ReadOnlyDispatch().get(ISSUE_PATH)
                self.assertEqual((refusal.exception.status, refusal.exception.code), (404, None))

    def test_a_page_is_read_with_the_target_of_the_page_after_it(self):
        following = "/api/v2/issues?limit=2&project=ACME&page_token=a.b%2Bc"
        body = json.dumps({"items": [ISSUE]}).encode()
        for links, expected in (((f'<{following}>; rel="next"',), following),
                                (('</docs>; rel="describedby"', f'<{following}>; rel="next"'), following),
                                (('</docs>; rel="describedby"',), None), ((), None),
                                ((f'</api/v2/openapi>; rel="service-desc", <{following}>; rel="next"',), following),
                                ((f'<{following}>; rel="next", </api/v2/openapi>; rel="service-desc"',), following),
                                (('</docs>; title="a, <b>; rel=next"; rel="describedby"',), None)):
            with self.subTest(links=links):
                server, url = loopback(self, (200, body, *links))
                self.proxy.answers = [(200, body, *links)]
                with self.environment():
                    for client in (ReadOnlyDispatch(), ReadOnlyDispatch(base=url, token="t")):
                        self.assertEqual(client.get_page("/api/v2/issues?project=ACME"), ({"items": [ISSUE]}, expected))
                self.assertEqual(len(server.requests), 1)

    def test_a_list_is_read_until_its_total(self):
        asked = [f"{ISSUE_PATH}/asks?limit=200&offset={offset}" for offset in (0, 2)]
        for answers, rows in (([{"items": [1, 2], "total": 3}, {"items": [3], "total": 3}], [1, 2, 3]),
                              ([{"items": [], "total": 0}], [])):
            with self.subTest(answers=answers):
                self.proxy.requests.clear()
                self.proxy.answers = [(200, json.dumps(page).encode()) for page in answers]
                with self.environment():
                    self.assertEqual(read_items(ReadOnlyDispatch(), ISSUE_PATH + "/asks"), rows)
                self.assertEqual([path for path, _ in self.proxy.requests], asked[:len(answers)])
        for left in (3, 2):
            with self.subTest(left=left):
                self.proxy.answers = [(200, json.dumps(page).encode()) for page in (
                    {"items": [1, 2], "total": 3}, {"items": [], "total": left})]
                with self.environment(), self.assertRaisesRegex(DispatchUnanswered, "counts 3 items.* held 2"):
                    read_items(ReadOnlyDispatch(), ISSUE_PATH + "/asks")

    def test_a_list_answer_that_is_no_page_is_refused(self):
        for answer in ({}, {"total": 0}, {"items": None, "total": 0}, {"items": {}, "total": 0}, {"items": []}, []):
            with self.subTest(answer=answer):
                self.proxy.answers = [(200, json.dumps(answer).encode())]
                with self.environment(), self.assertRaises(AnswerMalformed):
                    read_items(ReadOnlyDispatch(), ISSUE_PATH + "/asks")

    def test_a_5xx_is_tried_again(self):
        self.proxy.answers = [(503, b"busy"), (200, ISSUE_BODY)]
        with self.environment():
            self.assertEqual(ReadOnlyDispatch().get(ISSUE_PATH), ISSUE)
        self.assertEqual([path for path, _ in self.proxy.requests], [ISSUE_PATH, ISSUE_PATH])
        self.assertEqual(self.sleep.call_args_list, [call(1.0)])

    def test_a_paced_client_starts_each_try_at_least_the_pace_after_the_one_before(self):
        now = [100.0]
        self.sleep.side_effect = lambda seconds: now.__setitem__(0, now[0] + seconds)
        self.proxy.answers = [(200, ISSUE_BODY), (503, b"busy"), (200, ISSUE_BODY)]
        with self.environment(), patch("dispatch_read.time.monotonic", lambda: now[0]):
            client = ReadOnlyDispatch(pace=3.0)
            self.assertEqual(client.get(ISSUE_PATH), ISSUE)
            self.assertEqual(client.get(ISSUE_PATH), ISSUE)
        self.assertEqual(len(self.proxy.requests), 3)
        self.assertEqual(self.sleep.call_args_list, [call(3.0), call(1.0), call(2.0)])

    def test_an_error_body_cut_short_is_tried_again_in_turn_and_every_error_body_is_closed(self):
        now, sent, bodies = [100.0], [], []
        self.sleep.side_effect = lambda seconds: now.__setitem__(0, now[0] + seconds)

        class CutShort(io.BytesIO):
            def read(self, *size):
                raise http.client.IncompleteRead(b"bu", 2)

        def send(path, headers, decode):
            sent.append(path)
            if len(sent) in (2, 4):
                bodies.append(CutShort() if len(sent) == 2 else io.BytesIO(b'{"code": "ISSUE_NOT_FOUND"}'))
                raise urllib.error.HTTPError(path, 503 if len(sent) == 2 else 404, "", {}, bodies[-1])
            return decode(io.BytesIO(ISSUE_BODY))

        with self.environment(), patch("dispatch_read.time.monotonic", lambda: now[0]):
            client = ReadOnlyDispatch(pace=3.0)
            client._send_proxied = send
            self.assertEqual(client.get(ISSUE_PATH), ISSUE)
            self.assertEqual(client.get(ISSUE_PATH), ISSUE)
            with self.assertRaises(DispatchRefused) as refused:
                client.get(ISSUE_PATH)
        self.assertEqual((refused.exception.status, refused.exception.code), (404, "ISSUE_NOT_FOUND"))
        self.assertEqual(len(sent), 4)
        self.assertEqual(self.sleep.call_args_list, [call(3.0), call(1.0), call(2.0), call(3.0)])
        self.assertEqual([body.closed for body in bodies], [True, True])

    def test_a_paced_client_sends_one_try_at_a_time_from_several_threads_error_bodies_included(self):
        for pace in (3.0, 0.0):
            with self.subTest(pace=pace):
                now, guard, overlap, flight = [100.0], threading.Lock(), threading.Event(), {"active": 0, "most": 0}
                answers = []
                self.sleep.side_effect = lambda seconds: now.__setitem__(0, now[0] + seconds)

                def enter():
                    with guard:
                        flight["active"] += 1
                        flight["most"] = max(flight["most"], flight["active"])
                        if flight["active"] > 1:
                            overlap.set()

                def leave():
                    overlap.wait(0.2)
                    with guard:
                        flight["active"] -= 1

                class SlowBody(io.BytesIO):
                    def read(self, *size):
                        leave()
                        return b'{"code": "ISSUE_NOT_FOUND"}'

                def send(path, headers, decode):
                    enter()
                    if path == "/api/v2/issues/ACME-404":
                        raise urllib.error.HTTPError(path, 404, "Not Found", {}, SlowBody())
                    leave()
                    return decode(io.BytesIO(ISSUE_BODY))

                def read(client, path):
                    try:
                        answers.append(client.get(path))
                    except DispatchRefused as error:
                        answers.append(error.status)

                with self.environment(), patch("dispatch_read.time.monotonic", lambda: now[0]):
                    client = ReadOnlyDispatch(pace=pace)
                    client._send_proxied = send
                    threads = [threading.Thread(target=read, args=(client, path))
                               for path in ("/api/v2/issues/ACME-404", ISSUE_PATH, ISSUE_PATH, ISSUE_PATH)]
                    for thread in threads:
                        thread.start()
                    for thread in threads:
                        thread.join()
                self.assertCountEqual(answers, [404, ISSUE, ISSUE, ISSUE])
                if pace:
                    self.assertEqual(flight["most"], 1)
                else:
                    self.assertGreater(flight["most"], 1)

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
        server, url = loopback(self, (200, ISSUE_BODY))
        with self.environment(DISPATCH_URL=url):
            self.assertEqual(ReadOnlyDispatch(token="t").get(ISSUE_PATH), ISSUE)
        (path, headers), = server.requests
        self.assertEqual(path, ISSUE_PATH)
        self.assertEqual(headers.get("Authorization"), "Bearer t")
        self.assertEqual(self.proxy.requests, [])

    def test_a_server_other_than_dispatch_url_keeps_the_bearer(self):
        server, url = loopback(self, (200, ISSUE_BODY))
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


class PoolTest(unittest.TestCase):
    def test_one_items_error_is_its_answer_and_an_error_of_every_item_ends_the_pool(self):
        gone, unread = DispatchRefused(404, "gone", "ASK_NOT_FOUND"), DispatchUnanswered("/a", 503, "busy")
        wrong = DispatchRefused(400, "refused", "QUERY_KEY_UNKNOWN")
        asked = []

        def read(item):
            asked.append(item)
            if isinstance(item, Exception):
                raise item
            return item

        self.assertEqual(pmap(read, [1, gone, unread, 2], workers=1), [1, gone, unread, 2])
        asked.clear()
        with self.assertRaises(DispatchRefused) as refused:
            pmap(read, [1, wrong, 2, 3], workers=1)
        self.assertIs(refused.exception, wrong)
        self.assertEqual(asked, [1, wrong])


def beside(name):
    found = next((root / name for root in Path(__file__).resolve().parents if (root / name).exists()), None)
    if found is None:
        raise AssertionError(f"{name} is not beside this test; it is this target's data, "
                             f"so a missing file is a fault, not a silent pass")
    return found


class StandInTest(unittest.TestCase):
    def test_every_route_of_the_stand_in_is_a_read_the_server_declares(self):
        schemas = beside("packages/contracts/schemas")
        for route in _ROUTES:
            with self.subTest(route=route.path):
                document = "internal" if route.path.startswith("/api/internal/") else "v2"
                path = schemas / f"dispatch-openapi-{document}" / "paths" / f"{quote(route.path, safe='')}.json"
                read = json.loads(path.read_text())["get"]
                declared = {parameter["name"]: parameter for parameter in read["parameters"]
                            if parameter.get("in") == "query"}
                self.assertLessEqual(route.keys, declared.keys())
                if route.include:
                    self.assertLessEqual(route.include.keys(), set(declared["include"]["schema"]["items"]["enum"]))
                if route.exclude:
                    self.assertLessEqual(route.exclude.keys(), set(declared["exclude"]["schema"]["items"]["enum"]))
                if "limit" in route.keys:
                    self.assertEqual(route.most, declared["limit"]["schema"]["maximum"])
                if route.missing != "NO_ROUTE":
                    self.assertEqual(read["x-refusal-codes"][route.missing], 404)

    def test_an_issue_read_without_its_artifacts_answers_every_member_the_item_reads_use(self):
        """The item reads take an issue's status, title, created_at and primary_artifact_id, and the
        server answers each of them on every read of an issue; exclude=artifacts leaves out the
        artifacts alone, which the server's schema does not hold to be answered and no step takes
        from an issue answer."""
        read = json.loads((beside("packages/contracts/schemas/dispatch-openapi-v2/paths")
                           / f"{quote('/api/v2/issues/{key}', safe='')}.json").read_text())["get"]
        excluded = next(parameter for parameter in read["parameters"] if parameter["name"] == "exclude")
        self.assertIn("artifacts", excluded["schema"]["items"]["enum"])
        issue = json.loads((beside("packages/contracts/schemas/dispatch-openapi-v2/components/schemas")
                            / "IssueReadV2.json").read_text())
        self.assertLessEqual({"status", "title", "created_at", "primary_artifact_id"}, set(issue["required"]))
        self.assertIn("artifacts", issue["properties"])
        self.assertNotIn("artifacts", issue["required"])

    def test_an_include_or_an_exclude_is_taken_and_refused_as_the_server_does(self):
        """The server joins the members of a key given twice, and refuses an empty member or one the
        route does not declare before it looks for the item."""
        document = {"id": "a", "markdown": "The spec.", "version": 1, "blocks": []}
        client = V2Reads({ISSUE_PATH: ISSUE | {"artifacts": []}, "/api/v2/artifacts/a": document})
        for query in ("exclude=", "exclude=artifacts,", "exclude=artifact", "exclude=children&exclude=artifacts",
                      "include=&exclude=artifacts"):
            for path in (ISSUE_PATH, "/api/v2/issues/ACME-404"):
                with self.subTest(query=query, path=path):
                    with self.assertRaises(DispatchRefused) as refused:
                        client.get(f"{path}?{query}")
                    self.assertEqual((refused.exception.status, refused.exception.code), (400, "INVALID_QUERY"))
        for query in ("exclude=artifacts", "exclude=artifacts&exclude=artifacts", "exclude=artifacts,artifacts"):
            with self.subTest(query=query):
                self.assertEqual(client.get(f"{ISSUE_PATH}?{query}"), ISSUE)
        self.assertEqual(client.get("/api/v2/artifacts/a?include=text&include=blocks"), document)

    def test_the_search_records_are_read_a_page_at_a_time_by_next_alone(self):
        records = [{"id": f"r-{number}", "searched_at": f"2026-12-01T00:00:0{number}Z", "client": "dispatch"}
                   for number in range(5)]
        client = V2Reads({SEARCH_RECORDS: records})
        window = f"{SEARCH_RECORDS}?from=2026-12-01T00:00:00Z&to=2026-12-02T00:00:00Z"
        target, pages = f"{window}&limit=2", []
        while target is not None:
            page = client.get(target)
            self.assertEqual((page.keys(), page["total"]), ({"items", "total", "next"}, 5))
            pages.append([row["id"] for row in page["items"]])
            target = page["next"]
        self.assertEqual(pages, [["r-0", "r-1"], ["r-2", "r-3"], ["r-4"]])
        self.assertEqual(client.get(f"{window}&limit=0"), {"items": [], "total": 5, "next": None})
        for key, code in (("after=2026-12-01T00:00:00Z,r-0", "QUERY_KEY_UNKNOWN"),
                          ("before=2026-12-01T00:00:04Z,r-4", "QUERY_KEY_UNKNOWN"), ("offset=2", "QUERY_KEY_UNKNOWN"),
                          ("limit=201", "INVALID_INPUT"), ("limit=-1", "INVALID_INPUT")):
            with self.subTest(key=key), self.assertRaises(DispatchRefused) as refused:
                client.get(f"{window}&{key}")
            self.assertEqual((refused.exception.status, refused.exception.code), (400, code))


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

    def test_a_path_under_api_internal_is_refused_before_any_command_runs(self):
        """`dispatch api` sends no such path, and `dispatch proxy` starts only in a session with a broker
        token, which this route never serves."""
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                for path in ("/api/internal/search-coverage", f"{SEARCH_RECORDS}?limit=200"):
                    with self.subTest(path=path), self.assertRaisesRegex(
                            DispatchRefused, "under /api/internal .*name a token for this read"):
                        client.get(path)
            run.assert_not_called()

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
        a number in it is not a status."""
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
        """The search coverage's three waiting codes are 503s: a read that meets one and then succeeds
        must come back with the answer, not a refusal."""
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

    @staticmethod
    def _declared():
        """Every code the server declares, with every status it declares for it.

        It reads the server's own files: a declaration names its code as a quoted word, as two
        quoted words where /api/v2 renamed it, or as a constant of the contracts package.
        """
        package = beside("packages/envoy/internal/dispatch/api/apicode")
        codes = "\n".join(path.read_text() for path in sorted(package.glob("*.go"))
                          if not path.name.endswith("_test.go"))
        named = dict(re.findall(r'^\s*(?:const\s+)?(\w+)\s*(?::?=)\s*"([A-Z][A-Z0-9_]+)"',
                                beside("packages/envoy/internal/contracts/generated.go").read_text(),
                                re.M))
        statuses = {"ServiceUnavailable": 503, "GatewayTimeout": 504, "InternalServerError": 500,
                    "BadGateway": 502, "NotImplemented": 501, "Conflict": 409, "BadRequest": 400,
                    "RequestEntityTooLarge": 413, "NotFound": 404, "Forbidden": 403,
                    "Unauthorized": 401, "TooManyRequests": 429, "UnprocessableEntity": 422,
                    "MethodNotAllowed": 405, "Gone": 410}
        seen, unresolved = {}, set()
        for entry in re.finditer(r'(?:both|hookBoth|renamed|v1Only|v2Only)\((.*?)\)', codes, re.S):
            where = re.search(r'http\.Status(\w+)', entry[1])
            if where is None or where[1] not in statuses:
                continue
            words = re.findall(r'"([A-Z][A-Z0-9_]+)"', entry[1])
            for ref in re.findall(r'contracts\.(\w+)', entry[1]):
                words.append(named[ref]) if ref in named else unresolved.add(ref)
            for word in words:
                seen.setdefault(word, set()).add(statuses[where[1]])
        return seen, unresolved

    def test_the_map_agrees_with_every_status_the_server_declares(self):
        """The server's own files decide. A code it answers with one status must carry THAT status
        here; one it answers with several, every one a server failure, must be tried again under no
        number; one whose statuses disagree must be in neither list, and is refused once.
        """
        declared, unresolved = self._declared()
        self.assertEqual(sorted(unresolved), [], "a declaration names a constant this test cannot "
                                                 "resolve, so its status is unknown to it")
        self.assertGreater(len(declared), 400, "the reader found almost no declarations, so it is "
                                               "reading the wrong file or shape and its silence "
                                               "would mean nothing")
        wrong, absent, claimed, misfiled = [], [], [], []
        for name, found in declared.items():
            if len(found) > 1:
                if name in _CLI_STATUSES:
                    claimed.append(name)
                if all(number >= 500 for number in found):
                    if name not in _CLI_RETRY_CODES:
                        misfiled.append(f"{name} is tried again nowhere, though {sorted(found)} "
                                        f"are all server failures")
                elif name in _CLI_RETRY_CODES:
                    misfiled.append(f"{name} is tried again, though {sorted(found)} do not agree "
                                    f"on whether to")
                continue
            one = next(iter(found))
            if _CLI_STATUSES.get(name, one) != one:
                wrong.append(f"{name} is {_CLI_STATUSES[name]} here and {one} there")
            if one < 500:
                continue
            if name not in _CLI_STATUSES:
                absent.append(name)
            if _cli_code(f"{name}: a refusal") != name:
                self.fail(f"the code parser cannot read {name}")
        self.assertEqual(sorted(absent), [], f"5xx codes this client does not map: {sorted(absent)}")
        self.assertEqual(sorted(wrong), [], f"codes mapped to the wrong status: {sorted(wrong)}")
        self.assertEqual(sorted(misfiled), [],
                         "a code whose statuses are every one a server failure is tried again, and "
                         f"one whose statuses disagree is not: {sorted(misfiled)}")
        self.assertEqual(sorted(claimed), [],
                         "codes the server answers with more than one status must claim none here, "
                         f"or a refusal is retried under a status it may not have: {sorted(claimed)}")

    def test_the_renamed_and_constant_spellings_are_read(self):
        """One code is named only by /api/v2's rename and one only by a constant. Each must reach
        the map with its status."""
        declared, _ = self._declared()
        self.assertEqual(sorted(declared.get("FILE_STORE_UNCONFIGURED", [])), [503])
        self.assertEqual(sorted(declared.get("CHECK_STATES_UNSETTLED", [])), [503])
        self.assertEqual(_CLI_STATUSES.get("FILE_STORE_UNCONFIGURED"), 503)
        self.assertEqual(_CLI_STATUSES.get("CHECK_STATES_UNSETTLED"), 503)

    def test_the_status_the_command_states_decides_and_the_code_word_does_not(self):
        """`dispatch api` writes `dispatch: status: <n>` on standard error. Where it does, that
        number decides, even where the code word would have said something else: the word
        FILE_STORE_UNAVAILABLE is 502 and 503, and no guess is needed when the command said which.
        """
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(
                    returncode=1, stdout=b"DOC_SCHEMA: outside its schema",
                    stderr=b"dispatch: status: 409\n")
                with self.assertRaises(DispatchRefused) as refused:
                    client.get("/api/v2/artifacts/a?include=text", tries=3)
            self.assertEqual(run.call_count, 1)
            self.assertEqual(refused.exception.status, 409)

            with patch("dispatch_read.subprocess.run") as run:
                run.side_effect = [
                    unittest.mock.Mock(returncode=1, stdout=b"FILE_STORE_UNAVAILABLE: busy",
                                       stderr=b"dispatch: status: 503\n"),
                    unittest.mock.Mock(returncode=0, stdout=b'{"key": "INFRA-1"}', stderr=b""),
                ]
                self.assertEqual(client.get("/api/v2/issues/INFRA-1", tries=3)["key"], "INFRA-1")
                self.assertEqual(run.call_count, 2)

            # a word whose map entry says 503, stated as a 404: the stated number wins, and the
            # read is not tried again
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(
                    returncode=1, stdout=b"SEARCH_TIMEOUT: gone", stderr=b"dispatch: status: 404\n")
                with self.assertRaises(DispatchRefused) as refused:
                    client.get("/api/v2/issues/INFRA-1", tries=3)
            self.assertEqual(run.call_count, 1)
            self.assertEqual(refused.exception.status, 404)

    def command_on_path(self, url, *, states_status):
        """This class's environment with a stand-in `dispatch` first on PATH. It reads each route from url and
        prints a refusal's message; where states_status is true, it also states the refusal's status on standard
        error, as `dispatch api` does."""
        path = self.enterContext(tempfile.TemporaryDirectory())
        command = Path(path) / "dispatch"
        command.write_text(
            "#!/usr/bin/env python3\n"
            "import sys, urllib.request, urllib.error\n"
            "route = sys.argv[sys.argv.index('--path') + 1]\n"
            f"base = {url!r}\n"
            "try:\n"
            "    sys.stdout.write(urllib.request.urlopen(base + route).read().decode())\n"
            "except urllib.error.HTTPError as answer:\n"
            "    import json\n"
            "    told = json.loads(answer.read().decode())\n"
            + ("    sys.stderr.write('dispatch: status: %d\\n' % answer.code)\n" if states_status else "")
            + "    sys.stdout.write(told.get('message', told['code']))\n"
            "    raise SystemExit(1)\n")
        command.chmod(0o755)
        return self.environment(PATH=f"{path}:{os.environ['PATH']}")

    def test_a_real_command_on_the_path_retries_a_503_and_stops_on_a_404(self):
        """The client's own path, end to end: a real server, a real `dispatch` on PATH that
        states its status, and this client's retry loop.

        A 503 is asked again and the second answer is served; a 404 stops after one call. The
        command here is a stand-in written to this test's directory, which states the status of
        every refusal; it answers from the same server, over HTTP, in its own process, so the
        subprocess boundary, the stderr line and the loop are all real.
        """
        # Each body carries the word for the OTHER decision, so only the stated number can give
        # the right one: without the line, the 503 would refuse at once and the 404 would be asked
        # three times. The control below runs exactly that.
        server, url = loopback(self, (503, b'{"code": "NOT_FOUND", "message": "NOT_FOUND: a 503 body"}'),
                               (200, b'{"key": "INFRA-1"}'),
                               (404, b'{"code": "SEARCH_TIMEOUT", "message": "SEARCH_TIMEOUT: a 404"}'))
        with self.command_on_path(url, states_status=True):
            client = ReadOnlyDispatch()
            self.assertTrue(client.cli, "this read must go through the command, not a bearer")
            self.assertEqual(client.get("/api/v2/issues/INFRA-1", tries=3)["key"], "INFRA-1")
            self.assertEqual(len(server.requests), 2, "the 503 was not asked again")
            with self.assertRaises(DispatchRefused) as refused:
                client.get("/api/v2/issues/INFRA-2", tries=3)
        self.assertEqual(refused.exception.status, 404)
        self.assertEqual(len(server.requests), 3, "the 404 was asked again, and must not be")

    def test_without_the_stated_status_the_same_answers_go_the_other_way(self):
        """The control for the probe above, which is what shows the stated status decides it.

        The same server and the same bodies, through a command that states no status: now the word
        decides, so the 503 whose body says NOT_FOUND is refused at once and the 404 whose body
        says SEARCH_TIMEOUT is asked again until the tries run out.
        """
        server, url = loopback(self, (503, b'{"code": "NOT_FOUND", "message": "NOT_FOUND: a 503 body"}'),
                               *[(404, b'{"code": "SEARCH_TIMEOUT", "message": "SEARCH_TIMEOUT: a 404"}')] * 3)
        with self.command_on_path(url, states_status=False):
            client = ReadOnlyDispatch()
            with self.assertRaises(DispatchRefused) as refused:
                client.get("/api/v2/issues/INFRA-1", tries=3)
            self.assertEqual(refused.exception.status, 404, "the word decided, as it must here")
            self.assertEqual(len(server.requests), 1)
            with self.assertRaises(DispatchUnanswered):
                client.get("/api/v2/issues/INFRA-2", tries=3)
        self.assertEqual(len(server.requests), 4, "the word said 503, so the 404 was asked again")

    def test_one_word_with_two_statuses_stops_on_the_409_and_tries_the_500_again(self):
        """The pair this whole rule exists for, through the real command's own line.

        `DOC_SCHEMA` is 409 for a stored document outside its schema and 500 for an internal
        failure, and the command prints the same words for both. Stated as 409 the read stops after
        one call; stated as 500 it is tried again and the next answer is served.
        """
        words = b"DOC_SCHEMA: the stored tree is outside its schema"
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(returncode=1, stdout=words,
                                                      stderr=b"dispatch: status: 409\n")
                with self.assertRaises(DispatchRefused) as refused:
                    client.get("/api/v2/artifacts/a?include=text", tries=3)
            self.assertEqual((run.call_count, refused.exception.status), (1, 409))
            self.assertIn("outside its schema", refused.exception.body)

            with patch("dispatch_read.subprocess.run") as run:
                run.side_effect = [
                    unittest.mock.Mock(returncode=1, stdout=words,
                                       stderr=b"dispatch: status: 500\n"),
                    unittest.mock.Mock(returncode=0, stdout=b'{"key": "INFRA-1"}', stderr=b""),
                ]
                self.assertEqual(client.get("/api/v2/artifacts/a?include=text", tries=3)["key"],
                                 "INFRA-1")
                self.assertEqual(run.call_count, 2)

    def test_a_command_that_states_no_status_falls_back_to_the_code_word(self):
        """An older `dispatch` states nothing, so the word still decides and the client still
        works: this is what keeps the map worth holding."""
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(
                    returncode=1, stdout=b"NOT_FOUND: no such issue", stderr=b"")
                with self.assertRaises(DispatchRefused) as refused:
                    client.get("/api/v2/issues/INFRA-1", tries=3)
            self.assertEqual(run.call_count, 1)
            self.assertEqual(refused.exception.status, 404)

    def test_a_code_whose_statuses_are_all_server_failures_is_tried_again(self):
        """FILE_STORE_UNAVAILABLE is 502 or 503, so which number came is unknown and whether to
        try again is not: the read is repeated and reported unanswered with no status."""
        with self.environment():
            client = ReadOnlyDispatch()
            with patch("dispatch_read.subprocess.run") as run:
                run.return_value = unittest.mock.Mock(
                    returncode=1, stdout=b"FILE_STORE_UNAVAILABLE: the file store failed",
                    stderr=b"")
                with self.assertRaises(DispatchUnanswered) as unanswered:
                    client.get("/api/v2/artifacts/a?include=text", tries=3)
            self.assertEqual(run.call_count, 3)
            self.assertIsNone(unanswered.exception.status)
            self.assertIn("the file store failed", str(unanswered.exception))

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
                    client.get("/api/v2/artifacts/a?include=text", tries=3)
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
                self.assertEqual(client.get_bytes("/api/v2/artifacts/a/versions/1"),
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

    def token_file(self, contents):
        with tempfile.NamedTemporaryFile("w", suffix=".token", delete=False) as handle:
            handle.write(contents)
        self.addCleanup(os.unlink, handle.name)
        return handle.name

    def test_a_token_file_keeps_the_bearer_route(self):
        with self.environment(DISPATCH_TOKEN_FILE=self.token_file("a-token\n")):
            client = ReadOnlyDispatch()
            self.assertFalse(client.cli)
            self.assertEqual(client.token, "a-token")

    def test_a_token_file_with_no_valid_bearer_is_refused_before_any_read(self):
        for contents, reason in (("\n", "bearer file is empty"), ("a token\n", "invalid bearer file contents"),
                                 ("a-\x7ftoken\n", "invalid bearer file contents")):
            with self.subTest(contents=contents), self.environment(DISPATCH_TOKEN_FILE=self.token_file(contents)):
                with self.assertRaises(RuntimeError) as refused:
                    ReadOnlyDispatch()
                self.assertEqual(str(refused.exception), f"DISPATCH_TOKEN_FILE: {reason}")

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
        for query in ("q=a+person%27s+words", "limit=20&q=a+person%27s+words", "include=text&person=", "person"):
            with self.subTest(query=query), self.environment():
                client = ReadOnlyDispatch()
                with patch("dispatch_read.subprocess.run") as run, patch("dispatch_read.time.sleep") as slept:
                    with self.assertRaises(DispatchRefused) as refused:
                        client.get(f"/api/v2/search-results?{query}", tries=3)
                run.assert_not_called()
                slept.assert_not_called()
                self.assertNotIn("person", str(refused.exception))

    def test_a_query_of_an_include_an_exclude_or_a_page_goes_through_the_command(self):
        for path in ("/api/v2/artifacts/a?include=text,blocks", ISSUE_PATH + "/artifacts?limit=200&offset=0",
                     ISSUE_PATH + "?exclude=artifacts", ISSUE_PATH + "?include=children&exclude=artifacts"):
            with self.subTest(path=path), self.environment():
                client = ReadOnlyDispatch()
                with patch("dispatch_read.subprocess.run") as run:
                    run.return_value = unittest.mock.Mock(returncode=0, stdout=ISSUE_BODY, stderr=b"")
                    self.assertEqual(client.get(path), ISSUE)
                self.assertEqual(run.call_args.args[0], ["dispatch", "api", "--path", path])

    def test_a_refusal_through_the_command_carries_its_code(self):
        for code, by_code, by_line, wrong in (("NO_ROUTE", 404, 404, True), ("ISSUE_NOT_FOUND", 404, 404, False),
                                              ("ARTIFACT_DELETED", 410, 410, False), ("API_ROUTE_ENDED", 410, 410, True),
                                              ("THREAD_FORBIDDEN", 403, 403, False),
                                              ("QUERY_KEY_UNKNOWN", None, 400, True)):
            for stated, status in ((b"", by_code), (f"dispatch: status: {by_line}\n".encode(), by_line)):
                with self.subTest(code=code, stated=stated), self.environment():
                    client = ReadOnlyDispatch()
                    with patch("dispatch_read.subprocess.run") as run:
                        run.return_value = unittest.mock.Mock(
                            returncode=1, stdout=f"{code}: refused".encode(), stderr=stated)
                        with self.assertRaises(DispatchRefused) as refused:
                            client.get(ISSUE_PATH, tries=2)
                    self.assertEqual(run.call_count, 1)
                    self.assertEqual((refused.exception.status, refused.exception.code,
                                      program_wrong(refused.exception)), (status, code, wrong))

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
