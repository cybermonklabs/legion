"""Exercise the no-loss gate with neutral saved answers and an in-memory Dispatch."""

import io
import itertools
import json
import os
import subprocess
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from unittest.mock import patch

from dispatch_read import DispatchRefused
from quality_gate import DRY_RECORD, GATE_RECORD, METRIC, mode_numbers, start_check
from quality_judge import Judge, JudgePrompt
from quality_judge_test import OTHER_MODEL, PROMPT
from quality_run import MODES, write_saved_run
from quality_score import Estimate, boot_ci
from quality_score_test import answer, request
from quality_set import REFERENCE_SET_ISSUE
from quality_set_test import ISSUE, ITEM, agent, context, data, header, held_out
from score_set import main

CHANGE = "BETA-2"
DRY_ISSUE = "BETA-3"
BAD = "issue:ACME-2"


def paired(values, part="a", query_class=None):
    return {(part, query_class, "held-out"): {METRIC: Estimate(len(values), *boot_ci(values))}}


class VerdictTest(unittest.TestCase):
    def test_agent_mean_and_interval_rules(self):
        for values, mean, lower, verdict, reasons in (
            ([-.04, .06], .01, -.04, "pass", []),
            ([-.06, .08], .01, -.06, "fail", ["Agent interval lower end is not above -0.05"]),
            ([-.05, .07], .01, -.05, "fail", ["Agent interval lower end is not above -0.05"]),
            ([-.01], -.01, -.01, "fail", ["Agent mean is below 0"]),
        ):
            with self.subTest(values=values):
                numbers = mode_numbers(paired(values), [])
                self.assertAlmostEqual(numbers["agents"]["mean"], mean)
                self.assertAlmostEqual(numbers["agents"]["lo"], lower)
                self.assertEqual(numbers["verdict"], verdict)
                self.assertEqual(numbers["reasons"], reasons)

    def test_agent_class_uses_twenty_scored_queries_and_people_have_no_minimum(self):
        for count in (19, 20):
            with self.subTest(count=count):
                groups = paired([-.01] * count + [.03] * 20) | paired([-.01] * count, query_class="short")
                numbers = mode_numbers(groups, ["short"])
                self.assertEqual(numbers["verdict"], "pass" if count == 19 else "fail")
                self.assertEqual(numbers["aimed_classes"]["short"]["n"], count)
                self.assertLess(numbers["agent_classes"]["short"]["hi"], 0)
        numbers = mode_numbers(paired([.01]) | paired([-.02], part="b"), [])
        self.assertEqual(numbers["verdict"], "fail")
        self.assertEqual(numbers["reasons"], ["People's part (b) interval is wholly below 0"])
        self.assertEqual(mode_numbers(paired([.01]) | paired([-.02, 0], part="b"), [])["verdict"], "pass")


def artifact_path(issue, name):
    return f"/api/v1/issues/{issue}/artifacts/{name.replace('.', '-')}"


