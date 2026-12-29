"""Check production credential refusal and search pacing."""

import io
import os
import tempfile
import threading
import unittest
from contextlib import redirect_stderr, redirect_stdout
from http.server import HTTPServer
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from dispatch_read import SEARCH_USER_AGENT
from quality_judge_test import PROMPT, SET_MODEL
from quality_run import MODES, RunRefused, read_saved_run, write_saved_run
from quality_run_test import SearchHandler, write_rows
from quality_score_test import FixtureReads, answer, request
from quality_set import REFERENCE_SET_ISSUE
from quality_set_test import ISSUE, ITEM, agent, context, data, header, person, sourced
from score_set import main

CUT = "2026-11-23T21:57:00+01:00"


def baseline_row(qid, mode, *keys):
    return {"id": qid, "mode": mode, "ts": CUT, "status": 200, "took_ms": 1, "degraded": None,
            "results": [(key, key.split(":", 1)[1] if key.startswith("issue:") else None) for key in keys]}


class OutcomeTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.set_file = self.directory / "set.gz"
        self.set_file.write_bytes(data(agent()))
        self.artifacts = f"/api/v1/issues/{ISSUE}/artifacts"
        self.client = FixtureReads({})

    def invoke(self, args, expected=0):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            status = main(args)
        self.assertEqual(status, expected, err.getvalue())
        return out.getvalue(), err.getvalue()

    def test_production_refuses_bad_gateway_settings_before_search_or_write(self):
        slug = "set-v1-jsonl-gz"
        self.client.routes.update({
            self.artifacts: [
                {"kind": "file", "slug": slug, "versions": [{"number": 1}]},
                {"kind": "doc", "name": "judge-prompt.md", "id": "rubric"},
            ],
            f"{self.artifacts}/{slug}/versions/1": self.set_file.read_bytes(),
            "/api/v1/artifacts/rubric/text": {"markdown": PROMPT},
        })
        bearer = self.directory / "bearer"
        bearer.write_text("stand-in-token\n", encoding="utf-8")
        missing = self.directory / "missing-gateway-token"
        for gateway_env, message in (
            ({"ANTHROPIC_BASE_URL": "https://example.invalid"},
             f"--gateway-token-file: cannot read bearer file {missing}"),
        ):
            env = dict(gateway_env, DISPATCH_URL="https://example.invalid",
                       DISPATCH_TOKEN_FILE=str(bearer))
            with (self.subTest(gateway_env=tuple(gateway_env)), patch.dict(os.environ, env, clear=True),
                  patch("score_set.ReadOnlyDispatch", return_value=self.client),
                  patch("score_set.run_set", side_effect=RunRefused("unexpected search")) as search,
                  patch("score_set.write_artifact") as write):
                out, err = self.invoke(["production", "--set-issue", ISSUE, "--model-under-test", "none",
                                        "--gateway-token-file", str(missing)], expected=1)
                search.assert_not_called()
                write.assert_not_called()
                self.assertEqual(out, "")
                self.assertEqual(err, message + "\n")


    def test_v3_outcome_counts_held_out_failures_without_showing_request_details(self):
        qid = "P003"
        row = person(qid)
        self.assertTrue(row["held_out"])
        self.client.routes[self.artifacts] = [
            {"kind": "file", "slug": f"set-v{version}-jsonl-gz", "versions": [{"number": 1}]}
            for version in (1, 3)
        ] + [{"kind": "doc", "name": "judge-prompt.md", "id": "rubric"}]
        self.client.routes.update({
            f"{self.artifacts}/set-v1-jsonl-gz/versions/1": data(row),
            f"{self.artifacts}/set-v3-jsonl-gz/versions/1": data(sourced(row), meta=header(3)),
            "/api/v1/artifacts/rubric/text": {"markdown": PROMPT},
            f"/api/v1/issues/{REFERENCE_SET_ISSUE}": {"children": []},
            "/api/v1/issues/ACME-1": {
                "status": "todo", "title": "Parcel label", "created_at": "2026-11-01T00:00:00Z"},
        })
        baseline = self.directory / "baseline.gz"
        write_rows(baseline, {**baseline_row(qid, "full"), "status": 503},
                   baseline_row(qid, "full_rerun", ITEM), baseline_row(qid, "keywords_only", ITEM))
        full, keywords = self.directory / "full.gz", self.directory / "keywords.gz"
        hidden = "synthetic private request wording"
        write_saved_run(full, {"mode": "full", "set_version": 3},
                        [answer(qid, requests=[request(status=503) | {"error": hidden}])])
        write_saved_run(keywords, {"mode": "keywords_only", "set_version": 3}, [answer(qid, ITEM)])
        with (patch("score_set.ReadOnlyDispatch", return_value=self.client),
              patch("score_set.write_artifact") as upload):
            out, err = self.invoke(["outcome", "--set-issue", ISSUE, "--baseline", str(baseline),
                                    "--later-full", str(full), "--later-keywords", str(keywords),
                                    "--cache", str(self.directory / "cache"), "--model-under-test", "none",
                                    "--no-judge"])
        self.assertEqual(err, "")
        self.assertIn("Baseline full_rerun used, held-out: 1", out)
        self.assertIn("later failed queries, held-out: 1", out)
        self.assertIn("nDCG@10: baseline 1.00 (n=1), later 0.00 (n=1)", out)
        self.assertNotIn(qid, out + err)
        self.assertNotIn(hidden, out + err)
        upload.assert_not_called()

    def test_production_paces_search_modes_and_publishes_each_report_once(self):
        good = "issue:ACME-1"
        qid = "A052"
        slug = "set-v2-jsonl-gz"
        row = dict(agent(qid, pool={good: 2}), context=context())
        self.client.routes.update({
            self.artifacts: [
                {"kind": "file", "slug": slug, "versions": [{"number": 1}]},
                {"kind": "doc", "name": "judge-prompt.md", "id": "rubric"},
            ],
            f"{self.artifacts}/{slug}/versions/1": data(
                row, meta={**header(2, frozen=True), "judge_model": SET_MODEL}),
            "/api/v1/artifacts/rubric/text": {"markdown": PROMPT},
            f"/api/v1/issues/{REFERENCE_SET_ISSUE}": {"children": []},
            "/api/v1/issues/ACME-1": {
                "status": "todo", "title": "Parcel label", "created_at": "2026-11-01T00:00:00Z"},
        })
        baseline = self.directory / "one.gz"
        write_rows(baseline, *(baseline_row(qid, mode, good) for mode in MODES))
        server = HTTPServer(("127.0.0.1", 0), SearchHandler)
        self.addCleanup(server.server_close)
        server.requests = []
        server.answers = [(200, {"results": [{"kind": "issue", "id": "ACME-1"}], "rerank_fallback": "timed_out"})
                          for _ in MODES]
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .02}, daemon=True)
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)

        bearer = self.directory / "bearer"
        bearer.write_text("stand-in-token\n", encoding="utf-8")
        waits, written = [], {}
        names = {mode: f"answers-production-{mode}.jsonl.gz" for mode in MODES}

        def record_pause(seconds):
            waits.append((seconds, len(server.requests)))

        def upload(issue, name, path, *, token=None):
            self.assertEqual(issue, ISSUE)
            saved = read_saved_run(path)
            self.assertEqual(name, names[saved.mode])
            self.assertIsNone(token)
            self.assertNotIn(name, written)
            written[name] = saved

        with (
            patch.dict(os.environ, DISPATCH_URL=f"http://127.0.0.1:{server.server_port}",
                       DISPATCH_TOKEN_FILE=str(bearer), no_proxy="127.0.0.1"),
            patch("score_set.ReadOnlyDispatch", return_value=self.client),
            patch("score_set.write_artifact", side_effect=upload),
            patch("score_set.time", SimpleNamespace(sleep=record_pause)),
        ):
            out, _ = self.invoke(["production", "--set-issue", ISSUE, "--baseline", str(baseline),
                                  "--cache", str(self.directory / "cache"), "--model-under-test", "none", "--no-judge"])
        self.assertCountEqual([params.get("keywords_only", []) for _, _, params, *_ in server.requests],
                              [[], ["true"]])
        self.assertEqual([request[3:] for request in server.requests],
                         [(SEARCH_USER_AGENT, "Bearer stand-in-token")] * 2)
        self.assertEqual(waits, [(1.0, 1)])
        self.assertCountEqual(written, names.values())
        for mode, name in names.items():
            self.assertEqual(written[name].header["label"], f"production-{mode}")
            self.assertEqual(written[name].header["set_version"], 2)
            self.assertEqual(written[name].header["pace_s"], 1.0)
            self.assertIn(f"production-{mode}: ", out)
        self.assertIn("nDCG@10: baseline 1.00 (n=1), later 1.00 (n=1)", out)
        full, keywords = out.split("Mode: keywords_only")
        self.assertIn("  baseline: degraded 0, rerank_fallback 0\n", full)
        self.assertIn("  later: degraded 0, rerank_fallback 1\n", full)
        self.assertIn("  later: degraded 0, rerank_fallback 0\n", keywords)
