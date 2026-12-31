"""Exercise live payloads and text-free saved answers."""

import gzip
import io
import json
import os
import tempfile
import threading
import unittest
from contextlib import redirect_stderr, redirect_stdout
from http.server import HTTPServer
from pathlib import Path
from unittest.mock import patch

from measure_test import FakeClock

import quality_score
from quality_run import read_saved_run, write_saved_run
from quality_run_test import SearchHandler
from quality_set import read_set
from quality_set_test import ISSUE, ITEM, agent, data, header, held_out

MEASUREMENT = {"model": "synthetic-model", "deployment": "synthetic-deployment", "timeout_ms": 60000}


class CandidateMeasurementTest(unittest.TestCase):
    def _search_server(self, answers):
        """Serve SearchHandler on 127.0.0.1 with answers until the test ends."""
        server = HTTPServer(("127.0.0.1", 0), SearchHandler)
        self.addCleanup(server.server_close)
        server.requests, server.answers = [], answers
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        return server

    def test_tuning_filters_before_calls_judging_sampling_and_metrics(self):
        import quality_judge
        import score_set
        from quality_judge_test import OTHER_MODEL, PROMPT
        from quality_rerank import measurement_hook
        from quality_run import run_set
        from quality_score_test import answer
        from stand_in_dispatch import V2Reads, file_path, file_row

        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        tuning = next(qid for n in range(30) if not held_out(qid := f"A{n:03d}"))
        held = next(qid for n in range(30) if held_out(qid := f"A{n:03d}"))
        held_text, held_item = "held out parcel sentinel", "issue:ACME-99"
        payload = data(agent(tuning, pool={ITEM: 3}, opened=[ITEM], unreadable=[]),
                       agent(held, text=held_text, pool={held_item: 0}, opened=[held_item], unreadable=[]))
        source, captured, mixed, bearer = (directory / name for name in ("set.gz", "capture.gz", "mixed.gz", "token"))
        source.write_bytes(payload)
        bearer.write_text("synthetic-token", encoding="utf-8")
        hits = [{"id": "ACME-1", "kind": "issue"}, {"id": "ACME-2", "kind": "issue"}]
        server = self._search_server([(200, {"items": hits}), (200, {"items": hits})])
        candidate_queries = []

        def candidate(query, project, documents):
            candidate_queries.append(query)
            return [1, 0]

        with patch.dict(os.environ, no_proxy="127.0.0.1"):
            run_set(source, f"http://127.0.0.1:{server.server_port}", bearer, "full", 0, "candidate",
                    captured, half="tuning", set_issue=ISSUE, result_hook=measurement_hook(candidate, **MEASUREMENT))
        self.assertEqual(candidate_queries, ["parcel delivery"])
        self.assertEqual([row[2]["q"] for row in server.requests], [["parcel delivery"]])
        run = read_saved_run(captured)
        self.assertEqual([row["id"] for row in run.lines], [tuning])
        self.assertEqual([row["id"] for row in run.lines[0]["results"]], ["ACME-2", "ACME-1"])
        write_saved_run(mixed, run.header, [*run.lines, answer(held, held_item)])
        client = V2Reads({
            f"/api/v2/issues/{ISSUE}/artifacts": [
                {"kind": "doc", "name": "judge-prompt.md", "id": "rubric"},
                file_row(ISSUE, "set-v1-jsonl-gz", name="set-v1.jsonl.gz"),
            ],
            file_path(ISSUE, "set-v1-jsonl-gz"): payload,
            "/api/v2/artifacts/rubric": {"markdown": PROMPT},
            "/api/v2/issues/INFRA-4896": {"children": []},
            "/api/v2/issues/ACME-1": {"status": "todo", "title": "Parcel"},
            "/api/v2/issues/ACME-2": {"status": "todo", "title": "Another parcel"},
            "/api/v2/issues/ACME-99": {"status": "todo", "title": "Held out item"},
        })
        second = "kimi-k3.1-pro"
        graded = []

        def fake_grade(judge, prompt, *_):
            graded.append((judge.model, prompt))
            return {"grade": 3}, 1

        sample_pairs, summarize = quality_judge._sample_pairs, quality_score._summarize

        def sample(pool):
            self.assertEqual(set(pool), {(tuning, ITEM)})
            return sample_pairs(pool)

        def metrics(query_set, per_query, *args, **kwargs):
            self.assertEqual(set(per_query), {tuning})
            return summarize(query_set, per_query, *args, **kwargs)

        out, err = io.StringIO(), io.StringIO()
        with (patch("score_set.ReadOnlyDispatch", return_value=client),
              patch("quality_judge._gateway_grade", side_effect=fake_grade),
              patch("quality_judge._sample_pairs", side_effect=sample),
              patch("quality_score._summarize", side_effect=metrics),
              redirect_stdout(out), redirect_stderr(err)):
            status = score_set.main([
                "score", "--set-version", "1", "--set-issue", ISSUE, "--half", "tuning",
                "--run", f"candidate={mixed}", "--judge-model", OTHER_MODEL, "--second-judge", second,
                "--model-under-test", "claude-opus-5-5", "--gateway-url", "http://127.0.0.1:1",
                "--gateway-token-file", str(bearer), "--cache", str(directory / "cache"), "--no-save",
            ])
        self.assertEqual(status, 0, err.getvalue())
        self.assertCountEqual([judge for judge, _ in graded], [OTHER_MODEL, OTHER_MODEL, second])
        self.assertNotIn(held_text, str(graded))
        self.assertNotIn("ACME-99", str(graded))
        self.assertIn("over 1 pairs", out.getvalue())
        self.assertIn("nDCG@10", out.getvalue())
        self.assertNotIn("held-out", out.getvalue())
        self.assertEqual(source.read_bytes(), payload)

    def _measured_run(self, cases, *, timeout_ms=1000):
        from quality_rerank import measurement_hook
        from quality_run import run_set

        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        qids = [qid for n in range(1, 1000) if not held_out(qid := f"A{n:03d}")][:len(cases)]
        payload = data(*(agent(qid, text="PRIVATE_QUERY_SENTINEL", pool={ITEM: 3},
                               opened=[ITEM], unreadable=[], **{"class": "exact"}) for qid in qids))
        query_set = read_set(payload, ISSUE)
        set_path, bearer, out = directory / "set.gz", directory / "bearer", directory / "run.gz"
        set_path.write_bytes(payload)
        bearer.write_text("PRIVATE_CREDENTIAL_SENTINEL", encoding="utf-8")
        hits = [{"kind": "issue", "id": f"ACME-{number}", "rank": number,
                 "owner": {"key": f"ACME-{number}", "title": "PRIVATE_TITLE_SENTINEL"},
                 "snippet": "PRIVATE_SNIPPET_SENTINEL"} for number in (1, 2, 3)]
        server = self._search_server([(200, {"items": hits}) for _ in cases])
        clock, calls = FakeClock(), []
        attempts = iter(cases)

        def candidate(query, project, documents):
            seconds, answer = next(attempts)
            calls.append(len(documents))
            clock.sleep(seconds)
            if isinstance(answer, Exception):
                raise answer
            return answer

        hook = measurement_hook(candidate, model="synthetic-model", deployment="synthetic-deployment",
                                timeout_ms=timeout_ms, billing_unit="search_unit", clock=clock.monotonic)
        with patch.dict(os.environ, no_proxy="127.0.0.1"):
            live = run_set(set_path, f"http://127.0.0.1:{server.server_port}", bearer, "full", 0,
                           "candidate", out, limit=3, half="tuning", set_issue=ISSUE, result_hook=hook)
        saved = read_saved_run(out, query_set=query_set)
        self.assertEqual(saved, live)
        self.assertEqual(calls, [3] * len(cases))
        self.assertEqual(len(server.requests), len(cases))
        self.assertEqual(server.answers, [])
        self.assertEqual(set_path.read_bytes(), payload)
        for sentinel in ("PRIVATE_QUERY_SENTINEL", "PRIVATE_CREDENTIAL_SENTINEL",
                         "PRIVATE_TITLE_SENTINEL", "PRIVATE_SNIPPET_SENTINEL"):
            self.assertNotIn(sentinel.encode(), gzip.decompress(out.read_bytes()))
        return saved, out, calls

    def test_timeout_errors_and_usage_survive_replay(self):
        import urllib.error

        from quality_rerank import CandidateAnswer, replay_timeout, timing_summary
        from quality_run import RunRefused

        private = "PRIVATE_PROVIDER_SECRET_SENTINEL"
        saved, out, calls = self._measured_run([
            (.125, CandidateAnswer([2, 0], {"billed_units": 2, "input_tokens": 100,
                                          "output_tokens": 20, private: private}, 1, 200)),
            (.75, CandidateAnswer([2, 0], {"billed_units": 4}, 2, 200)),
            (.5, TimeoutError(private)),
            (.25, OSError(private)),
            (.25, CandidateAnswer([2, 2], {"billed_units": 6}, 1, 200)),
            (.125, urllib.error.HTTPError(f"https://example.invalid/{private}", 429, private,
                                          {"Authorization": private}, io.BytesIO(private.encode()))),
            (.25, CandidateAnswer([2, 0], {"billed_units": 8}, 1, 503)),
            (.125, RuntimeError(private)),
            (1.25, CandidateAnswer([2, 0], {"billed_units": 10}, 1, 200)),
        ])
        receipts = [line["requests"][0]["candidate"] for line in saved.lines]
        self.assertEqual([receipt["outcome"] for receipt in receipts],
                         ["ok", "ok", "timeout", "transport_error", "invalid_order",
                          "http_error", "http_error", "candidate_error", "timeout"])
        self.assertEqual([receipt["wall_ms"] for receipt in receipts],
                         [125, 750, 500, 250, 250, 125, 250, 125, 1250])
        self.assertEqual([receipt["http_class"] for receipt in receipts],
                         ["2xx", "2xx", None, None, "2xx", "4xx", "5xx", None, "2xx"])
        self.assertEqual(receipts[0]["usage"], {"billed_units": 2, "input_tokens": 100, "output_tokens": 20})
        self.assertEqual([receipt["error_class"] for receipt in receipts],
                         [None, None, "timeout", "transport", "invalid_order", "http", "http", "candidate", None])
        self.assertEqual([receipt["positions"] for receipt in receipts],
                         [[2, 0, 1], [2, 0, 1], *([[0, 1, 2]] * 7)])
        fused = ["ACME-1", "ACME-2", "ACME-3"]
        self.assertEqual([[hit["id"] for hit in line["results"]] for line in saved.lines],
                         [["ACME-3", "ACME-1", "ACME-2"]] * 2 + [fused] * 7)
        self.assertEqual(timing_summary(saved), {
            "attempts": 9, "successful_uncapped": 2, "censored": 2, "capture_bounds_ms": [1000],
            "outcomes": {"candidate_error": 1, "http_error": 2, "invalid_order": 1,
                         "ok": 2, "timeout": 2, "transport_error": 1},
            "complete": False, "p95_ms": None,
        })
        replayed = replay_timeout(saved, 500)
        replay_path = out.with_name("replayed.gz")
        write_saved_run(replay_path, replayed.header, replayed.lines)
        replayed = read_saved_run(replay_path)
        self.assertEqual([[hit["id"] for hit in line["results"]] for line in replayed.lines],
                         [["ACME-3", "ACME-1", "ACME-2"]] + [fused] * 8)
        for before, line in zip(receipts, replayed.lines):
            after = line["requests"][0]["candidate"]
            self.assertEqual({key: after[key] for key in before}, before)
            self.assertEqual([hit["rank"] for hit in line["results"]], [1, 2, 3])
            self.assertEqual(after["replay"]["timeout_ms"], 500)
        self.assertEqual([line["requests"][0]["candidate"]["replay"]["outcome"] for line in replayed.lines],
                         ["ok", "timeout", "timeout", "transport_error", "invalid_order",
                          "http_error", "http_error", "candidate_error", "timeout"])
        self.assertEqual(timing_summary(replayed), timing_summary(saved))
        self.assertEqual(calls, [3] * 9, "timeout replay called the candidate")
        self.assertEqual(read_saved_run(out), saved, "replay changed the measured run")
        self.assertNotIn(private.encode(), gzip.decompress(replay_path.read_bytes()))
        with self.assertRaises(RunRefused):
            replay_timeout(saved, 1001)
        with self.assertRaises(RunRefused):
            replay_timeout(replayed, 250)

        complete, _, _ = self._measured_run([((number + 1) / 32, [2, 0]) for number in range(21)])

        self.assertEqual(timing_summary(complete), {
            "attempts": 21, "successful_uncapped": 21, "censored": 0, "capture_bounds_ms": [1000],
            "outcomes": {"ok": 21}, "complete": True, "p95_ms": 625,
        })
        failed, _, _ = self._measured_run([(.125, OSError(private))])
        self.assertEqual(timing_summary(failed), {
            "attempts": 1, "successful_uncapped": 0, "censored": 0, "capture_bounds_ms": [1000],
            "outcomes": {"transport_error": 1}, "complete": False, "p95_ms": None,
        })

    def test_receipts_include_vector_set_and_all_step_times(self):
        from quality_rerank import replay_timeout, search_receipt
        from quality_run import RunRefused

        private = "PRIVATE_SEARCH_RECORD_SENTINEL"
        steps = [
            {"name": "keys", "us": 5, "outcome": "ok"},
            {"name": "numnode", "us": 7, "outcome": "ok"},
            {"name": "embed", "us": 100, "outcome": "ok"},
            {"name": "statement", "us": 500, "outcome": "timed_out"},
            {"name": "keyword_fallback", "us": 200, "outcome": "ok"},
            {"name": "rarest_words", "us": 11, "outcome": "ok"},
            {"name": "broadened_statement", "us": 150, "outcome": "ok"},
            {"name": "post_marks", "us": 13, "outcome": "ok"},
            {"name": "asks_at_cut", "us": 17, "outcome": "ok"},
            {"name": "display", "us": 19, "outcome": "ok"},
        ]
        record = {
            "id": "00000000-0000-0000-0000-000000000001", "embedder": "synthetic-vector-set",
            "text_version": 7, "steps": [dict(step, private=private) for step in steps],
            "total_us": 1200, "embed_us": 100, "less_embed_us": 1100,
            "pipeline_version": "synthetic-pipeline-v1", "status": "ok", "http_status": 200,
            "words": private, "caller_id": private, "caller_kind": private, "client": private,
            "filters": {"project": private}, "results": [{"title": private}], "opened_hits": [private],
        }
        saved, out, _ = self._measured_run([(.125, [2, 0])])
        saved.lines[0]["requests"][0]["search_record"] = search_receipt(record)
        write_saved_run(out, saved.header, saved.lines)
        saved = read_saved_run(out)
        replayed = replay_timeout(saved, 500)
        replay_path = out.with_name("search-replay.gz")
        write_saved_run(replay_path, replayed.header, replayed.lines)
        receipt = read_saved_run(replay_path).lines[0]["requests"][0]["search_record"]
        self.assertEqual(receipt, {
            "id": "00000000-0000-0000-0000-000000000001", "embedder": "synthetic-vector-set",
            "text_version": 7, "steps": steps, "total_us": 1200, "embed_us": 100,
            "less_embed_us": 1100, "pipeline_version": "synthetic-pipeline-v1",
            "status": "ok", "http_status": 200,
        })
        self.assertEqual(sum(step["us"] for step in receipt["steps"]), 1022)
        self.assertEqual(receipt["total_us"] - receipt["embed_us"], receipt["less_embed_us"])
        self.assertNotIn(private.encode(), gzip.decompress(replay_path.read_bytes()))
        for invalid in (-1, True, float("nan"), float("inf")):
            with self.subTest(step_time=invalid), self.assertRaises(RunRefused):
                search_receipt(dict(record, steps=[dict(steps[0], us=invalid)]))

    def test_capture_records_status_timing_without_credentials(self):
        import urllib.error

        from quality_rerank import CandidateAnswer, capture, measurement_hook
        from quality_run import RunRefused

        private = "PRIVATE_CAPTURE_CREDENTIAL_SENTINEL"
        clock, calls = FakeClock(), []

        def transport():

            headers, endpoint = {"Authorization": private}, f"https://example.invalid/{private}"
            calls.append((headers, endpoint))
            clock.sleep(.25)
            return 429, {private: private, "results": [{"index": 1, "text": private}]}

        options = {"model": "synthetic-model", "deployment": "synthetic-deployment",
                   "timeout_ms": 1000, "clock": clock.monotonic}
        receipt = capture(transport, **options)
        self.assertEqual(receipt, {
            "model": "synthetic-model", "deployment": "synthetic-deployment", "timeout_ms": 1000,
            "wall_ms": 250, "http_status": 429, "http_class": "4xx", "outcome": "http_error",
            "error_class": "http", "censored": False, "usage": {}, "request_count": None,
            "response_shape": {"type": "object", "items": [
                {"type": "array", "items": [{"type": "object", "items": [
                    {"type": "number"}, {"type": "string"}]}]}, {"type": "string"}]},
        })
        self.assertEqual(len(calls), 1)
        self.assertNotIn(private, json.dumps(receipt))
        for error, outcome, status, elapsed in (
            (TimeoutError(private), "timeout", None, 125),
            (OSError(private), "transport_error", None, 125),
            (urllib.error.HTTPError(f"https://example.invalid/{private}", 503, private,
                                    {"Authorization": private}, io.BytesIO(private.encode())),
             "http_error", 503, 125),


            (urllib.error.HTTPError(f"https://example.invalid/{private}", 999, private,
                                    {"Authorization": private}, io.BytesIO(private.encode())),
             "http_error", None, 125),
        ):
            def fault():
                clock.sleep(.125)
                raise error

            failed = capture(fault, **options)
            self.assertEqual((failed["outcome"], failed["http_status"], failed["wall_ms"],
                              failed["censored"], failed["response_shape"]),
                             (outcome, status, elapsed, outcome == "timeout", None))
            self.assertNotIn(private, json.dumps(failed))
        for invalid in (0, -1, True, float("nan"), float("inf")):
            with self.subTest(timeout=invalid), self.assertRaises(RunRefused):
                capture(transport, **(options | {"timeout_ms": invalid}))
        for field in ("billed_units", "request_count"):
            for invalid in (-1, True, float("nan"), float("inf")):
                def malformed(_query, _project, _documents):
                    return CandidateAnswer([1], {field: invalid} if field == "billed_units" else {},
                                           invalid if field == "request_count" else 1, 200)

                hook = measurement_hook(malformed, **options)
                results, failed = hook("PRIVATE_QUERY", None, [{"kind": "issue"}, {"kind": "issue"}])
                self.assertEqual((failed["outcome"], failed["usage"], failed["positions"]),
                                 ("invalid_response", {}, [0, 1]))
                self.assertEqual(results, [{"kind": "issue"}, {"kind": "issue"}])

        def partially_malformed(_query, _project, _documents):
            return CandidateAnswer([1], {"billed_units": 3, "total_tokens": float("nan")}, 2, 429)

        hook = measurement_hook(partially_malformed, **options)
        _, failed = hook("PRIVATE_QUERY", None, [{"kind": "issue"}, {"kind": "issue"}])
        self.assertEqual((failed["outcome"], failed["usage"], failed["request_count"],
                          failed["http_status"], failed["http_class"], failed["positions"]),
                         ("invalid_response", {"billed_units": 3}, 2, 429, "4xx", [0, 1]))
        with self.assertRaises(RunRefused):
            capture(lambda: (200, {}), **(options | {"clock": iter((1, 0)).__next__}))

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

        server = self._search_server([(200, {"items": hits, "took_ms": 7, "caller_context": private["context"],
                                             "judge_context": private["judge"]})])
        with patch.dict(os.environ, no_proxy="127.0.0.1"):
            live = run_set(set_path, f"http://127.0.0.1:{server.server_port}", bearer, "full", 0,
                           "candidate", out, limit=4, half="tuning", set_issue=ISSUE,
                           result_hook=measurement_hook(candidate, **MEASUREMENT))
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
                         [("/api/v2/search-results", {"q": ["parcel delivery"], "project": ["ACME"],
                                                       "limit": ["4"]})])
        self.assertEqual(server.answers, [])
        self.assertEqual(set_path.read_bytes(), payload)

    def test_hook_runs_only_for_successful_nonempty_full_search(self):
        from quality_run import RunRefused, run_set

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
        failed_body = {"items": [hits[1]], "error": "PRIVATE_FAILED_SEARCH_BODY"}
        cases = (
            ("empty", "full", [(200, {"items": []})], [], []),
            ("keywords", "keywords_only", [(200, {"items": hits})], [], [0, 1]),
            ("failed", "full", [(503, failed_body), (503, failed_body)], [], []),
            ("retry", "full", [(503, failed_body), (200, {"items": hits})],
             [("parcel delivery", "ACME", hits)], [1, 0]),
        )
        server = self._search_server([])
        for name, mode, answers, expected_calls, positions in cases:
            with self.subTest(search=name), patch.dict(os.environ, no_proxy="127.0.0.1"):
                calls = []

                def result_hook(query, project, results):
                    calls.append((query, project, list(results)))
                    return list(reversed(results)), None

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
                                 [("/api/v2/search-results", expected_query)] * len(answers))
                self.assertEqual(server.answers, [])
                self.assertNotIn(b"PRIVATE_FAILED_SEARCH_BODY", gzip.decompress(out.read_bytes()))
        for body in ({}, {"items": None}, {"items": {}}):
            with self.subTest(body=body), patch.dict(os.environ, no_proxy="127.0.0.1"):
                server.answers = [(200, body)]
                out = directory / "refused.gz"
                with self.assertRaisesRegex(RunRefused, "search answered 200 without a list of items"):
                    run_set(set_path, f"http://127.0.0.1:{server.server_port}", bearer, "full", 0, "candidate", out,
                            limit=2, retry_wait_s=0, half="tuning", set_issue=ISSUE)
                self.assertFalse(out.exists())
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
        server = self._search_server([])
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

                server.answers = [(200, {"items": hits, "took_ms": 7})]
                out = directory / f"{name}.gz"
                stdout, stderr = io.StringIO(), io.StringIO()
                with redirect_stdout(stdout), redirect_stderr(stderr):
                    live = run_set(set_path, f"http://127.0.0.1:{server.server_port}", bearer, "full", 0,
                                   "candidate", out, limit=2, half="tuning", set_issue=ISSUE,
                                   result_hook=measurement_hook(candidate, **MEASUREMENT))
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

