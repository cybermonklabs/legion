"""Score hand-written rankings and check the item reads used for exclusions."""

import gzip
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from dataclasses import replace
from pathlib import Path
from unittest.mock import patch

from dispatch_read import DispatchRefused
from quality_dispatch import ItemMetadata, ItemReads, read_seeded_items, reference_tree, write_artifact
from quality_run import SavedRun, baseline_label, read_baseline_answers, write_saved_run
from quality_score import MEASURES, Estimate, ScoreRefused, keep_items, paired_differences, score_runs
from quality_set import Query, QuerySet
from quality_set_test import agent, data, header, held_out, json_lines
from score_set import main

STAMP = "2026-01-01T00:00:00Z"
DOC = "00000000-0000-0000-0000-000000000001"
POOLED = "00000000-0000-0000-0000-000000000002"


def query(qid, part="a", held_out=True, pool=None, **fields):
    return Query(qid, part, "parcel label", False, "short" if held_out else "long", {}, "fixture",
                 held_out, [], {"issue:ACME-1": 2} if pool is None else pool, **fields)


def result(key, owner, rank):
    kind, _, identifier = key.partition(":")
    return {"kind": "document" if kind == "doc" else kind, "id": identifier, "owner": owner,
            "rank": rank, "score": None, "block_id": None}


def request(status=200, degraded=None):
    return {"at": STAMP, "status": status, "took_ms": None, "wall_ms": 1.0, "degraded": degraded, "error": None}


def answer(qid, *keys, requests=None):
    return {"id": qid, "requests": [request()] if requests is None else requests,
            "results": [result(key, key.partition(":")[2] if key.startswith("issue:") else None, rank)
                        for rank, key in enumerate(keys, 1)]}


def run(*answers, mode="full"):
    return SavedRun({"mode": mode, "set_version": 1}, list(answers))


def judgments(query_set, extra=None):
    return {(q.id, key): grade for q in query_set.queries for key, grade in q.pool.items()} | (extra or {})


