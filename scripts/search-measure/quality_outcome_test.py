"""Check the outcome report and production command with neutral saved answers."""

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
from quality_judge import Judge, JudgePrompt
from quality_judge_test import OTHER_MODEL, PROMPT, SET_MODEL
from quality_outcome import REFERENCE_BAR_QUESTION_ID
from quality_run import MODES, RunRefused, read_saved_run, write_saved_run
from quality_run_test import SearchHandler, write_rows
from quality_score_test import FixtureReads, answer, request
from quality_set import REFERENCE_SET_ISSUE
from quality_set_test import ISSUE, agent, context, data, header, json_lines, person
from score_set import main

GOOD = "issue:ACME-1"
BAD = ("issue:ACME-2", "issue:ACME-3", "issue:ACME-4")
NOVEL = "issue:ACME-5"
LATE = "doc:parcel-late"
TREE = "issue:ACME-72"
CUT = "2026-11-23T21:57:00+01:00"
BAR = REFERENCE_BAR_QUESTION_ID


def baseline_row(qid, mode, *keys, status=200):
    return {"id": qid, "mode": mode, "ts": CUT, "status": status, "took_ms": 1, "degraded": None,
            "results": [(key, key.split(":", 1)[1] if key.startswith("issue:") else None) for key in keys]}


class ArtifactReads(FixtureReads):
    def get_bytes(self, path):
        return self.get(path)


