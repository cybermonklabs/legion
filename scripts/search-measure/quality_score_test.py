"""Shared search-result fixtures, Dispatch credential refusal and the bootstrap interval."""

import io
import os
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from unittest.mock import patch

from quality_score import boot_ci
from quality_set_test import agent, data
from score_set import main

STAMP = "2026-01-01T00:00:00Z"


def result(key, owner, rank):
    kind, _, identifier = key.partition(":")
    return {"kind": "document" if kind == "doc" else kind, "id": identifier, "owner": owner,
            "rank": rank, "score": None, "block_id": None}


def request(status=200):
    return {"at": STAMP, "status": status, "took_ms": None, "wall_ms": 1.0, "degraded": None, "error": None}


def answer(qid, *keys, requests=None):
    return {"id": qid, "requests": [request()] if requests is None else requests,
            "results": [result(key, key.partition(":")[2] if key.startswith("issue:") else None, rank)
                        for rank, key in enumerate(keys, 1)]}


def run_main(test, argv, status=0):
    """Run score_set with argv in this process, check its exit status, and return what it wrote to
    standard output and standard error."""
    out, err = io.StringIO(), io.StringIO()
    with redirect_stdout(out), redirect_stderr(err):
        result = main(argv)
    test.assertEqual(result, status, err.getvalue() + out.getvalue())
    return out.getvalue(), err.getvalue()


class ScoreCommandTest(unittest.TestCase):
    def test_missing_dispatch_settings_are_named_on_stderr(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        bearer = directory / "bearer"
        bearer.write_text(" \n", encoding="utf-8")
        local = directory / "set.gz"
        local.write_bytes(data(agent()))
        for env, missing in (
            ({"DISPATCH_URL": "https://example.invalid"}, "DISPATCH_TOKEN"),
            ({"DISPATCH_URL": "https://example.invalid", "DISPATCH_TOKEN_FILE": str(bearer)}, "DISPATCH_TOKEN_FILE"),
        ):
            with self.subTest(setting=missing), patch.dict(os.environ, env, clear=True):
                argv = ["read-set", "--issue", "ACME-10", "--file", str(local), "--show-prompt", "A001"]
                _, err = run_main(self, argv, 1)
                self.assertRegex(err, rf"^{missing}\b[^\n]*\n$")

    def test_a_bad_dispatch_token_file_is_named_where_the_output_is_protected(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        for name, contents, reason in (("empty", b" \n", "bearer file is empty"),
                                       ("space", b"a token\n", "invalid bearer file contents"),
                                       ("not-utf-8", b"a-\xfftoken\n", "cannot read bearer file"),
                                       ("missing", None, "cannot read bearer file")):
            token = directory / name
            if contents is not None:
                token.write_bytes(contents)
            environment = {"DISPATCH_URL": "https://example.invalid", "DISPATCH_TOKEN_FILE": str(token)}
            with self.subTest(token=name), patch.dict(os.environ, environment, clear=True):
                out, err = run_main(self, ["read-set", "--issue", "ACME-10"], 1)
                self.assertEqual(out, "")
                self.assertIn(f"DISPATCH_TOKEN_FILE: {reason}", err)


class BootstrapIntervalTest(unittest.TestCase):
    def test_the_interval_spans_the_resampled_means(self):
        mean, low, high = boot_ci([0.0] * 10 + [1.0] * 10)
        self.assertEqual(mean, 0.5)
        self.assertTrue(0.2 < low < 0.4 < 0.6 < high < 0.8, (low, high))
        self.assertEqual(boot_ci([0.5] * 20), (0.5, 0.5, 0.5))
