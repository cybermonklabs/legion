"""Shared search-result fixtures and Dispatch credential refusal coverage."""

import io
import os
import tempfile
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest.mock import patch

from dispatch_read import DispatchRefused
from quality_run import SavedRun
from quality_score import keep_items, prepare_rankings
from quality_set import read_set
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
    def test_owner_comparison_folds_case_without_rewriting_judgment_keys(self):
        removed, kept = "issue:infra-4896", "issue:acme-2"
        row = agent(pool={removed: 3, kept: 2}, opened=[kept], unreadable=[])
        queries = read_set(data(row), "ACME-42")
        hit = answer(row["id"], kept)
        runs = {"full": SavedRun({"set_version": 1, "mode": "full"}, [hit])}
        eligible = keep_items(runs.values(), {"INFRA-4896"})
        prepared = prepare_rankings(queries, runs, keep_item=eligible)
        self.assertEqual(prepared.stored[row["id"]], [kept])
        self.assertEqual(set(prepared.candidates()), {(row["id"], kept)})
        self.assertEqual(set(queries.queries[0].pool), {removed, kept})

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

