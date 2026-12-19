"""Exercise the no-loss gate with neutral saved answers and an in-memory Dispatch."""

import hashlib
import io
import itertools
import json
import os
import subprocess
import tempfile
import threading
import unittest
from contextlib import redirect_stderr, redirect_stdout
from dataclasses import replace
from http.server import HTTPServer
from pathlib import Path
from unittest.mock import Mock, patch

import quality_score
from dispatch_read import DispatchRefused
from measure_test import FakeClock
from quality_gate import (DRY_RECORD, GATE_RECORD, METRIC, LeaveOut, case_wordings, compare, fold_query, mode_numbers,
                          scored_held_out, start_check, tuning_skipped_classes, tuning_verdict)
from quality_judge import Judge, JudgePrompt
from quality_judge_test import OTHER_MODEL, PROMPT
from quality_outcome_test import baseline_row
from quality_run import MODES, write_saved_run
from quality_run_test import SearchHandler, write_rows
from quality_score import Estimate, ScoreRefused, boot_ci
from quality_score_test import answer, judgments, request, run
from quality_set import REFERENCE_SET_ISSUE, ClassRule, classify, read_set, select_half
from quality_set_test import (CLASS_RULE, ISSUE, ITEM, agent, context, data, header, held_out, json_lines, person,
                              sourced)
from score_set import main

CHANGE = "ACME-100"
DRY_ISSUE = "ACME-101"
BAD = "issue:ACME-2"


def paired(values, part="a", query_class=None, *, half="held-out"):
    return {(part, query_class, half): {METRIC: Estimate(len(values), *boot_ci(values))}}


class VerdictTest(unittest.TestCase):
    def test_agent_mean_and_interval_rules(self):
        for values, mean, lower, verdict, reasons in (
            ([-.04, .06], .01, -.04, "pass", []),
            ([-.06, .08], .01, -.06, "fail", ["Agent interval lower end is not above -0.05"]),
            ([-.05, .07], .01, -.05, "fail", ["Agent interval lower end is not above -0.05"]),
            ([-.01], -.01, -.01, "fail", ["Agent mean is below 0"]),
        ):
            with self.subTest(values=values):
                numbers = mode_numbers(paired(values), [], {})
                self.assertAlmostEqual(numbers["agents"]["mean"], mean)
                self.assertAlmostEqual(numbers["agents"]["lo"], lower)
                self.assertEqual(numbers["verdict"], verdict)
                self.assertEqual(numbers["reasons"], reasons)

    def test_agent_class_minimum_and_people_have_no_minimum(self):
        for count in (19, 20):
            with self.subTest(count=count):
                groups = paired([-.01] * count + [.03] * 20) | paired([-.01] * count, query_class="short")
                numbers = mode_numbers(groups, ["short"], {"short": count})
                self.assertEqual(numbers["verdict"], "pass" if count == 19 else "fail")
                self.assertEqual(numbers["aimed_classes"]["short"]["n"], count)
                self.assertLess(numbers["agent_classes"]["short"]["hi"], 0)
        numbers = mode_numbers(paired([.01]) | paired([-.02], part="b"), [], {})
        self.assertEqual(numbers["verdict"], "fail")
        self.assertEqual(numbers["reasons"], ["People's part (b) interval is wholly below 0"])
        self.assertEqual(mode_numbers(paired([.01]) | paired([-.02, 0], part="b"), [], {})["verdict"], "pass")

    def test_tuning_verdict_keeps_agent_and_people_thresholds(self):
        held = (paired([-.9]) | paired([-.9], part="b") | paired([-.9], part="c")
                | paired([-.9], query_class="short"))
        for agents, people, reasons in (
            ([0], {}, []),
            ([-.01], {}, ["Agent mean is below 0"]),
            ([-.05, .07], {}, ["Agent interval lower end is not above -0.05"]),
            ([-.049, .069], {}, []),
            ([], {}, ["Agent part has no paired tuning nDCG@10"]),
            ([.01], {"b": [-.01]}, ["People's part (b) interval is wholly below 0"]),
            ([.01], {"c": [-.01]}, ["People's part (c) interval is wholly below 0"]),
            ([.01], {"b": [-.02, 0], "c": [.01]}, []),
        ):
            with self.subTest(agents=agents, people=people):
                tuning = paired(agents, half="tuning")
                for part, values in people.items():
                    tuning |= paired(values, part=part, half="tuning")
                numbers = mode_numbers(held | tuning, ["short"], {"short": 20}, half="tuning")
                self.assertEqual(numbers["verdict"], "fail" if reasons else "pass")
                self.assertEqual(numbers["reasons"], reasons)
                self.assertEqual(set(numbers["people"]), set(people))
                self.assertEqual(numbers["agent_classes"]["short"]["n"], 0)
                self.assertEqual(numbers["aimed_classes"]["short"]["tuning_size"], 20)

    def test_class_loss_uses_agent_tuning_minimum_and_frozen_header(self):
        meta = header()
        meta["class_rule"] = {**meta["class_rule"], "long": "len(text.split()) >= 2"}

        def ids(prefix, held):
            return [qid for n in range(1, 200) if held_out(qid := f"{prefix}{n:03d}") == held][:20]

        tuning_ids, held_ids = ids("AT", False), ids("AH", True)
        fields = {"text": "parcel delivery", "class": "long", "pool": {ITEM: 3},
                  "opened": [], "unreadable": []}
        other_parts = []
        for part in ("b", "c"):
            for qid in ids(part.upper(), False):
                row = {**person(qid), **fields, "part": part}
                if part == "c":
                    del row["named"]
                other_parts.append(row)

        class HeldOutQuery:
            held_out = True

            def __init__(self, qid):
                self.id = qid

            def __getattr__(self, name):
                raise AssertionError(f"held-out query reached {name}")

        class HeldOutEstimates:
            def get(self, *_args):
                raise AssertionError("held-out estimates reached a tuning verdict")

        for count in (19, 20):
            canonical = read_set(data(
                *(agent(qid, **fields) for qid in (*tuning_ids[:count], *held_ids)),
                *other_parts, meta=meta,
            ), ISSUE)
            self.assertEqual({query.query_class for query in canonical.queries}, {"long"})
            guarded = replace(canonical, queries=[
                HeldOutQuery(query.id) if query.held_out else query for query in canonical.queries
            ])
            for upper in (-.01, 0, .01, None):
                with self.subTest(agent_tuning_size=count, upper=upper):
                    value = Estimate(3 if upper is not None else 0, *boot_ci([upper] * 3))
                    raw_paired = {
                        ("a", None, "tuning"): {"nDCG@10": Estimate(1, *boot_ci([.01]))},
                        ("a", "long", "tuning"): {"nDCG@10": value},
                        **{(part, None, "tuning"): {"nDCG@10": Estimate(1, *boot_ci([0]))}
                           for part in ("b", "c")},
                        **{(part, query_class, half): HeldOutEstimates()
                           for part in ("a", "b", "c") for query_class in (None, "long")
                           for half in ("held-out", "whole")},
                    }
                    skipped = tuning_skipped_classes(guarded, raw_paired)
                    self.assertEqual(skipped, ["long"] if count == 20 and upper is not None and upper < 0 else [])
                    # These prepared effective estimates stand for fused order in the skipped class.
                    effective_value = replace(value, mean=0, lo=0, hi=0) if skipped else value
                    effective_paired = raw_paired | {("a", "long", "tuning"): {"nDCG@10": effective_value}}
                    numbers = tuning_verdict(guarded, effective_paired, aimed=("long",))
                    self.assertEqual(numbers["verdict"], "pass")
                    self.assertNotIn("skip_classes", numbers)
                    self.assertEqual(numbers["agent_classes"]["long"]["tuning_size"], count)
                    self.assertEqual(numbers["agent_classes"]["long"]["n"], value.n)
                    self.assertEqual(numbers["aimed_classes"]["long"], numbers["agent_classes"]["long"])
                    self.assertEqual(numbers["agent_classes"]["short"]["tuning_size"], 0)
                    self.assertNotIn("held_out_size", numbers["agent_classes"]["long"])
                    self.assertEqual(set(numbers["people"]), {"b", "c"})
            self.assertEqual(canonical.meta, meta)
            self.assertEqual(canonical.half, "all")
            self.assertEqual(len(canonical.queries), count + 60)

    def test_skipped_class_passes_only_after_fused_answers_are_rescored(self):
        rows = []
        for prefix, query_class, text in (
            ("L", "long", "parcel delivery tracking number status"),
            ("S", "short", "parcel delivery"),
        ):
            qids = [qid for n in range(1, 200) if not held_out(qid := f"{prefix}{n:03d}")][:20]
            rows.extend(agent(qid, text=text, pool={ITEM: 3}, opened=[], unreadable=[],
                              **{"class": query_class}) for qid in qids)
        canonical = read_set(data(*rows), ISSUE)
        tuning = select_half(canonical, "tuning")
        bad = "issue:ACME-2"
        fused_lines, raw_lines = [], []
        for query in tuning.queries:
            order = (ITEM, bad) if query.query_class == "long" else (bad, ITEM)
            fused_lines.append(answer(query.id, *order))
            raw_lines.append(answer(query.id, *reversed(order)))
        fused, raw = run(*fused_lines), run(*raw_lines)
        grades = judgments(tuning, {(query.id, bad): 0 for query in tuning.queries})
        runs = {"fused": fused, "raw": raw}
        raw_sides = quality_score.score_runs(tuning, runs, "synthetic-judge", grades)
        raw_paired = quality_score.paired_differences(
            tuning, raw_sides["fused"], raw_sides["raw"], measures=("nDCG@10",),
        )
        self.assertLess(raw_paired["a", "long", "tuning"]["nDCG@10"].hi, 0)
        self.assertGreater(raw_paired["a", "short", "tuning"]["nDCG@10"].lo, 0)
        skipped = tuning_skipped_classes(canonical, raw_paired)
        self.assertEqual(skipped, ["long"])
        self.assertEqual(tuning_verdict(canonical, raw_paired, aimed=("short",))["verdict"], "fail")

        fused_by_id = {line["id"]: line for line in fused.lines}
        skipped_ids = {query.id for query in tuning.queries if query.query_class in skipped}
        effective = replace(raw, lines=[
            fused_by_id[line["id"]] if line["id"] in skipped_ids else line for line in raw.lines
        ])
        # Keep the raw run in the comparison so rescoring uses the same shared candidate pool.
        effective_sides = quality_score.score_runs(
            tuning, runs | {"effective": effective}, "synthetic-judge", grades,
        )
        for label in runs:
            self.assertEqual(effective_sides[label].per_query, raw_sides[label].per_query)
        for query in tuning.queries:
            source = "fused" if query.id in skipped_ids else "raw"
            self.assertEqual(effective_sides["effective"].per_query[query.id],
                             raw_sides[source].per_query[query.id])
        effective_paired = quality_score.paired_differences(
            tuning, effective_sides["fused"], effective_sides["effective"], measures=("nDCG@10",),
        )
        self.assertEqual(effective_paired["a", "long", "tuning"]["nDCG@10"], Estimate(20, 0, 0, 0))
        self.assertEqual(tuning_skipped_classes(canonical, effective_paired), [])
        numbers = tuning_verdict(canonical, effective_paired, aimed=("short",))
        self.assertEqual(numbers["verdict"], "pass")
        self.assertEqual(numbers["reasons"], [])
        self.assertGreater(numbers["agents"]["mean"], 0)
        self.assertGreaterEqual(numbers["agents"]["lo"], 0)
        self.assertEqual(numbers["agent_classes"]["long"]["tuning_size"], 20)
        self.assertNotIn("skip_classes", numbers)
        self.assertEqual(skipped, ["long"])
        self.assertLess(raw_paired["a", "long", "tuning"]["nDCG@10"].hi, 0)


