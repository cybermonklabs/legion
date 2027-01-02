"""Exercise quality_candidates.py against a stand-in Dispatch and dispatch CLI."""

import json
import subprocess
import sys
import tempfile
import unittest
from http.server import ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, parse_qsl, urlsplit

from dispatch_read import ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_dispatch import SetArtifacts
from quality_judge_test import stand_in_environment
from quality_set import ClassRule, SetRefused, classify, read_set
from quality_set_test import CLASS_RULE, ISSUE, agent, data, header, held_out, person
from stand_in_dispatch import QuietHandler, directory_routes, records_page, refusal, serve, serving

SEARCH_RECORDS = "/api/internal/search-records"

DAY = "2026-11-30"
DOC_UUID = "11111111-1111-4111-8111-111111111111"
COMMENT_UUID = "22222222-2222-4222-8222-222222222222"

P1_ID = "00000000-0000-4000-8000-000000000001"
P2_ID = "00000000-0000-4000-8000-000000000002"
P3_ID = "00000000-0000-4000-8000-000000000003"
N1_ID = "00000000-0000-4000-8000-000000000004"
N2_ID = "00000000-0000-4000-8000-000000000005"
N3_ID = "00000000-0000-4000-8000-000000000006"
N4_ID = "00000000-0000-4000-8000-000000000007"


def _record(record_id, searched_at, *, caller_kind="user", source="/api/v1/search", client="dispatch-web/1.0",
            words="parcel label", words_cut=False, filters=None, keywords_only=False, opened_hits=None):
    return {
        "id": record_id,
        "searched_at": searched_at,
        "source": source,
        "caller_kind": caller_kind,
        "caller_id": "user-1" if caller_kind == "user" else "session-1",
        "client": client,
        "words": words,
        "words_cut": words_cut,
        "filters": {} if filters is None else filters,
        "keywords_only": keywords_only,
        "results": [],
        "opened_hits": opened_hits,
    }


class CandidatesTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.search_pages = []
        self.invalid_requests = []
        self.answered = lambda page: page
        self.put("set-v1.jsonl.gz", data(agent(), person()))
        self.records = [
            _record(
                P1_ID,
                f"{DAY}T10:00:00Z",
                source="/api/v1/search/results",
                keywords_only=True,
                words="ACME-1",
                filters={"number_project": "ACME"},
                opened_hits=[
                    {"rank": 1, "opened_at": f"{DAY}T10:00:01Z", "kind": "issue", "id": "ACME-1",
                     "ref": "dispatch://ACME-1", "title": "Parcel one"},
                    {"rank": 2, "opened_at": f"{DAY}T10:00:02Z"},
                    {"rank": 1, "opened_at": f"{DAY}T10:00:03Z", "kind": "issue", "id": "ACME-1",
                     "ref": "dispatch://ACME-1", "title": "Parcel one"},
                ],
            ),
            _record(
                N1_ID,
                f"{DAY}T10:30:00Z",
                source="/api/v1/search",
                words="parcel route",
                opened_hits=None,
            ),
            _record(
                P2_ID,
                f"{DAY}T11:00:00Z",
                source="/api/v1/search",
                words="where is the parcel label",
                filters={"projects": ["BETA"], "project_count": 1},
                opened_hits=[{"rank": 3, "opened_at": f"{DAY}T11:00:01Z", "kind": "document", "id": DOC_UUID}],
            ),
            _record(
                N2_ID,
                f"{DAY}T12:00:00Z",
                source="answerer",
                words="parcel answer",
                opened_hits=[{"rank": 1, "opened_at": f"{DAY}T12:00:01Z", "kind": "issue", "id": "ACME-2"}],
            ),
            _record(
                N3_ID,
                f"{DAY}T13:00:00Z",
                caller_kind="session",
                client="dispatch/1.0 (pi-envoy)",
                source="/api/v2/search-results",
                words="parcel session",
                opened_hits=[{"rank": 1, "opened_at": f"{DAY}T13:00:01Z", "kind": "issue", "id": "ACME-3"}],
            ),
            _record(
                P3_ID,
                f"{DAY}T14:00:00Z",
                source="/api/v2/search-results",
                words="parcel label",
                words_cut=True,
                filters={"status": "todo", "number_project": "BETA"},
                opened_hits=[{"rank": 4, "opened_at": f"{DAY}T14:00:01Z", "kind": "comment", "id": COMMENT_UUID}],
            ),
            _record(
                N4_ID,
                f"{DAY}T15:00:00Z",
                source="/api/v1/search/results",
                keywords_only=True,
                words="parcel hidden",
                opened_hits=[{"rank": 5, "opened_at": f"{DAY}T15:00:01Z"}],
            ),
        ]
        fixture = self

        class Handler(QuietHandler):
            def do_GET(self):
                if self.headers.get("User-Agent") != SEARCH_USER_AGENT:
                    fixture.invalid_requests.append("Dispatch User-Agent")
                parts = urlsplit(self.path)
                if parts.path == SEARCH_RECORDS and (refused := refusal(self.path)):
                    self.respond(*refused)
                elif parts.path == SEARCH_RECORDS:
                    query = dict(parse_qsl(parts.query, keep_blank_values=True))
                    page = fixture.answered(records_page(fixture.records, query, most=3))
                    fixture.search_pages.append((self.path, page))
                    self.respond(200, page)
                else:
                    status, body, _ = serve(directory_routes(fixture.directory, ISSUE), self.path)
                    self.respond(status, body)

        server = serving(self, ThreadingHTTPServer(("127.0.0.1", 0), Handler))
        self.url = f"http://127.0.0.1:{server.server_port}"
        self.env = stand_in_environment(self.directory, self.url)

    def put(self, name, contents):
        (self.directory / f"{ISSUE}.1.{name}").write_bytes(contents)

    def command(self, *args, expected=0):
        completed = subprocess.run([sys.executable, "quality_candidates.py", *args], env=self.env,
                                   stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=15)
        self.assertEqual(completed.returncode, expected, completed.stderr)
        self.assertEqual(self.invalid_requests, [])
        return completed

    def test_filters_shapes_and_uploads_candidates(self):
        completed = self.command("--from", DAY, "--issue", ISSUE, expected=0)
        ordered = sorted(self.records, key=lambda record: (record["searched_at"], record["id"]))
        (first, _), *later = self.search_pages
        self.assertEqual(urlsplit(first).path, "/api/internal/search-records")
        self.assertEqual(parse_qs(urlsplit(first).query),
                         {"from": [f"{DAY}T00:00:00Z"], "to": ["2026-12-01T00:00:00Z"], "caller_kind": ["user"],
                          "limit": ["200"]})
        pages = [page for _, page in self.search_pages]
        self.assertEqual([len(page["items"]) for page in pages], [3, 3, 1])
        self.assertEqual([target for target, _ in later], [page["next"] for page in pages[:-1]])
        self.assertEqual([row["id"] for page in pages for row in page["items"]], [record["id"] for record in ordered])
        self.assertIn("3 rows kept", completed.stdout)
        self.assertIn(
            f"{DAY}: 5 people's route searches read, 3 rows kept, 1 left out with opened hits naming no item",
            completed.stdout.splitlines(),
        )
        for record in self.records:
            self.assertNotIn(record["words"], completed.stdout)
            self.assertNotIn(record["words"], completed.stderr)

        uploaded_paths = sorted(self.directory.glob(f"{ISSUE}.*.set-part-c-candidates.jsonl"))
        self.assertEqual(len(uploaded_paths), 1)
        uploaded_bytes = uploaded_paths[0].read_bytes()
        rows = [json.loads(line) for line in uploaded_bytes.decode("utf-8").splitlines()]
        self.assertEqual([row["id"] for row in rows], [P1_ID, P2_ID, P3_ID])

        rule = ClassRule.parse(CLASS_RULE)
        expected_rows = [
            (P1_ID, "ACME-1", False, "key", {}, ["issue:ACME-1"]),
            (P2_ID, "where is the parcel label", False, "question", {"project": "BETA"}, [f"doc:{DOC_UUID}"]),
            (P3_ID, "parcel label", True, "short", {"status": "todo"}, [f"comment:{COMMENT_UUID}"]),
        ]
        expected_keys = ["id", "part", "text", "cut", "class", "filters", "caller", "held_out", "unreadable", "opened"]
        self.assertTrue(any(row["held_out"] for row in rows))
        self.assertTrue(any(not row["held_out"] for row in rows))
        for row, (qid, text, cut, query_class, filters, opened) in zip(rows, expected_rows, strict=True):
            self.assertEqual(list(row.keys()), expected_keys)
            self.assertEqual(row["part"], "c")
            self.assertEqual(row["caller"], "person")
            self.assertEqual(row["unreadable"], [])
            self.assertEqual(row["text"], text)
            self.assertEqual(row["cut"], cut)
            self.assertEqual(row["opened"], opened)
            self.assertEqual(row["filters"], filters)
            self.assertEqual(row["class"], classify(text, rule))
            self.assertEqual(row["class"], query_class)
            self.assertEqual(row["held_out"], held_out(qid))

        with self.assertRaises(SetRefused):
            read_set(uploaded_bytes, ISSUE)
        with self.assertRaisesRegex(SetRefused, "missing pool"):
            read_set(data(*rows, meta=header()), ISSUE)
        graded = [{**row, "pool": {key: 2 for key in row["opened"]}} for row in rows]
        parsed = read_set(data(*graded, meta=header()), ISSUE)
        self.assertEqual([query.id for query in parsed.queries], [P1_ID, P2_ID, P3_ID])

        client = ReadOnlyDispatch(base=self.url, token="stand-in", user_agent=SEARCH_USER_AGENT)
        frozen_set = SetArtifacts(ISSUE, client).read()
        self.assertEqual(frozen_set.version, 1)
        self.assertEqual([query.id for query in frozen_set.queries], ["A001", "P001"])

    def test_a_day_whose_records_are_not_all_read_uploads_nothing(self):
        for answered, why in (
            (lambda page: page | {"next": None}, f"{DAY} counts 7 records, and its pages held 3"),
            (lambda page: page | {"items": [] if self.search_pages else page["items"]},
             f"{DAY} counts 7 records, and its pages held 3"),
            (lambda page: page | {"items": None}, "answered 200 without a list of items"),
            (lambda page: {"items": page["items"], "total": page["total"]}, "without the address of its next page"),
            (lambda page: page | {"next": "@other.example.invalid/"}, "without the address of its next page"),
        ):
            with self.subTest(why=why):
                self.search_pages.clear()
                self.answered = answered
                completed = self.command("--from", DAY, "--issue", ISSUE, expected=1)
                self.assertIn(why, completed.stderr)
                self.assertEqual(list(self.directory.glob(f"{ISSUE}.*.set-part-c-candidates.jsonl")), [])


if __name__ == "__main__":
    unittest.main()