class OutcomeTest(unittest.TestCase):
    def setUp(self):
        self.directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.set_file = self.directory / "set.gz"
        self.sample = self.directory / "sample.jsonl"
        self.sample.write_bytes(json_lines(
            {"pair": f"A052|{GOOD}", "model": OTHER_MODEL, "score": 2},
            {"pair": f"A03|{GOOD}", "model": OTHER_MODEL, "score": 1},
        ))
        self.baseline = self.directory / "baseline.gz"
        self.later = {mode: self.directory / f"{mode}.gz" for mode in MODES}
        self.grades = self.directory / "judgments.jsonl"
        self.abc = ["A052", "A02", "A03"]
        self.people = [BAR, *(f"P{n:02d}" for n in range(1, 9))]
        self.rows = [agent(self.abc[0], pool={GOOD: 2}),
                     agent(self.abc[1], pool={GOOD: 2, **dict.fromkeys(BAD, 0)}),
                     agent(self.abc[2], pool={GOOD: 1}),
                     *(person(qid) for qid in self.people),
                     agent("C01", part="c", pool={GOOD: 2})]
        self.meta = {**header(), "judge_model": SET_MODEL}
        self.set_file.write_bytes(data(*self.rows, meta=self.meta))
        self.base_rows = [baseline_row("A052", "full", status=500), baseline_row("A052", "full_rerun", GOOD),
                          baseline_row("A02", "full", *BAD, GOOD), baseline_row("A03", "full", GOOD),
                          *(baseline_row(qid, "full") for qid in (*self.people, "C01")),
                          *(baseline_row(row["id"], "keywords_only") for row in self.rows)]
        write_rows(self.baseline, *self.base_rows)
        self.clean = [answer("A052", GOOD), answer("A02", GOOD), answer("A03", NOVEL),
                      *(answer(qid, GOOD) for qid in self.people[:5]),
                      *(answer(qid) for qid in self.people[5:]), answer("C01", GOOD)]
        keywords = [answer(row["id"]) for row in self.rows]
        write_saved_run(self.later["keywords_only"], {"mode": "keywords_only", "set_version": 1}, keywords)
        self.grades.write_bytes(json_lines({"query": "A03", "item": NOVEL, "grade": 3, "model": SET_MODEL,
                                            "prompt": JudgePrompt.parse(PROMPT).hash, "at": CUT}))
        self.artifacts = f"/api/v1/issues/{ISSUE}/artifacts"
        self.client = ArtifactReads({
            self.artifacts: [{"kind": "doc", "name": "judge-prompt.md", "id": "rubric"}],
            "/api/v1/artifacts/rubric/text": {"markdown": PROMPT},
            f"/api/v1/issues/{REFERENCE_SET_ISSUE}": {"children": [{"key": "ACME-71"}]},
            "/api/v1/issues/ACME-71": {"children": [{"key": "ACME-72"}]},
            "/api/v1/issues/ACME-72": {"children": []},
            "/api/v1/artifacts/parcel-late": {"issue_key": "ACME-9", "created_at": "2026-11-23T20:57:00.000001Z"},
            **{f"/api/v1/issues/{key.split(':')[1]}": {"created_at": CUT, "status": "todo", "title": key}
               for key in (GOOD, *BAD, NOVEL)},
        })

    def invoke(self, args, expected=0):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            status = main(args)
        self.assertEqual(status, expected, err.getvalue())
        return out.getvalue(), err.getvalue()

    def outcome(self, full, *extra, local_baseline=True, local_judgments=True, judge=False):
        write_saved_run(self.later["full"], {"mode": "full", "set_version": 1}, full)
        args = ["outcome", "--set-issue", ISSUE, "--set-file", str(self.set_file),
                "--sample", str(self.sample),
                "--later-full", str(self.later["full"]), "--later-keywords", str(self.later["keywords_only"]),
                "--cache", str(self.directory / "cache"), "--model-under-test", "none", *extra]
        if local_baseline:
            args.extend(["--baseline", str(self.baseline)])
        if not judge:
            args.append("--no-judge")
            if local_judgments:
                args.extend(["--judgments", str(self.grades)])
        with patch("score_set.ReadOnlyDispatch", return_value=self.client):
            out, _ = self.invoke(args)
        self.assertFalse(any("search/results" in path for path in self.client.paths))
        return out

    def test_local_outcome_with_the_set_judge_and_baseline_does_not_read_set_artifacts(self):
        full = [answer("A03", GOOD) if line["id"] == "A03" else line for line in self.clean]
        out = self.outcome(full, "--judge-model", SET_MODEL, local_judgments=False)
        self.assertIn(f"Judge {SET_MODEL}@judge-prompt.md: 0 judge calls", out)
        self.assertIn(f"second judge {OTHER_MODEL}: linear weighted kappa 1.000 over 2 pairs", out)
        self.assertNotIn(self.artifacts, self.client.paths)

    def test_offline_outcome_refuses_judgments_for_another_prompt(self):
        self.grades.write_bytes(json_lines({"query": "A03", "item": NOVEL, "grade": 3, "model": SET_MODEL,
                                            "prompt": "0123456789ab", "at": CUT}))
        write_saved_run(self.later["full"], {"mode": "full", "set_version": 1}, self.clean)
        with (patch("score_set.ReadOnlyDispatch", return_value=self.client),
              patch("quality_judge.write_artifact") as write,
              patch("quality_judge._gateway_grade") as grade):
            out, err = self.invoke(["outcome", "--set-issue", ISSUE, "--set-file", str(self.set_file),
                                    "--sample", str(self.sample),
                                    "--baseline", str(self.baseline), "--later-full", str(self.later["full"]),
                                    "--later-keywords", str(self.later["keywords_only"]), "--no-judge",
                                    "--model-under-test", "none", "--judgments", str(self.grades)], expected=1)
        self.assertEqual(out, "")
        self.assertIn(f"expected judge {SET_MODEL}@{JudgePrompt.parse(PROMPT).hash}", err)
        write.assert_not_called()
        grade.assert_not_called()

    def test_outcome_refuses_a_family_clash_before_item_metadata_reads(self):
        write_saved_run(self.later["full"], {"mode": "full", "set_version": 1}, self.clean)
        with patch("score_set.ReadOnlyDispatch", return_value=self.client):
            out, err = self.invoke(["outcome", "--set-issue", ISSUE, "--set-file", str(self.set_file),
                                    "--sample", str(self.sample),
                                    "--baseline", str(self.baseline), "--later-full", str(self.later["full"]),
                                    "--later-keywords", str(self.later["keywords_only"]), "--no-judge",
                                    "--model-under-test", "claude-sonnet", "--cache", str(self.directory / "cache")],
                                   expected=1)
        self.assertEqual(out, "")
        self.assertEqual(err, f"judge {SET_MODEL} shares the anthropic family with a model under test\n")
        self.assertEqual(self.client.paths, [])

    def test_production_keeps_finished_mode_when_second_mode_stops(self):
        slug = "set-v1-jsonl-gz"
        self.client.routes[self.artifacts] = [
            {"kind": "file", "slug": slug, "versions": [{"number": 1}]},
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"},
        ]
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        self.client.routes[f"{self.artifacts}/{slug}/versions/1"] = self.set_file.read_bytes()
        bearer = self.directory / "bearer"
        bearer.write_text("stand-in-token\n", encoding="utf-8")
        events = []

        def run_mode(_path, _url, _bearer, mode, _pace, label, path, *, set_issue):
            events.append(("search", mode))
            if mode == "keywords_only":
                raise RunRefused("query A052: last try HTTPError 429")
            write_saved_run(path, {"label": label, "mode": mode, "set_version": 1}, self.clean)

        def upload(issue, name, path, **_options):
            self.assertEqual((issue, name), (ISSUE, "answers-production-full.jsonl.gz"))
            self.assertEqual(read_saved_run(path).lines, self.clean)
            events.append(("save", "full"))

        with (patch.dict(os.environ, DISPATCH_URL="https://example.invalid", DISPATCH_TOKEN_FILE=str(bearer)),
              patch("score_set.ReadOnlyDispatch", return_value=self.client), patch("score_set.time"),
              patch("score_set.run_set", side_effect=run_mode),
              patch("score_set.write_artifact", side_effect=upload)):
            _, err = self.invoke(["production", "--set-issue", ISSUE, "--model-under-test", "none", "--no-judge",
                                  "--baseline", str(self.baseline), "--cache", str(self.directory / "cache")],
                                 expected=1)
        self.assertIn("query A052: last try HTTPError 429", err)
        self.assertEqual(events, [("search", "full"), ("save", "full"), ("search", "keywords_only")])

    def test_share_count_target_rerun_and_ndcg_for_both_modes(self):
        out = self.outcome(self.clean)
        full, keywords = out.split("Mode: keywords_only")
        self.assertIn("Baseline full_rerun used: A052", full)
        self.assertIn("baseline 1 of 2 (50%), later 0 of 2 (0%), target 25% (met)", full)
        self.assertIn("paired difference -50.000 pp [95% CI -100.000, +0.000] pp (n=2)", full)
        self.assertIn("baseline 9 of 9, later 4 of 9, target 4 (met)", full)
        self.assertIn("paired difference -5.000 [95% CI -8.000, -2.000] (n=9)", full)
        # Full agent baseline: 1, 1/log2(5), 1 on the stored pool, but 1, 1/log2(5), 1/(7+1/log2(3)) on the shared pool.
        self.assertIn("nDCG@10: baseline 0.52 (n=3), later 0.97 (n=3)", full)
        self.assertIn("nDCG@10 (stored): baseline 0.81 (n=3), later 0.67 (n=3)", full)
        for part in "abc":
            for half in ("whole", "held-out"):
                self.assertIn(f"Part ({part}) {half}:", full)
                self.assertIn(f"Part ({part}) {half}:", keywords)
        agents_held_out = full.split("Part (a) held-out:\n")[1].split("Part (b)")[0]
        # Under the set's held-out rule A052 and A03 are held out, and so are six of the nine people's queries.
        self.assertIn("nDCG@10 (stored): baseline 1.00 (n=2), later 0.50 (n=2)", agents_held_out)
        people_held_out = full.split("Part (b) held-out:\n")[1].split("Part (c)")[0]
        self.assertIn("baseline 6 of 6, later 3 of 6, target 3 (met)", people_held_out)
        self.assertIn("baseline 2 of 2 (100%), later 2 of 2 (100%), target 50% (not met)", keywords)
        self.assertIn("nDCG@10: baseline 0.00 (n=3), later 0.00 (n=3), paired difference +0.000", keywords)
        self.assertIn(f"{BAR} first later full-search result: 2", keywords)
        self.assertIn(f"Judge {SET_MODEL}@{JudgePrompt.parse(PROMPT).hash}: 0 judge calls", keywords)

    def test_outcome_prints_fallbacks_and_agreement_for_each_side_and_mode(self):
        self.rows[3] = {**self.rows[3], "named": [GOOD, BAD[0]], "pool": {GOOD: 2, BAD[0]: 1}}
        self.set_file.write_bytes(data(*self.rows, meta=self.meta))
        baseline = [{**row, "degraded": "meaning unavailable"} if row["mode"] == "full_rerun" else row
                    for row in self.base_rows]
        write_rows(self.baseline, *baseline)
        later = [{**line, "requests": [request(degraded="meaning unavailable")]} if line["id"] in self.abc[:2]
                 else line for line in self.clean]
        full, keywords = self.outcome(later).split("Mode: keywords_only")
        for block, counts in ((full, (1, 2)), (keywords, (0, 0))):
            for side, count in zip(("baseline", "later"), counts, strict=True):
                self.assertIn(f"{side}: degraded {count}\n", block)
                self.assertIn(f"{side} opened items graded 2 or 3: 3 of 4 graded", block)
                self.assertIn(f"{side} named items graded 2 or 3: 9 of 10 graded", block)

    def test_outcome_refuses_a_later_run_with_missing_queries(self):
        missing = {"A02", "C01"}
        write_saved_run(self.later["full"], {"mode": "full", "set_version": 1},
                        [line for line in self.clean if line["id"] not in missing])
        with patch("score_set.ReadOnlyDispatch", return_value=self.client):
            out, err = self.invoke(["outcome", "--set-issue", ISSUE, "--set-file", str(self.set_file),
                                    "--sample", str(self.sample),
                                    "--baseline", str(self.baseline), "--later-full", str(self.later["full"]),
                                    "--later-keywords", str(self.later["keywords_only"]), "--no-judge",
                                    "--model-under-test", "none", "--judgments", str(self.grades)], expected=1)
        self.assertEqual(out, "")
        for qid in missing:
            self.assertRegex(err, rf"\b{qid}\b")

    def test_ungraded_items_refusal_names_both_halves(self):
        # A02 is tuning and A03 is held out.
        self.client.routes[self.artifacts].append(
            {"kind": "file", "slug": "set-v1-jsonl-gz", "versions": [{"number": 1}]})
        self.client.routes[f"{self.artifacts}/set-v1-jsonl-gz/versions/1"] = self.set_file.read_bytes()
        later = [answer("A02", "issue:ACME-6") if line["id"] == "A02" else
                 answer("A03", GOOD) if line["id"] == "A03" else line for line in self.clean]
        write_saved_run(self.later["full"], {"mode": "full", "set_version": 1}, later)
        write_saved_run(self.later["keywords_only"], {"mode": "keywords_only", "set_version": 1}, [
            answer(row["id"], NOVEL) if row["id"] == "A03" else answer(row["id"]) for row in self.rows
        ])
        with (patch("score_set.ReadOnlyDispatch", return_value=self.client),
              patch("score_set.write_artifact") as upload):
            out, err = self.invoke(["outcome", "--set-issue", ISSUE, "--baseline", str(self.baseline),
                                    "--later-full", str(self.later["full"]),
                                    "--later-keywords", str(self.later["keywords_only"]), "--no-judge",
                                    "--model-under-test", "none", "--cache", str(self.directory / "cache")], expected=1)
        self.assertEqual(out, "")
        self.assertEqual(err, f"Ungraded items (2):\nA02 issue:ACME-6\nA03 {NOVEL}\n")
        upload.assert_not_called()

    def test_a_later_query_that_failed_on_both_tries_is_named_with_its_error_and_counted(self):
        # A final HTTP 503 is scored as a miss and reported with both attempts and the count.
        failed = [answer("A02", requests=[request(503), request(503)]) if line["id"] == "A02" else line
                  for line in self.clean]
        full, _ = self.outcome(failed).split("Mode: keywords_only")
        self.assertRegex(full, r"\bA02\b[^\n]*\b503\b", "the failed query is not named with its error")
        agents = full.split("Part (a) whole:\n")[1].split("Part (a) held-out:")[0]
        measures = [line.strip() for line in agents.splitlines() if line.strip()]
        self.assertTrue(measures)
        for line in measures:
            with self.subTest(line=line):
                self.assertRegex(line, r"\bfailed\b\D{0,20}\b1\b|\b1\b\D{0,20}\bfailed\b")
        # A02 is a miss: the clean answers' "later 0 of 2" becomes 1 of 2.
        self.assertIn("later 1 of 2 (50%)", agents)

    def test_tree_and_post_cut_items_do_not_change_scores_and_date_is_cached(self):
        clean = self.outcome(self.clean)
        modified = [answer("A02", LATE, GOOD) if line["id"] == "A02" else
                    answer(BAR, TREE, GOOD) if line["id"] == BAR else line for line in self.clean]
        excluded = self.outcome(modified)
        self.assertEqual(clean.replace("removed from later answers: 0", "removed from later answers: 1"), excluded)
        self.assertEqual(self.client.paths.count("/api/v1/issues/ACME-1"), 1)
        self.assertEqual(self.client.paths.count("/api/v1/artifacts/parcel-late"), 1)
        self.assertEqual(excluded, self.outcome(modified))
        self.assertEqual(self.client.paths.count("/api/v1/artifacts/parcel-late"), 1)

    def test_date_scan_uses_the_same_owner_hint_as_scoring_to_reach_rank_eleven(self):
        tree_doc = "doc:parcel-tree"
        fillers = [f"issue:ACME-{n}" for n in range(10, 18)]
        self.rows[1]["pool"].update(dict.fromkeys(fillers, 0))
        self.set_file.write_bytes(data(*self.rows, meta=self.meta))
        self.client.routes.update({f"/api/v1/issues/{key.split(':')[1]}": {"created_at": CUT} for key in fillers})
        self.client.routes["/api/v1/artifacts/parcel-tree"] = {"created_at": CUT}
        # Only the baseline gives this document's owner. The later ranking has an
        # ownerless hit for the same document, followed by nine old items and one late item.
        before = [{**row, "results": [*row["results"], (tree_doc, "ACME-72")]}
                  if row["id"] == "A02" and row["mode"] == "full" else row for row in self.base_rows]
        write_rows(self.baseline, *before)
        clean = self.outcome(self.clean)
        modified = [answer("A02", tree_doc, GOOD, *fillers, LATE) if line["id"] == "A02" else line
                    for line in self.clean]
        out = self.outcome(modified)
        self.assertEqual(out, clean.replace("removed from later answers: 0", "removed from later answers: 1"))
        self.assertNotIn("/api/v1/artifacts/parcel-tree", self.client.paths)
        self.assertEqual(self.client.paths.count("/api/v1/artifacts/parcel-late"), 1)

    def test_post_cut_filter_does_not_remove_a_baseline_hit(self):
        write_rows(self.baseline, *(row if not (row["id"] == "A02" and row["mode"] == "full")
                                    else baseline_row("A02", "full", LATE) for row in self.base_rows))
        self.grades.write_bytes(self.grades.read_bytes() + json_lines({
            "query": "A02", "item": LATE, "grade": 3, "model": SET_MODEL,
            "prompt": JudgePrompt.parse(PROMPT).hash, "at": CUT}))
        modified = [answer("A02", LATE, GOOD) if line["id"] == "A02" else line for line in self.clean]
        out = self.outcome(modified)
        self.assertIn("baseline 0 of 2 (0%), later 0 of 2 (0%), target 0% (met)", out)
        self.assertIn("removed from later answers: 1", out)

    def test_default_baseline_download_also_uses_the_sets_saved_judgments(self):
        self.set_file.write_bytes(data(*(dict(row, context=context()) for row in self.rows),
                                       meta={**header(2), "judge_model": SET_MODEL}))
        judge = Judge(SET_MODEL, JudgePrompt.parse(PROMPT))
        judgments = judge.filename.replace(".", "-")
        self.client.routes[self.artifacts] = [
            {"kind": "doc", "name": "judge-prompt.md", "id": "rubric"},
            {"kind": "file", "name": judge.filename, "slug": judgments, "versions": [{"number": 1}]},
            {"kind": "file", "slug": "baseline-answers-jsonl-gz", "versions": [{"number": 7}, {"number": 6}]},
        ]
        self.client.routes["/api/v1/artifacts/rubric/text"] = {"markdown": PROMPT}
        judgment_path = f"{self.artifacts}/{judgments}/versions/1"
        self.client.routes[judgment_path] = self.grades.read_bytes()
        newest = f"{self.artifacts}/baseline-answers-jsonl-gz/versions/7"
        self.client.routes[newest] = self.baseline.read_bytes()
        out = self.outcome(self.clean, local_baseline=False, local_judgments=False)
        self.assertIn("Baseline full_rerun used: A052", out)
        self.assertIn(f"Judge {judge.id}: 0 judge calls", out)
        self.assertIn(judgment_path, self.client.paths)
        self.assertIn(newest, self.client.paths)

    def test_another_judge_regrades_both_raw_baseline_modes_and_changes_denominator(self):
        self.client.routes[self.artifacts] = [{"kind": "doc", "name": "judge-prompt.md", "id": "rubric"}]
        self.client.routes["/api/v1/artifacts/rubric/text"] = {"markdown": PROMPT}
        rows = [dict(row, text=f"Parcel {row['id']}") if row["part"] == "a" else row for row in self.rows]
        self.set_file.write_bytes(data(*rows, meta=self.meta))
        before = [row for row in self.base_rows if not (row["id"] == "A03" and row["mode"] == "keywords_only")]
        before.append(baseline_row("A03", "keywords_only", TREE))
        before = [row if not (row["id"] == "A03" and row["mode"] == "full")
                  else baseline_row("A03", "full", "issue:ACME-71") for row in before]
        write_rows(self.baseline, *before)
        for index in (71, 72):
            self.client.routes[f"/api/v1/issues/ACME-{index}"].update(title=f"Parcel {index}", status="todo")
        called = set()

        def grade(judge, prompt, _url, _key):
            called.add((judge.model, prompt))
            irrelevant = "Parcel A02" in prompt or ("Parcel A03" in prompt and "Issue ACME-1 " in prompt)
            score = 1 if irrelevant else 2
            return {"grade": score}, 1

        with (patch("quality_judge._gateway_grade", side_effect=grade), patch("quality_judge.write_artifact"),
              patch.dict(os.environ, ANTHROPIC_BASE_URL="https://example.invalid",
                         LEGION_GATEWAY_KEY_INFRA="stand-in-key")):
            out = self.outcome(self.clean, "--judge-model", OTHER_MODEL, "--second-judge", SET_MODEL,
                               "--judge-workers", "1", judge=True)
        prompts = [prompt for model, prompt in called if model == OTHER_MODEL]
        for key in ("ACME-71", "ACME-72"):
            self.assertTrue(any(f"Issue {key} " in prompt for prompt in prompts))
        # A02 loses eligibility. A03's novel grade does not make its version-1 pool relevant.
        self.assertIn("baseline 0 of 1 (0%), later 0 of 1 (0%), target 0% (met)", out)
        self.assertIn(f"Judge {OTHER_MODEL}@", out)

    def test_production_refuses_model_family_clash_before_search_or_write(self):
        slug = "set-v1-jsonl-gz"
        self.client.routes.update({
            self.artifacts: [
                {"kind": "file", "slug": slug, "versions": [{"number": 1}]},
                {"kind": "doc", "name": "judge-prompt.md", "id": "rubric"},
            ],
            f"{self.artifacts}/{slug}/versions/1": data(agent("A052", pool={GOOD: 2}), meta=self.meta),
            "/api/v1/artifacts/rubric/text": {"markdown": PROMPT},
        })
        write_rows(self.baseline, *(baseline_row("A052", mode, GOOD) for mode in MODES))
        server = self.start_search_server()
        bearer = self.directory / "bearer"
        bearer.write_text("stand-in-token\n", encoding="utf-8")
        with (patch.dict(os.environ, DISPATCH_URL=f"http://127.0.0.1:{server.server_port}",
                         DISPATCH_TOKEN_FILE=str(bearer), no_proxy="127.0.0.1"),
              patch("score_set.ReadOnlyDispatch", return_value=self.client),
              patch("score_set.write_artifact") as write):
            _, err = self.invoke(["production", "--set-issue", ISSUE, "--baseline", str(self.baseline),
                                  "--model-under-test", "claude-sonnet", "--no-judge"], expected=1)
        self.assertEqual(err, f"judge {SET_MODEL} shares the anthropic family with a model under test\n")
        self.assertEqual(len(server.requests), 0)
        write.assert_not_called()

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
        for gateway_env, message in (
            ({"ANTHROPIC_BASE_URL": "https://example.invalid"},
             "set the gateway key environment variable PARCEL_KEY"),
            ({"PARCEL_KEY": "stand-in-key"},
             "give an HTTP(S) gateway URL with --gateway-url or ANTHROPIC_BASE_URL"),
        ):
            env = dict(gateway_env, DISPATCH_URL="https://example.invalid",
                       DISPATCH_TOKEN_FILE=str(bearer))
            with (self.subTest(gateway_env=tuple(gateway_env)), patch.dict(os.environ, env, clear=True),
                  patch("score_set.ReadOnlyDispatch", return_value=self.client),
                  patch("score_set.run_set", side_effect=RunRefused("unexpected search")) as search,
                  patch("score_set.write_artifact") as write):
                out, err = self.invoke(["production", "--set-issue", ISSUE, "--model-under-test", "none",
                                        "--gateway-key-env", "PARCEL_KEY"], expected=1)
                search.assert_not_called()
                write.assert_not_called()
                self.assertEqual(out, "")
                self.assertEqual(err, message + "\n")

    def start_search_server(self):
        server = HTTPServer(("127.0.0.1", 0), SearchHandler)
        self.addCleanup(server.server_close)
        server.requests = []
        server.answers = [(200, {"results": [{"kind": "issue", "id": "ACME-1"}]}) for _ in MODES]
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .02}, daemon=True)
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        return server

    def test_production_paces_search_modes_and_publishes_each_report_once(self):
        one = agent("A052", pool={GOOD: 2})
        versions = {number: data(dict(one, context=context()), meta={**header(number, frozen=number == 2),
                                                                     "judge_model": SET_MODEL}) for number in (2, 3)}
        baseline = self.directory / "one.gz"
        write_rows(baseline, *(baseline_row("A052", mode, GOOD) for mode in MODES))
        names = {mode: f"answers-production-{mode}.jsonl.gz" for mode in MODES}
        self.client.routes.update({self.artifacts: [
            {"kind": "file", "slug": f"set-v{number}-jsonl-gz", "versions": [{"number": 1}]} for number in versions
        ] + [
            {"kind": "file", "slug": name.replace(".", "-"), "name": name,
             "versions": [{"number": 1, "token": f"token:{mode}"}]} for mode, name in names.items()
        ] + [{"kind": "doc", "name": "judge-prompt.md", "id": "rubric"}],
            "/api/v1/artifacts/rubric/text": {"markdown": PROMPT},
            **{f"{self.artifacts}/set-v{n}-jsonl-gz/versions/1": contents for n, contents in versions.items()},
        })
        server = self.start_search_server()
        bearer = self.directory / "bearer"
        bearer.write_text("stand-in-token\n", encoding="utf-8")
        self.client.token = "stand-in-token"
        written = {}
        waits = []

        def record_pause(seconds):
            waits.append((seconds, len(server.requests)))

        def upload(issue, name, path, *, omit_env, token=None):
            self.assertEqual(issue, ISSUE)
            saved = read_saved_run(path)
            self.assertEqual(name, names[saved.mode])
            self.assertIsNone(token)
            self.assertNotIn(name, written)
            written[name] = saved

        with patch.dict(os.environ, DISPATCH_URL=f"http://127.0.0.1:{server.server_port}",
                        DISPATCH_TOKEN_FILE=str(bearer), no_proxy="127.0.0.1"), \
                patch("score_set.ReadOnlyDispatch", return_value=self.client), \
                patch("score_set.write_artifact", side_effect=upload), \
                patch("score_set.time", SimpleNamespace(sleep=record_pause)):
            out, _ = self.invoke(["production", "--set-issue", ISSUE, "--baseline", str(baseline),
                                  "--cache", str(self.directory / "cache"), "--model-under-test", "none", "--no-judge"])
        self.assertCountEqual([params.get("keywords_only", []) for _, _, params, *_ in server.requests],
                              [[], ["true"]])
        self.assertEqual([row[3:] for row in server.requests], [(SEARCH_USER_AGENT, "Bearer stand-in-token")] * 2)
        self.assertEqual(waits, [(1.0, 1)])
        self.assertCountEqual(written, names.values())
        for mode, name in names.items():
            self.assertEqual(written[name].header["label"], f"production-{mode}")
            self.assertEqual(written[name].header["set_version"], 2)
            self.assertEqual(written[name].header["pace_s"], 1.0)
            self.assertIn(f"production-{mode}: ", out)
        self.assertIn("nDCG@10: baseline 1.00 (n=1), later 1.00 (n=1)", out)
