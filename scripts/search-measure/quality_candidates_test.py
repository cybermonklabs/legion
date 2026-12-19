"""Exercise quality_candidates.py against a stand-in Dispatch and dispatch CLI."""

import hashlib
import json
import os
import subprocess
import sys
import tempfile
import threading
import unittest
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

from dispatch_read import ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_dispatch import SetArtifacts
from quality_judge_test import KEY_ENV, STAND_IN
from quality_set import ClassRule, SetRefused, classify, read_set
from quality_set_test import CLASS_RULE, ISSUE, agent, data, header, held_out, person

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
        self.reads = []
        self.search_queries = []
        self.search_pages = []
        self.invalid_requests = []
        executable = self.directory / "dispatch"
        executable.write_text(f"#!{sys.executable}\n{STAND_IN}", encoding="utf-8")
        executable.chmod(0o700)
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

        class Handler(BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def respond(self, status, payload):
                if not isinstance(payload, bytes):
                    payload = json.dumps(payload).encode()
                self.send_response(status)
                self.send_header("Content-Length", str(len(payload)))
                self.end_headers()
                self.wfile.write(payload)

            def do_GET(self):
                if self.headers.get("User-Agent") != SEARCH_USER_AGENT:
                    fixture.invalid_requests.append("Dispatch User-Agent")
                fixture.reads.append(self.path)
                parts = urlsplit(self.path)
                prefix = f"/api/v1/issues/{ISSUE}/artifacts"
                if parts.path == prefix:
                    self.respond(200, fixture.index())
                elif parts.path.startswith(prefix + "/"):
                    slug, _, number = parts.path.removeprefix(prefix + "/").split("/")
                    match = next((entry for entry in fixture.index() if entry.get("slug") == slug), None)
                    if match is None:
                        self.respond(404, {})
                        return
                    self.respond(200, (fixture.directory / f"{ISSUE}.{number}.{match['name']}").read_bytes())
                elif parts.path == "/api/v2/search-records":
                    params = parse_qs(parts.query, keep_blank_values=True)
                    fixture.search_queries.append(params)
                    window_from = datetime.fromisoformat(params["from"][0]) if "from" in params else None
                    window_to = datetime.fromisoformat(params["to"][0]) if "to" in params else None
                    records = [
                        record for record in fixture.records
                        if (window_from is None or datetime.fromisoformat(record["searched_at"]) >= window_from)
                        and (window_to is None or datetime.fromisoformat(record["searched_at"]) < window_to)
                    ]
                    ordered = sorted(records, key=lambda record: (record["searched_at"], record["id"]))
                    after_raw = params.get("after", [None])[0]
                    if after_raw is not None:
                        after_at, after_id = after_raw.split(",", 1)
                        ordered = [record for record in ordered
                                   if (record["searched_at"], record["id"]) > (after_at, after_id)]
                    limit = min(int(params.get("limit", ["500"])[0]), 3)
                    page = ordered[:limit]
                    fixture.search_pages.append(page)
                    self.respond(200, {"items": page, "total": len(records), "limit": limit, "offset": 0})
                else:
                    self.respond(404, {})

        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .05}, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        self.url = f"http://127.0.0.1:{server.server_port}"
        env = {key: value for key, value in os.environ.items() if key != KEY_ENV}
        self.env = {**env, "DISPATCH_URL": self.url, "DISPATCH_TOKEN_FILE": "",
                    "DISPATCH_TOKEN": "stand-in-dispatch", "DISPATCH_BIN": str(executable),
                    "ARTIFACTS": str(self.directory), "TMPDIR": str(self.directory),
                    "NO_PROXY": "127.0.0.1", "no_proxy": "127.0.0.1"}

    def put(self, name, contents):
        (self.directory / f"{ISSUE}.1.{name}").write_bytes(contents)

    def index(self):
        files = {}
        for path in sorted(self.directory.glob(f"{ISSUE}.*")):
            _, number, name = path.name.split(".", 2)
            slug = name.replace(".", "-")
            file = files.setdefault(name, {"name": name, "slug": slug, "kind": "file", "versions": []})
            file["versions"].append({"number": int(number), "token": "sha256:" + hashlib.sha256(path.read_bytes()).hexdigest()})
        return list(files.values())

    def command(self, *args, expected=0):
        completed = subprocess.run([sys.executable, "quality_candidates.py", *args], env=self.env,
                                   stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=15)
        self.assertEqual(completed.returncode, expected, completed.stderr)
        self.assertEqual(self.invalid_requests, [])
        return completed

    def test_filters_shapes_and_uploads_candidates(self):
        completed = self.command("--from", DAY, "--issue", ISSUE, expected=0)
        ordered = sorted(self.records, key=lambda record: (record["searched_at"], record["id"]))
        self.assertGreater(len(self.search_queries), 1)
        self.assertEqual(self.search_pages[-1], [])
        seen = 0
        for index, (query, page) in enumerate(zip(self.search_queries, self.search_pages, strict=True)):
            self.assertEqual(query["from"], [f"{DAY}T00:00:00Z"])
            self.assertEqual(query["to"], ["2026-12-01T00:00:00Z"])
            self.assertEqual(query["caller_kind"], ["user"])
            self.assertEqual(query["limit"], ["500"])
            self.assertNotIn("offset", query)
            if index == 0:
                self.assertNotIn("after", query)
            else:
                before = ordered[seen - 1]
                self.assertEqual(query.get("after"), [f"{before['searched_at']},{before['id']}"])
            seen += len(page)
        self.assertEqual(seen, len(ordered))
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
        expected_keys = ["id", "part", "text", "cut", "class", "filters", "caller", "held_out", "unreadable", "opened",
                         "asked_at", "source"]
        self.assertTrue(any(row["held_out"] for row in rows))
        self.assertTrue(any(not row["held_out"] for row in rows))
        searched_at = {record["id"]: record["searched_at"] for record in self.records}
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
            # Set version 3 records when each query was asked and where it was read from.
            self.assertEqual(row["asked_at"], searched_at[qid])
            self.assertEqual(row["source"], f"search record {qid}")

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

    def test_keeps_filters_that_change_a_search(self):
        ten_keys = [f"ACME{i}" for i in range(1, 11)]
        cases = [
            ("00000000-0000-4000-8000-000000000101", f"{DAY}T10:00:00Z",
             " 1042 ", {"number_project": "ACME"}, {"number_project": "ACME"}),
            ("00000000-0000-4000-8000-000000000102", f"{DAY}T10:01:00Z",
             "1042", {"projects": ["BETA"], "project_count": 1, "number_project": "ACME"}, {"project": "BETA"}),
            ("00000000-0000-4000-8000-000000000103", f"{DAY}T10:02:00Z",
             "0", {"number_project": "ACME"}, {}),
            ("00000000-0000-4000-8000-000000000104", f"{DAY}T10:03:00Z",
             "parcel 1042", {"number_project": "ACME"}, {}),
            ("00000000-0000-4000-8000-000000000105", f"{DAY}T10:04:00Z",
             "1042", {"projects": ["ACME", "BETA"], "project_count": 2, "number_project": "ACME"},
             {"projects": ["ACME", "BETA"], "project_count": 2}),
            ("00000000-0000-4000-8000-000000000106", f"{DAY}T10:05:00Z",
             "parcel label", {"projects": ten_keys, "project_count": 12},
             {"projects": ten_keys, "project_count": 12}),
        ]
        self.records = [
            _record(
                record_id,
                searched_at,
                words=words,
                filters=raw_filters,
                opened_hits=[{"rank": 1, "opened_at": searched_at, "kind": "issue", "id": "ACME-1"}],
            )
            for record_id, searched_at, words, raw_filters, _ in cases
        ]
        self.command("--from", DAY, "--issue", ISSUE, expected=0)
        uploaded = (self.directory / f"{ISSUE}.1.set-part-c-candidates.jsonl").read_text(encoding="utf-8")
        rows = [json.loads(line) for line in uploaded.splitlines()]
        self.assertEqual(
            {row["id"]: row["filters"] for row in rows},
            {record_id: expected_filters for record_id, _, _, _, expected_filters in cases},
        )
        self.assertEqual(len(rows), len(cases))

    def test_range_reads_each_day_from_its_own_start(self):
        next_day = "2026-12-01"
        day_one = [
            _record("00000000-0000-4000-8000-000000000201", f"{DAY}T09:00:00Z",
                    opened_hits=[{"rank": 1, "opened_at": f"{DAY}T09:00:01Z", "kind": "issue", "id": "ACME-1"}]),
            _record("00000000-0000-4000-8000-000000000202", f"{DAY}T10:00:00Z",
                    opened_hits=None),
            _record("00000000-0000-4000-8000-000000000203", f"{DAY}T11:00:00Z",
                    opened_hits=[{"rank": 1, "opened_at": f"{DAY}T11:00:01Z", "kind": "issue", "id": "ACME-2"}]),
            _record("00000000-0000-4000-8000-000000000204", f"{DAY}T12:00:00Z",
                    opened_hits=[{"rank": 1, "opened_at": f"{DAY}T12:00:01Z", "kind": "issue", "id": "ACME-3"}]),
        ]
        day_two = [
            _record("00000000-0000-4000-8000-000000000205", f"{next_day}T00:00:00Z",
                    opened_hits=[{"rank": 1, "opened_at": f"{next_day}T00:00:01Z", "kind": "issue", "id": "ACME-4"}]),
            _record("00000000-0000-4000-8000-000000000206", f"{next_day}T08:00:00Z",
                    opened_hits=[{"rank": 1, "opened_at": f"{next_day}T08:00:01Z", "kind": "issue", "id": "ACME-5"}]),
        ]
        self.records = day_one + day_two
        completed = self.command("--from", DAY, "--to", next_day, "--issue", ISSUE, expected=0)

        groups = []
        current = []
        for query, page in zip(self.search_queries, self.search_pages, strict=True):
            current.append((query, page))
            if not page:
                groups.append(current)
                current = []
        self.assertEqual(current, [])
        self.assertEqual(len(groups), 2)
        self.assertGreater(len(groups[0]), 2)

        expected_windows = [
            (f"{DAY}T00:00:00Z", f"{next_day}T00:00:00Z"),
            (f"{next_day}T00:00:00Z", "2026-12-02T00:00:00Z"),
        ]
        for group, (window_from, window_to) in zip(groups, expected_windows, strict=True):
            for index, (query, _page) in enumerate(group):
                self.assertEqual(query["from"], [window_from])
                self.assertEqual(query["to"], [window_to])
                if index == 0:
                    self.assertNotIn("after", query)
                else:
                    last = group[index - 1][1][-1]
                    self.assertEqual(query.get("after"), [f"{last['searched_at']},{last['id']}"])

        uploaded = (self.directory / f"{ISSUE}.1.set-part-c-candidates.jsonl").read_text(encoding="utf-8")
        rows = [json.loads(line) for line in uploaded.splitlines()]
        self.assertEqual(
            [row["id"] for row in rows],
            [
                "00000000-0000-4000-8000-000000000201",
                "00000000-0000-4000-8000-000000000203",
                "00000000-0000-4000-8000-000000000204",
                "00000000-0000-4000-8000-000000000205",
                "00000000-0000-4000-8000-000000000206",
            ],
        )
        day_lines = [line for line in completed.stdout.splitlines() if line.startswith((f"{DAY}:", f"{next_day}:"))]
        self.assertEqual([line.split(":", 1)[0] for line in day_lines], [DAY, next_day])

    def test_refuses_today_before_any_read_or_upload(self):
        today = datetime.now(timezone.utc).date().isoformat()
        completed = self.command("--from", today, "--issue", ISSUE, expected=2)
        self.assertIn(today, completed.stderr)
        self.assertIn("not ended", completed.stderr)
        self.assertEqual(self.reads, [])
        self.assertFalse((self.directory / "writes.jsonl").exists())
        self.assertEqual(list(self.directory.glob(f"{ISSUE}.*.set-part-c-candidates.jsonl")), [])

    def test_refuses_to_before_from_before_any_read(self):
        completed = self.command("--from", DAY, "--to", "2026-11-29", "--issue", ISSUE, expected=2)
        self.assertIn(DAY, completed.stderr)
        self.assertIn("2026-11-29", completed.stderr)
        self.assertEqual(self.reads, [])
        self.assertFalse((self.directory / "writes.jsonl").exists())
        self.assertEqual(list(self.directory.glob(f"{ISSUE}.*.set-part-c-candidates.jsonl")), [])

    def test_no_kept_row_uploads_nothing(self):
        self.records = [record for record in self.records if record["id"] in {N1_ID, N2_ID, N3_ID, N4_ID}]
        completed = self.command("--from", DAY, "--issue", ISSUE, expected=0)
        self.assertIn(
            f"0 rows kept; nothing uploaded to {ISSUE} set-part-c-candidates.jsonl",
            completed.stdout.splitlines(),
        )
        self.assertFalse((self.directory / "writes.jsonl").exists())
        self.assertEqual(list(self.directory.glob(f"{ISSUE}.*.set-part-c-candidates.jsonl")), [])

    def test_second_run_writes_next_version_on_the_one_it_read(self):
        self.command("--from", DAY, "--issue", ISSUE, expected=0)
        self.command("--from", DAY, "--issue", ISSUE, expected=0)

        versions = sorted(self.directory.glob(f"{ISSUE}.*.set-part-c-candidates.jsonl"))
        self.assertEqual([path.name for path in versions], [
            f"{ISSUE}.1.set-part-c-candidates.jsonl",
            f"{ISSUE}.2.set-part-c-candidates.jsonl",
        ])
        first_token = "sha256:" + hashlib.sha256(versions[0].read_bytes()).hexdigest()

        writes = [json.loads(line) for line in (self.directory / "writes.jsonl").read_text(encoding="utf-8").splitlines()]
        self.assertEqual(len(writes), 2)
        self.assertNotIn("--precondition-json", writes[0]["argv"])
        second_argv = writes[1]["argv"]
        self.assertIn("--precondition-json", second_argv)
        precondition = json.loads(second_argv[second_argv.index("--precondition-json") + 1])
        self.assertEqual(precondition, {"document": first_token})


if __name__ == "__main__":
    unittest.main()
