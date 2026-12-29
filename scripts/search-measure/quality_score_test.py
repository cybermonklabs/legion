"""Shared search-result fixtures, Dispatch credential refusal and the bootstrap interval."""

import io
import os
import tempfile
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest.mock import patch

from dispatch_read import DispatchRefused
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


class FixtureReads:
    base = "https://example.invalid"

    def __init__(self, routes):
        self.routes = routes

    def get(self, path):
        if path not in self.routes:
            raise DispatchRefused(404, "not found")
        return self.routes[path]

    def get_bytes(self, path):
        return self.get(path)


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
                stderr = io.StringIO()
                with redirect_stderr(stderr):
                    self.assertEqual(main(["read-set", "--issue", "ACME-10", "--file", str(local),
                                           "--show-prompt", "A001"]), 1)
                self.assertRegex(stderr.getvalue(), rf"^{missing}\b[^\n]*\n$")


class BootstrapIntervalTest(unittest.TestCase):
    def test_the_interval_spans_the_resampled_means(self):
        mean, low, high = boot_ci([0.0] * 10 + [1.0] * 10)
        self.assertEqual(mean, 0.5)
        self.assertTrue(0.2 < low < 0.4 < 0.6 < high < 0.8, (low, high))
        self.assertEqual(boot_ci([0.5] * 20), (0.5, 0.5, 0.5))