class DispatchFixture:
    base = "https://example.invalid"

    def __init__(self, rows):
        self.records = {}
        self.reads = []
        self.routes = {f"/api/v1/issues/{REFERENCE_SET_ISSUE}": {"children": []},
                       f"/api/v1/issues/{ISSUE}/artifacts": [
                           {"kind": "file", "slug": f"set-v{n}-jsonl-gz", "versions": [{"number": 1}]}
                           for n in (1, 2, 3)]}
        for version in (1, 2, 3):
            self.routes[f"/api/v1/issues/{ISSUE}/artifacts/set-v{version}-jsonl-gz/versions/1"] = data(
                *(dict(row, context=context()) if version > 1 else row for row in rows),
                meta=header(version, frozen=version != 3))

    def get(self, path):
        self.reads.append(path)
        if path in self.routes:
            return self.routes[path]
        root, sep, number = path.partition("/versions/")
        if root in self.records:
            versions = self.records[root]
            if sep:
                return versions[int(number) - 1]
            return {"versions": [{"number": n, "token": f"token-{n}"}
                                 for n in range(len(versions), 0, -1)]}
        raise DispatchRefused(404, "not found")

    def get_bytes(self, path):
        return self.get(path)

    def dispatch(self, command, *, env, check):
        executable, action, *flags = command
        if (executable, action) != ("fixture-dispatch", "artifact") or "--force" not in flags:
            raise AssertionError(command)
        flags.remove("--force")
        values = dict(zip(flags[::2], flags[1::2]))
        path = artifact_path(values["--issue"], values["--name"])
        versions = self.records.setdefault(path, [])
        expected = {"document": f"token-{len(versions)}"} if versions else None
        if json.loads(values.get("--precondition-json", "null")) != expected:
            raise AssertionError("incorrect file version precondition")
        versions.append(Path(values["--path"]).read_bytes())
        return subprocess.CompletedProcess(command, 0)

    def history(self, issue, name):
        return list(map(json.loads, self.records.get(artifact_path(issue, name), [])))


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

    def write_run(self, label, mode, hits=None, version=2):
        path = self.root / f"{label}.jsonl.gz"
        hits = hits or {}
        write_saved_run(path, {"mode": mode, "set_version": version},
                        [answer(qid, *hits.get(qid, (ITEM,))) for qid in self.ids])
        return str(path)

    def invoke(self, args, status=0):
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            result = main(args)
        self.assertEqual(result, status, err.getvalue() + out.getvalue())
        return out.getvalue(), err.getvalue()

    def gate(self, *extras, status=0, aim="short", options=None):
        options = self.options if options is None else options
        args = ["gate", "--issue", CHANGE, "--commit", "deadbeef", "--set-issue", ISSUE,
                "--cache", str(self.root / "cache"), "--model-under-test", "none", "--no-judge"]
        if aim is not None:
            args.extend(["--aim", aim])
        return self.invoke([*args, *(word for pair in options.items() for word in pair), *extras], status)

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
        with patch("quality_judge._gateway_grade", return_value=({"grade": 2}, 1)):
            out, _ = self.invoke([*args, *(word for pair in options.items() for word in pair)])
        self.assertIn("Gate verdict: pass", out)
        judge = Judge(OTHER_MODEL, JudgePrompt.parse(PROMPT))
        [artifact] = self.client.records[artifact_path(ISSUE, judge.filename)]
        self.assertEqual({json.loads(line)["item"] for line in artifact.splitlines()}, {ITEM, BAD})

    def test_the_verdict_holds_only_both_with_failed_queries_as_misses_and_left_out(self):
        # SC2 and SC7 of INFRA-6680's spec v11 and cs-gate of its Verification v10. main's full search
        # failed 20 held-out queries on both tries. Scored as misses, the change gains 1.0 on each of
        # them, loses 0.37 on 10 others and passes. With each query that failed on either side left
        # out of both sides, only the 10 losses remain and it fails. The verdict passes only when it
        # holds both ways, so the gate fails and prints both verdicts with each side's count.
        failed, worse = self.held[:20], self.held[20:30]
        main_full = self.root / "main-full-failed.jsonl.gz"
        write_saved_run(main_full, {"mode": "full", "set_version": 2}, [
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
        write_saved_run(path, {"mode": "full", "set_version": 2}, [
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
        # SC2 and SC7 of INFRA-6680's spec v12: main's full-search run holds no line for 20 held-out
        # queries. Read as empty answers that are not counted as failed, the change gains on them in
        # both readings and the gate passed, though it loses on 10 other queries. The program either
        # refuses the run or counts those queries as failed, so that the reading with failed queries
        # left out of both sides fails, as it does when they answered 503 on both tries.
        absent, worse = set(self.held[:20]), self.held[20:30]
        main_full = self.root / "main-full-missing.jsonl.gz"
        write_saved_run(main_full, {"mode": "full", "set_version": 2},
                        [answer(qid, ITEM) for qid in self.ids if qid not in absent])
        change_full = self.write_run("change-full-worse", "full", {qid: (BAD, ITEM) for qid in worse})
        out, _ = self.gate(status=1, options=self.options | {"--main-full": str(main_full),
                                                            "--change-full": change_full})
        self.assertNotIn("Gate verdict: pass", out)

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
        _, err = self.gate("--dry-run", "--record-issue", DRY_ISSUE,
                           options={"--main-full": self.options["--main-full"]}, status=1)
        self.assertIn("at least one mode", err)

    def test_versions_keep_first_aims_and_dry_run_does_not_write_to_change(self):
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


if __name__ == "__main__":
    unittest.main()
