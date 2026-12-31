"""Shared search-result fixtures, Dispatch credential refusal and the bootstrap interval."""

import hashlib
import io
import os
import tempfile
import unittest
from contextlib import redirect_stderr
from pathlib import Path
from unittest.mock import patch
from urllib.parse import parse_qs

from dispatch_read import DispatchRefused
from quality_dispatch import SetArtifacts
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


FIRST_PAGE = "limit=200&offset=0"


def file_row(issue, slug, name=None, versions=1):
    """One file as an issue's artifact list answers it."""
    return {"kind": "file", "id": f"{issue}-{slug}", "slug": slug, "name": name,
            "latest_version": versions, "version_count": versions}


def file_path(issue, slug, version=1):
    return f"/api/v2/artifacts/{issue}-{slug}/versions/{version}"


def uploaded_files(directory, issue, documents=()):
    """The routes of an issue's documents and of the files a test's upload command left in directory,
    each named <issue>.<version>.<name>."""
    routes, files = {}, {}
    for path in sorted(directory.glob(f"{issue}.*")):
        _, number, name = path.name.split(".", 2)
        slug, contents = name.replace(".", "-"), path.read_bytes()
        routes[file_path(issue, slug, number)] = contents
        versions = routes.setdefault(f"/api/v2/artifacts/{issue}-{slug}/versions", [])
        versions.append({"number": int(number), "token": "sha256:" + hashlib.sha256(contents).hexdigest()})
        files[slug] = file_row(issue, slug, name, versions=len(versions))
    routes[f"/api/v2/issues/{issue}/artifacts"] = [*documents, *files.values()]
    return routes


def answered(routes, path):
    """What routes answer at path: a list answers the page that the query names."""
    if path in routes:
        return routes[path]
    base, _, query = path.partition("?")
    rows, query = routes.get(base), parse_qs(query)
    if not isinstance(rows, list) or set(query) != {"limit", "offset"}:
        raise DispatchRefused(404, "not found")
    limit, offset = int(query["limit"][0]), int(query["offset"][0])
    return {"items": rows[offset:offset + limit], "total": len(rows), "limit": limit, "offset": offset}


class FixtureReads:
    base = "https://example.invalid"

    def __init__(self, routes):
        self.routes = routes

    def get(self, path):
        return answered(self.routes, path)

    def get_bytes(self, path):
        return self.get(path)


class SetArtifactsTest(unittest.TestCase):
    def test_an_upload_after_the_listing_does_not_move_the_token_to_replace(self):
        name = "judgments.jsonl"
        listing, versions = "/api/v2/issues/ACME-1/artifacts", "/api/v2/artifacts/ACME-1-judgments/versions"
        client = FixtureReads({listing: [file_row("ACME-1", "judgments", name)],
                               versions: [{"number": 1, "token": "sha256:first"}]})
        artifacts = SetArtifacts("ACME-1", client)
        client.routes[versions].append({"number": 2, "token": "sha256:second"})
        self.assertEqual(artifacts.file_token(name), "sha256:first")
        self.assertEqual(SetArtifacts("ACME-1", FixtureReads({listing: []})).file_versions(name), ())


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
