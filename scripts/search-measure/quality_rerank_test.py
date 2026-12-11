"""Exercise tuning isolation, live payloads and text-free saved answers."""

import gzip
import io
import json
import os
import subprocess
import sys
import tempfile
import threading
import unittest
from contextlib import ExitStack, redirect_stderr, redirect_stdout
from http.server import BaseHTTPRequestHandler, HTTPServer, ThreadingHTTPServer
from pathlib import Path
from unittest.mock import patch

import quality_judge
import quality_score
import score_set
from quality_dispatch import ItemReads
from quality_judge import Judge, JudgePrompt
from quality_run import read_saved_run, write_saved_run
from quality_run_test import SearchHandler
from quality_score_test import STAMP, FixtureReads, answer
from quality_set import read_set
from quality_set_test import ISSUE, ITEM, agent, data, held_out, json_lines


class CandidateMeasurementTest(unittest.TestCase):
    def test_exact_live_payload_and_sanitized_saved_answers(self):
        from quality_rerank import measurement_hook
        from quality_run import run_set
        from quality_set_test import context, header

        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        qid = next(qid for n in range(1, 30) if not held_out(qid := f"A{n:03d}"))
        private = {
            "context": "PRIVATE_CALLER_CONTEXT_SENTINEL",
            "session": "PRIVATE_SESSION_SENTINEL",
            "judge": "PRIVATE_JUDGE_CONTEXT_SENTINEL",
            "body": "PRIVATE_FULL_BODY_SENTINEL",
            "tree": "PRIVATE_SNIPPET_TREE_SENTINEL",
            "href": "https://example.invalid/PRIVATE_HREF_SENTINEL",
            "status": "PRIVATE_STATUS_SENTINEL",
            "legacy": "PRIVATE_LEGACY_TITLE_SENTINEL",
            "slug": "PRIVATE_DOCUMENT_SLUG_SENTINEL",
        }
        row = agent(qid, filters={"project": "ACME"}, pool={ITEM: 3}, opened=[ITEM], unreadable=[],
                    context={**context(), "text": private["context"], "session_id": private["session"]},
                    judge_context=private["judge"])
        payload = data(row, meta=header(2))
        query_set = read_set(payload, ISSUE)
        set_path, out = directory / "set.gz", directory / "run.gz"
        set_path.write_bytes(payload)
        bearer = directory / "bearer"
        bearer.write_text("synthetic-search-token", encoding="utf-8")
        owned_doc = "00000000-0000-0000-0000-000000000001"
        standalone_doc = "00000000-0000-0000-0000-000000000002"
        comment = "00000000-0000-0000-0000-000000000003"
        hits = [
            {"kind": "issue", "id": "ACME-1",
             "owner": {"kind": "issue", "key": "ACME-1", "title": "Parcel issue title",
                       "status": private["status"]},
             "issue": {"key": "ACME-99", "title": private["legacy"]},
             "snippet": "Parcel issue snippet", "rank": 4.25, "body": private["body"],
             "snippet_tree": {"text": private["tree"]}, "href": private["href"], "position": 99},
            {"kind": "document", "id": owned_doc,
             "owner": {"kind": "issue", "key": "ACME-2", "title": "Parcel document owner"},
             "artifact": {"name": "parcel-spec.md", "slug": private["slug"]},
             "snippet": "Owned document snippet", "rank": 3.25, "block_id": "b-owned"},
            {"kind": "document", "id": standalone_doc,
             "owner": {"kind": "document", "project": "ACME", "name": "Project parcel guide",
                       "artifact_id": standalone_doc, "slug": private["slug"]},
             "snippet": "Standalone document snippet", "rank": 2.25, "block_id": "b-standalone"},
            {"kind": "comment", "id": comment,
             "owner": {"kind": "issue", "key": "ACME-3", "title": "Parcel comment owner"},
             "snippet": "Parcel comment snippet", "rank": 1.25, "block_id": "b-comment"},
        ]
        expected_payload = [
            {"position": 0, "kind": "issue", "owner_key": "ACME-1", "owner_title": "Parcel issue title",
             "document_name": "", "snippet": "Parcel issue snippet"},
            {"position": 1, "kind": "document", "owner_key": "ACME-2", "owner_title": "Parcel document owner",
             "document_name": "parcel-spec.md", "snippet": "Owned document snippet"},
            {"position": 2, "kind": "document", "owner_key": "", "owner_title": "",
             "document_name": "Project parcel guide", "snippet": "Standalone document snippet"},
            {"position": 3, "kind": "comment", "owner_key": "ACME-3", "owner_title": "Parcel comment owner",
             "document_name": "", "snippet": "Parcel comment snippet"},
        ]
        calls = []

        def candidate(query, project, documents):
            self.assertEqual(query, "parcel delivery")
            self.assertEqual(project, "ACME")
            self.assertEqual(documents, expected_payload)
            captured = json.dumps([query, project, documents])
            for sentinel in private.values():
                self.assertNotIn(sentinel, captured)
            calls.append((query, project, documents))
            return [2, 0, 3, 1]

        server = HTTPServer(("127.0.0.1", 0), SearchHandler)
        self.addCleanup(server.server_close)
        server.requests = []
        server.answers = [(200, {"results": hits, "took_ms": 7,
                                 "caller_context": private["context"], "judge_context": private["judge"]})]
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        with patch.dict(os.environ, no_proxy="127.0.0.1"):
            live = run_set(set_path, f"http://127.0.0.1:{server.server_port}", bearer, "full", 0,
                           "candidate", out, limit=4, half="tuning", set_issue=ISSUE,
                           result_hook=measurement_hook(candidate))
        saved = read_saved_run(out, query_set=query_set)
        self.assertEqual(saved, live)
        self.assertEqual(calls, [("parcel delivery", "ACME", expected_payload)])
        self.assertEqual([line["id"] for line in saved.lines], [qid])
        self.assertEqual(set(saved.lines[0]), {"id", "requests", "results"})
        self.assertEqual(saved.lines[0]["results"], [
            {"kind": "document", "id": standalone_doc, "owner": "ACME", "rank": 1,
             "score": 2.25, "block_id": "b-standalone"},
            {"kind": "issue", "id": "ACME-1", "owner": "ACME-1", "rank": 2,
             "score": 4.25, "block_id": None},
            {"kind": "comment", "id": comment, "owner": "ACME-3", "rank": 3,
             "score": 1.25, "block_id": "b-comment"},
            {"kind": "document", "id": owned_doc, "owner": "ACME-2", "rank": 4,
             "score": 3.25, "block_id": "b-owned"},
        ])
        prepared = quality_score.prepare_rankings(query_set, {"candidate": saved})
        self.assertEqual([key for key, _ in prepared.ranked["candidate"][qid]],
                         [f"doc:{standalone_doc}", ITEM, f"comment:{comment}", f"doc:{owned_doc}"])
        raw = gzip.decompress(out.read_bytes())
        forbidden = [*private.values(), "synthetic-search-token", "parcel delivery",
                     *(hit["snippet"] for hit in hits),
                     *(hit.get("owner", {}).get("title", "") for hit in hits),
                     "parcel-spec.md", "Project parcel guide"]
        for text in filter(None, forbidden):
            self.assertNotIn(text.encode(), raw)
        self.assertEqual([(path, query) for _, path, query, *_ in server.requests],
                         [("/api/v1/search/results", {"q": ["parcel delivery"], "project": ["ACME"],
                                                       "limit": ["4"]})])
        self.assertEqual(server.answers, [])
        self.assertEqual(set_path.read_bytes(), payload)

    def test_orders_append_omissions_and_fail_open_on_invalid_positions(self):
        from quality_rerank import measurement_hook
        from quality_run import run_set

        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        qid = next(qid for n in range(1, 30) if not held_out(qid := f"A{n:03d}"))
        payload = data(agent(qid, pool={ITEM: 3}, opened=[ITEM], unreadable=[]))
        query_set = read_set(payload, ISSUE)
        set_path, bearer = directory / "set.gz", directory / "bearer"
        set_path.write_bytes(payload)
        bearer.write_text("synthetic-search-token", encoding="utf-8")
        hits = [
            {"kind": "issue", "id": f"ACME-{number}",
             "owner": {"key": f"ACME-{number}", "title": f"Parcel title {number}"},
             "snippet": f"Parcel snippet {number}", "rank": number + .25}
            for number in range(1, 5)
        ]
        cases = (
            ("complete", [3, 1, 0, 2], [3, 1, 0, 2]),
            ("partial", [2, 0], [2, 0, 1, 3]),
            ("empty", [], [0, 1, 2, 3]),
            ("duplicate", [2, 0, 2], [0, 1, 2, 3]),
            ("past_end", [2, 4, 0], [0, 1, 2, 3]),
            ("negative", [2, -1, 0], [0, 1, 2, 3]),
            ("string", [2, "1", 0], [0, 1, 2, 3]),
            ("float", [2, 1.0, 0], [0, 1, 2, 3]),
            ("true", [2, True, 0], [0, 1, 2, 3]),
            ("false", [2, False, 1], [0, 1, 2, 3]),
            ("null", [2, None, 0], [0, 1, 2, 3]),
            ("object", [2, {"position": 1}, 0], [0, 1, 2, 3]),
            ("list", [2, [1], 0], [0, 1, 2, 3]),
            ("null_order", None, [0, 1, 2, 3]),
            ("integer_order", 2, [0, 1, 2, 3]),
            ("string_order", "2013", [0, 1, 2, 3]),
            ("object_order", {"positions": [2, 0]}, [0, 1, 2, 3]),
            ("tuple_order", (2, 0), [0, 1, 2, 3]),
            ("set_order", {2, 0}, [0, 1, 2, 3]),
        )
        server = HTTPServer(("127.0.0.1", 0), SearchHandler)
        self.addCleanup(server.server_close)
        server.requests = []
        server.answers = []
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        for name, positions, expected in cases:
            with self.subTest(order=name), patch.dict(os.environ, no_proxy="127.0.0.1"):
                calls = []

                def candidate(query, project, documents):
                    self.assertIsNone(project)
                    self.assertEqual(query, "parcel delivery")
                    self.assertEqual([document["position"] for document in documents], [0, 1, 2, 3])
                    calls.append(query)
                    return positions

                server.answers = [(200, {"results": hits})]
                out = directory / f"{name}.gz"
                live = run_set(set_path, f"http://127.0.0.1:{server.server_port}", bearer, "full", 0,
                               "candidate", out, limit=4, half="tuning", set_issue=ISSUE,
                               result_hook=measurement_hook(candidate))
                saved = read_saved_run(out, query_set=query_set)
                self.assertEqual(saved, live)
                self.assertEqual(calls, ["parcel delivery"])
                self.assertEqual(saved.lines[0]["results"], [
                    {"kind": "issue", "id": f"ACME-{position + 1}", "owner": f"ACME-{position + 1}",
                     "rank": rank, "score": position + 1.25, "block_id": None}
                    for rank, position in enumerate(expected, 1)
                ])
                prepared = quality_score.prepare_rankings(query_set, {"candidate": saved})
                self.assertEqual([key for key, _ in prepared.ranked["candidate"][qid]],
                                 [f"issue:ACME-{position + 1}" for position in expected])
                self.assertEqual(server.answers, [])
        self.assertEqual([(path, query) for _, path, query, *_ in server.requests],
                         [("/api/v1/search/results", {"q": ["parcel delivery"], "limit": ["4"]})] * len(cases))
        self.assertEqual(set_path.read_bytes(), payload)

    def test_hook_runs_only_for_successful_nonempty_full_search(self):
        from quality_run import run_set

        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        qid = next(qid for n in range(1, 30) if not held_out(qid := f"A{n:03d}"))
        payload = data(agent(qid, filters={"project": "ACME"}, pool={ITEM: 3},
                             opened=[ITEM], unreadable=[]))
        query_set = read_set(payload, ISSUE)
        set_path, bearer = directory / "set.gz", directory / "bearer"
        set_path.write_bytes(payload)
        bearer.write_text("synthetic-search-token", encoding="utf-8")
        hits = [
            {"kind": "issue", "id": f"ACME-{number}",
             "owner": {"key": f"ACME-{number}", "title": f"Parcel title {number}"},
             "snippet": f"Parcel snippet {number}", "rank": number + .25,
             "block_id": f"b-{number}"}
            for number in (1, 2)
        ]
        failed_body = {"results": [hits[1]], "error": "PRIVATE_FAILED_SEARCH_BODY"}
        cases = (
            ("empty", "full", [(200, {"results": []})], [], []),
            ("missing", "full", [(200, {})], [], []),
            ("keywords", "keywords_only", [(200, {"results": hits})], [], [0, 1]),
            ("failed", "full", [(503, failed_body), (503, failed_body)], [], []),
            ("retry", "full", [(503, failed_body), (200, {"results": hits})],
             [("parcel delivery", "ACME", hits)], [1, 0]),
        )
        server = HTTPServer(("127.0.0.1", 0), SearchHandler)
        self.addCleanup(server.server_close)
        server.requests = []
        server.answers = []
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        for name, mode, answers, expected_calls, positions in cases:
            with self.subTest(search=name), patch.dict(os.environ, no_proxy="127.0.0.1"):
                calls = []

                def result_hook(query, project, results):
                    calls.append((query, project, list(results)))
                    return list(reversed(results))

                server.requests.clear()
                server.answers = list(answers)
                out = directory / f"{name}.gz"
                live = run_set(set_path, f"http://127.0.0.1:{server.server_port}", bearer, mode, 0,
                               "candidate", out, limit=2, retry_wait_s=0, half="tuning",
                               set_issue=ISSUE, result_hook=result_hook)
                saved = read_saved_run(out, query_set=query_set)
                self.assertEqual(saved, live)
                self.assertEqual(calls, expected_calls)
                self.assertEqual([line["id"] for line in saved.lines], [qid])
                self.assertEqual([request["status"] for request in saved.lines[0]["requests"]],
                                 [status for status, _ in answers])
                self.assertEqual(saved.lines[0]["results"], [
                    {"kind": "issue", "id": f"ACME-{position + 1}", "owner": f"ACME-{position + 1}",
                     "rank": rank, "score": position + 1.25, "block_id": f"b-{position + 1}"}
                    for rank, position in enumerate(positions, 1)
                ])
                expected_query = {"q": ["parcel delivery"], "project": ["ACME"], "limit": ["2"]}
                if mode == "keywords_only":
                    expected_query["keywords_only"] = ["true"]
                self.assertEqual([(path, query) for _, path, query, *_ in server.requests],
                                 [("/api/v1/search/results", expected_query)] * len(answers))
                self.assertEqual(server.answers, [])
                self.assertNotIn(b"PRIVATE_FAILED_SEARCH_BODY", gzip.decompress(out.read_bytes()))
        self.assertEqual(set_path.read_bytes(), payload)

    def test_candidate_transport_errors_restore_order_without_recording_text(self):
        import http.client
        import urllib.error

        from quality_rerank import measurement_hook
        from quality_run import run_set

        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        qid = next(qid for n in range(1, 30) if not held_out(qid := f"A{n:03d}"))
        payload = data(agent(qid, filters={"project": "ACME"}, pool={ITEM: 3},
                             opened=[ITEM], unreadable=[]))
        query_set = read_set(payload, ISSUE)
        set_path, bearer = directory / "set.gz", directory / "bearer"
        set_path.write_bytes(payload)
        bearer.write_text("synthetic-search-token", encoding="utf-8")
        private = "PRIVATE_PROVIDER_RESPONSE_SENTINEL"
        document = "00000000-0000-0000-0000-000000000001"
        hits = [
            {"kind": "issue", "id": "ACME-1", "owner": {"kind": "issue", "key": "ACME-1"},
             "issue": {"title": private}, "snippet": "Parcel snippet", "rank": 4.25},
            {"kind": "document", "id": document,
             "owner": {"kind": "issue", "key": "ACME-2", "name": private},
             "artifact": {"slug": private}, "issue": {"title": private},
             "rank": 2.25, "block_id": "b-owned"},
        ]
        errors = (
            ("timeout", TimeoutError(private)),
            ("os_error", OSError(private)),
            ("url_error", urllib.error.URLError(private)),
            ("http_error", urllib.error.HTTPError(
                f"https://example.invalid/{private}", 429, private,
                {"Authorization": private}, io.BytesIO(private.encode()))),
            ("http_exception", http.client.HTTPException(private)),
        )
        server = HTTPServer(("127.0.0.1", 0), SearchHandler)
        self.addCleanup(server.server_close)
        server.requests = []
        server.answers = []
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        for name, error in errors:
            with self.subTest(error=name), patch.dict(os.environ, no_proxy="127.0.0.1"):
                calls = []

                def candidate(query, project, documents):
                    self.assertEqual(documents, [
                        {"position": 0, "kind": "issue", "owner_key": "ACME-1", "owner_title": "",
                         "document_name": "", "snippet": "Parcel snippet"},
                        {"position": 1, "kind": "document", "owner_key": "ACME-2", "owner_title": "",
                         "document_name": "", "snippet": ""},
                    ])
                    calls.append((query, project))
                    documents.reverse()
                    raise error

                server.answers = [(200, {"results": hits, "took_ms": 7})]
                out = directory / f"{name}.gz"
                stdout, stderr = io.StringIO(), io.StringIO()
                with redirect_stdout(stdout), redirect_stderr(stderr):
                    live = run_set(set_path, f"http://127.0.0.1:{server.server_port}", bearer, "full", 0,
                                   "candidate", out, limit=2, half="tuning", set_issue=ISSUE,
                                   result_hook=measurement_hook(candidate))
                saved = read_saved_run(out, query_set=query_set)
                self.assertEqual(saved, live)
                self.assertEqual(calls, [("parcel delivery", "ACME")])
                self.assertEqual([line["id"] for line in saved.lines], [qid])
                self.assertEqual(saved.lines[0]["results"], [
                    {"kind": "issue", "id": "ACME-1", "owner": "ACME-1", "rank": 1,
                     "score": 4.25, "block_id": None},
                    {"kind": "document", "id": document, "owner": "ACME-2", "rank": 2,
                     "score": 2.25, "block_id": "b-owned"},
                ])
                self.assertEqual(len(saved.lines[0]["requests"]), 1)
                self.assertEqual(saved.lines[0]["requests"][0]["status"], 200)
                self.assertIsNone(saved.lines[0]["requests"][0]["error"])
                recorded = gzip.decompress(out.read_bytes()).decode() + stdout.getvalue() + stderr.getvalue()
                for text in (private, "parcel delivery", "Parcel snippet", "synthetic-search-token"):
                    self.assertNotIn(text, recorded)
                self.assertEqual(server.answers, [])
        self.assertEqual(len(server.requests), len(errors))
        self.assertEqual(set_path.read_bytes(), payload)

    def test_tuning_filters_before_calls_judging_sampling_and_metrics(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        tuning_ids = [qid for n in range(1, 30) if not held_out(qid := f"A{n:03d}")][:2]
        held_id = next(qid for n in range(1, 30) if held_out(qid := f"A{n:03d}"))
        sentinel_text, sentinel_item = "heldout sentinel", "issue:ACME-99"
        baseline_item = "issue:ACME-3"
        rows = [agent(qid, pool={ITEM: 3}, opened=[ITEM], unreadable=[]) for qid in tuning_ids]
        rows.append(agent(held_id, text=sentinel_text, pool={sentinel_item: 0},
                          opened=[sentinel_item], unreadable=[]))
        payload = data(*rows)
        set_path, run_path = directory / "set.gz", directory / "run.gz"
        set_path.write_bytes(payload)
        bearer = directory / "bearer"
        bearer.write_text("synthetic-search-token", encoding="utf-8")

        server = HTTPServer(("127.0.0.1", 0), SearchHandler)
        self.addCleanup(server.server_close)
        server.requests = []
        server.answers = [(200, {"results": [{"id": "ACME-1", "kind": "issue"}]}) for _ in tuning_ids]
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        completed = subprocess.run([
            sys.executable, "-B", str(Path(__file__).with_name("score_set.py")), "run",
            "--set", str(set_path), "--set-issue", ISSUE, "--half", "tuning", "--limit", "7",
            "--url", f"http://127.0.0.1:{server.server_port}", "--bearer-file", str(bearer),
            "--mode", "full", "--pace", "0", "--label", "candidate", "--out", str(run_path),
        ], capture_output=True, text=True, timeout=15, env={**os.environ, "no_proxy": "127.0.0.1"})
        self.assertEqual(completed.returncode, 0, completed.stderr)
        self.assertEqual([line["id"] for line in read_saved_run(run_path).lines], tuning_ids)
        self.assertEqual([request[2] for request in server.requests],
                         [{"q": ["parcel delivery"], "limit": ["7"]} for _ in tuning_ids])
        self.assertEqual(server.answers, [])
        self.assertEqual(set_path.read_bytes(), payload)

        # A full answer file and both baseline modes carry held-out sentinels too.
        full_path = directory / "full.gz"
        write_saved_run(full_path, {"mode": "full", "set_version": 1}, [
            *(answer(qid, ITEM) for qid in tuning_ids), answer(held_id, sentinel_item),
        ])
        baseline_path = directory / "baseline.gz"
        baseline_path.write_bytes(gzip.compress(json_lines(*(
            {"id": qid, "mode": mode, "ts": STAMP, "status": 200, "took_ms": 1,
             "degraded": None, "results": [[sentinel_item if qid == held_id else baseline_item, None]]}
            for qid in (*tuning_ids, held_id) for mode in ("full", "keywords_only")
        ))))
        primary, second = "openai/gpt-6.2-sol", "kimi-k3.1-pro"
        prompt = "## System\n```\nGrade relevance.\n```\n## User\n```\n{query} {project} {context} {item_text}\n```\n"
        judge = Judge(primary, JudgePrompt.parse(prompt))
        historical = {"query": held_id, "item": sentinel_item, "grade": 0,
                      "model": primary, "prompt": judge.prompt.hash, "at": STAMP}
        index = f"/api/v1/issues/{ISSUE}/artifacts"
        client = FixtureReads({
            index: [{"kind": "doc", "name": "judge-prompt.md", "id": "rubric"},
                    {"kind": "file", "name": judge.filename, "slug": "primary-grades",
                     "versions": [{"number": 1, "token": "synthetic-version"}]}],
            "/api/v1/artifacts/rubric/text": {"markdown": prompt},
            f"{index}/primary-grades/versions/1": json_lines(historical),
            "/api/v1/issues/ACME-1": {"key": "ACME-1", "status": "todo", "title": "Parcel"},
            "/api/v1/issues/ACME-3": {"key": "ACME-3", "status": "todo", "title": "Parcel baseline"},
        })
        sample_path = directory / "sample.jsonl"
        sample_path.write_bytes(json_lines(
            {"pair": f"{tuning_ids[0]}|{ITEM}", "score": 3, "model": second},
            {"pair": f"{held_id}|{sentinel_item}", "score": 0, "model": second},
        ))
        calls, writes = [], {}
        test = self

        class Gateway(BaseHTTPRequestHandler):
            def log_message(self, *_args):
                pass

            def do_POST(self):
                request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
                calls.append(request)
                content = request["messages"][1]["content"]
                if sentinel_text in content or "ACME-99" in content:
                    self.send_response(400)
                    self.end_headers()
                    return
                body = json.dumps({"choices": [{"message": {"content": '{"score": 2}'}}]}).encode()
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        gateway = ThreadingHTTPServer(("127.0.0.1", 0), Gateway)
        self.addCleanup(gateway.server_close)
        gateway_thread = threading.Thread(target=gateway.serve_forever, kwargs={"poll_interval": .02})
        gateway_thread.start()
        self.addCleanup(gateway_thread.join)
        self.addCleanup(gateway.shutdown)

        class HeldOutSentinel:
            id = held_id
            held_out = True

            def __getattr__(self, name):
                raise AssertionError(f"held-out query reached {name}")

        def validated_set(raw, issue):
            query_set = read_set(raw, issue)
            query_set.queries = [HeldOutSentinel() if query.id == held_id else query for query in query_set.queries]
            return query_set

        class FaultingItems(ItemReads):
            def owner(self, key):
                test.assertNotEqual(key, sentinel_item, "held-out owner resolution")
                return super().owner(key)

            def text(self, key, **kwargs):
                test.assertNotEqual(key, sentinel_item, "held-out judge item resolution")
                return super().text(key, **kwargs)

        def no_held_pairs(pairs):
            self.assertFalse(any(pair[0] == held_id for pair in pairs), "held-out candidate/sample/grade")
            return pairs

        sample_pairs = quality_judge._sample_pairs
        kappa = quality_judge.kappa_text
        metric = quality_score._ndcg
        prepare = score_set.prepare_rankings
        summarize = quality_score._summarize

        def checked_sample(pool):
            return sample_pairs(no_held_pairs(pool))

        def checked_kappa(first, other):
            return kappa(no_held_pairs(first), no_held_pairs(other))

        def checked_metric(ranked, pool):
            self.assertNotIn(sentinel_item, pool, "held-out per-query metric")
            return metric(ranked, pool)

        def checked_prepare(query_set, runs, **kwargs):
            self.assertNotIn(held_id, [line["id"] for run in runs.values() for line in run.lines])
            prepared = prepare(query_set, runs, **kwargs)
            no_held_pairs(prepared.candidates())
            return prepared

        def checked_summary(query_set, per_query, seed, **kwargs):
            self.assertNotIn(held_id, per_query, "held-out per-query summary")
            groups = summarize(query_set, per_query, seed, **kwargs)
            self.assertTrue(groups)
            self.assertEqual({group[2] for group in groups}, {"tuning"})
            return groups

        def save_judgments(issue, name, path, **kwargs):
            self.assertEqual(issue, ISSUE)
            writes[name] = [json.loads(line) for line in path.read_text().splitlines()]

        options = ["score", "--set-issue", ISSUE, "--set-file", str(set_path), "--sample", str(sample_path),
                   "--half", "tuning", "--no-save", "--cache", str(directory / "cache")]
        with ExitStack() as stack:
            stack.enter_context(patch("score_set.ReadOnlyDispatch", return_value=client))
            stack.enter_context(patch("score_set.reference_tree", return_value={"ACME-40"}))
            stack.enter_context(patch("score_set.read_set", side_effect=validated_set))
            stack.enter_context(patch("score_set.ItemReads", FaultingItems))
            stack.enter_context(patch("score_set.prepare_rankings", side_effect=checked_prepare))
            stack.enter_context(patch("quality_score.prepare_rankings", side_effect=checked_prepare))
            stack.enter_context(patch("quality_judge._sample_pairs", side_effect=checked_sample))
            stack.enter_context(patch("quality_judge.kappa_text", side_effect=checked_kappa))
            stack.enter_context(patch("quality_score._ndcg", side_effect=checked_metric))
            stack.enter_context(patch("quality_score._summarize", side_effect=checked_summary))
            stack.enter_context(patch("quality_judge.write_artifact", side_effect=save_judgments))
            stack.enter_context(patch.dict(os.environ, SYNTHETIC_JUDGE_KEY="synthetic-key", no_proxy="127.0.0.1"))
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                status = score_set.main([
                    *options, "--run", f"candidate={full_path}", "--baseline", str(baseline_path),
                    "--compare", "baseline-full", "candidate", "--judge-model", primary, "--second-judge", second,
                    "--model-under-test", "claude-opus-5-5", "--gateway-key-env", "SYNTHETIC_JUDGE_KEY",
                    "--gateway-url", f"http://127.0.0.1:{gateway.server_port}", "--judge-workers", "1",
                ])
            self.assertEqual(status, 0, err.getvalue())
            self.assertEqual({call["model"] for call in calls}, {primary, second})
            self.assertEqual(len(calls), len(tuning_ids) * 3)
            self.assertIn(historical, writes[judge.filename], "authoritative held-out history was erased")
            self.assertTrue(any(row["item"] == baseline_item for row in writes[judge.filename]))
            self.assertIn(f"over {len(tuning_ids)} pairs", out.getvalue())
            self.assertNotIn("held-out", out.getvalue())
            self.assertNotIn(" whole:", out.getvalue())
            self.assertNotIn(held_id, out.getvalue())
            self.assertNotIn("/api/v1/issues/ACME-99", client.paths)

            # The no-call path reuses a stored sample, but never its held-out pair.
            calls.clear()
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                status = score_set.main([*options, "--run", f"candidate={run_path}", "--no-judge",
                                         "--second-judge", second, "--model-under-test", "none"])
            self.assertEqual(status, 0, err.getvalue())
            self.assertEqual(calls, [])
            self.assertIn("over 1 pairs", out.getvalue())
            self.assertNotIn("held-out", out.getvalue())
            self.assertNotIn(" whole:", out.getvalue())
        self.assertEqual(set_path.read_bytes(), payload)