def artifact_path(issue, name):
    return f"/api/v1/issues/{issue}/artifacts/{name.replace('.', '-')}"


class DispatchFixture:
    base = "https://example.invalid"

    def __init__(self, rows):
        self.records = {}
        self.reads = []
        self.slugs = {}
        self.names = {}
        self.set_rows(rows)

    def set_rows(self, rows):
        self.routes = {f"/api/v1/issues/{REFERENCE_SET_ISSUE}": {"children": []},
                       f"/api/v1/issues/{CHANGE}": {"key": CHANGE},
                       f"/api/v1/issues/{DRY_ISSUE}": {"key": DRY_ISSUE},
                       f"/api/v1/issues/{ISSUE}": {"key": ISSUE},
                       f"/api/v1/issues/{ISSUE}/artifacts": [
                           {"kind": "file", "slug": f"set-v{n}-jsonl-gz", "versions": [{"number": 1}]}
                           for n in (1, 2, 3)]}
        later = {2: lambda row: dict(row, context=context()), 3: sourced}
        for version in (1, 2, 3):
            self.routes[f"/api/v1/issues/{ISSUE}/artifacts/set-v{version}-jsonl-gz/versions/1"] = data(
                *(later[version](row) if version > 1 else row for row in rows),
                meta=header(version, frozen=version != 3))

    def get(self, path):
        self.reads.append(path)
        if path in self.routes and not path.endswith("/artifacts"):
            return self.routes[path]
        if path.endswith("/artifacts"):
            return [*self.routes.get(path, []), *(
                {"kind": "file", "slug": root.rsplit("/", 1)[1], "name": self.names[root],
                 "versions": self.versions(versions)}
                for root, versions in self.records.items() if root.rsplit("/", 1)[0] == path
            )]
        root, sep, number = path.partition("/versions/")
        if root in self.records:
            versions = self.records[root]
            if sep:
                return versions[int(number) - 1]
            return {"versions": self.versions(versions)}
        raise DispatchRefused(404, "NOT_FOUND")

    @staticmethod
    def versions(contents):
        return [{"number": n, "token": f"token-{n}"} for n in range(len(contents), 0, -1)]

    def record_path(self, issue, name):
        slug = self.slugs.get(name)
        return f"/api/v1/issues/{issue}/artifacts/{slug}" if slug else artifact_path(issue, name)

    def get_bytes(self, path):
        return self.get(path)

    def dispatch(self, command, *, env, check):
        executable, action, *flags = command
        if (executable, action) != ("fixture-dispatch", "artifact") or "--force" not in flags:
            raise AssertionError(command)
        flags.remove("--force")
        values = dict(zip(flags[::2], flags[1::2]))
        path = self.record_path(values["--issue"], values["--name"])
        self.names[path] = values["--name"]
        versions = self.records.setdefault(path, [])
        is_answer = values["--name"].startswith("answers-")
        expected = {"document": f"token-{len(versions)}"} if versions and not is_answer else None
        token = json.loads(values.get("--precondition-json", "null"))
        if token != expected:
            raise AssertionError("incorrect file version precondition")
        versions.append(Path(values["--path"]).read_bytes())
        return subprocess.CompletedProcess(command, 0)

    def history(self, issue, name):
        return list(map(json.loads, self.records.get(self.record_path(issue, name), [])))