class ScoreTest(unittest.TestCase):
    def test_scoring_removes_owners_without_the_dispatch_client(self):
        result = subprocess.run([sys.executable, "-B", "-c", """
import sys
sys.modules["quality_dispatch"] = None
from quality_score import keep_items
kept = keep_items([], {"ACME-1", "ACME-2"}, {"doc:parcel": "ACME-2"}.get)
print([key for key in ("issue:ACME-1", "doc:parcel", "issue:ACME-3") if kept(key)])
"""], cwd=Path(__file__).resolve().parent, capture_output=True, text=True, check=False)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stdout, "['issue:ACME-3']\n")

    def test_each_measure_interval_and_paired_difference_by_part_class_and_half(self):
        queries, a, b = [], [], []
        for part in "abc":
            h, t = part + "H", part + "T"
            for qid, held_out in ((h, True), (t, False)):
                queries.append(query(qid, part, held_out,
                                     {"issue:ACME-1": 2, "issue:ACME-2": 0,
                                      "issue:ACME-3": 0, "issue:ACME-4": 0}))
            a.extend([answer(h, "issue:ACME-2", "issue:ACME-1"), answer(t, "issue:ACME-1")])
            b.extend([answer(h, "issue:ACME-1"),
                      answer(t, "issue:ACME-2", "issue:ACME-3", "issue:ACME-4", "issue:ACME-1")])
        query_set = QuerySet({"version": 1}, queries)
        sides = score_runs(query_set, {"a": run(*a), "b": run(*b)}, "model@prompt", judgments(query_set), seed=13)
        self.assertEqual(sides["a"].seed, 13)
        self.assertEqual(sides["a"].judge_id, "model@prompt")
        measured = [sides["a"].summarize(query_set), sides["b"].summarize(query_set),
                    paired_differences(query_set, sides["a"], sides["b"])]
        # First relevant ranks are 2,1 in A and 1,4 in B. MRR is 1/rank. The only
        # positive gain is 3, so nDCG is 1/log2(rank+1). A pair resampled twice
        # has means at the two extremes (each ~25% of draws) and their midpoint.
        # With one query every resample is that same query. Deltas are B minus A.
        expected = (
            ((0, 1, 1, .5, .630929754, .630929754), (1, 1, 1, 1, 1, 1),
             (.5, 1, 1, .75, .815464877, .815464877)),
            ((1, 1, 1, 1, 1, 1), (0, 0, 1, .25, .430676558, .430676558),
             (.5, .5, 1, .625, .715338279, .715338279)),
            ((1, 0, 0, .5, .369070246, .369070246), (-1, -1, 0, -.75, -.569323442, -.569323442),
             (0, -.5, 0, -.125, -.100126598, -.100126598)),
        )
        for part in "abc":
            for groups, (held, tuning, whole) in zip(measured, expected, strict=True):
                for name, h, t, average in zip(MEASURES, held, tuning, whole, strict=True):
                    with self.subTest(part=part, measure=name, mean=average):
                        self.assert_estimate(groups[part, None, "held-out"][name], 1, h, h, h)
                        self.assert_estimate(groups[part, None, "tuning"][name], 1, t, t, t)
                        self.assert_estimate(groups[part, None, "whole"][name], 2, average, min(h, t), max(h, t))
                        self.assert_estimate(groups[part, "short", "whole"][name], 1, h, h, h)
                        self.assert_estimate(groups[part, "long", "whole"][name], 1, t, t, t)
                        self.assertEqual(groups[part, "short", "tuning"][name], Estimate(0, None, None, None))

        held_out_ndcg = paired_differences(query_set, sides["a"], sides["b"], measures=("nDCG@10",),
                                           halves=(("held-out", True),))
        self.assertEqual(held_out_ndcg, {
            group: {"nDCG@10": values["nDCG@10"]}
            for group, values in measured[2].items() if group[2] == "held-out"
        })

    def assert_estimate(self, estimate, n, mean, lo, hi):
        self.assertEqual(estimate.n, n)
        self.assertAlmostEqual(estimate.mean, mean, places=8)
        self.assertAlmostEqual(estimate.lo, lo, places=8)
        self.assertAlmostEqual(estimate.hi, hi, places=8)

    def test_comparison_pool_and_undefined_pairs(self):
        query_set = QuerySet({"version": 1}, [query("Q1"), query("Q2", pool={"issue:ACME-3": 0})])
        a = run(answer("Q1", "issue:ACME-1"), answer("Q2", "issue:ACME-3"))
        b = run(answer("Q1", "issue:ACME-2"), answer("Q2", "issue:ACME-3"))
        extra = {("Q1", "issue:ACME-2"): 3}
        sides = score_runs(query_set, {"a": a, "b": b}, "judge", judgments(query_set, extra))
        # The shared ideal DCG is 7 + 3/log2(3). The stored ideal is 3.
        self.assertAlmostEqual(sides["a"].per_query["Q1"]["nDCG@10"], .337351973)
        self.assertAlmostEqual(sides["b"].per_query["Q1"]["nDCG@10"], .787154603)
        self.assertEqual(sides["a"].per_query["Q1"]["nDCG@10 (stored)"], 1.0)
        self.assertEqual(sides["b"].per_query["Q1"]["nDCG@10 (stored)"], 0.0)
        self.assertIsNone(sides["a"].per_query["Q2"]["nDCG@10"])
        delta = paired_differences(query_set, sides["a"], sides["b"])["a", None, "whole"]
        # The held-out query without positive gain contributes to success but not nDCG.
        self.assert_estimate(delta["nDCG@10"], 1, .449802630, .449802630, .449802630)
        self.assertEqual(delta["success@10"], Estimate(2, 0.0, 0.0, 0.0))
        with self.assertRaisesRegex(ScoreRefused, r"judges judge and other"):
            paired_differences(query_set, sides["a"], replace(sides["b"], judge_id="other"))

    def test_agreement_degraded_and_failed_counts(self):
        q1 = query("Q1", opened=["issue:ACME-1"], pool={"issue:ACME-1": 3, "issue:ACME-2": 1})
        q2 = query("Q2", "b", named=["issue:ACME-1", "issue:ACME-2"],
                   pool={"issue:ACME-1": 2, "issue:ACME-2": 0})
        q3 = query("Q3", "c", opened=["issue:ACME-1"])
        query_set = QuerySet({"version": 1}, [q1, q2, q3])
        full = run(answer("Q1"), answer("Q2", requests=[request(500, "ignored"), request()]),
                   answer("Q3", requests=[request(500), request(500)]))
        scores = score_runs(query_set, {"full": full}, "judge", judgments(query_set))["full"]
        # Two of two opens are relevant. One of two named items is relevant.
        self.assertEqual(scores.agreement, {"opened": (2, 2), "named": (1, 2)})
        self.assertEqual((scores.degraded, scores.failed), (0, 1))
        q1.opened.append("issue:ACME-2")
        full.lines[0]["requests"][0]["degraded"] = "vectors unavailable"
        keyword = run(*full.lines, mode="keywords_only")
        sides = score_runs(query_set, {"full": full, "keyword": keyword}, "judge", judgments(query_set))
        # The extra grade 1 changes 2/2 to 2/3. Only the full side counts its degraded 200.
        self.assertEqual(sides["full"].agreement, {"opened": (2, 3), "named": (1, 2)})
        self.assertEqual((sides["full"].degraded, sides["full"].failed), (1, 1))
        self.assertEqual(sides["keyword"].degraded, 0)

    def test_rank_swap_and_aggregate_missing_grades(self):
        query_set = QuerySet({"version": 1}, [query("Q1"), query("Q2")])
        a = run(answer("Q1", "issue:ACME-1", "issue:ACME-2"), answer("Q2", "issue:ACME-1"))
        b = run(answer("Q1", "issue:ACME-2", "issue:ACME-1"), answer("Q2", "issue:ACME-1"))
        sides = score_runs(query_set, {"a": a, "b": b}, "judge",
                           judgments(query_set, {("Q1", "issue:ACME-2"): 0}))
        self.assertEqual(sides["a"].per_query["Q2"], sides["b"].per_query["Q2"])
        # Rank 1 to rank 2: success@1 changes from 1 to 0; MRR changes from 1 to 1/2.
        for label, expected in (("a", (1, 1)), ("b", (0, .5))):
            measures = sides[label].per_query["Q1"]
            self.assertEqual((measures["success@1"], measures["MRR@10"]), expected)
        b.lines[1] = answer("Q2", "issue:ACME-3")
        with self.assertRaises(ScoreRefused) as refusal:
            score_runs(query_set, {"a": a, "b": b}, "judge", judgments(query_set))
        self.assertEqual(str(refusal.exception), "Ungraded items (2):\nQ1 issue:ACME-2\nQ2 issue:ACME-3")

    def test_tree_items_removed_from_rankings_and_pools(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        seeds = directory / "items.jsonl"
        seeds.write_text(json.dumps({"item": f"doc:{POOLED}", "kind": "document", "id": POOLED,
                                     "owner": "ACME-42", "text": "parcel reference"}) + "\n", encoding="utf-8")
        client = FixtureReads({
            "/api/v1/issues/ACME-40": {"children": [{"key": "ACME-41"}, {"key": "ACME-41"}]},
            "/api/v1/issues/ACME-41": {"children": [{"key": "ACME-42"}]},
            "/api/v1/issues/ACME-42": {"children": []},
        })
        items = ItemReads(client, directory / "cache", read_seeded_items(seeds))
        excluded = reference_tree(client, root="ACME-40")
        self.assertEqual(excluded, {"ACME-40", "ACME-41", "ACME-42"})
        self.assertCountEqual(client.paths, [f"/api/v1/issues/ACME-{n}" for n in (40, 41, 42)])
        query_set = QuerySet({"version": 1}, [query("Q1", pool={"issue:ACME-1": 2,
                                                                   f"doc:{POOLED}": 3, "issue:ACME-9": 3})])
        a = run(answer("Q1", "issue:ACME-1"))
        grade_map = judgments(query_set)
        # After dropping hits and pooled items from excluded owners, the score is 3/3.
        # If the unreturned seeded item stays, the ideal is 7 + 3/log2(3), so 3/ideal is ~.337.
        for key in ("issue:ACME-40", "issue:ACME-42", "issue:ACME-9", f"doc:{DOC}"):
            with self.subTest(key=key):
                first = answer("Q1", key, "issue:ACME-1")
                if key == f"doc:{DOC}":
                    first["results"][0]["owner"] = "ACME-42"
                runs = {"a": a, "b": run(first)}
                scored = score_runs(query_set, runs, "judge", grade_map,
                                    keep_item=keep_items(runs.values(), excluded | {"ACME-9"}, items.owner))
                self.assertEqual(scored["a"].per_query, scored["b"].per_query)
                self.assertEqual(scored["b"].per_query["Q1"]["nDCG@10"], 1.0)
                self.assertEqual(scored["b"].per_query["Q1"]["nDCG@10 (stored)"], 1.0)
        without_tree = score_runs(query_set, {"a": a}, "judge", grade_map, keep_item=keep_items([a], {"ACME-9"}))["a"]
        self.assertAlmostEqual(without_tree.per_query["Q1"]["nDCG@10"], .337351973)
        self.assertEqual(client.paths.count(f"/api/v1/artifacts/{POOLED}"), 1)

    def test_removal_promotes_rank_eleven_into_the_pool(self):
        query_set = QuerySet({"version": 1}, [query("Q1", pool={})])
        line = answer("Q1", *(f"issue:ACME-{n}" for n in range(1, 12)))
        grades = {("Q1", f"issue:ACME-{n}"): 0 for n in range(1, 11)} | {("Q1", "issue:ACME-11"): 2}
        runs = {"r": run(line)}
        side = score_runs(query_set, runs, "judge", grades, keep_item=keep_items(runs.values(), {"ACME-1"}))["r"]
        # Rank 11 becomes rank 10, so the sole relevant result gives MRR 1/10.
        self.assertEqual(side.first_relevant_rank, {"Q1": 10})
        self.assertEqual(side.per_query["Q1"]["MRR@10"], .1)

    def test_run_removals_only_filter_the_named_run_and_refuse_a_list(self):
        excluded = "issue:ACME-9"
        query_set = QuerySet({"version": 1}, [query("Q1", pool={"issue:ACME-1": 2, excluded: 3})])
        same = run(answer("Q1", excluded, "issue:ACME-1"))
        runs = {"baseline": same, "later": same}
        side = score_runs(query_set, runs, "judge", judgments(query_set), run_removals={"later": {excluded}})
        self.assertEqual(side["baseline"].per_query["Q1"]["nDCG@10"], 1.0)
        self.assertAlmostEqual(side["later"].per_query["Q1"]["nDCG@10"], .337351973)
        self.assertAlmostEqual(side["later"].per_query["Q1"]["nDCG@10 (stored)"], .337351973)
        with self.assertRaisesRegex(TypeError, "run_removals must map run labels"):
            score_runs(query_set, runs, "judge", judgments(query_set), run_removals=[excluded])


class FixtureReads:
    base = "https://example.invalid"

    def __init__(self, routes):
        self.routes = routes
        self.paths = []

    def get(self, path):
        self.paths.append(path)
        if path not in self.routes:
            raise DispatchRefused(404, "not found")
        return self.routes[path]

    def get_bytes(self, path):
        return self.get(path)


class DispatchTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))

    def test_owner_and_creation_time_reads_are_cached(self):
        row = {"issue_key": "ACME-1", "created_at": STAMP}
        routes = {"/api/v1/issues/ACME-1": {"key": "ACME-1", "created_at": STAMP},
                  f"/api/v1/artifacts/{DOC}": {**row, "issue_key": None, "project": "ACME"},
                  f"/api/v1/comments/{DOC}": {"comment": row},
                  f"/api/v1/messages/{DOC}": {"message": {**row, "id": DOC}, "replies": None},
                  f"/api/v1/asks/{DOC}": {"ask": row}}
        client = FixtureReads(routes)
        reads = ItemReads(client, self.directory)
        self.assertEqual(reads.owner("issue:ACME-1"), "ACME-1")
        self.assertEqual(client.paths, [])
        keys = ("issue:ACME-1", *(f"{kind}:{DOC}" for kind in ("doc", "comment", "message", "ask")))
        for key in keys:
            self.assertEqual(reads.metadata(key), ItemMetadata("ACME" if key.startswith("doc:") else "ACME-1", STAMP))
        cached_client = FixtureReads({})
        cached = ItemReads(cached_client, self.directory)
        for key in keys:
            self.assertEqual(cached.metadata(key), reads.metadata(key))
        self.assertCountEqual(client.paths, routes)
        self.assertEqual(cached_client.paths, [])

    def test_artifact_write_uses_dispatch_bin(self):
        executable, path, record = [self.directory / name for name in ("dispatch", "answers.gz", "argv.json")]
        executable.write_text("#!/usr/bin/env python3\nimport json, os, pathlib, sys\n"
                              "pathlib.Path(os.environ['RECORD']).write_text(json.dumps(sys.argv[1:]))\n",
                              encoding="utf-8")
        executable.chmod(0o700)
        path.write_bytes(b"answers")
        with patch.dict(os.environ, DISPATCH_BIN=str(executable), RECORD=str(record)):
            write_artifact("ACME-1", "answers-trial.jsonl.gz", path)
        self.assertEqual(json.loads(record.read_text(encoding="utf-8")), [
            "artifact", "--issue", "ACME-1", "--name", "answers-trial.jsonl.gz", "--path", str(path), "--force",
        ])