class GateCommandTest(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        ids = (f"H{n:04d}" for n in itertools.count())
        self.held = list(itertools.islice(filter(held_out, ids), 100))
        self.tuning = next(qid for i in itertools.count() if not held_out(qid := f"T{i:04d}"))
        self.ids = [*self.held, self.tuning]
        self.client = DispatchFixture([agent(qid, pool={ITEM: 3, BAD: 0}) for qid in self.ids])
        self.enterContext(patch("score_set.ReadOnlyDispatch", return_value=self.client))
        self.enterContext(patch("quality_gate.ReadOnlyDispatch", return_value=self.client))
        self.enterContext(patch("quality_dispatch.subprocess.run", side_effect=self.client.dispatch))
        self.enterContext(patch.dict(os.environ, {"DISPATCH_BIN": "fixture-dispatch"}))
        self.options = {}
        for mode, suffix in zip(MODES, ("full", "keywords")):
            for side in ("main", "change"):
                self.options[f"--{side}-{suffix}"] = self.write_run(f"{side}-{suffix}", mode)

    def write_run(self, label, mode, hits=None, version=2, requests=None, *, header_label=None):
        path = self.root / f"{label}.jsonl.gz"
        hits = hits or {}
        requests = requests or {}
        write_saved_run(path, {"label": label if header_label is None else header_label,
                               "mode": mode, "set_version": version},
                        [answer(qid, *hits.get(qid, (ITEM,)), requests=requests.get(qid)) for qid in self.ids])
        return str(path)

    def invoke(self, args, status=0):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            result = main(args)
        self.assertEqual(result, status, err.getvalue() + out.getvalue())
        return out.getvalue(), err.getvalue()

    def gate(self, *extras, status=0, aim="short", options=None, model_under_test="none", judge=False):
        options = self.options if options is None else options
        args = ["gate", "--issue", CHANGE, "--commit", "deadbeef", "--set-issue", ISSUE,
                "--cache", str(self.root / "cache"), "--model-under-test", model_under_test]
        if not judge:
            args.append("--no-judge")
        if aim is not None:
            args.extend(["--aim", aim])
        return self.invoke([*args, *(word for pair in options.items() for word in pair), *extras], status)

    def test_class_size_uses_held_out_set_queries_without_ndcg(self):
        for size in (19, 20):
            with self.subTest(size=size):
                undefined = set(self.held[:2])
                losses = self.held[2:size]
                gains = self.held[size:]
                self.client.set_rows([
                    agent(qid, pool={ITEM: 0 if qid in undefined else 3, BAD: 0},
                          **({"class": "long", "text": "find my missing parcel label"} if qid in gains else {}))
                    for qid in self.ids
                ])
                main_full = self.write_run("main-class", "full", {qid: (BAD, ITEM) for qid in gains})
                change_full = self.write_run("change-class", "full", {qid: (BAD, ITEM) for qid in losses})
                verdict = "pass" if size == 19 else "fail"
                out, err = self.gate(status=int(size == 20), options=self.options | {
                    "--main-full": main_full, "--change-full": change_full})
                self.assertEqual(err, "")
                self.assertEqual(out.splitlines()[-1], f"Gate verdict: {verdict}")
                full = out.split("Whole change: full\n")[1].split("Whole change: keywords_only\n")[0]
                self.assertIn(f"n={size - 2}; scored held-out size={size}", full)
                self.assertEqual("fewer than 20 scored held-out queries" in full, size == 19)
                record = self.client.history(CHANGE, GATE_RECORD)[-1]
                for reading in record["numbers"]["modes"]["full"]["readings"].values():
                    short = reading["agent_classes"]["short"]
                    self.assertEqual((short["held_out_size"], short["n"]), (size, size - 2))
                    self.assertLess(short["hi"], 0)
                    self.assertEqual(reading["aimed_classes"]["short"], short)
                    self.assertEqual(reading["verdict"], verdict)

    def test_mode_and_step_reports_record_fallbacks_and_agreement_for_each_side(self):
        self.client.set_rows([
            agent(qid, pool={ITEM: 3, BAD: 1}, opened=[ITEM, BAD]) for qid in self.ids
        ] + [dict(person("P001"), named=[ITEM, BAD], pool={ITEM: 2, BAD: 1})])
        self.ids.append("P001")
        modes = {}
        for mode, suffix in zip(MODES, ("full", "keywords")):
            for side in ("main", "change"):
                count = 1 if side == "main" else 2
                requests = {qid: [request(degraded="meaning unavailable")] for qid in self.held[:count]}
                modes[f"--{side}-{suffix}"] = self.write_run(f"{side}-{suffix}", mode, requests=requests)
        step_paths = [self.write_run(f"step-{mode}", mode) for mode in MODES]
        out, _ = self.gate("--step", f"parcels={','.join(step_paths)}", options=modes)
        record, = self.client.history(CHANGE, GATE_RECORD)
        for label, entries in (("Whole change", record["numbers"]["modes"]),
                               ("parcels", record["numbers"]["steps"]["parcels"])):
            for mode, numbers in entries.items():
                with self.subTest(label=label, mode=mode):
                    main_degraded = int(mode == "full")
                    change_degraded = 2 * int(mode == "full" and label == "Whole change")
                    block = out.split(f"{label}: {mode}\n")[1].split("  Verdict", 1)[0]
                    self.assertIn(f"  main: degraded {main_degraded}\n", block)
                    self.assertIn(f"  change: degraded {change_degraded}\n", block)
                    self.assertEqual(numbers["degraded"], {"main": main_degraded, "change": change_degraded})
                    for side in ("main", "change"):
                        self.assertIn(f"{side} opened items graded 2 or 3: 101 of 202 graded", block)
                        self.assertIn(f"{side} named items graded 2 or 3: 1 of 2 graded", block)
                        self.assertEqual(numbers["agreement"][side], {"opened": [101, 202], "named": [1, 2]})

    def test_gate_refuses_invalid_step_names_before_any_write(self):
        files = f"{self.options['--change-full']},{self.options['--change-keywords']}"
        for name, reason in (("parcel/labels", "is not filename-safe"),
                             ("main", "is reserved"), ("change", "is reserved")):
            with self.subTest(name=name):
                out, err = self.gate("--step", f"{name}={files}", status=1)
                self.assertEqual(err, f"step name {name!r} {reason}\n")
                self.assertEqual(out, "")
                self.assertEqual(self.client.records, {})

    def test_scratch_gate_refuses_local_judgments_without_published_prompt(self):
        judgments = self.root / "judgments.jsonl"
        judgments.write_bytes(json_lines({"query": self.held[0], "item": ITEM, "grade": 0,
                                          "model": header()["judge_model"], "prompt": "0123456789ab",
                                          "at": "2026-11-23T20:57:00Z"}))
        with patch("quality_judge._gateway_grade") as grade:
            out, err = self.gate("--judgments", str(judgments), status=1)
        self.assertEqual(out, "")
        self.assertEqual(err, f"{ISSUE}: no judge-prompt.md document\n")
        self.assertEqual(self.client.records, {})
        grade.assert_not_called()

    def test_gate_uploads_each_input_after_grading_and_scoring_before_saving(self):
        from score_set import _prepare_scoring, compare_gate, save_record

        prior, expected = {}, {}

        def check_writes(wanted):
            set_writes = {path: versions for path, versions in self.client.records.items()
                          if path.startswith(f"/api/v1/issues/{ISSUE}/artifacts/")}
            self.assertEqual(set_writes, wanted)

        def before_upload(function, *args, **kwargs):
            check_writes(prior)
            return function(*args, **kwargs)

        def record(*args, **kwargs):
            self.assertEqual(grading.call_count, 1)
            self.assertEqual(comparison.call_count, 4)
            check_writes(expected)
            return save_record(*args, **kwargs)

        with (patch("score_set._prepare_scoring", side_effect=lambda *a, **kw: before_upload(_prepare_scoring, *a, **kw))
              as grading, patch("score_set.compare_gate", side_effect=lambda *a, **kw: before_upload(compare_gate, *a, **kw))
              as comparison, patch("score_set.save_record", side_effect=record) as saving):
            for attempt in ("first", "second"):
                options, steps = {}, []
                for mode, suffix in zip(MODES, ("full", "keywords")):
                    for side in ("main", "change", "parcels"):
                        label = f"{attempt}-{side}-{suffix}"
                        path = self.write_run(label, mode, header_label="" if attempt == "second" else label)
                        name = f"answers-gate-acme-100-{side}-{mode}.jsonl.gz"
                        expected.setdefault(artifact_path(ISSUE, name), []).append(Path(path).read_bytes())
                        if side == "parcels":
                            steps.append(path)
                        else:
                            options[f"--{side}-{suffix}"] = path
                out, _ = self.gate("--step", f"parcels={','.join(steps)}", options=options)
                self.assertIn("Gate verdict: pass", out.splitlines()[-1])
                saving.assert_called_once()
                prior = {path: versions.copy() for path, versions in expected.items()}
                for mock in (grading, comparison, saving):
                    mock.reset_mock()

    def test_refuses_model_family_clash_before_any_write(self):
        out, err = self.gate(model_under_test="claude-sonnet", status=1)
        self.assertEqual(out, "")
        self.assertEqual(err, "judge claude-opus-5-5 shares the anthropic family with a model under test\n")
        self.assertEqual(list(self.client.records), [])

    def test_refuses_stored_second_judge_family_clash_before_any_write(self):
        slug = "judge2-sample-v2-jsonl"
        artifacts = f"/api/v1/issues/{ISSUE}/artifacts"
        self.client.routes[artifacts].extend([
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"},
            {"kind": "file", "slug": slug, "versions": [{"number": 1}]},
        ])
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        self.client.routes[f"{artifacts}/{slug}/versions/1"] = json_lines(
            {"pair": f"{self.held[0]}|{ITEM}", "score": 3, "model": "gemini-pro"})
        out, err = self.gate(model_under_test="gemini-flash", status=1)
        self.assertEqual(out, "")
        self.assertEqual(err, "second judge gemini-pro shares the google family with a model under test\n")
        self.assertEqual(self.client.records, {})

    def test_ungraded_items_refusal_names_only_tuning_pairs_in_gate_and_dry_run(self):
        full = self.write_run("ungraded-full", "full", {self.tuning: ("issue:ACME-4",)})
        keywords = self.write_run("ungraded-keywords", "keywords_only", {self.held[0]: ("issue:ACME-3",)})
        options = self.options | {"--change-full": full, "--change-keywords": keywords}
        for extra in ((), ("--dry-run", "--record-issue", DRY_ISSUE)):
            with self.subTest(dry_run=bool(extra)):
                out, err = self.gate(*extra, options=options, status=1)
                self.assertEqual(out, "")
                self.assertEqual(err, f"Ungraded items (2):\n{self.tuning} issue:ACME-4\nUngraded items, held-out: 1\n")
                self.assertEqual(self.client.records, {})
        step_full = self.write_run("ungraded-step", "full", {self.held[1]: ("issue:ACME-5",)})
        out, err = self.gate("--step", f"parcels={step_full},{keywords}", options=options, status=1)
        self.assertEqual(out, "")
        self.assertEqual(err, f"Ungraded items (3):\n{self.tuning} issue:ACME-4\nUngraded items, held-out: 2\n")
        self.assertEqual(self.client.records, {})

    def test_refuses_invalid_judging_options_before_any_write(self):
        for judge, option, value, message in (
            (True, "--judge-workers", "0", "--judge-workers must be positive"),
            (False, "--judge-workers", "0", "--judge-workers must be positive"),
        ):
            with self.subTest(judge=judge, option=option):
                out, err = self.gate(option, value, judge=judge, status=1)
                self.assertEqual(out, "")
                self.assertEqual(err, message + "\n")
                self.assertEqual(self.client.records, {})

    def test_gate_without_prompt_refuses_before_any_write(self):
        out, err = self.gate(judge=True, status=1)
        self.assertEqual(out, "")
        self.assertEqual(err, f"{ISSUE}: no judge-prompt.md document\n")
        self.assertEqual(self.client.records, {})

    def test_refused_step_with_bad_last_try_writes_nothing(self):
        path = self.write_run("bad-step", "full", {self.tuning: ()},
                              requests={self.tuning: [request(503), request(401)]})
        out, err = self.gate("--step", f"parcels={path},{self.options['--change-keywords']}", status=1)
        self.assertIn(f"saved run query {self.tuning}: last try HTTP status 401", err)
        self.assertEqual(out, "")
        self.assertEqual(self.client.records, {})

    def test_both_modes_decide_independently_and_losses_only_name_tuning_queries(self):
        held = self.held[0]
        keywords = self.write_run("worse-keywords", "keywords_only", {held: (), self.tuning: (BAD, ITEM)})
        options = self.options | {"--change-keywords": keywords}
        out, err = self.gate(status=1, options=options)
        self.assertEqual(err, "")
        self.assertIn("Whole change: full", out)
        self.assertIn("Whole change: keywords_only", out)
        self.assertIn("Agents: -0.010", out)
        self.assertIn(f"Lost first relevant hit, tuning: {self.tuning}", out)
        self.assertIn("Lost first relevant hit, held-out: 1", out)
        self.assertNotIn(held, out)
        self.assertIn("Gate verdict: fail", out)
        record, = self.client.history(CHANGE, GATE_RECORD)
        self.assertNotIn(held, json.dumps(record))
        scores = record["numbers"]["modes"]
        self.assertEqual(scores["full"]["verdict"], "pass")
        self.assertEqual(scores["keywords_only"]["verdict"], "fail")
        self.assertEqual(scores["keywords_only"]["lost_first_relevant_hit"], {"tuning": [self.tuning], "held_out": 1})

    def test_new_judge_does_not_grade_excluded_hits_from_main(self):
        excluded = "issue:ACME-4"
        self.client.routes[f"/api/v1/issues/{REFERENCE_SET_ISSUE}"]["children"] = [{"key": "ACME-4"}]
        for key in (ITEM, BAD, excluded):
            issue = key.split(":", 1)[1]
            self.client.routes[f"/api/v1/issues/{issue}"] = {
                "children": [], "status": "todo", "title": f"Parcel {issue}",
            }
        self.client.routes[f"/api/v1/issues/{ISSUE}/artifacts"].append(
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"})
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        options = self.options | {
            "--main-full": self.write_run("main-with-excluded", "full", {self.held[0]: (excluded, ITEM)}),
        }
        args = ["gate", "--issue", CHANGE, "--commit", "deadbeef", "--set-issue", ISSUE, "--aim", "short",
                "--cache", str(self.root / "cache"), "--model-under-test", "none", "--judge-model", OTHER_MODEL]
        with (patch("quality_judge._gateway_grade", return_value=({"grade": 2}, 1)),
              patch.dict(os.environ, ANTHROPIC_BASE_URL="https://example.invalid",
                         LEGION_GATEWAY_KEY_INFRA="stand-in-key")):
            out, _ = self.invoke([*args, *(word for pair in options.items() for word in pair)])
        self.assertIn("Gate verdict: pass", out)
        self.assertIn(f"second judge {header()['judge_model']}: linear weighted kappa 0.000 over 200 pairs", out)
        judge = Judge(OTHER_MODEL, JudgePrompt.parse(PROMPT))
        [artifact] = self.client.records[artifact_path(ISSUE, judge.filename)]
        self.assertEqual({json.loads(line)["item"] for line in artifact.splitlines()}, {ITEM, BAD})

    def test_the_verdict_holds_only_both_with_failed_queries_as_misses_and_left_out(self):
        # Main failed 20 held-out queries. Scoring them as misses adds 20 gains of 1.0
        # to the change's 10 losses of 0.37 each. Leaving them out leaves only the losses.
        failed, worse = self.held[:20], self.held[20:30]
        main_full = self.root / "main-full-failed.jsonl.gz"
        write_saved_run(main_full, {"label": "main-full-failed", "mode": "full", "set_version": 2}, [
            answer(qid, requests=[request(503), request(503)]) if qid in failed else answer(qid, ITEM)
            for qid in self.ids])
        change_full = self.write_run("change-full-worse", "full", {qid: (BAD, ITEM) for qid in worse})
        out, _ = self.gate(status=1, options=self.options | {"--main-full": str(main_full),
                                                            "--change-full": change_full})
        self.assertIn("Gate verdict: fail", out)
        record, = self.client.history(CHANGE, GATE_RECORD)
        self.assertEqual(record["verdict"], "fail")
        full = out.split("Whole change: full")[1].split("Whole change: keywords_only")[0]
        verdicts = [line for line in full.splitlines() if "erdict" in line]
        self.assertTrue(any("pass" in line for line in verdicts), verdicts)
        self.assertTrue(any("fail" in line for line in verdicts), verdicts)
        self.assertRegex(full, r"failed\D{0,40}\b20\b|\b20\b\D{0,40}failed", "main's count of failed queries")

    def test_failed_queries_name_only_tuning_and_record_both_readings(self):
        held = self.held[0]
        path = self.root / "main-full-failed.jsonl.gz"
        write_saved_run(path, {"label": "main-full-failed", "mode": "full", "set_version": 2}, [
            answer(qid, requests=[request(503), request(503)]) if qid in (held, self.tuning)
            else answer(qid, ITEM) for qid in self.ids
        ])
        out, _ = self.gate(options=self.options | {"--main-full": str(path)})
        self.assertNotIn(held, out)
        self.assertIn(f"main failed queries, tuning: {self.tuning}", out)
        self.assertIn("main failed queries, held-out: 1", out)
        self.assertEqual(out.splitlines()[-1], "Gate verdict: pass")
        record, = self.client.history(CHANGE, GATE_RECORD)
        self.assertNotIn(held, json.dumps(record))
        full = record["numbers"]["modes"]["full"]
        self.assertEqual(full["failed_queries"]["main"], {"tuning": [self.tuning], "held_out": 1})
        self.assertEqual(full["readings"]["failed_as_misses"]["agents"]["n"], 100)
        self.assertEqual(full["readings"]["failed_left_out"]["agents"]["n"], 99)

    def test_a_main_run_with_no_answer_for_some_queries_does_not_pass_the_gate(self):
        # Missing lines are not empty answers. Refuse before publishing the valid runs.
        absent, worse = set(self.held[:20]), self.held[20:30]
        main_full = self.root / "main-full-missing.jsonl.gz"
        write_saved_run(main_full, {"label": "main-full-missing", "mode": "full", "set_version": 2},
                        [answer(qid, ITEM) for qid in self.ids if qid not in absent])
        change_full = self.write_run("change-full-worse", "full", {qid: (BAD, ITEM) for qid in worse})
        out, err = self.gate(status=1, options=self.options | {"--main-full": str(main_full),
                                                              "--change-full": change_full})
        self.assertEqual(out, "")
        for qid in absent:
            self.assertIn(qid, err)
        self.assertEqual(self.client.records, {})

    def test_missing_gate_mode_is_named_and_only_paired_modes_count_for_a_dry_run(self):
        for flag, reason in (("--main-full", "main's full-search run"),
                             ("--main-keywords", "main's keyword-only run"),
                             ("--change-full", "change's full-search run"),
                             ("--change-keywords", "change's keyword-only run")):
            with self.subTest(flag=flag):
                out, err = self.gate(status=1, options={flag_: path for flag_, path in self.options.items()
                                                       if flag_ != flag})
                self.assertIn(reason, err)
                self.assertEqual(out, "")
        self.assertEqual(self.client.reads, [])
        options = self.options | {"--main-keywords": "/not-read.gz"}
        del options["--change-keywords"]
        out, _ = self.gate("--dry-run", "--record-issue", DRY_ISSUE, options=options)
        self.assertIn("Whole change: full", out)
        self.assertNotIn("Whole change: keywords_only", out)
        record, = self.client.history(DRY_ISSUE, DRY_RECORD)
        self.assertEqual(list(record["numbers"]["modes"]), ["full"])
        self.assertEqual(record["gate_runs"], 0)
        self.assertEqual(
            {path: versions for path, versions in self.client.records.items()
             if path.startswith(f"/api/v1/issues/{ISSUE}/artifacts/")},
            {artifact_path(ISSUE, f"answers-gate-acme-101-{side}-full.jsonl.gz"):
                 [Path(options[f"--{side}-full"]).read_bytes()] for side in ("main", "change")},
        )
        _, err = self.gate("--dry-run", "--record-issue", DRY_ISSUE,
                           options={"--main-full": self.options["--main-full"]}, status=1)
        self.assertIn("at least one mode", err)

    def test_versions_keep_first_aims_and_dry_run_does_not_write_to_change(self):
        self.client.slugs.update({GATE_RECORD: "retained-gate-log", DRY_RECORD: "retained-dry-log"})
        out, _ = self.invoke(["gate-check", "--issue", CHANGE, "--aim", "short"])
        self.assertEqual(out, "First aimed classes: short\nGate runs: 0\n")
        _, err = self.gate(aim=None, status=1)
        self.assertIn("aimed class", err)
        self.assertEqual(self.client.records, {})
        first, _ = self.gate()
        self.assertIn("Gate verdict: pass", first)
        self.assertIn("Set version 2", first)
        writes = self.client.history(CHANGE, GATE_RECORD)
        self.assertEqual(len(writes), 1)
        out, _ = self.invoke(["gate-check", "--issue", CHANGE, "--aim", "long"])
        self.assertEqual(out, "First aimed classes: short\nGate runs: 1\n")
        _, err = self.invoke(["gate-check", "--issue", CHANGE], status=1)
        self.assertIn("aimed class", err)
        out = io.StringIO()
        with redirect_stdout(out):
            self.assertEqual(start_check(CHANGE, ["long"]), (["short"], 1))
        self.gate("--dry-run", "--record-issue", DRY_ISSUE, aim="long")
        self.assertEqual(self.client.history(CHANGE, GATE_RECORD), writes)
        self.assertEqual(self.client.history(CHANGE, DRY_RECORD), [])
        self.assertEqual(self.client.history(DRY_ISSUE, GATE_RECORD), [])
        dry, = self.client.history(DRY_ISSUE, DRY_RECORD)
        self.assertEqual((dry["kind"], dry["aimed_classes"], dry["gate_runs"]), ("dry_run", ["long"], 1))
        self.gate("--dry-run", "--record-issue", DRY_ISSUE, aim="key")
        self.assertEqual(len(self.client.history(DRY_ISSUE, DRY_RECORD)), 2)
        second, _ = self.gate(aim="exact")
        self.assertIn("First aimed classes: short\nGate runs: 2", second)
        _, last = self.client.history(CHANGE, GATE_RECORD)
        self.assertEqual(last["first_aimed_classes"], ["short"])
        self.assertEqual(last["aimed_classes"], ["exact"])
        self.assertEqual(last["gate_runs"], 2)
        out, _ = self.invoke(["gate-check", "--issue", CHANGE, "--aim", "key"])
        self.assertEqual(out, "First aimed classes: short\nGate runs: 2\n")
        self.assertEqual(len(self.client.history(CHANGE, GATE_RECORD)), 2)
        self.assertFalse(any("search/results" in path for path in self.client.reads))

    def test_steps_report_both_modes_but_do_not_decide_the_whole_change(self):
        paths = [self.write_run(f"step-{mode}", mode, {self.held[0]: ()}) for mode in MODES]
        out, _ = self.gate("--step", f"tokenizer={','.join(paths)}")
        self.assertIn("Gate verdict: pass", out)
        self.assertIn("tokenizer: full", out)
        self.assertIn("tokenizer: keywords_only", out)
        record, = self.client.history(CHANGE, GATE_RECORD)
        step = record["numbers"]["steps"]["tokenizer"]
        self.assertEqual([step[mode]["verdict"] for mode in MODES], ["fail", "fail"])

    def test_refuses_wrong_run_mode_or_frozen_set_version_without_recording(self):
        _, err = self.gate(status=1, options=self.options | {"--main-full": self.options["--main-keywords"]})
        self.assertIn("main: expected mode full, got keywords_only", err)
        old = self.write_run("old", "full", version=1)
        _, err = self.gate(status=1, options=self.options | {"--main-full": old})
        self.assertIn("set version 1 does not match frozen version 2", err)
        self.assertEqual(self.client.records, {})


class EarlyRefusalTest(unittest.TestCase):
    def test_bad_inputs_refuse_before_search_item_reads_or_writes(self):
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        server = self.enterContext(HTTPServer(("127.0.0.1", 0), SearchHandler))
        thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": .02})
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(server.shutdown)
        url = f"http://127.0.0.1:{server.server_port}"

        qid = "A001"
        rows = [agent(qid, pool={ITEM: 3})]
        set_file = root / "set.gz"
        set_file.write_bytes(data(*rows))
        sample = root / "sample.jsonl"
        sample.write_bytes(json_lines({"pair": f"{qid}|{ITEM}", "model": OTHER_MODEL, "score": 3}))
        baseline = root / "baseline.gz"
        write_rows(baseline, *(baseline_row(qid, mode, ITEM) for mode in MODES))
        short_baseline = root / "short-baseline.gz"
        write_rows(short_baseline, baseline_row(qid, "full", ITEM))
        malformed_baseline = root / "malformed-baseline.gz"
        write_rows(malformed_baseline, {"id": qid, "mode": "full"})
        invalid = root / "invalid"
        invalid.write_bytes(b"not a valid input\n")
        missing = root / "missing"
        broken = root / "broken-cache"
        broken.symlink_to(root / "absent-target")
        bearer = root / "bearer"
        bearer.write_text("fixture-token\n", encoding="utf-8")
        empty = root / "empty-bearer"
        empty.write_text(" \n", encoding="utf-8")
        multiline = root / "multiline-bearer"
        multiline.write_text("fixture-token\nsecond-line\n", encoding="utf-8")
        out = root / "run-output.gz"
        blocked_out = missing / "run-output.gz"
        cache = root / "cache"
        item = "doc:parcel-extra"
        saved_line = answer(qid, ITEM, item)

        def saved(name, mode="full", version=2, lines=(saved_line,)):
            path = root / f"{name}.gz"
            write_saved_run(path, {"mode": mode, "set_version": version}, lines)
            return path

        full, keywords = saved("full"), saved("keywords", mode="keywords_only")
        v1_full = saved("v1-full", version=1)
        v1_keywords = saved("v1-keywords", mode="keywords_only", version=1)
        old = saved("wrong-version", version=3)
        no_lines = saved("no-lines", lines=())
        bad_try = saved("bad-try", lines=[answer(qid, requests=[request(429)])])
        bad_keywords = saved("bad-keyword-try", mode="keywords_only", lines=[answer(qid, requests=[request(429)])])
        set_index = f"/api/v1/issues/{ISSUE}/artifacts"
        prompt_path = "/api/v1/artifacts/parcel-rubric/text"
        item_path = "/api/v1/artifacts/parcel-extra"
        absent_issue = "ACME-404"
        env = {"DISPATCH_URL": url, "DISPATCH_TOKEN_FILE": str(bearer),
               "ANTHROPIC_BASE_URL": url, "PARCEL_TEST_KEY": "fixture-key",
               "NO_PROXY": "127.0.0.1", "no_proxy": "127.0.0.1"}
        scoring = {"--model-under-test": "none", "--set-issue": ISSUE, "--cache": cache,
                   "--gateway-key-env": "PARCEL_TEST_KEY"}
        gate = scoring | {"--issue": CHANGE, "--commit": "deadbeef", "--aim": "short",
                          "--main-full": full, "--main-keywords": keywords,
                          "--change-full": full, "--change-keywords": keywords}
        defaults = {
            "score": scoring | {"--run": f"trial={full}"},
            "outcome": scoring | {"--later-full": full, "--later-keywords": keywords, "--baseline": baseline},
            "production": scoring | {"--baseline": baseline},
            "gate": gate,
            "gate dry run": gate | {"--dry-run": True, "--record-issue": DRY_ISSUE},
            "read-set": {"--issue": ISSUE},
            "run": {"--set": set_file, "--url": url, "--bearer-file": bearer, "--mode": "full",
                    "--pace": "0", "--label": "trial", "--out": out},
        }

        # Each row changes one input or its source. None removes an option.
        cases = []

        def case(command, bad_input, message, options=None, *, fixture=None, variables=None, status=1, reads=False):
            cases.append((command, bad_input, message, options or {}, fixture, variables or {}, status, reads))

        for command in ("score", "outcome", "production", "gate", "gate dry run"):
            case(command, "missing model under test", "--model-under-test", {"--model-under-test": None})
            case(command, "unknown model under test", "parcel-model", {"--model-under-test": "parcel-model"})
            case(command, "model family conflict", "model under test", {"--model-under-test": "claude-sonnet"})
            case(command, "unknown judge model", "parcel-judge", {"--judge-model": "parcel-judge"})
            case(command, "invalid judge workers", "--judge-workers", {"--judge-workers": "0"})
            case(command, "missing judge prompt", "judge-prompt.md", fixture="no prompt")
            case(command, "missing named prompt", f"{ISSUE}: no missing-prompt.md document",
                 {"--judge-prompt": "missing-prompt.md"})
            case(command, "unreadable judge prompt", "judge-prompt.md", fixture="unreadable prompt")
            case(command, "malformed judge prompt", "judge prompt", {"--no-judge": True}, fixture="bad prompt")
            case(command, "missing gateway URL", "gateway URL", variables={"ANTHROPIC_BASE_URL": ""})
            case(command, "invalid gateway URL", "gateway URL", {"--gateway-url": url + "?query=parcel"})
            case(command, "control character in gateway URL", "gateway URL", {"--gateway-url": url + "/\x7f"})
            case(command, "non-ASCII gateway URL", "gateway URL", {"--gateway-url": url + "/p\u00e4rcel"})
            case(command, "gateway URL ending in ?", "gateway URL", {"--gateway-url": url + "?"})
            case(command, "gateway URL ending in #", "gateway URL", {"--gateway-url": url + "/#"})
            case(command, "missing gateway key", "PARCEL_TEST_KEY", variables={"PARCEL_TEST_KEY": ""})
            case(command, "invalid gateway key", "PARCEL_TEST_KEY", variables={"PARCEL_TEST_KEY": "a\nb"})
            case(command, "missing set issue", absent_issue, {"--set-issue": absent_issue})
            case(command, "no frozen set", "frozen set", fixture="no set")
            case(command, "invalid seeded items", "items", {"--items": invalid})
            case(command, "unreadable local judgments", missing.name, {"--judgments": missing})
            case(command, "invalid local judgments", "judgments", {"--judgments": invalid})
            case(command, "invalid saved second-judge judgments", "judgments", fixture="bad second judgments")
            case(command, "invalid cache location", "--cache", {"--cache": invalid})
            case(command, "broken symlink at cache", "--cache", {"--cache": broken})
        for command in ("score", "outcome"):
            local_runs = ({"--run": f"trial={v1_full}"} if command == "score"
                          else {"--later-full": v1_full, "--later-keywords": v1_keywords})
            local_options = local_runs | {"--set-file": set_file, "--no-judge": True}
            case(command, "local set without sample", "--set-file needs --sample, the second-judge sample file",
                 local_options)
            case(command, "sample without local set", "--sample requires --set-file", {"--sample": sample})
            case(command, "malformed local sample", "sample line 1", local_options | {"--sample": invalid})
            case(command, "unreadable local set", missing.name, {"--set-file": missing, "--sample": sample})
            case(command, "invalid local set", "set", {"--set-file": invalid, "--sample": sample})
        for command in ("score", "outcome", "production"):
            case(command, "missing prompt with judging off", "judge-prompt.md",
                 {"--no-judge": True}, fixture="no prompt")
            case(command, "missing set version", "set-v99-jsonl-gz", {"--set-version": "99"})
            case(command, "unreadable baseline", missing.name, {"--baseline": missing})
            case(command, "malformed baseline", "baseline", {"--baseline": malformed_baseline})
            case(command, "baseline missing a query", "baseline-keywords_only", {"--baseline": short_baseline})
            v1_options = {"score": {"--run": f"trial={v1_full}"},
                          "outcome": {"--later-full": v1_full, "--later-keywords": v1_keywords}}
            case(command, "invalid context file", "context file",
                 {"--set-version": "1", "--context-file": set_file} | v1_options.get(command, {}))
        case("score", "no runs", "--run", {"--run": None})
        case("score", "bad --run syntax", "--run", {"--run": "trial"})
        case("score", "unreadable run", missing.name, {"--run": f"trial={missing}"})
        case("score", "invalid saved run", "saved run", {"--run": f"trial={invalid}"})
        case("score", "run set version mismatch", "set version", {"--run": f"trial={old}"})
        case("score", "run missing a query", "trial", {"--run": f"trial={no_lines}"})
        case("score", "run invalid last try", "last try", {"--run": f"trial={bad_try}"})
        case("score", "invalid compare labels", "--compare", {"--compare": ("trial", "unknown")})
        case("score", "duplicate run label", "duplicate run label", {"--run": f"baseline-full={full}",
                                                                    "--baseline": baseline})
        case("score", "missing upload issue with local set", absent_issue,
             {"--set-file": set_file, "--sample": sample, "--no-judge": True, "--set-issue": absent_issue,
              "--run": f"trial={saved('v1-stored', version=1, lines=[answer(qid, ITEM)])}"})
        for flag, bad_status in (("--later-full", bad_try), ("--later-keywords", bad_keywords)):
            case("outcome", f"missing {flag}", flag, {flag: None}, status=2)
            case("outcome", f"unreadable {flag}", missing.name, {flag: missing})
            case("outcome", f"bad last try in {flag}", "last try", {flag: bad_status})
        case("outcome", "later mode mismatch", "expected mode", {"--later-full": keywords})
        case("outcome", "later version mismatch", "set version", {"--later-full": old})
        case("outcome", "later run missing a query", "later-full", {"--later-full": no_lines})
        for command in ("outcome", "production"):
            case(command, "missing baseline artifact", "baseline-answers-jsonl-gz", {"--baseline": None})
        case("production", "missing DISPATCH_URL", "DISPATCH_URL", variables={"DISPATCH_URL": ""})
        case("production", "invalid DISPATCH_URL", "DISPATCH_URL", variables={"DISPATCH_URL": "invalid"})
        case("production", "DISPATCH_URL ending in ?", "DISPATCH_URL", variables={"DISPATCH_URL": url + "?"})
        case("production", "DISPATCH_URL ending in #", "DISPATCH_URL", variables={"DISPATCH_URL": url + "/#"})
        case("production", "missing DISPATCH_TOKEN_FILE", "DISPATCH_TOKEN_FILE", variables={"DISPATCH_TOKEN_FILE": ""})
        for name, path in (("unreadable", missing), ("empty", empty), ("invalid", multiline)):
            case("production", f"{name} bearer file", "DISPATCH_TOKEN_FILE", variables={"DISPATCH_TOKEN_FILE": str(path)})
        case("production", "invalid pace", "--pace", {"--pace": ".5"})
        case("production", "unfrozen set version", "not frozen", {"--set-version": "3"})
        case("production", "invalid query filter", "unknown filter", fixture="bad filter")
        for command in ("gate", "gate dry run"):
            case(command, "ungraded top-10 item", f"Ungraded items (1):\n{qid} {item}",
                 {"--no-judge": True}, reads=True)
            case(command, "missing named prompt in scratch set", f"{ISSUE}: no missing-prompt.md document",
                 {"--judge-prompt": "missing-prompt.md", "--no-judge": True}, fixture="no prompt")
            case(command, "missing change issue", absent_issue, {"--issue": absent_issue})
            case(command, "invalid gate history", GATE_RECORD, fixture="bad history")
            case(command, "unreadable saved run", missing.name, {"--main-full": missing})
            case(command, "invalid saved run", "saved run", {"--change-full": invalid})
            case(command, "run mode mismatch", "expected mode", {"--main-full": keywords})
            case(command, "run version mismatch", "set version", {"--main-full": old})
            case(command, "run missing a query", "missing quer", {"--main-full": no_lines})
            case(command, "run invalid last try", "last try", {"--main-full": bad_try})
            case(command, "bad --step syntax", "--step", {"--step": "parcels"})
            case(command, "reserved step name", "step name", {"--step": f"main={full},{keywords}"})
            case(command, "unreadable step run", missing.name, {"--step": f"parcels={missing},{keywords}"})
        for flag, what in (("--main-full", "main's full-search"),
                           ("--main-keywords", "main's keyword-only"),
                           ("--change-full", "change's full-search"),
                           ("--change-keywords", "change's keyword-only")):
            case("gate", f"missing {flag}", what, {flag: None})
        case("gate", "missing aimed class", "--aim", {"--aim": None})
        case("gate", "unexpected record issue", "--record-issue", {"--record-issue": DRY_ISSUE})
        case("gate dry run", "no complete pair", "saved runs", {"--change-full": None, "--change-keywords": None})
        case("gate dry run", "missing record option", "--record-issue", {"--record-issue": None})
        case("gate dry run", "record issue returns 404", absent_issue, {"--record-issue": absent_issue})
        case("read-set", "missing issue", absent_issue, {"--issue": absent_issue})
        case("read-set", "missing set version", "set-v99-jsonl-gz", {"--set-version": "99"})
        case("read-set", "no frozen set", "frozen set", fixture="no set")
        case("read-set", "unreadable local set", missing.name, {"--file": missing, "--show-prompt": qid})
        case("read-set", "invalid local set", "invalid gzip", {"--file": invalid, "--show-prompt": qid})
        case("read-set", "local version mismatch", "header version", {"--file": set_file, "--set-version": "2"})
        case("read-set", "unknown prompt query", "ACME-Q404",
             {"--file": set_file, "--show-prompt": "ACME-Q404", "--context-file": missing})
        case("read-set", "missing prompt document", "judge-prompt.md",
             {"--set-version": "1", "--show-prompt": qid}, fixture="no prompt")
        case("read-set", "invalid context file", "context file", {"--file": set_file, "--context-file": set_file})
        case("read-set", "invalid local sample", "sample", {"--set-version": "1", "--sample": invalid})
        case("run", "missing URL", "--url", {"--url": None}, status=2)
        case("run", "invalid URL", "--url", {"--url": "invalid"})
        case("run", "URL ending in ?", "--url", {"--url": url + "?"})
        case("run", "URL ending in #", "--url", {"--url": url + "/#"})
        case("run", "missing bearer option", "--bearer-file", {"--bearer-file": None}, status=2)
        for name, path in (("unreadable", missing), ("empty", empty), ("invalid", multiline)):
            case("run", f"{name} bearer file", "bearer file", {"--bearer-file": path})
        case("run", "invalid mode", "--mode", {"--mode": "unknown"}, status=2)
        case("run", "invalid pace", "pace", {"--pace": "nan"})
        case("run", "unreadable set", missing.name, {"--set": missing})
        case("run", "invalid set", "set", {"--set": invalid})
        case("run", "invalid settings", "settings", {"--settings": "{"})
        case("run", "missing output directory", "--out", {"--out": blocked_out})

        for index, (command, bad_input, message, options, fixture, variables, status, reads) in enumerate(cases):
            with self.subTest(command=command, bad_input=bad_input):
                client = DispatchFixture(rows)
                client.routes[item_path] = {"project": "ACME", "name": "Parcel label",
                                            "created_at": "2026-11-01T00:00:00Z"}
                client.routes[item_path + "/text"] = {"markdown": "A parcel label"}
                item_issue = f"/api/v1/issues/{ITEM.split(':', 1)[1]}"
                client.routes[item_issue] = {"status": "todo", "title": "Parcel label",
                                             "created_at": "2026-11-01T00:00:00Z"}
                if fixture != "no prompt":
                    client.routes[set_index].append({"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"})
                if fixture != "unreadable prompt":
                    client.routes[prompt_path] = {"markdown": "No rubric" if fixture == "bad prompt" else PROMPT}
                if fixture == "no set":
                    client.routes[set_index] = []
                if fixture == "bad filter":
                    client.routes[f"{set_index}/set-v2-jsonl-gz/versions/1"] = data(
                        dict(rows[0], filters={"kind": "issue"}, context=context()), meta=header(2))
                if fixture in ("bad history", "bad second judgments"):
                    judge = Judge(OTHER_MODEL, JudgePrompt.parse(PROMPT))
                    issue, name = (CHANGE, GATE_RECORD) if fixture == "bad history" else (ISSUE, judge.filename)
                    path = artifact_path(issue, name)
                    client.names[path], client.records[path] = name, [b"{}\n"]

                argv = [command.split()[0]]
                case_cache = cache / str(index)
                case_out = out.with_name(f"run-output-{index}.gz")
                flags = defaults[command] | options
                if flags.get("--cache") == cache:
                    flags["--cache"] = case_cache
                if flags.get("--out") == out:
                    flags["--out"] = case_out
                for flag, value in flags.items():
                    if value is not None:
                        argv.append(flag)
                        if value is not True:
                            argv.extend(value if isinstance(value, tuple) else (str(value),))
                stdout, stderr = io.StringIO(), io.StringIO()
                server.requests = []
                server.answers = [(200, {"results": []})] * 2
                upload = Mock()
                with (redirect_stdout(stdout), redirect_stderr(stderr),
                      patch.dict(os.environ, env | variables),
                      patch("quality_dispatch.ReadOnlyDispatch", return_value=client),
                      patch("score_set.ReadOnlyDispatch", return_value=client),
                      patch("score_set.write_artifact", upload), patch("quality_gate.write_artifact", upload),
                      patch("quality_judge.write_artifact", upload),
                      patch("quality_judge._gateway_grade", return_value=({"grade": 2}, 1)) as judge_call,
                      patch("quality_run.time", FakeClock()), patch("score_set.time", FakeClock())):
                    try:
                        result = main(argv)
                    except SystemExit as error:
                        result = error.code
                owner_root = f"/api/v1/issues/{REFERENCE_SET_ISSUE}"
                self.assertEqual((result, message in stderr.getvalue(), server.requests, upload.call_count,
                                  judge_call.call_count, stdout.getvalue(), case_out.exists()),
                                 (status, True, [], 0, 0, "", False), stderr.getvalue())
                if not reads:
                    item_reads = [path for path in client.reads
                                  if path.startswith(item_path) or path in (item_issue, owner_root)]
                    self.assertEqual(item_reads, [])
                    self.assertFalse(case_cache.exists())
                if command == "read-set":
                    unneeded = (set_index if options.get("--file") else f"{set_index}/set-v2-jsonl-gz/versions/1")
                    self.assertNotIn(unneeded, client.reads)


class LeaveOutTest(unittest.TestCase):
    """The gate leaves out each query a measurement scored, by id or by folded text."""

    def setUp(self):
        def ids(prefix, held):
            return (qid for n in itertools.count() if held_out(qid := f"{prefix}{n:03d}") == held)

        held = ids("N", True)
        self.wording, self.prior_id, self.near, self.kept_person = (next(held) for _ in range(4))
        self.tuning = next(ids("T", False))
        rule = ClassRule.parse(CLASS_RULE)

        def row(qid, text, base=agent):
            return {**base(qid), "text": text, "class": classify(text, rule)}

        self.rows = [
            # A wording the measurement scored, after NFKC, case folding, punctuation and white space.
            row(self.wording, "Ｒｅｆｃｏｕｎｔ  #PUT_pwq!"),
            # A query the measurement scored under its own id, with other text.
            row(self.prior_id, "parcel labels"),
            # A near miss: one more character, so not the same folded text.
            row(self.near, "refcount put pwq2"),
            row(self.kept_person, "Where is my parcel", person),
            row(self.tuning, "refcount put_pwq"),
        ]
        self.leave_out = LeaveOut().add("ruling wordings", [("S20.1", "refcount put_pwq")]).add(
            "set version 2", [(self.prior_id, "an older text")])

    def query_set(self, rows):
        return read_set(data(*rows), ISSUE)

    def test_folded_repeat_is_left_out_and_scored_ids_hash_is_stable(self):
        query_set = self.query_set(self.rows)
        left_out = self.leave_out.query_ids(query_set)
        self.assertEqual(left_out, {self.wording, self.prior_id, self.tuning})
        scored = scored_held_out(query_set, left_out)
        expected = sorted([self.near, self.kept_person])
        self.assertEqual(scored, {"count": 2, "by_part": {"a": 1, "b": 1},
                                  "sha256": hashlib.sha256("\n".join(expected).encode()).hexdigest()})
        shuffled = self.query_set(list(reversed(self.rows)))
        self.assertEqual(scored_held_out(shuffled, self.leave_out.query_ids(shuffled)), scored)
        self.assertEqual(self.leave_out.sources, ("ruling wordings (1 queries)", "set version 2 (1 queries)"))
        # Symbols go as punctuation does: a repeat with backticks around an identifier still folds
        # to the same text.
        self.assertEqual(fold_query("`refcount_put` pwq"), fold_query("refcount_put pwq"))
        self.assertEqual(fold_query("a + b | c"), "a b c")

    def test_control_without_a_list_scores_every_held_out_query(self):
        query_set = self.query_set(self.rows)
        self.assertEqual(LeaveOut().query_ids(query_set), frozenset())
        scored = scored_held_out(query_set, frozenset())
        every = sorted([self.wording, self.prior_id, self.near, self.kept_person])
        self.assertEqual(scored, {"count": 4, "by_part": {"a": 3, "b": 1},
                                  "sha256": hashlib.sha256("\n".join(every).encode()).hexdigest()})

    def test_comparison_scores_only_the_kept_held_out_queries(self):
        query_set = self.query_set(self.rows)
        left_out = self.leave_out.query_ids(query_set)
        ids = [row["id"] for row in self.rows]
        # main finds every answer; the change loses the left-out queries alone, so leaving them
        # out is what keeps its held-out agent difference at 0. The change's searches of the
        # left-out wording (held out) and of the left-out tuning query fail, so only leaving them
        # out keeps the failed counts at 0 and the second reading's queries the first's.
        failing = {self.wording, self.tuning}
        main_run = run(*(answer(qid, ITEM) for qid in ids))
        change_run = run(*(answer(qid, *((BAD, ITEM) if qid in left_out else (ITEM,)),
                                  requests=[request(status=500)] if qid in failing else None) for qid in ids))
        grades = judgments(query_set, {(qid, BAD): 0 for qid in ids})
        for leave_out, agents_n, lost, failed in ((left_out, {"failed_as_misses": 1, "failed_left_out": 1}, 0,
                                                   {"tuning": [], "held_out": 0}),
                                                  (frozenset(), {"failed_as_misses": 3, "failed_left_out": 2}, 2,
                                                   {"tuning": [self.tuning], "held_out": 1})):
            with self.subTest(left_out=bool(leave_out)):
                numbers = compare(query_set, {"main": main_run, "change": change_run}, OTHER_MODEL, grades, [],
                                  leave_out=leave_out)
                self.assertEqual(numbers["lost_first_relevant_hit"]["held_out"], lost)
                self.assertEqual(numbers["failed_queries"]["change"], failed)
                for name, reading in numbers["readings"].items():
                    self.assertEqual(reading["agents"]["n"], agents_n[name], name)
                    if leave_out:
                        self.assertEqual(reading["agents"]["mean"], 0.0, name)
                    else:
                        self.assertLess(reading["agents"]["mean"], 0, name)
                    sizes = sum(value["held_out_size"] for value in reading["agent_classes"].values())
                    self.assertEqual(sizes, 1 if leave_out else 3, name)
                    self.assertEqual(reading["agents"]["failed"]["change"], failed["held_out"], name)

    def test_cases_file_gives_the_scored_wordings_without_controls(self):
        cases = {"cases": [
            {"id": "S20", "queries": [{"q": "refcount put_pwq"}, {"q": "tile watcher"}]},
            {"id": "POS-C", "control": "positive", "queries": [{"q": "parcel labels"}]},
        ]}
        self.assertEqual(case_wordings(json.dumps(cases).encode(), "ACME-7/cases.json@1"),
                         [("S20.1", "refcount put_pwq"), ("S20.2", "tile watcher")])
        for bad in (b"[]", b"not json", b'{"cases": [{"id": "S1"}]}',
                    b'{"cases": [{"id": "S1", "queries": [{"q": 3}]}]}'):
            with self.subTest(bad=bad), self.assertRaises(ScoreRefused) as refused:
                case_wordings(bad, "ACME-7/cases.json@1")
            self.assertIn("ACME-7/cases.json@1", str(refused.exception))

    def gate_fixture(self):
        fixture = GateCommandTest("test_class_size_uses_held_out_set_queries_without_ndcg")
        fixture.setUp()
        self.addCleanup(fixture.doCleanups)
        return fixture

    def test_gate_reads_the_list_prints_and_records_the_scored_count_and_hash(self):
        fixture = self.gate_fixture()
        rule = ClassRule.parse(CLASS_RULE)
        repeat, prior = fixture.held[0], fixture.held[1]
        rows = [agent(qid, pool={ITEM: 3, BAD: 0}) for qid in fixture.ids]
        rows[0] = {**rows[0], "text": "Refcount put_pwq", "class": classify("Refcount put_pwq", rule)}
        fixture.client.set_rows(rows)
        # Set version 1 of the fixture holds the prior query alone, under another text, so it
        # leaves out that id and no text.
        fixture.client.routes[f"/api/v1/issues/{ISSUE}/artifacts/set-v1-jsonl-gz/versions/1"] = data(
            agent(prior, text="an older text"))
        cases_issue = "ACME-7"
        fixture.client.routes[f"/api/v1/issues/{cases_issue}"] = {"key": cases_issue}
        fixture.client.routes[f"/api/v1/issues/{cases_issue}/artifacts"] = [
            {"kind": "file", "slug": "ruling-cases-json", "name": "ruling-cases.json", "versions": [{"number": 1}]}]
        fixture.client.routes[f"/api/v1/issues/{cases_issue}/artifacts/ruling-cases-json/versions/1"] = json.dumps(
            {"cases": [{"id": "S20", "queries": [{"q": "refcount PUT_PWQ"}]}]}).encode()
        out, err = fixture.gate("--leave-out-set-version", "1",
                                "--leave-out-cases", f"{cases_issue}/ruling-cases.json@1")
        self.assertEqual(err, "")
        scored = sorted(set(fixture.held) - {repeat, prior})
        digest = hashlib.sha256("\n".join(scored).encode()).hexdigest()
        self.assertIn("Left out of scoring: 2 queries that set version 1 (1 queries), "
                      f"{cases_issue}/ruling-cases.json@1 (1 queries) hold\n", out)
        self.assertIn(f"Scored held-out queries: 98 (a 98); sha256 {digest}\n", out)
        for qid in fixture.held:
            self.assertNotIn(qid, out)
        full = out.split("Whole change: full\n")[1].split("Whole change: keywords_only\n")[0]
        self.assertIn("(n=98; scored held-out size=98)", full)
        record = fixture.client.history(CHANGE, GATE_RECORD)[-1]
        self.assertEqual(record["numbers"]["leave_out"], {
            "sources": ["set version 1 (1 queries)", f"{cases_issue}/ruling-cases.json@1 (1 queries)"],
            "left_out": 2, "scored": {"count": 98, "by_part": {"a": 98}, "sha256": digest}})
        for mode in MODES:
            for name, reading in record["numbers"]["modes"][mode]["readings"].items():
                self.assertEqual(reading["agents"]["n"], 98, f"{mode} {name}")
        self.assertFalse(any(qid in json.dumps(record) for qid in fixture.held))

    def test_gate_without_a_list_records_every_held_out_query_as_scored(self):
        fixture = self.gate_fixture()
        out, _ = fixture.gate()
        self.assertIn("Left out of scoring: 0 queries\n", out)
        record = fixture.client.history(CHANGE, GATE_RECORD)[-1]
        self.assertEqual(record["numbers"]["leave_out"]["scored"]["count"], 100)
        self.assertEqual(record["numbers"]["leave_out"]["sources"], [])

    def test_gate_refuses_a_bad_cases_reference_before_any_write(self):
        fixture = self.gate_fixture()
        out, err = fixture.gate("--leave-out-cases", "ACME-7/ruling-cases.json", status=1)
        self.assertEqual(out, "")
        self.assertEqual(err, "--leave-out-cases: expected ISSUE/FILE@VERSION, got 'ACME-7/ruling-cases.json'\n")
        self.assertEqual(fixture.client.records, {})

    def test_gate_refuses_a_list_that_leaves_nothing_scored_before_any_write(self):
        for version, message in (
            # The version the gate scores is refused by its number.
            ("2", "--leave-out-set-version 2: that is the set version the gate scores, so it would leave out "
                  "every query\n"),
            # The fixture's version 1 holds the same rows, so it leaves out every query.
            ("1", "the leave-out list leaves no held-out query of set version 2 to score; nothing was written\n"),
        ):
            with self.subTest(version=version):
                fixture = self.gate_fixture()
                out, err = fixture.gate("--leave-out-set-version", version, status=1)
                self.assertEqual((out, err), ("", message))
                self.assertEqual(fixture.client.records, {})


if __name__ == "__main__":
    unittest.main()