class ScoreCommandTest(unittest.TestCase):
    def sample_file(self, directory):
        path = directory / "sample.jsonl"
        path.write_bytes(json_lines({"pair": "A001|issue:ACME-1", "score": 2, "model": "openai/gpt-6.2-sol"}))
        return str(path)

    def test_missing_dispatch_settings_are_named_on_stderr(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        bearer = directory / "bearer"
        bearer.write_text(" \n", encoding="utf-8")
        local = directory / "set.gz"
        local.write_bytes(data(agent()))
        for env, missing in (
            ({}, "DISPATCH_URL"),
            ({"DISPATCH_URL": "https://example.invalid"}, "DISPATCH_TOKEN"),
            ({"DISPATCH_URL": "https://example.invalid", "DISPATCH_TOKEN_FILE": str(bearer)}, "DISPATCH_TOKEN_FILE"),
        ):
            with self.subTest(setting=missing), patch.dict(os.environ, env, clear=True):
                stderr = io.StringIO()
                with redirect_stderr(stderr):
                    self.assertEqual(main(["read-set", "--issue", "ACME-10", "--file", str(local),
                                           "--show-prompt", "A001"]), 1)
                self.assertRegex(stderr.getvalue(), rf"^{missing}\b[^\n]*\n$")

    def test_key_error_is_not_reported_as_a_refusal(self):
        with patch("score_set._production", side_effect=KeyError("nDCG@10")):
            with self.assertRaisesRegex(KeyError, "nDCG@10"):
                main(["production", "--model-under-test", "none"])

    def test_score_refuses_a_family_clash_before_item_metadata_reads(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        set_path, run_path = directory / "set.gz", directory / "run.gz"
        set_path.write_bytes(data(agent()))
        write_saved_run(run_path, {"mode": "full", "set_version": 1}, [answer("A001", f"doc:{DOC}")])
        token = directory / "gateway-token"
        token.write_text("stand-in-key\n", encoding="utf-8")
        listing = "/api/v1/issues/ACME-10/artifacts"
        client = FixtureReads({
            "/api/v1/issues/ACME-10": {"key": "ACME-10"},
            listing: [{"kind": "doc", "name": "judge-prompt.md", "id": "rubric"}],
            "/api/v1/artifacts/rubric/text": {
                "markdown": "## System\n```\nGrade relevance.\n```\n"
                            "## User\n```\n{query} {project} {context} {item_text}\n```\n",
            },
            f"/api/v1/artifacts/{DOC}": {"issue_key": "ACME-1"},
        })
        out, err = io.StringIO(), io.StringIO()
        with (patch("score_set.ReadOnlyDispatch", return_value=client),
              patch("score_set.reference_tree", return_value={"ACME-10"}),
              redirect_stdout(out), redirect_stderr(err)):
            status = main(["score", "--set-issue", "ACME-10", "--set-file", str(set_path),
                           "--sample", self.sample_file(directory),
                           "--run", f"trial={run_path}", "--cache", str(directory / "cache"),
                           "--model-under-test", "claude-sonnet", "--gateway-url", "https://example.invalid",
                           "--gateway-token-file", str(token)])
        self.assertEqual(status, 1)
        self.assertEqual(out.getvalue(), "")
        self.assertEqual(err.getvalue(),
                         f"judge {header()['judge_model']} shares the anthropic family with a model under test\n")
        self.assertNotIn(f"/api/v1/artifacts/{DOC}", client.paths)

    def test_baseline_labels_in_the_report_match_the_reader(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        set_path, baseline = directory / "set.gz", directory / "baseline.gz"
        set_path.write_bytes(data(agent(pool={"issue:ACME-1": 2}, opened=[])))
        rows = [{"id": "A001", "mode": mode, "ts": STAMP, "status": 200, "took_ms": 1,
                 "degraded": None, "results": [["issue:ACME-1", "ACME-1"]]}
                for mode in ("full", "keywords_only")]
        baseline.write_bytes(gzip.compress(json_lines(*rows)))
        full, keywords = (run.header["label"] for run in read_baseline_answers(baseline).values())
        self.assertEqual((full, keywords), tuple(map(baseline_label, ("full", "keywords_only"))))
        client = FixtureReads({})
        stdout = io.StringIO()
        with (patch("score_set.ReadOnlyDispatch", return_value=client),
              patch("score_set.reference_tree", return_value=set()), redirect_stdout(stdout)):
            self.assertEqual(main(["score", "--set-issue", "ACME-10", "--set-file", str(set_path),
                                   "--sample", self.sample_file(directory),
                                   "--baseline", str(baseline), "--compare", full, keywords,
                                   "--no-judge", "--model-under-test", "none"]), 0)
        self.assertIn(f"Paired difference: {keywords} minus {full}", stdout.getvalue())

    def test_tuning_candidates_share_one_comparison_pool(self):
        from quality_judge import Judge, JudgePrompt
        from quality_judge_test import PROMPT

        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        qid = next(qid for n in range(1, 30) if not held_out(qid := f"A{n:03d}"))
        set_path, sample_path, local_grades = [
            directory / name for name in ("set.gz", "sample.jsonl", "old-grades.jsonl")
        ]
        set_path.write_bytes(data(agent(qid, pool={"issue:ACME-1": 2}, opened=[], unreadable=[])))
        sample_path.write_bytes(json_lines(
            {"pair": f"{qid}|issue:ACME-1", "score": 2, "model": "openai/gpt-6.2-sol"},
        ))
        paths = {label: directory / f"{label}.gz" for label in ("baseline", "candidate", "third")}
        for label, path in paths.items():
            key = "issue:ACME-2" if label == "third" else "issue:ACME-1"
            write_saved_run(path, {"mode": "full", "set_version": 1}, [answer(qid, key)])

        judge = Judge(header()["judge_model"], JudgePrompt.parse(PROMPT))
        old = {"query": qid, "item": "issue:ACME-2", "grade": 0,
               "model": judge.model, "prompt": judge.prompt.hash, "at": STAMP}
        latest = {**old, "grade": 3, "at": "2026-01-02T00:00:00Z"}
        local_grades.write_bytes(json_lines(old))
        listing = "/api/v1/issues/ACME-10/artifacts"
        client = FixtureReads({
            listing: [
                {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"},
                {"kind": "file", "name": judge.filename, "slug": "primary-grades",
                 "versions": [{"number": 1, "token": "old"}, {"number": 2, "token": "latest"}]},
            ],
            "/api/v1/artifacts/parcel-rubric/text": {"markdown": PROMPT},
            f"{listing}/primary-grades/versions/1": json_lines(old),
            f"{listing}/primary-grades/versions/2": json_lines(latest),
        })
        arguments = ["score", "--set-issue", "ACME-10", "--set-file", str(set_path),
                     "--sample", str(sample_path), "--judgments", str(local_grades),
                     "--run", f"baseline={paths['baseline']}", "--run", f"candidate={paths['candidate']}",
                     "--cache", str(directory / "cache"), "--no-judge", "--no-save",
                     "--model-under-test", "none"]
        for half, compare, third in (
            ("tuning", False, True), ("tuning", True, True), ("tuning", True, False),
            ("all", False, True), ("all", True, True),
        ):
            with self.subTest(half=half, compare=compare, third=third):
                options = [*arguments, "--half", half]
                if compare:
                    options += ["--compare", "baseline", "candidate"]
                if third:
                    options += ["--run", f"third={paths['third']}"]
                out, err = io.StringIO(), io.StringIO()
                with (patch("score_set.ReadOnlyDispatch", return_value=client),
                      patch("score_set.reference_tree", return_value=set()),
                      patch("score_set.write_artifact") as upload,
                      redirect_stdout(out), redirect_stderr(err)):
                    self.assertEqual(main(options), 0, err.getvalue())
                upload.assert_not_called()
                report = out.getvalue()
                expected = "0.337" if half == "tuning" and third else "1.000"
                baseline_report = report.split("baseline: degraded", 1)[1].split("candidate: degraded", 1)[0]
                candidate_report = report.split("candidate: degraded", 1)[1].split("third: degraded", 1)[0]
                candidate_report = candidate_report.split("Paired difference:", 1)[0]
                for side in (baseline_report, candidate_report):
                    self.assertIn(f"nDCG@10 {expected} [{expected}, {expected}] (n=1)", side)
                    self.assertIn("nDCG@10 (stored) 1.000 [1.000, 1.000] (n=1)", side)
                if third:
                    third_report = report.split("third: degraded", 1)[1].split("Paired difference:", 1)[0]
                    self.assertIn("nDCG@10 0.787 [0.787, 0.787] (n=1)", third_report)
                    self.assertIn("nDCG@10 (stored) 0.000 [0.000, 0.000] (n=1)", third_report)
                if half == "tuning":
                    self.assertNotIn("held-out", report)
                    self.assertNotIn(" whole:", report)

    def test_saves_normal_runs_only_after_grading(self):
        # quality_judge_test imports this module, so its prompt is imported here, not at the top.
        from quality_judge import JudgePrompt
        from quality_judge_test import PROMPT

        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        set_path, a_path, b_path, grades_path = [
            directory / name for name in ("set.gz", "a.gz", "b.gz", "judgments.jsonl")
        ]
        set_path.write_bytes(data(agent(pool={"issue:ACME-1": 2}, opened=[], unreadable=[])))
        for path, key in ((a_path, "issue:ACME-2"), (b_path, "issue:ACME-3")):
            write_saved_run(path, {"mode": "full", "set_version": 1}, [answer("A001", key)])
        # A local judgments file is checked against the published prompt's hash.
        client = FixtureReads({"/api/v1/issues/ACME-10": {"key": "ACME-10"},
                               "/api/v1/issues/ACME-10/artifacts": [
                                   {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"}],
                               "/api/v1/artifacts/parcel-rubric/text": {"markdown": PROMPT}})
        arguments = ["score", "--set-issue", "ACME-10", "--set-file", str(set_path),
                     "--sample", self.sample_file(directory),
                     "--run", f"a={a_path}", "--run", f"b={b_path}", "--cache", str(directory),
                     "--model-under-test", "none", "--no-judge"]
        with (patch("score_set.ReadOnlyDispatch", return_value=client),
              patch("score_set.reference_tree", return_value={"ACME-40"}) as tree,
              patch("score_set.write_artifact") as upload):
            stderr = io.StringIO()
            with redirect_stderr(stderr):
                self.assertEqual(main(arguments), 1)
            self.assertEqual(stderr.getvalue(), "Ungraded items (2):\nA001 issue:ACME-2\nA001 issue:ACME-3\n")
            upload.assert_not_called()
            tree.assert_called_once_with(client)

            with grades_path.open("w", encoding="utf-8") as stream:
                for key in ("issue:ACME-2", "issue:ACME-3"):
                    stream.write(json.dumps({"query": "A001", "item": key, "grade": 0,
                                             "model": header()["judge_model"], "prompt": JudgePrompt.parse(PROMPT).hash,
                                             "at": STAMP}) + "\n")
            arguments += ["--judgments", str(grades_path), "--compare", "a", "b", "--seed", "17"]
            stdout = io.StringIO()
            with redirect_stdout(stdout):
                self.assertEqual(main([*arguments, "--no-save"]), 0)
            upload.assert_not_called()
            self.assertIn("bootstrap seed 17", stdout.getvalue())
            self.assertIn("Paired difference: b minus a", stdout.getvalue())
            with redirect_stdout(io.StringIO()):
                self.assertEqual(main(arguments), 0)
            self.assertEqual([call.args for call in upload.call_args_list], [
                ("ACME-10", "answers-a.jsonl.gz", a_path), ("ACME-10", "answers-b.jsonl.gz", b_path),
            ])

    def test_ungraded_items_refusal_names_only_tuning_pairs(self):
        # quality_judge_test imports this module, so its prompt is imported here, not at the top.
        from quality_judge_test import PROMPT

        held_id = next(qid for n in range(4, 20) if held_out(qid := f"A{n:03d}"))
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        run_path = directory / "run.gz"
        set_data = data(agent(), agent(held_id))
        listing = "/api/v1/issues/ACME-10/artifacts"
        slug = "set-v1-jsonl-gz"
        client = FixtureReads({
            listing: [{"kind": "file", "slug": slug, "versions": [{"number": 1}]},
                      {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"}],
            f"{listing}/{slug}/versions/1": set_data,
            "/api/v1/artifacts/parcel-rubric/text": {"markdown": PROMPT},
        })
        write_saved_run(run_path, {"mode": "full", "set_version": 1}, [
            answer("A001", "issue:ACME-2"), answer(held_id, "issue:ACME-3"),
        ])
        stderr = io.StringIO()
        with (patch("score_set.ReadOnlyDispatch", return_value=client),
              patch("score_set.reference_tree", return_value=set()),
              patch("score_set.write_artifact") as upload, redirect_stderr(stderr)):
            self.assertEqual(main(["score", "--set-issue", "ACME-10", "--run", f"trial={run_path}",
                                   "--model-under-test", "none", "--no-judge"]), 1)
        self.assertEqual(stderr.getvalue(), "Ungraded items (2):\nA001 issue:ACME-2\nUngraded items, held-out: 1\n")
        upload.assert_not_called()

    def test_a_query_that_failed_on_both_tries_is_named_and_counted_beside_each_measure(self):
        held_id = next(qid for n in range(4, 20) if held_out(qid := f"A{n:03d}"))
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        set_path, run_path = directory / "set.gz", directory / "run.gz"
        set_path.write_bytes(data(*(agent(qid, pool={"issue:ACME-1": 2}, opened=[], unreadable=[])
                                    for qid in ("A001", held_id, "A003"))))
        write_saved_run(run_path, {"mode": "full", "set_version": 1}, [
            answer("A001", "issue:ACME-1"), answer(held_id, requests=[request(503), request(503)]),
            answer("A003", requests=[request(503), request(503)]),
        ])
        stdout = io.StringIO()
        with (patch("score_set.ReadOnlyDispatch", return_value=FixtureReads({})),
              patch("score_set.reference_tree", return_value=set()),
              redirect_stdout(stdout), redirect_stderr(io.StringIO())):
            self.assertEqual(main(["score", "--set-issue", "ACME-10", "--set-file", str(set_path),
                                   "--sample", self.sample_file(directory),
                                   "--run", f"trial={run_path}", "--cache", str(directory),
                                   "--model-under-test", "none", "--no-judge", "--no-save"]), 0)
        out = stdout.getvalue()
        self.assertRegex(out, r"\bA003\b", "the failed tuning-half query is not named")
        self.assertNotRegex(out, rf"\b{held_id}\b", "the failed held-out query is named")
        measures = [line for line in out.splitlines() if "success@3" in line]
        self.assertTrue(measures)
        for line in measures:
            with self.subTest(line=line):
                self.assertRegex(line, r"\bfailed\b\D{0,20}\b\d+\b|\b\d+\b\D{0,20}\bfailed\b")
        # The failed queries are misses: one of the three queries has a relevant item in its first 3.
        whole = next(line for line in measures if line.startswith("Part (a) whole:"))
        self.assertIn("success@3 0.333", whole)

    def test_a_run_with_no_answer_for_a_query_of_the_set_does_not_score_it_as_a_silent_miss(self):
        # The saved run has no line for A003. It is not an empty answer from a completed search.
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        set_path, run_path = directory / "set.gz", directory / "run.gz"
        set_path.write_bytes(data(*(agent(qid, pool={"issue:ACME-1": 2}, opened=[], unreadable=[])
                                    for qid in ("A001", "A002", "A003"))))
        write_saved_run(run_path, {"mode": "full", "set_version": 1}, [
            answer("A001", "issue:ACME-1"), answer("A002", "issue:ACME-1"),
        ])
        stdout, stderr = io.StringIO(), io.StringIO()
        with (patch("score_set.ReadOnlyDispatch", return_value=FixtureReads({})),
              patch("score_set.reference_tree", return_value=set()),
              redirect_stdout(stdout), redirect_stderr(stderr)):
            status = main(["score", "--set-issue", "ACME-10", "--set-file", str(set_path),
                           "--sample", self.sample_file(directory),
                           "--run", f"trial={run_path}", "--cache", str(directory),
                           "--model-under-test", "none", "--no-judge", "--no-save"])
        out = stdout.getvalue() + stderr.getvalue()
        self.assertRegex(out, r"\bA003\b", "the query with no answer is neither refused nor named")
        if status == 0:
            self.assertIn("trial: degraded 0, failed 1", out)

    def test_a_saved_run_whose_last_try_is_not_a_5xx_is_refused_by_name(self):
        # The runner does not save a run that ends a query with a 4xx, redirect or transport error.
        # If a saved run holds one anyway, score refuses it and names the query.
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        set_path, run_path = directory / "set.gz", directory / "run.gz"
        set_path.write_bytes(data(*(agent(qid, pool={"issue:ACME-1": 2}, opened=[], unreadable=[])
                                    for qid in ("A001", "A002", "A003"))))
        for last in (401, 302, None):
            with self.subTest(last=last):
                write_saved_run(run_path, {"mode": "full", "set_version": 1}, [
                    answer("A001", "issue:ACME-1"), answer("A002", "issue:ACME-1"),
                    answer("A003", requests=[request(503), request(last)]),
                ])
                stdout, stderr = io.StringIO(), io.StringIO()
                with (patch("score_set.ReadOnlyDispatch", return_value=FixtureReads({})),
                      patch("score_set.reference_tree", return_value=set()),
                      redirect_stdout(stdout), redirect_stderr(stderr)):
                    status = main(["score", "--set-issue", "ACME-10", "--set-file", str(set_path),
                                   "--sample", self.sample_file(directory),
                                   "--run", f"trial={run_path}", "--cache", str(directory),
                                   "--model-under-test", "none", "--no-judge", "--no-save"])
                self.assertEqual(status, 1, stdout.getvalue())
                self.assertRegex(stderr.getvalue(), r"\bA003\b")

    def test_a_saved_run_missing_many_queries_is_refused_naming_each_one(self):
        # Twenty-one queries have no line. The refusal must name all of them.
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        set_path, run_path = directory / "set.gz", directory / "run.gz"
        ids = [f"A{number:03d}" for number in range(1, 23)]
        set_path.write_bytes(data(*(agent(qid, pool={"issue:ACME-1": 2}, opened=[], unreadable=[]) for qid in ids)))
        write_saved_run(run_path, {"mode": "full", "set_version": 1}, [answer(ids[0], "issue:ACME-1")])
        stdout, stderr = io.StringIO(), io.StringIO()
        with (patch("score_set.ReadOnlyDispatch", return_value=FixtureReads({})),
              patch("score_set.reference_tree", return_value=set()),
              redirect_stdout(stdout), redirect_stderr(stderr)):
            status = main(["score", "--set-issue", "ACME-10", "--set-file", str(set_path),
                           "--sample", self.sample_file(directory),
                           "--run", f"trial={run_path}", "--cache", str(directory),
                           "--model-under-test", "none", "--no-judge", "--no-save"])
        self.assertEqual(status, 1, stdout.getvalue())
        for qid in ids[1:]:
            with self.subTest(qid=qid):
                self.assertRegex(stderr.getvalue(), rf"\b{qid}\b")

    def test_tuning_accepts_partial_answers_but_all_still_requires_exact_coverage(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        set_path, run_path = directory / "set.gz", directory / "run.gz"
        tuning_id = next(qid for n in range(1, 20) if not held_out(qid := f"A{n:03d}"))
        held_id = next(qid for n in range(1, 20) if held_out(qid := f"A{n:03d}"))
        payload = data(*(agent(qid, pool={"issue:ACME-1": 3}, opened=[], unreadable=[])
                         for qid in (tuning_id, held_id)))
        set_path.write_bytes(payload)
        write_saved_run(run_path, {"mode": "full", "set_version": 1}, [answer(tuning_id, "issue:ACME-1")])
        options = ["score", "--set-issue", "ACME-10", "--set-file", str(set_path),
                   "--sample", self.sample_file(directory), "--run", f"trial={run_path}",
                   "--no-judge", "--model-under-test", "none", "--no-save", "--cache", str(directory)]
        with (patch("score_set.ReadOnlyDispatch", return_value=FixtureReads({})),
              patch("score_set.reference_tree", return_value=set())):
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                self.assertEqual(main([*options, "--half", "tuning"]), 0, err.getvalue())
            self.assertIn("success@1 1.000 [1.000, 1.000] (n=1)", out.getvalue())
            self.assertNotIn("held-out", out.getvalue())
            self.assertNotIn(" whole:", out.getvalue())
            for half in ([], ["--half", "all"]):
                out, err = io.StringIO(), io.StringIO()
                with redirect_stdout(out), redirect_stderr(err):
                    self.assertEqual(main([*options, *half]), 1)
                self.assertEqual(out.getvalue(), "")
                self.assertIn(f"missing queries: {held_id}", err.getvalue())
            write_saved_run(run_path, {"mode": "full", "set_version": 1},
                            [answer(tuning_id, "issue:ACME-1"), answer(held_id, "issue:ACME-1")])
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                self.assertEqual(main(options), 0, err.getvalue())
            self.assertIn("Part (a) held-out:", out.getvalue())
            self.assertIn("Part (a) tuning:", out.getvalue())
            self.assertIn("Part (a) whole:", out.getvalue())
            write_saved_run(run_path, {"mode": "full", "set_version": 1},
                            [answer(qid, "issue:ACME-1") for qid in (tuning_id, held_id, "unknown-query")])
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                self.assertEqual(main(options), 1)
            self.assertEqual(out.getvalue(), "")
            self.assertIn("answer for query unknown-query not in the set", err.getvalue())
        self.assertEqual(set_path.read_bytes(), payload)

    def test_tuning_filters_run_and_baseline_rows_before_validation_without_dropping_unknown_ids(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        set_path, run_path, baseline_path = (directory / name for name in ("set.gz", "run.gz", "baseline.gz"))
        tuning_id = next(qid for n in range(1, 20) if not held_out(qid := f"A{n:03d}"))
        held_id = next(qid for n in range(1, 20) if held_out(qid := f"A{n:03d}"))
        unknown_id = next(qid for n in range(40, 60) if held_out(qid := f"A{n:03d}"))
        set_path.write_bytes(data(*(agent(qid, pool={"issue:ACME-1": 3}, opened=[], unreadable=[])
                                   for qid in (tuning_id, held_id))))
        options = ["score", "--set-issue", "ACME-10", "--set-file", str(set_path),
                   "--sample", self.sample_file(directory), "--no-judge", "--model-under-test", "none",
                   "--no-save", "--half", "tuning", "--cache", str(directory)]
        baseline_rows = [{"id": tuning_id, "mode": mode, "ts": STAMP, "status": 200,
                          "took_ms": 1, "degraded": None, "results": [["issue:ACME-1", "ACME-1"]]}
                         for mode in ("full", "keywords_only")]
        with (patch("score_set.ReadOnlyDispatch", return_value=FixtureReads({})),
              patch("score_set.reference_tree", return_value=set()) as tree):
            for source in ("saved", "baseline"):
                for extra_id in (held_id, unknown_id):
                    with self.subTest(source=source, extra_id=extra_id):
                        if source == "saved":
                            extra = answer(extra_id, "issue:ACME-1")
                            if extra_id == held_id:
                                extra["requests"] = None
                                extra["results"] = "not a ranking"
                            write_saved_run(run_path, {"mode": "full", "set_version": 1},
                                            [answer(tuning_id, "issue:ACME-1"), extra])
                            inputs = ["--run", f"trial={run_path}"]
                        else:
                            extra = {"id": held_id, "mode": "not a mode"} if extra_id == held_id else {
                                **baseline_rows[0], "id": extra_id,
                            }
                            baseline_path.write_bytes(gzip.compress(json_lines(*baseline_rows, extra)))
                            inputs = ["--baseline", str(baseline_path)]
                        tree.reset_mock()
                        out, err = io.StringIO(), io.StringIO()
                        with redirect_stdout(out), redirect_stderr(err):
                            status = main([*options, *inputs])
                        self.assertEqual(status, 0 if extra_id == held_id else 1, err.getvalue())
                        if extra_id == unknown_id:
                            self.assertIn(unknown_id, err.getvalue())
                            self.assertIn("not in the set", err.getvalue())
                            self.assertEqual(out.getvalue(), "")
                            tree.assert_not_called()

    def test_tuning_score_validates_full_canonical_set_and_refuses_empty_selection(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        set_path, run_path = directory / "set.gz", directory / "run.gz"
        held_id = next(qid for n in range(1, 20) if held_out(qid := f"A{n:03d}"))
        write_saved_run(run_path, {"mode": "full", "set_version": 1}, [])
        options = ["score", "--set-issue", "ACME-10", "--set-file", str(set_path),
                   "--sample", self.sample_file(directory), "--run", f"trial={run_path}",
                   "--no-judge", "--model-under-test", "none", "--no-save", "--half", "tuning"]
        for row, reason in ((agent(held_id, **{"class": "long"}), "stored class"),
                            (agent(held_id), "no tuning queries")):
            with self.subTest(reason=reason):
                set_path.write_bytes(data(row))
                out, err = io.StringIO(), io.StringIO()
                with (patch("score_set.ReadOnlyDispatch", return_value=FixtureReads({})),
                      patch("score_set._scoring_inputs") as prepare,
                      redirect_stdout(out), redirect_stderr(err)):
                    self.assertEqual(main(options), 1)
                self.assertIn(reason, err.getvalue())
                self.assertEqual(out.getvalue(), "")
                prepare.assert_not_called()

    def test_tuning_publishes_selected_answers_without_rewriting_input(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        set_path, run_path = directory / "set.gz", directory / "run.gz"
        tuning_id = next(qid for n in range(1, 20) if not held_out(qid := f"A{n:03d}"))
        held_id = next(qid for n in range(1, 20) if held_out(qid := f"A{n:03d}"))
        set_path.write_bytes(data(*(agent(qid, pool={"issue:ACME-1": 3}, opened=[], unreadable=[])
                                   for qid in (tuning_id, held_id))))
        saved_header = {"mode": "full", "set_version": 1, "commit": "synthetic"}
        lines = [answer(qid, "issue:ACME-1") for qid in (tuning_id, held_id)]
        write_saved_run(run_path, saved_header, lines)
        original = run_path.read_bytes()
        uploads = []

        def upload(issue, name, path, **kwargs):
            from quality_run import read_saved_run

            self.assertEqual((issue, name), ("ACME-10", "answers-trial.jsonl.gz"))
            saved = read_saved_run(path)
            self.assertEqual(saved.header, {**saved_header, "half": "tuning"})
            self.assertEqual(saved.lines, lines[:1])
            uploads.append(name)

        with (patch("score_set.ReadOnlyDispatch", return_value=FixtureReads({
                  "/api/v1/issues/ACME-10": {"key": "ACME-10"},
              })), patch("score_set.reference_tree", return_value=set()),
              patch("score_set.write_artifact", side_effect=upload),
              redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO())):
            self.assertEqual(main([
                "score", "--set-issue", "ACME-10", "--set-file", str(set_path),
                "--sample", self.sample_file(directory), "--run", f"trial={run_path}", "--half", "tuning",
                "--no-judge", "--model-under-test", "none", "--cache", str(directory),
            ]), 0)
        self.assertEqual(uploads, ["answers-trial.jsonl.gz"])
        self.assertEqual(run_path.read_bytes(), original)

    def test_tuning_scopes_sample_before_grades_but_retains_model_and_refuses_unknown_queries(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        set_path, run_path, sample_path = (directory / name for name in ("set.gz", "run.gz", "sample.jsonl"))
        tuning_id = next(qid for n in range(1, 20) if not held_out(qid := f"A{n:03d}"))
        held_id = next(qid for n in range(1, 20) if held_out(qid := f"A{n:03d}"))
        set_path.write_bytes(data(*(agent(qid, pool={"issue:ACME-1": 3}, opened=[], unreadable=[])
                                   for qid in (tuning_id, held_id))))
        write_saved_run(run_path, {"mode": "full", "set_version": 1}, [answer(tuning_id, "issue:ACME-1")])
        options = ["score", "--set-issue", "ACME-10", "--set-file", str(set_path),
                   "--sample", str(sample_path), "--run", f"trial={run_path}", "--half", "tuning",
                   "--no-judge", "--model-under-test", "none", "--no-save", "--cache", str(directory)]
        with (patch("score_set.ReadOnlyDispatch", return_value=FixtureReads({})),
              patch("score_set.reference_tree", return_value=set()) as tree):
            sample_path.write_bytes(json_lines({
                "pair": f"{held_id}|issue:ACME-1", "score": "held-out sentinel", "model": "kimi-k3.1-pro",
            }))
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                self.assertEqual(main(options), 0, err.getvalue())
            self.assertIn("second judge kimi-k3.1-pro: linear weighted kappa n/a over 0 pairs", out.getvalue())
            self.assertNotIn("held-out", out.getvalue())
            sample_path.write_bytes(json_lines({
                "pair": "unknown-query|issue:ACME-1", "score": 3, "model": "kimi-k3.1-pro",
            }))
            tree.reset_mock()
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                self.assertEqual(main(options), 1)
            self.assertIn("unknown-query not in the set", err.getvalue())
            self.assertEqual(out.getvalue(), "")
            tree.assert_not_called()
