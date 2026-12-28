"""The gate leaves out of its scoring each query a measurement scored, by id or by folded text."""

import gzip
import hashlib
import io
import itertools
import json
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

import quality_gate
import score_set
import copy_run_test
from dispatch_read import DispatchRefused, DispatchUnanswered
from quality_gate import GATE_RECORD, case_wordings, compare, fold_query, leave_out_queries
from quality_gate_test import CHANGE, DRY_ISSUE, DispatchFixture
from quality_judge import Judge, JudgePrompt, JudgingResult, kappa_text
from quality_judge_test import OTHER_MODEL, PROMPT
from quality_run import MODES, SavedRun, read_saved_run, write_saved_run
from quality_score import ScoreRefused
from quality_score_test import answer, request
from quality_set import CLASSES, REFERENCE_SET_ISSUE, ClassRule, classify, read_set
from quality_set_test import CLASS_RULE, ISSUE, ITEM, agent, context, data, header, held_out, person, sourced
from score_set import main

BAD = "issue:ACME-2"
COMMIT = "a" * 40
CHANGED_COMMIT = "b" * 40
RULING_CASES = "INFRA-8556/ruling-search-cases.json@1"
RULING_INDEX = "/api/v1/issues/INFRA-8556/artifacts"
RULING_FILE = f"{RULING_INDEX}/ruling-search-cases-json/versions/1"
PLACEMENT_CONTROL_RECORD = "search-gate-placement-reverse.json"


def pinned_cases(wording="blue PARCEL label"):
    return {"cases": [{"id": "S1", "queries": [{"q": wording}] +
                       [{"q": f"synthetic unmatched fixture {n}"} for n in range(103)]}]}


def run(*answers):
    return SavedRun({"mode": "full", "set_version": 1}, list(answers))


def sha256_of(ids):
    return hashlib.sha256("\n".join(sorted(ids)).encode()).hexdigest()


class LeaveOutTest(unittest.TestCase):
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
        self.sources = [("ruling wordings", [("S20.1", "refcount put_pwq")]),
                        ("set version 2", [(self.prior_id, "an older text")])]

    def query_set(self, rows):
        return read_set(data(*rows), ISSUE)

    def test_folded_repeat_is_left_out_and_scored_ids_hash_is_stable(self):
        left_out, numbers = leave_out_queries(self.query_set(self.rows), self.sources)
        self.assertEqual(left_out, {self.wording, self.prior_id, self.tuning})
        self.assertEqual(numbers, {
            "sources": ["ruling wordings (1 queries)", "set version 2 (1 queries)"], "left_out": 3,
            "scored": {"count": 2, "by_part": {"a": 1, "b": 1}, "sha256": sha256_of([self.near, self.kept_person])},
        })
        self.assertEqual(leave_out_queries(self.query_set(list(reversed(self.rows))), self.sources),
                         (left_out, numbers))
        # Symbols go as punctuation does: a repeat with backticks around an identifier still folds
        # to the same text.
        self.assertEqual(fold_query("`refcount_put` pwq"), fold_query("refcount_put pwq"))
        self.assertEqual(fold_query("a + b | c"), "a b c")

    def test_control_without_a_list_scores_every_held_out_query(self):
        left_out, numbers = leave_out_queries(self.query_set(self.rows), [])
        self.assertEqual(left_out, frozenset())
        every = [self.wording, self.prior_id, self.near, self.kept_person]
        self.assertEqual(numbers, {"sources": [], "left_out": 0,
                                   "scored": {"count": 4, "by_part": {"a": 3, "b": 1}, "sha256": sha256_of(every)}})

    def test_a_list_that_leaves_no_held_out_query_is_refused(self):
        query_set = self.query_set(self.rows)
        every = [(row["id"], "unrelated") for row in self.rows]
        with self.assertRaises(ScoreRefused) as refused:
            leave_out_queries(query_set, [("every id", every)])
        self.assertEqual(str(refused.exception),
                         "the leave-out list leaves no held-out query of set version 1 to score; nothing was written")

    def test_comparison_scores_only_the_kept_held_out_queries(self):
        query_set = self.query_set(self.rows)
        left_out, _ = leave_out_queries(query_set, self.sources)
        ids = [row["id"] for row in self.rows]
        # main finds every answer; the change loses the left-out queries alone, so leaving them
        # out is what keeps its held-out agent difference at 0. The change's searches of the
        # left-out wording (held out) and of the left-out tuning query fail, so only leaving them
        # out keeps the failed counts at 0 and the second reading's queries the first's.
        failing = {self.wording, self.tuning}
        main_run = run(*(answer(qid, ITEM) for qid in ids))
        change_run = run(*(answer(qid, *((BAD, ITEM) if qid in left_out else (ITEM,)),
                                  requests=[request(status=500)] if qid in failing else None) for qid in ids))
        grades = {(q.id, key): grade for q in query_set.queries for key, grade in q.pool.items()}
        grades.update({(qid, BAD): 0 for qid in ids})
        for listed, agents_n, lost, failed in ((left_out, {"failed_as_misses": 1, "failed_left_out": 1}, 0,
                                                {"tuning": [], "held_out": 0}),
                                               (frozenset(), {"failed_as_misses": 3, "failed_left_out": 2}, 2,
                                                {"tuning": [self.tuning], "held_out": 1})):
            with self.subTest(left_out=bool(listed)):
                numbers = compare(query_set, {"main": main_run, "change": change_run}, OTHER_MODEL, grades, [],
                                  left_out=listed)
                self.assertEqual(numbers["lost_first_relevant_hit"]["held_out"], lost)
                self.assertEqual(numbers["failed_queries"]["change"], failed)
                for name, reading in numbers["readings"].items():
                    self.assertEqual(reading["agents"]["n"], agents_n[name], name)
                    if listed:
                        self.assertEqual(reading["agents"]["mean"], 0.0, name)
                    else:
                        self.assertLess(reading["agents"]["mean"], 0, name)
                    sizes = sum(value["held_out_size"] for value in reading["agent_classes"].values())
                    self.assertEqual(sizes, 1 if listed else 3, name)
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


class GateDispatch(DispatchFixture):
    def set_rows(self, rows):
        super().set_rows(rows)
        self.routes[f"/api/v1/issues/{CHANGE}/artifacts"] = []
        self.routes[f"/api/v1/issues/{ITEM.split(':', 1)[1]}"] = {
            "status": "todo", "title": "Parcel label", "created_at": "2026-11-01T00:00:00Z"}


class LeaveOutGateTest(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        ids = (f"H{n:04d}" for n in itertools.count())
        self.held = list(itertools.islice(filter(held_out, ids), 100))
        tuning = (qid for n in itertools.count() if not held_out(qid := f"T{n:04d}"))
        self.tuning = list(itertools.islice(tuning, 2))
        self.ids = [*self.held, *self.tuning]
        self.client = GateDispatch([agent(qid, pool={ITEM: 3, BAD: 0}) for qid in self.ids])
        self.records = {}
        self.enterContext(patch("score_set.ReadOnlyDispatch", return_value=self.client))
        self.enterContext(patch("quality_gate.ReadOnlyDispatch", return_value=self.client))

        def write_artifact(issue, name, path, **_):
            self.records.setdefault((issue, name), []).append(Path(path).read_bytes())

        self.enterContext(patch("quality_gate.write_artifact", side_effect=write_artifact))
        self.enterContext(patch("score_set.write_artifact", side_effect=write_artifact))
        self.enterContext(patch("quality_judge.write_artifact", side_effect=write_artifact))
        self.saved_runs(2)

    def saved_runs(self, version, *, commit=COMMIT):
        self.run_options = []
        self.paths = {}
        for mode, suffix in zip(MODES, ("full", "keywords"), strict=True):
            for side in ("main", "change"):
                path = self.root / f"{side}-{suffix}.jsonl.gz"
                self.write_run(path, mode, version, side, [answer(qid, ITEM) for qid in self.ids], commit=commit)
                self.paths[side, mode] = path
                self.run_options.extend((f"--{side}-{suffix}", str(path)))

    def write_run(self, path, mode, version, side, lines, *, commit=COMMIT):
        meta = {"label": f"{side}-{mode}", "mode": mode, "set_version": version}
        if version >= 3:
            meta["commit"] = commit if side == "change" else "c" * 40
        write_saved_run(path, meta, lines)

    def gate(self, *extras, status=0, commit=COMMIT, no_judge=True):
        args = ["gate", "--issue", CHANGE, "--commit", commit, "--set-issue", ISSUE,
                "--cache", str(self.root / "cache"), "--model-under-test", "none",
                "--aim", "short", *self.run_options, *extras]
        if no_judge:
            args.append("--no-judge")
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            result = main(args)
        self.assertEqual(result, status, err.getvalue() + out.getvalue())
        return out.getvalue(), err.getvalue()

    def assert_hidden(self, values, out, err):
        for hidden in values:
            self.assertNotIn(hidden, out + err)
            for artifact, versions in self.records.items():
                self.assertNotIn(hidden, "/".join(artifact))
                for content in versions:
                    if artifact[-1].endswith(".gz"):
                        content = gzip.decompress(content)
                    self.assertNotIn(hidden.encode(), content)

    def version_three(self, *, prompt_name=None, extra_tuning_pool=()):
        by_id, by_wording = self.held[:2]
        tuning_left, _ = self.tuning
        rows = [agent(qid, pool={ITEM: 3, BAD: 0}) for qid in self.ids]
        rows[1] = {**rows[1], "text": "ＢＬＵＥ parcel, label!"}
        rows[-1]["pool"].update(dict.fromkeys(extra_tuning_pool, 0))
        people = person("P003")
        self.assertTrue(people["held_out"])
        self.held.append(people["id"])
        self.ids.append(people["id"])
        rows.append(people)
        self.client.set_rows(rows)
        prefix = f"/api/v1/issues/{ISSUE}/artifacts"
        meta = header(3)
        if prompt_name is not None:
            meta["judge_prompt"] = prompt_name
        self.client.routes[f"{prefix}/set-v1-jsonl-gz/versions/1"] = data(agent("older", text="shipping cart"))
        self.client.routes[f"{prefix}/set-v2-jsonl-gz/versions/1"] = data(
            *(dict(agent(qid, text="parcel conveyor"), context=context()) for qid in (by_id, tuning_left)),
            meta=header(2))
        self.client.routes[f"{prefix}/set-v3-jsonl-gz/versions/1"] = data(
            *(sourced(row) for row in rows), meta=meta)
        reference = f"/api/v1/issues/{REFERENCE_SET_ISSUE}/artifacts"
        self.client.routes[reference] = [entry for entry in self.client.routes[prefix]
                                         if entry["slug"] == "set-v2-jsonl-gz"]
        self.client.routes[f"{reference}/set-v2-jsonl-gz/versions/1"] = data(
            *(dict(agent(qid, text="parcel conveyor"), context=context()) for qid in (by_id, tuning_left)),
            *(dict(agent(f"PRIOR{i:03d}", text=f"archived manifest {i}"), context=context()) for i in range(298)),
            meta=header(2))
        self.client.routes[RULING_INDEX] = [
            {"kind": "file", "slug": "ruling-search-cases-json", "name": "ruling-search-cases.json",
             "versions": [{"number": 1}, {"number": 2}]}]
        self.client.routes[RULING_FILE] = json.dumps(pinned_cases()).encode()
        self.client.routes[RULING_FILE[:-1] + "2"] = json.dumps(
            {"cases": [{"id": "S2", "queries": [{"q": "garden tools"}]}]}).encode()
        self.saved_runs(3)
        return by_id, by_wording

    def assert_default_sources(self, out, excluded):
        record = json.loads(self.records[CHANGE, GATE_RECORD][-1])
        self.assertEqual(record["numbers"]["leave_out"], {
            "sources": ["set version 2 (300 queries)", f"{RULING_CASES} (104 queries)"],
            "left_out": 3,
            "scored": {"count": 99, "by_part": {"a": 98, "b": 1}, "sha256": sha256_of(set(self.held) - set(excluded))},
        })
        self.assertCountEqual(record["numbers"]["modes"], MODES)
        for mode, numbers in record["numbers"]["modes"].items():
            for reading in numbers["readings"].values():
                self.assertEqual(reading["agents"]["n"], 98, mode)
                self.assertEqual(reading["people"]["b"]["n"], 1, mode)
        digest = sha256_of(set(self.held) - set(excluded))
        self.assertIn(f"Scored held-out queries: 99 (a 98, b 1); sha256 {digest}\n", out)
        self.assertIn(f"Left-out tuning query IDs: {self.tuning[0]}\n", out)
        self.assertIn(f"Scored tuning query IDs: {self.tuning[1]}\n", out)
        for qid in self.held:
            self.assertNotIn(qid, out)

    def test_v3_gate_defaults_to_prior_sets_and_ruling_wordings_in_both_modes(self):
        excluded = self.version_three()
        out, err = self.gate()
        self.assertEqual(err, "")
        self.assert_default_sources(out, excluded)

    def test_v3_gate_skips_missing_grades_and_metrics_for_excluded_queries(self):
        by_id, by_wording = self.version_three()
        excluded_ids = {by_id, by_wording, self.tuning[0]}
        step_paths = [self.root / f"step-{mode}.gz" for mode in MODES]
        paths = self.paths | {("step-1", mode): path for mode, path in zip(MODES, step_paths, strict=True)}
        expected = {}
        for index, ((side, mode), path) in enumerate(paths.items()):
            hits = [f"issue:ACME-{900 + index * 12 + rank}" for rank in range(12)]
            expected[side, mode] = [
                answer(qid, ITEM, *hits, requests=[request() | {"degraded": "meaning_timeout"}])
                if qid in excluded_ids else answer(qid, ITEM) for qid in self.ids
            ]
            self.write_run(path, mode, 3, side, expected[side, mode])
        out, err = self.gate("--step", "placement=" + ",".join(map(str, step_paths)))
        self.assertEqual(err, "")
        self.assert_default_sources(out, (by_id, by_wording))
        numbers = json.loads(self.records[CHANGE, GATE_RECORD][-1])["numbers"]["modes"]["full"]
        self.assertEqual(numbers["degraded"], {"main": 0, "change": 0})
        self.assertEqual(numbers["agreement"]["change"], {"opened": [99, 99], "named": [1, 1]})
        for side, mode in paths:
            [payload] = self.records[ISSUE, f"answers-gate-{CHANGE.lower()}-{side}-{mode}.jsonl.gz"]
            _, *answers = map(json.loads, gzip.decompress(payload).splitlines())
            self.assertEqual([(row["id"], row["results"]) for row in answers],
                             [(row["id"], row["results"]) for row in expected[side, mode]])

    def test_v3_gate_sends_only_retained_candidates_to_the_judges(self):
        excluded, _ = self.version_three()
        kept = self.tuning[-1]
        index = f"/api/v1/issues/{ISSUE}/artifacts"
        self.client.routes[index].extend([
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"},
            {"kind": "file", "slug": "judge2-sample-v3-jsonl", "name": "judge2-sample-v3.jsonl",
             "versions": [{"number": 1}]},
        ])
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        self.client.routes[f"{index}/judge2-sample-v3-jsonl/versions/1"] = b"".join(
            json.dumps({"pair": f"{qid}|{ITEM}", "model": OTHER_MODEL, "score": 3}).encode() + b"\n"
            for qid in (excluded, kept))
        extra = {excluded: "issue:ACME-900", kept: "issue:ACME-901"}
        for qid, key in extra.items():
            self.client.routes[f"/api/v1/issues/{key.split(':', 1)[1]}"] = {
                "status": "todo", "title": f"Synthetic item {qid}"}
        self.write_run(self.paths["change", "full"], "full", 3, "change", [
            answer(qid, ITEM, extra[qid]) if qid in extra else answer(qid, ITEM) for qid in self.ids
        ])
        gateway_token = self.root / "gateway-token"
        gateway_token.write_text("fixture-token", encoding="utf-8")
        with patch("quality_judge._gateway_grade", return_value=({"grade": 0}, 1)) as grade:
            out, err = self.gate("--gateway-url", "http://127.0.0.1:1",
                                 "--gateway-token-file", str(gateway_token), no_judge=False)
        self.assertEqual(err, "")
        self.assertEqual(grade.call_count, 1, "only the retained novel item should reach the fake gateway")
        self.assertIn("ACME-901", grade.call_args.args[1])
        self.assertIn("over 1 pairs", out)
        self.assertNotIn("/api/v1/issues/ACME-900", self.client.reads)

    def test_v3_gate_judges_the_first_matched_block_from_a_digest(self):
        self.version_three()
        kept = self.tuning[-1]
        index = f"/api/v1/issues/{ISSUE}/artifacts"
        self.client.routes[index].extend([
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"},
            {"kind": "file", "slug": "judge2-sample-v3-jsonl", "name": "judge2-sample-v3.jsonl",
             "versions": [{"number": 1}]},
        ])
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        self.client.routes[f"{index}/judge2-sample-v3-jsonl/versions/1"] = json.dumps(
            {"pair": f"{kept}|{ITEM}", "model": OTHER_MODEL, "score": 3}).encode() + b"\n"

        doc = "12345678-1234-4234-8234-123456789abc"
        prose = ("Document introduction " * 100 + " " * 2000 + "First matched excerpt" +
                 " " * 2000 + "Later matched excerpt")
        blocks = [("first author-controlled block", "First matched excerpt"),
                  ("later author-controlled block", "Later matched excerpt")]
        path = f"/api/v1/artifacts/{doc}"
        self.client.routes[path] = {"name": "Synthetic document", "issue_key": "ACME-1"}
        self.client.routes[path + "/text"] = {"markdown": prose}
        self.client.routes[path + "/blocks"] = [
            {"id": block_id, "from": prose.index(text), "to": prose.index(text) + len(text)} for block_id, text in blocks
        ]
        for mode, (block_id, _) in zip(MODES, blocks, strict=True):
            answers = [answer(qid, ITEM, f"doc:{doc}") if qid == kept else answer(qid, ITEM) for qid in self.ids]
            hit = answers[-2]["results"][-1]
            self.assertEqual((answers[-2]["id"], hit["id"]), (kept, doc))
            hit["block_sha256"] = hashlib.sha256(block_id.encode()).hexdigest()
            self.write_run(self.paths["change", mode], mode, 3, "change", answers)

        gateway_token = self.root / "gateway-token"
        gateway_token.write_text("fixture-token", encoding="utf-8")
        with patch("quality_judge._gateway_grade", return_value=({"grade": 0}, 1)) as grade:
            _, err = self.gate("--gateway-url", "http://127.0.0.1:1",
                               "--gateway-token-file", str(gateway_token), no_judge=False)
        self.assertEqual(err, "")
        self.assertEqual(grade.call_count, 1)
        prompt = grade.call_args.args[1]
        self.assertIn("First matched excerpt", prompt)
        self.assertNotIn("Later matched excerpt", prompt)
        self.assertNotIn("Document introduction", prompt)

    def test_v3_gate_refuses_when_exclusions_remove_the_only_held_out_person(self):
        self.version_three()
        self.client.routes[RULING_FILE] = json.dumps(pinned_cases("where is my parcel?")).encode()
        self.enterContext(patch("score_set._prepare_scoring", side_effect=AssertionError("scoring started")))
        _, err = self.gate(status=1)
        self.assertIn("requires a held-out query from people", err)
        self.assertEqual(self.records, {})

    def test_v3_gate_fails_a_reading_with_no_surviving_people_scores(self):
        self.version_three()
        qid = self.held[-1]
        for side in ("main", "change"):
            no_hit = answer(qid) if side == "main" else answer(qid, requests=[request(status=503)])
            self.write_run(self.paths[side, "full"], "full", 3, side,
                           [no_hit if value == qid else answer(value, ITEM) for value in self.ids])
        out, err = self.gate(status=1)
        self.assertEqual(err, "")
        record = json.loads(self.records[CHANGE, GATE_RECORD][-1])
        full = record["numbers"]["modes"]["full"]["readings"]
        self.assertEqual(full["failed_as_misses"]["people"]["b"]["n"], 1)
        self.assertEqual(full["failed_as_misses"]["verdict"], "pass")
        self.assertEqual(full["failed_left_out"]["people"]["b"]["n"], 0)
        self.assertEqual(full["failed_left_out"]["verdict"], "fail")
        self.assertIn("People's parts have no paired held-out nDCG@10", full["failed_left_out"]["reasons"])
        self.assertEqual(record["numbers"]["modes"]["keywords_only"]["verdict"], "pass")
        self.assertIn("Gate verdict: fail", out)
        self.assertNotIn(qid, out)

    def test_v3_gate_passes_when_peoples_queries_have_paired_scores(self):
        self.version_three()
        qid = self.held[-1]
        for mode in MODES:
            self.write_run(self.paths["main", mode], mode, 3, "main",
                           [answer(value) if value == qid else answer(value, ITEM) for value in self.ids])
        out, err = self.gate()
        self.assertEqual(err, "")
        record = json.loads(self.records[CHANGE, GATE_RECORD][-1])
        for mode in MODES:
            for reading in record["numbers"]["modes"][mode]["readings"].values():
                self.assertEqual(reading["people"]["b"]["n"], 1)
                self.assertEqual(reading["people"]["b"]["mean"], 1.0)
                self.assertEqual(reading["verdict"], "pass")
        self.assertIn("Gate verdict: pass", out)

    def test_v3_gate_refuses_wording_in_item_identity_before_upload(self):
        self.version_three()
        held = self.held[2]
        wording = "synthetic hidden ranking wording"
        path = self.paths["change", "full"]
        for field in ("owner", "id", "kind"):
            with self.subTest(field=field):
                self.records.clear()
                answers = [answer(qid, ITEM) for qid in self.ids]
                next(row for row in answers if row["id"] == held)["results"][0][field] = wording
                self.write_run(path, "full", 3, "change", answers)
                out, err = self.gate(status=1)
                self.assertEqual(self.records, {})
                self.assertNotIn(wording, out + err)

    def test_v3_gate_rejects_unfiltered_rankings_before_any_judgment_or_upload(self):
        excluded, _ = self.version_three()
        retained = self.tuning[-1]
        artifacts = f"/api/v1/issues/{ISSUE}/artifacts"
        sample = "judge2-sample-v3-jsonl"
        self.client.routes[artifacts].extend([
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"},
            {"kind": "file", "name": "judge2-sample-v3.jsonl", "slug": sample, "versions": [{"number": 1}]},
        ])
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        self.client.routes[f"{artifacts}/{sample}/versions/1"] = (
            json.dumps({"pair": f"{retained}|{ITEM}", "model": OTHER_MODEL, "score": 3}).encode() + b"\n")
        extra = "issue:ACME-901"
        self.client.routes["/api/v1/issues/ACME-901"] = {"status": "todo", "title": "Synthetic parcel"}
        gateway_token = self.root / "gateway-token"
        gateway_token.write_text("fixture-token", encoding="utf-8")
        opts = ("--gateway-url", "http://127.0.0.1:1", "--gateway-token-file", str(gateway_token))
        marker = "synthetic wording in an unchecked field"
        path = self.paths["change", "full"]
        baseline = self.paths["main", "full"]
        for field in ("owner", "kind", "id", "block_sha256", "baseline commit"):
            with self.subTest(field=field):
                self.records.clear()
                answers = [answer(qid, ITEM, extra) if qid == retained else answer(qid, ITEM) for qid in self.ids]
                if field != "baseline commit":
                    excluded_hit = next(row for row in answers if row["id"] == excluded)["results"][0]
                    excluded_hit[field] = marker
                self.write_run(path, "full", 3, "change", answers)
                saved = read_saved_run(baseline)
                write_saved_run(baseline, saved.header | {"commit": marker if field == "baseline commit" else "c" * 40},
                                saved.lines)
                with patch("quality_judge._gateway_grade", return_value=({"grade": 0}, 1)) as gateway:
                    out, err = self.gate(*opts, status=1, no_judge=False)
                self.assertEqual((gateway.call_count, self.records), (0, {}))
                self.assertNotIn(marker, out + err)

        self.write_run(baseline, "full", 3, "main", [answer(qid, ITEM) for qid in self.ids])
        with patch("quality_judge._gateway_grade", return_value=({"grade": 0}, 1)) as gateway:
            out, err = self.gate(*opts, no_judge=False)
        self.assertEqual(gateway.call_count, 1)
        self.assertIn("Gate verdict: pass", out)
        self.assertEqual(err, "")

    def test_v3_gate_uploads_only_a_digest_for_an_author_controlled_block_reference(self):
        self.version_three()
        wording = "synthetic hidden ranking wording"
        answers = [answer(qid, ITEM) for qid in self.ids]
        answers[2]["results"][0]["block_id"] = wording
        self.write_run(self.paths["change", "full"], "full", 3, "change", answers)
        out, err = self.gate()
        [saved] = self.records[ISSUE, f"answers-gate-{CHANGE.lower()}-change-full.jsonl.gz"]
        decoded = gzip.decompress(saved).decode()
        self.assertNotIn(wording, out + err + decoded)
        self.assertEqual(json.loads(decoded.splitlines()[3])["results"][0]["block_sha256"],
                         hashlib.sha256(wording.encode()).hexdigest())

    def test_v3_gate_explicit_source_flags_cannot_skip_either_required_source(self):
        self.version_three()
        index = f"/api/v1/issues/{REFERENCE_SET_ISSUE}/artifacts"
        faults = [
            (RULING_FILE, ("--leave-out-set-version", "2"), RULING_CASES),
            (f"{index}/set-v2-jsonl-gz/versions/1", ("--leave-out-cases", RULING_CASES), "set-v2.jsonl.gz"),
        ]
        for path, options, source in faults:
            for dry_run in (False, True):
                with self.subTest(source=source, dry_run=dry_run):
                    self.records.clear()
                    saved = self.client.routes.pop(path)
                    self.client.routes.setdefault(f"/api/v1/issues/{DRY_ISSUE}/artifacts", [])
                    try:
                        flags = ("--dry-run", "--record-issue", DRY_ISSUE) if dry_run else ()
                        out, err = self.gate(*options, *flags, status=1)
                        self.assertIn(source, err)
                        self.assertEqual(out, "")
                        self.assertEqual(self.records, {})
                    finally:
                        self.client.routes[path] = saved


    def test_v3_gate_refuses_missing_default_sources_before_writing(self):
        self.version_three()
        prefix = f"/api/v1/issues/{REFERENCE_SET_ISSUE}/artifacts"
        self.enterContext(patch("score_set._prepare_scoring", side_effect=AssertionError("scoring started")))
        for path, name in ((RULING_INDEX, RULING_CASES), (RULING_FILE, RULING_CASES),
                           (f"{prefix}/set-v2-jsonl-gz/versions/1", "set-v2.jsonl.gz")):
            with self.subTest(source=name, path=path):
                route = self.client.routes.pop(path)
                try:
                    out, err = self.gate(status=1)
                    self.assertEqual(out, "")
                    self.assertIn(name, err)
                    self.assertEqual(self.records, {})
                finally:
                    self.client.routes[path] = route
        for index, slug, name in (
            (prefix, "set-v2-jsonl-gz", "set-v2.jsonl.gz"),
            (RULING_INDEX, "ruling-search-cases-json", RULING_CASES),
        ):
            with self.subTest(source=name, absent_from=index):
                listing = self.client.routes[index]
                self.client.routes[index] = [row for row in listing if row["slug"] != slug]
                try:
                    out, err = self.gate(status=1)
                    self.assertEqual(out, "")
                    self.assertIn(name, err)
                    self.assertEqual(self.records, {})
                finally:
                    self.client.routes[index] = listing

    def test_v3_gate_names_the_default_cases_pin_when_the_artifact_index_cannot_be_read(self):
        self.version_three()
        read = self.client.get

        def get(path):
            if path == RULING_INDEX:
                raise DispatchUnanswered(path, 503, "unavailable")
            return read(path)

        with patch.object(self.client, "get", side_effect=get):
            out, err = self.gate(status=1)
        self.assertEqual(out, "")
        self.assertIn(f"{RULING_CASES}: required cases file (HTTP 503)", err)
        self.assertEqual(self.records, {})

    def test_v3_gate_masks_artifact_lookup_input_and_response_before_loading_the_set(self):
        hidden = "SYNTHETIC-900"
        self.version_three()
        read = self.client.get

        def get(path):
            if path == f"/api/v1/issues/{hidden}/artifacts":
                raise DispatchRefused(403, "synthetic private response")
            return read(path)

        with patch.object(self.client, "get", side_effect=get):
            out, err = self.gate("--set-issue", hidden, status=1)
        self.assertEqual(out, "")
        self.assertIn("set artifacts", err)
        self.assertIn("HTTP 403", err)
        self.assertNotIn(hidden, err)
        self.assertNotIn("synthetic private response", err)
        self.assertFalse(self.records)

    def test_invalid_default_set_does_not_expose_its_held_out_ids(self):
        self.version_three()
        repeated = self.held[0]
        self.client.routes[f"/api/v1/issues/{REFERENCE_SET_ISSUE}/artifacts/set-v2-jsonl-gz/versions/1"] = data(
            dict(agent(repeated), context=context(), held_out=False), meta=header(2))
        for flags in ((), ("--leave-out-set-version", "2")):
            with self.subTest(flags=flags):
                out, err = self.gate(*flags, status=1)
                self.assertEqual(out, "")
                self.assertIn("set-v2.jsonl.gz", err)
                self.assertNotIn(repeated, err)
                self.assertEqual(self.records, {})

    def test_v3_gate_refuses_an_invalid_scored_set_without_a_held_out_id(self):
        self.version_three()
        qid = self.held[0]
        self.client.routes[f"/api/v1/issues/{ISSUE}/artifacts/set-v3-jsonl-gz/versions/1"] = data(
            sourced(agent(qid, held_out=False)), meta=header(3))
        out, err = self.gate(status=1)
        self.assertEqual(out, "")
        self.assertIn("set-v3.jsonl.gz: invalid frozen set", err)
        self.assertNotIn(qid, err)
        self.assertEqual(self.records, {})

    def test_v3_gate_refuses_a_malformed_cases_file_without_echoing_case_ids(self):
        self.version_three()
        self.client.routes[RULING_FILE] = json.dumps(
            {"cases": [{"id": "blue parcel", "queries": [{"q": 123}]}]}).encode()
        _, err = self.gate(status=1)
        self.assertIn(RULING_CASES, err)
        self.assertNotIn("blue parcel", err)
        self.assertIn("row 1", err)
        self.assertIn("q must be text", err)
        self.assertEqual(self.records, {})

    def test_v3_gate_rejects_incomplete_or_malformed_pinned_cases_before_scoring(self):
        self.version_three()
        valid = pinned_cases()
        for payload, reason in (
            ({"cases": []}, "expected 104 scored wordings"),
            (pinned_cases(" "), "q must be nonempty"),
            (pinned_cases("!!!"), "q must be nonempty"),
            ({"cases": valid["cases"] + [{"id": "C1", "control": "synthetic invalid control",
                                          "queries": [{"q": "synthetic control"}]}]}, "invalid control"),
            ({"cases": [{"id": "S1", "queries": valid["cases"][0]["queries"][:-1]}]}, "found 103"),
        ):
            with self.subTest(reason=reason):
                self.client.routes[RULING_FILE] = json.dumps(payload).encode()
                out, err = self.gate(status=1)
                self.assertEqual(out, "")
                self.assertIn(RULING_CASES, err)
                self.assertIn(reason, err)
                self.assertNotIn("synthetic invalid control", err)
                self.assertFalse(self.records)

    def test_v3_gate_names_the_logical_source_when_a_saved_run_is_missing(self):
        self.version_three()
        path = str(self.root / "blue parcel")
        out, err = self.gate("--main-full", path, status=1)
        self.assertEqual(out, "")
        self.assertIn("whole change main", err)
        self.assertIn("missing saved run", err)
        self.assertNotIn(path, err)
        self.assertEqual(self.records, {})

    def test_v3_gate_uses_indexed_sources_for_caller_supplied_labels(self):
        self.version_three()
        held_id = self.held[0]
        for flags, label in (
            (("--step", f"{held_id}=absent-full,absent-keywords"), "step 1 change"),
            (("--leave-out-cases", f"INFRA-8556/{held_id}.json@1"), "leave-out cases file 1"),
        ):
            with self.subTest(label=label):
                _, err = self.gate(*flags, status=1)
                self.assertIn(label, err)
                self.assertNotIn(held_id, err)
                self.assertEqual(self.records, {})

    def test_v3_gate_refuses_raw_commit_before_reads_or_writes(self):
        self.version_three()
        hidden = "synthetic private commit wording"
        out, err = self.gate(status=1, commit=hidden)
        self.assertIn("--commit", err)
        self.assertEqual(self.client.reads, [])
        self.assertEqual(self.records, {})
        self.assert_hidden([hidden], out, err)

    def test_v3_gate_refuses_missing_or_mismatched_change_commit_in_either_mode(self):
        self.version_three()
        self.client.routes[f"/api/v1/issues/{DRY_ISSUE}/artifacts"] = []
        for mode in MODES:
            path = self.paths["change", mode]
            for saved_commit in (None, CHANGED_COMMIT):
                meta = {"mode": mode, "set_version": 3}
                if saved_commit is not None:
                    meta["commit"] = saved_commit
                write_saved_run(path, meta, [answer(qid, ITEM) for qid in self.ids])
                for dry_run in (False, True):
                    with self.subTest(mode=mode, saved_commit=saved_commit, dry_run=dry_run):
                        args = ("--dry-run", "--record-issue", DRY_ISSUE) if dry_run else ()
                        out, err = self.gate(*args, status=1)
                        self.assertIn(f"whole change {mode}", err)
                        self.assertIn("--commit", err)
                        self.assert_hidden([CHANGED_COMMIT, str(path)], out, err)
                        self.assertEqual(self.records, {})
            self.write_run(path, mode, 3, "change", [answer(qid, ITEM) for qid in self.ids])

    def test_v3_gate_rejects_unknown_second_judge_argument_and_sample(self):
        self.version_three()
        prefix = f"/api/v1/issues/{ISSUE}/artifacts"
        self.client.routes[prefix].append(
            {"kind": "file", "slug": "judge2-sample-v3-jsonl", "name": "judge2-sample-v3.jsonl",
             "versions": [{"number": 1}]})
        for hidden in ("synthetic private judge wording", "openai/gpt-synthetic-private-judge"):
            for from_sample in (False, True):
                with self.subTest(model=hidden, from_sample=from_sample):
                    self.client.routes[f"{prefix}/judge2-sample-v3-jsonl/versions/1"] = (
                        json.dumps({"pair": f"{self.tuning[-1]}|{ITEM}", "score": 3,
                                    "model": hidden if from_sample else OTHER_MODEL}).encode())
                    flags = () if from_sample else ("--second-judge", hidden)
                    out, err = self.gate(*flags, status=1)
                    self.assertIn("stored second judge" if from_sample else "--second-judge", err)
                    self.assertIn("known judge model", err)
                    self.assertEqual(self.records, {})
                    self.assert_hidden([hidden], out, err)

    def test_v3_gate_labels_set_judge_with_header_hash_and_never_the_prompt_name(self):
        hidden = "private-prompt-wording.md"
        self.version_three(prompt_name=hidden)
        out, err = self.gate()
        identity = "claude-opus-5-5@6288ad93f06f"
        self.assertEqual(err, "")
        self.assertIn(f"Judge {identity}:", out)
        record = json.loads(self.records[CHANGE, GATE_RECORD][-1])
        self.assertEqual(record["numbers"]["judge"], identity)
        self.assert_hidden([hidden], out, err)

    def test_v3_gate_refuses_malformed_prompt_lookup_without_echoing_it(self):
        hidden = "synthetic private prompt wording.md"
        self.version_three(prompt_name=hidden)
        out, err = self.gate(status=1)
        self.assertIn("judge_prompt", err)
        self.assertEqual(self.records, {})
        self.assert_hidden([hidden], out, err)

    def test_v3_gate_masks_invalid_tuning_ids_in_reports_and_aggregate_records(self):
        hidden = next(value for index in itertools.count()
                      if not held_out(value := f"synthetic private query ID {index}"))
        self.tuning[-1] = self.ids[-1] = hidden
        synthetic_uuid = next(value for index in range(16)
                              if held_out(value := f"01234567-89ab-4def-89ab-0123456789a{index:x}"))
        self.held[2] = self.ids[2] = synthetic_uuid
        hidden_held = next(value for index in itertools.count()
                           if held_out(value := f"synthetic private held-out query ID {index}"))
        self.held[3] = self.ids[3] = hidden_held
        self.version_three()
        self.write_run(self.paths["change", "full"], "full", 3, "change", [
            answer(qid, requests=[request(status=503)]) if qid == hidden else answer(qid, ITEM)
            for qid in self.ids
        ])
        out, err = self.gate()
        self.assertTrue(any(name.endswith(".jsonl.gz") for _, name in self.records))
        self.assertEqual(err, "")
        self.assertIn("Scored tuning query IDs: <invalid query ID>", out)
        self.assertIn("change failed queries, tuning: <invalid query ID>", out)
        self.assertIn("Lost first relevant hit, tuning: <invalid query ID>", out)
        content = self.records[CHANGE, GATE_RECORD][-1]
        numbers = json.loads(content)["numbers"]["modes"]["full"]
        self.assertEqual(numbers["failed_queries"]["change"]["tuning"], ["<invalid query ID>"])
        self.assertEqual(numbers["lost_first_relevant_hit"]["tuning"], ["<invalid query ID>"])
        self.assertNotIn(hidden.encode(), content)
        self.assertNotIn(hidden, out + err)
        self.assertNotIn(hidden_held.encode(), content)
        self.assertNotIn(hidden_held, out + err)
        saved = [payload for (issue, name), payloads in self.records.items()
                 if issue == ISSUE and name.endswith(".jsonl.gz") for payload in payloads]
        self.assertEqual(len(saved), 4)
        replacements = {qid: "query-sha256:" + hashlib.sha256(qid.encode()).hexdigest()
                        for qid in (hidden, hidden_held)}
        expected_ids = [replacements.get(qid, qid) for qid in self.ids]
        route = f"/api/v1/issues/{ISSUE}/artifacts/set-v3-jsonl-gz/versions/1"
        trusted = read_set(self.client.routes[route], ISSUE)
        saved_path = self.root / "saved-comparison.jsonl.gz"
        for payload in saved:
            decoded = gzip.decompress(payload)
            self.assertNotIn(hidden.encode(), decoded)
            self.assertNotIn(hidden_held.encode(), decoded)
            self.assertIn(synthetic_uuid.encode(), decoded)
            self.assertEqual([json.loads(row)["id"] for row in decoded.splitlines()[1:]], expected_ids)
            saved_path.write_bytes(payload)
            replay = read_saved_run(saved_path, query_set=trusted, blind_gate=True)
            self.assertEqual([row["id"] for row in replay.lines], self.ids)

    def test_v3_gate_keeps_successful_caller_labels_out_of_reports_and_artifacts(self):
        self.version_three()
        self.saved_runs(3, commit=CHANGED_COMMIT)
        hidden_case, hidden_step = "synthetic-cases-label", "synthetic-step-label"
        self.client.routes[RULING_INDEX].append(
            {"kind": "file", "slug": "custom-cases-json", "name": f"{hidden_case}.json",
             "versions": [{"number": 1}]})
        self.client.routes[f"{RULING_INDEX}/custom-cases-json/versions/1"] = json.dumps(
            {"cases": [{"id": "X1", "queries": [{"q": "synthetic custom fixture"}]}]}).encode()
        steps = []
        for mode in MODES:
            path = self.root / f"private-{mode}.gz"
            write_saved_run(path, {"label": hidden_step, "mode": mode, "set_version": 3,
                                   "commit": CHANGED_COMMIT, "settings": {"private": hidden_case}},
                            [answer(qid, BAD, ITEM) if qid == self.held[0] else answer(qid, ITEM)
                             for qid in self.ids])
            steps.append(str(path))
        step = f"{hidden_step}={','.join(steps)}"
        for path in steps:
            rows = [json.loads(row) for row in gzip.decompress(Path(path).read_bytes()).splitlines()]
            rows[1]["requests"][0].update(error=hidden_case, degraded=hidden_step)
            write_saved_run(Path(path), rows[0]["saved_run"], rows[1:])
        out, err = self.gate("--leave-out-cases", f"INFRA-8556/{hidden_case}.json@1", "--step", step,
                             commit=CHANGED_COMMIT)
        self.assertEqual(err, "")
        record = json.loads(self.records[CHANGE, GATE_RECORD][-1])
        self.assertEqual(record["commit"], CHANGED_COMMIT)
        self.assertEqual(record["numbers"]["leave_out"]["sources"],
                         ["set version 2 (300 queries)", "leave-out cases file 1 (1 queries)",
                          f"{RULING_CASES} (104 queries)"])
        self.assertEqual(list(record["numbers"]["steps"]), ["step-1"])
        self.assertIn("step-1: full", out)
        self.assertEqual(set(self.records), {(CHANGE, GATE_RECORD)} | {
            (ISSUE, f"answers-gate-{CHANGE.lower()}-{side}-{mode}.jsonl.gz")
            for side in ("main", "change", "step-1") for mode in MODES
        })
        for mode in MODES:
            key = ISSUE, f"answers-gate-{CHANGE.lower()}-step-1-{mode}.jsonl.gz"
            [payload] = self.records[key]
            head, first, *_ = map(json.loads, gzip.decompress(payload).splitlines())
            self.assertEqual(head["saved_run"]["commit"], CHANGED_COMMIT)
            self.assertEqual(head["saved_run"]["label"], "step-1")
            self.assertEqual(first["id"], self.held[0])
            self.assertEqual(first["results"], answer(self.held[0], BAD, ITEM)["results"])
        self.assert_hidden([hidden_case, hidden_step], out, err)

    def test_v3_score_uses_numbered_run_labels_in_reports_and_uploads(self):
        self.version_three()
        self.client.routes[f"/api/v1/issues/{ISSUE}/artifacts"].append(
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"})
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        out, err = io.StringIO(), io.StringIO()
        first, second = "private-score-before", "private-score-after"
        with redirect_stdout(out), redirect_stderr(err):
            status = main(["score", "--set-issue", ISSUE, "--model-under-test", "none", "--no-judge",
                           "--cache", str(self.root / "cache"), "--run", f"{first}={self.paths['main', 'full']}",
                           "--run", f"{second}={self.paths['change', 'full']}", "--compare", second, first])
        self.assertEqual(status, 0, err.getvalue())
        self.assertIn("Paired difference: run 1 minus run 2", out.getvalue())
        self.assertEqual(set(self.records), {(ISSUE, "answers-run-1.jsonl.gz"), (ISSUE, "answers-run-2.jsonl.gz")})
        for index in (1, 2):
            [payload] = self.records[ISSUE, f"answers-run-{index}.jsonl.gz"]
            header, first_row, *_ = map(json.loads, gzip.decompress(payload).splitlines())
            self.assertEqual(header["saved_run"]["label"], f"run-{index}")
            self.assertEqual(first_row["results"], answer(self.ids[0], ITEM)["results"])
        self.assert_hidden([first, second], out.getvalue(), err.getvalue())

    def test_v3_gate_reports_invalid_options_without_echoing_caller_values(self):
        self.version_three()
        qid = self.held[0]
        step = f"{qid}=absent-full,absent-keywords"
        for flags, expected, hidden in (
            (("--step", step, "--step", step), "gate step row 2: duplicate step", qid),
            (("--step", f"{qid}=absent-full,"), "gate step row 1: supply a saved run for each required mode", qid),
            (("--leave-out-cases", "blue parcel"), "--leave-out-cases row 1: expected ISSUE/FILE@VERSION",
             "blue parcel"),
        ):
            with self.subTest(expected=expected):
                _, err = self.gate(*flags, status=1)
                self.assertIn(expected, err)
                self.assertNotIn(hidden, err)
                self.assertEqual(self.records, {})

    def test_invalid_gate_options_fail_closed_when_the_set_version_is_unavailable(self):
        with patch("score_set.ReadOnlyDispatch", side_effect=RuntimeError("unavailable")):
            _, err = self.gate("--leave-out-cases", "blue parcel", status=1)
        self.assertEqual(err, "--leave-out-cases row 1: expected ISSUE/FILE@VERSION\n")

    def test_invalid_gate_options_fail_closed_when_the_header_and_filename_disagree(self):
        for declared in (0, 1):
            with self.subTest(declared=declared):
                self.client.routes[f"/api/v1/issues/{ISSUE}/artifacts/set-v2-jsonl-gz/versions/1"] = data(
                    dict(agent(), context=context()), meta={**header(2), "version": declared})
                _, err = self.gate("--leave-out-cases", "blue parcel", status=1)
                self.assertEqual(err, "--leave-out-cases row 1: expected ISSUE/FILE@VERSION\n")

    def test_gate_parser_does_not_echo_an_invalid_integer(self):
        hidden = "P003"
        err = io.StringIO()
        with redirect_stderr(err), self.assertRaises(SystemExit) as refused:
            main(["gate", "--issue", CHANGE, "--commit", COMMIT, "--leave-out-set-version", hidden])
        self.assertEqual(refused.exception.code, 2)
        self.assertIn("--leave-out-set-version", err.getvalue())
        self.assertNotIn(hidden, err.getvalue())

    def test_gate_cli_does_not_echo_an_unknown_model_value(self):
        hidden = person("P003")["text"]
        err = io.StringIO()
        with redirect_stderr(err):
            status = main(["gate", "--issue", CHANGE, "--commit", COMMIT, "--model-under-test", hidden])
        self.assertEqual(status, 1)
        self.assertIn("--model-under-test row 1:", err.getvalue())
        self.assertNotIn(hidden, err.getvalue())

    def test_v3_gate_refuses_an_invalid_saved_run_without_a_held_out_id(self):
        self.version_three()
        qid = self.held[-1]
        path = self.paths["main", "full"]
        write_saved_run(path, {"mode": "full", "set_version": 3}, [answer(qid, requests=[request(status=403)])])
        out, err = self.gate(status=1)
        self.assertEqual(out, "")
        self.assertIn("HTTP status 403", err)
        self.assertNotIn(qid, err)
        self.assertEqual(self.records, {})

    def test_v3_gate_reports_status_and_transport_faults_without_raw_values(self):
        self.version_three()
        path = self.paths["main", "full"]
        tuning = self.tuning[0]
        write_saved_run(path, {"mode": "full", "set_version": 3}, [
            answer("older", requests=[request(status="older")]),
            answer(tuning, requests=[request(status=None) | {"error": "TimeoutError"}]),
        ])
        _, err = self.gate(status=1)
        self.assertIn("whole change main row 2 query <unknown query ID>: invalid HTTP status", err)
        self.assertIn(f"whole change main row 3 query {tuning}: transport error", err)
        self.assertNotIn("older", err)
        self.assertEqual(self.records, {})

    def test_v3_gate_hides_an_earlier_held_out_id_from_a_stray_answer(self):
        self.version_three()
        older = "older"
        self.assertTrue(held_out(older))
        path = self.paths["main", "full"]
        write_saved_run(path, {"mode": "full", "set_version": 3},
                        [answer(qid, ITEM) for qid in [*self.ids, older]])
        for flags in ((), ("--leave-out-set-version", "2")):
            with self.subTest(flags=flags):
                out, err = self.gate(*flags, status=1)
                self.assertEqual(out, "")
                self.assertIn("query <unknown query ID>: answer not in the set", err)
                self.assertNotIn(older, err)

    def test_v3_gate_does_not_echo_an_unknown_saved_answer_id_that_hashes_as_tuning(self):
        self.version_three()
        unknown = "invoice"
        self.assertFalse(held_out(unknown))
        path = self.paths["main", "full"]
        write_saved_run(path, {"mode": "full", "set_version": 3},
                        [answer(qid, ITEM) for qid in [*self.ids, unknown]])
        out, err = self.gate(status=1)
        self.assertEqual(out, "")
        self.assertIn(f"saved run row {len(self.ids) + 2} query <unknown query ID>: answer not in the set", err)
        self.assertNotIn(unknown, err)

    def test_v3_gate_hides_an_earlier_held_out_id_from_duplicate_judgments(self):
        self.version_three()
        self.client.routes[f"/api/v1/issues/{ISSUE}/artifacts"].append(
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"})
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        judgments = self.root / "judgments.jsonl"
        row = {"query": "older", "item": "older", "grade": 2, "at": header(3)["frozen_at"],
               "model": header(3)["judge_model"], "prompt": JudgePrompt.parse(PROMPT).hash}
        judgments.write_text((json.dumps(row) + "\n") * 2, encoding="utf-8")
        out, err = self.gate("--judgments", str(judgments), status=1)
        self.assertEqual(out, "")
        self.assertIn("judgments row 2 query <unknown query ID>: duplicate judgment", err)
        self.assertNotIn("older", err)
        self.assertEqual(self.records, {})

    def test_v3_gate_reports_only_unjudged_counts_without_echoing_the_stored_reason(self):
        self.assert_stored_judgment_report("unjudged", 1, 0)

    def test_v3_gate_reports_safe_stored_refusal_attribution(self):
        self.assert_stored_judgment_report("refused", 0, 1)

    def test_v3_gate_retains_sampled_second_judge_failures_offline(self):
        supplemental, owner_excluded = ("issue:ACME-901", "issue:ACME-902")
        self.version_three(extra_tuning_pool=(supplemental, owner_excluded))
        self.client.routes[f"/api/v1/issues/{REFERENCE_SET_ISSUE}"] = {"children": [{"key": "ACME-902"}]}
        self.client.routes["/api/v1/issues/ACME-902"] = {"children": []}
        index = f"/api/v1/issues/{ISSUE}/artifacts"
        second = Judge("kimi-k3.1-pro", JudgePrompt.parse(PROMPT))
        self.client.routes[index].extend([
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"},
            {"kind": "file", "slug": "second-judgments", "name": second.filename, "versions": [{"number": 1}]},
        ])
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        excluded, tuning = self.tuning
        extra = "issue:ACME-900"
        self.write_run(self.paths["change", "full"], "full", 3, "change", [
            answer(qid, ITEM, extra) if qid == tuning else answer(qid, ITEM) for qid in self.ids
        ])

        def judgment(model, qid, item, grade, **failure):
            return {"query": qid, "item": item, "grade": grade, "model": model, "prompt": second.prompt.hash,
                    "at": header(3)["frozen_at"], **failure}

        secret = "synthetic saved judge reason"
        primary = [
            judgment(OTHER_MODEL, qid, key, None, refused=secret) if (qid, key) == (tuning, ITEM)
            else judgment(OTHER_MODEL, qid, key, 3 if key == ITEM else 0)
            for qid in self.ids for key in ((ITEM,) if qid == self.held[-1] else (ITEM, BAD))
        ]
        primary.append(judgment(OTHER_MODEL, tuning, extra, 0))
        primary.extend(judgment(OTHER_MODEL, tuning, item, 0) for item in (supplemental, owner_excluded))
        local = self.root / "primary-judgments.jsonl"
        local.write_text("".join(json.dumps(row) + "\n" for row in primary), encoding="utf-8")
        secondary = [
            judgment(second.model, tuning, ITEM, None, refused=secret),
            judgment(second.model, tuning, BAD, None, unjudged=secret),
            judgment(second.model, tuning, extra, None, refused=secret),
            judgment(second.model, excluded, ITEM, None, refused=secret),
            judgment(second.model, tuning, owner_excluded, None, refused=secret),
            judgment(second.model, "H0129", BAD, None, refused=secret),
        ]
        self.client.routes[f"{index}/second-judgments/versions/1"] = (
            "".join(json.dumps(row) + "\n" for row in secondary).encode())
        out, err = self.gate("--judge-model", OTHER_MODEL, "--second-judge", second.model,
                             "--judgments", str(local))
        self.assertEqual(err, "")
        self.assertIn(f"refused tuning pair {tuning}|{ITEM} ({second.model})", out)
        self.assertIn(f"refused tuning pair {tuning}|{ITEM} ({OTHER_MODEL})", out)
        self.assertIn(f"unjudged tuning pair {tuning}|{BAD} ({second.model})", out)
        self.assertIn(f"refused tuning pair {tuning}|{owner_excluded} ({second.model})", out)
        self.assertIn("over 2 pairs", out)
        self.assertIn("refused pairs, held-out: 0", out)
        self.assertNotIn(extra, out)
        self.assertNotIn(f"refused tuning pair {excluded}|", out)
        self.assert_hidden([secret], out, err)
        stats = json.loads(self.records[CHANGE, GATE_RECORD][-1])["numbers"]["judge_stats"]
        self.assertEqual((stats["calls"], stats["unjudged"], stats["refused"]), (0, 1, 3))


    def assert_stored_judgment_report(self, category, unjudged, refused):
        self.version_three()
        self.client.routes[f"/api/v1/issues/{ISSUE}/artifacts"].append(
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"})
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        tuning = self.tuning[-1]
        held = person("P003")
        extra = "issue:ACME-900"
        path = self.paths["main", "full"]
        self.write_run(path, "full", 3, "main", [
            answer(qid, ITEM, extra) if qid == tuning else answer(qid, ITEM) for qid in self.ids])
        judgments = self.root / "judgments.jsonl"
        row = {"query": tuning, "item": extra, "grade": None, category: f"{held['id']} {held['text']}",
               "at": header(3)["frozen_at"], "model": header(3)["judge_model"], "prompt": JudgePrompt.parse(PROMPT).hash}
        judgments.write_text(json.dumps(row) + "\n", encoding="utf-8")
        out, err = self.gate("--judgments", str(judgments))
        self.assertEqual(err, "")
        self.assertIn(f"0 judge calls; {unjudged} unjudged pairs; {refused} refused pairs", out)
        self.assertIn(f"{category} pairs, tuning: 1", out)
        self.assertIn(f"{category} tuning pair {tuning}|{extra} ({row['model']})", out)
        self.assertTrue(self.records)
        statistics = json.loads(self.records[CHANGE, GATE_RECORD][-1])["numbers"]["judge_stats"]
        self.assertEqual((statistics["calls"], statistics["unjudged"], statistics["refused"]), (0, unjudged, refused))
        self.assert_hidden([held["text"]], out, err)
        self.assertNotIn(held["id"], out + err)
        self.assertNotIn(held["id"].encode(), self.records[CHANGE, GATE_RECORD][-1])

    def test_gate_hides_ids_when_a_v3_header_uses_an_older_artifact_name(self):
        qid = self.held[0]
        self.client.routes[f"/api/v1/issues/{ISSUE}/artifacts/set-v2-jsonl-gz/versions/1"] = data(
            sourced(agent(qid, held_out=False)), meta=header(3))
        out, err = self.gate(status=1)
        self.assertEqual(out, "")
        self.assertIn("set-v2.jsonl.gz: header declares set version 3", err)
        self.assertNotIn(qid, err)

    def test_read_set_refuses_a_mismatched_local_filename_before_reporting_rows(self):
        qid = self.held[0]
        path = self.root / "set-v2.jsonl.gz"
        path.write_bytes(data(agent(qid, held_out=False), meta=header(1)))
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            status = main(["read-set", "--issue", ISSUE, "--file", str(path)])
        self.assertEqual(status, 1)
        self.assertEqual(out.getvalue(), "")
        self.assertIn("set-v2.jsonl.gz: header declares set version 1", err.getvalue())
        self.assertNotIn(qid, err.getvalue())

    def test_v3_read_set_names_only_aggregate_agreement_for_untrusted_sample(self):
        path = self.root / "set-v3.jsonl.gz"
        path.write_bytes(data(sourced(agent()), meta=header(3)))
        sample = self.root / "sample.jsonl"
        label, unknown = "synthetic private model", "synthetic private pair"
        sample.write_text(json.dumps({"pair": f"{unknown}|{ITEM}", "score": 3, "model": label}) + "\n",
                          encoding="utf-8")
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            status = main(["read-set", "--issue", ISSUE, "--file", str(path), "--sample", str(sample)])
        self.assertEqual(status, 0)
        self.assertEqual(err.getvalue(), "")
        self.assertIn("Pairs not found: 1", out.getvalue())
        self.assertNotIn(label, out.getvalue())
        self.assertNotIn(unknown, out.getvalue())

    def test_v3_read_set_refuses_to_show_a_held_out_prompt(self):
        self.version_three()
        self.client.routes[f"/api/v1/issues/{ISSUE}/artifacts"].append(
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"})
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        out, err = io.StringIO(), io.StringIO()
        with patch("quality_dispatch.ReadOnlyDispatch", return_value=self.client):
            with redirect_stdout(out), redirect_stderr(err):
                status = main(["read-set", "--issue", ISSUE, "--show-prompt", "P003"])
        self.assertEqual(status, 1)
        self.assertIn("cannot show a held-out prompt", err.getvalue())
        self.assertNotIn("P003", err.getvalue())
        self.assertEqual(out.getvalue(), "")

    def test_v3_read_set_reports_prompt_identity_without_previewing_query_wording(self):
        self.version_three()
        qid = self.tuning[0]
        hidden = "synthetic prompt wording probe"
        prefix = f"/api/v1/issues/{ISSUE}/artifacts"
        self.client.routes[f"{prefix}/set-v3-jsonl-gz/versions/1"] = data(
            sourced(agent(qid, text=hidden)), meta=header(3))
        self.client.routes[prefix].append({"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"})
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        out, err = io.StringIO(), io.StringIO()
        with patch("quality_dispatch.ReadOnlyDispatch", return_value=self.client):
            with redirect_stdout(out), redirect_stderr(err):
                status = main(["read-set", "--issue", ISSUE, "--show-prompt", qid])
        self.assertEqual(status, 0, err.getvalue())
        self.assertEqual(out.getvalue(), f"Prompt hash for {qid}: {header(3)['judge_prompt_hash']}\n")
        self.assert_hidden([hidden], out.getvalue(), err.getvalue())

    def test_v4_gate_uses_v2_and_pinned_cases_without_requiring_an_earlier_v3(self):
        excluded = self.version_three()
        prefix = f"/api/v1/issues/{ISSUE}/artifacts"
        self.client.routes[f"{prefix}/set-v3-jsonl-gz/versions/1"] = data(
            sourced(agent("older-v3")), meta=header(3, frozen=False))
        self.client.routes[prefix].append(
            {"kind": "file", "slug": "set-v4-jsonl-gz", "versions": [{"number": 1}]})
        rows = (person(qid) if qid == "P003" else
                agent(qid, text="ＢＬＵＥ parcel, label!" if qid == excluded[1] else "parcel delivery",
                      pool={ITEM: 3, BAD: 0}) for qid in self.ids)
        self.client.routes[f"{prefix}/set-v4-jsonl-gz/versions/1"] = data(
            *(sourced(row) for row in rows), meta=header(4))
        self.saved_runs(4)
        out, err = self.gate()
        self.assertEqual(err, "")
        self.assert_default_sources(out, excluded)
        self.assertNotIn(f"{prefix}/set-v3-jsonl-gz/versions/1", self.client.reads)

    def test_v3_gate_loads_each_required_source_once_when_v2_is_explicit(self):
        excluded = self.version_three()
        out, err = self.gate("--leave-out-set-version", "2")
        self.assertEqual(err, "")
        self.assert_default_sources(out, excluded)

    def test_v3_gate_adds_an_explicit_cases_file_to_the_required_sources(self):
        excluded = self.version_three()
        explicit = RULING_CASES[:-1] + "2"
        _, err = self.gate("--leave-out-cases", explicit)
        self.assertEqual(err, "")
        numbers = json.loads(self.records[CHANGE, GATE_RECORD][-1])["numbers"]["leave_out"]
        self.assertEqual(numbers["sources"], ["set version 2 (300 queries)", "leave-out cases file 1 (1 queries)",
                                              f"{RULING_CASES} (104 queries)"])
        self.assertEqual(numbers["left_out"], 3)
        self.assertEqual(numbers["scored"]["sha256"], sha256_of(set(self.held) - set(excluded)))
        prefix = f"/api/v1/issues/{ISSUE}/artifacts"
        self.assertNotIn(f"{prefix}/set-v1-jsonl-gz/versions/1", self.client.reads)
        self.assertIn(f"/api/v1/issues/{REFERENCE_SET_ISSUE}/artifacts/set-v2-jsonl-gz/versions/1", self.client.reads)

    def test_copy_run_gate_invocation_uses_the_same_default(self):
        excluded = self.version_three()
        index = f"/api/v1/issues/{ISSUE}/artifacts"
        self.client.routes[index].extend([
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"},
            {"kind": "file", "slug": "judge2-sample-v3-jsonl", "name": "judge2-sample-v3.jsonl",
             "versions": [{"number": 1}]},
        ])
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        self.client.routes[f"{index}/judge2-sample-v3-jsonl/versions/1"] = json.dumps(
            {"pair": f"{self.tuning[1]}|{ITEM}", "model": OTHER_MODEL, "score": 3}).encode()
        self.enterContext(patch("quality_judge._gateway_settings"))
        self.enterContext(patch("quality_judge._gateway_grade", side_effect=AssertionError("unexpected grading call")))
        copy = copy_run_test.CommandTest()
        copy.setUp()
        self.addCleanup(copy.doCleanups)
        original_run = copy.runner.run
        judges = copy_run_test.PLACEMENT_JUDGES
        scorer_out = []

        def invoke(argv, **options):
            if Path(argv[1]).name != "score_set.py":
                return original_run(argv, **options)
            out, err = io.StringIO(), io.StringIO()
            self.assertEqual(argv[2], "gate")
            self.assertNotIn("--leave-out-set-version", argv)
            self.assertNotIn("--leave-out-cases", argv)
            self.assertIn("--judge-model", argv)
            self.assertIn("--second-judge", argv)
            self.assertEqual(argv[argv.index("--judge-model") + 1], judges["judge_model"])
            self.assertEqual(argv[argv.index("--second-judge") + 1], judges["second_judge"])
            with redirect_stdout(out), redirect_stderr(err):
                status = main([*argv[2:], "--no-judge", "--cache", str(self.root / "cache")])
            self.assertEqual(err.getvalue(), "")
            scorer_out.append(out.getvalue())
            return SimpleNamespace(returncode=status, stdout=out.getvalue())

        request = copy_run_test.spec(
            builds=[copy_run_test.build("main", "main"), copy_run_test.build("change"), copy_run_test.build("extra")],
            record_issue=CHANGE, set={"issue": ISSUE},
            gate={"issue": CHANGE, "aim": ["short"], "steps": {"synthetic-private-step": "extra"}}, **judges)
        with (patch("copy_run.REFERENCE_SET_ISSUE", ISSUE),
              patch.object(copy.runner, "run", side_effect=invoke),
              patch("quality_judge.check_judging", wraps=copy_run_test.copy_run.quality_judge.check_judging) as check):
            self.assertEqual(copy.invoke(request, client=self.client), 0, copy.error)
        check.assert_called_once()
        self.assertEqual({field: check.call_args.kwargs.get(field) for field in judges}, judges)
        [nested] = scorer_out
        self.assert_default_sources(nested, excluded)
        self.assertNotIn("Scored held-out queries:", "\n".join(copy.out))
        [receipt] = [json.loads(content) for _, name, content in copy.uploads
                     if name.startswith("copy-run-") and name != "copy-run-times.json"]
        self.assertEqual(receipt["gate"]["steps"], {"step-1": "build 3"})
        self.assertNotIn("synthetic-private-step", "\n".join(copy.out) + json.dumps(receipt))

    def test_gate_reads_the_list_prints_and_records_the_scored_count_and_hash(self):
        rule = ClassRule.parse(CLASS_RULE)
        repeat, prior = self.held[0], self.held[1]
        rows = [agent(qid, pool={ITEM: 3, BAD: 0}) for qid in self.ids]
        rows[0] = {**rows[0], "text": "Refcount put_pwq", "class": classify("Refcount put_pwq", rule)}
        self.client.set_rows(rows)
        # Set version 1 of the fixture holds the prior query alone, under another text, so it
        # leaves out that id and no text.
        self.client.routes[f"/api/v1/issues/{ISSUE}/artifacts/set-v1-jsonl-gz/versions/1"] = data(
            agent(prior, text="an older text"))
        cases_issue = "ACME-7"
        self.client.routes[f"/api/v1/issues/{cases_issue}"] = {"key": cases_issue}
        self.client.routes[f"/api/v1/issues/{cases_issue}/artifacts"] = [
            {"kind": "file", "slug": "ruling-cases-json", "name": "ruling-cases.json", "versions": [{"number": 1}]}]
        self.client.routes[f"/api/v1/issues/{cases_issue}/artifacts/ruling-cases-json/versions/1"] = json.dumps(
            {"cases": [{"id": "S20", "queries": [{"q": "refcount PUT_PWQ"}]}]}).encode()
        out, err = self.gate("--leave-out-set-version", "1", "--leave-out-cases", f"{cases_issue}/ruling-cases.json@1")
        self.assertEqual(err, "")
        digest = sha256_of(set(self.held) - {repeat, prior})
        self.assertIn("Left out of scoring: 2 queries that set version 1 (1 queries), "
                      f"{cases_issue}/ruling-cases.json@1 (1 queries) hold\n", out)
        self.assertIn(f"Scored held-out queries: 98 (a 98); sha256 {digest}\n", out)
        for qid in self.held:
            self.assertNotIn(qid, out)
        full = out.split("Whole change: full\n")[1].split("Whole change: keywords_only\n")[0]
        self.assertIn("(n=98; scored held-out size=98)", full)
        record = json.loads(self.records[CHANGE, GATE_RECORD][-1])
        self.assertEqual(record["numbers"]["leave_out"], {
            "sources": ["set version 1 (1 queries)", f"{cases_issue}/ruling-cases.json@1 (1 queries)"],
            "left_out": 2, "scored": {"count": 98, "by_part": {"a": 98}, "sha256": digest}})
        for mode in MODES:
            for name, reading in record["numbers"]["modes"][mode]["readings"].items():
                self.assertEqual(reading["agents"]["n"], 98, f"{mode} {name}")
        self.assertFalse(any(qid in json.dumps(record) for qid in self.held))

    def test_v2_gate_without_a_list_records_every_held_out_query_as_scored(self):
        out, _ = self.gate()
        self.assertIn("Left out of scoring: 0 queries\n", out)
        record = json.loads(self.records[CHANGE, GATE_RECORD][-1])
        self.assertEqual(record["numbers"]["leave_out"]["scored"]["count"], 100)
        self.assertEqual(record["numbers"]["leave_out"]["sources"], [])
        self.assertNotIn(RULING_INDEX, self.client.reads)
        self.assertNotIn(f"/api/v1/issues/{ISSUE}/artifacts/set-v1-jsonl-gz/versions/1", self.client.reads)
        self.assertNotIn("tuning query IDs:", out)

    def test_gate_refuses_a_bad_cases_reference_before_any_write(self):
        out, err = self.gate("--leave-out-cases", "ACME-7/ruling-cases.json", status=1)
        self.assertEqual(out, "")
        self.assertEqual(err, "--leave-out-cases: expected ISSUE/FILE@VERSION, got 'ACME-7/ruling-cases.json'\n")
        self.assertEqual(self.records, {})

    def test_gate_refuses_a_list_that_leaves_nothing_scored_before_any_write(self):
        for version, message in (
            # The version the gate scores is refused by its number.
            ("2", "--leave-out-set-version 2: that is the set version the gate scores, so it would leave out "
                  "every query\n"),
            # The fixture's version 1 holds the same rows, so it leaves out every query.
            ("1", "the leave-out list leaves no held-out query of set version 2 to score; nothing was written\n"),
        ):
            with self.subTest(version=version):
                out, err = self.gate("--leave-out-set-version", version, status=1)
                self.assertEqual((out, err), ("", message))
                self.assertEqual(self.records, {})


    def _check_copy_tuning_attribution(self, expected_judge):
        self.version_three()
        index = f"/api/v1/issues/{ISSUE}/artifacts"
        query_set = read_set(self.client.routes[f"{index}/set-v3-jsonl-gz/versions/1"], ISSUE)
        prompt = JudgePrompt.parse(PROMPT)
        primary = Judge(OTHER_MODEL, prompt)
        second = Judge("kimi-k3.1-pro", prompt)
        self.client.routes[index].extend([
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"},
            {"kind": "file", "slug": "second-judgments", "name": second.filename, "versions": [{"number": 1}]},
        ])
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        tuning, held = self.tuning[-1], self.held[2]
        reason = "synthetic private judgment reason"

        def judgment(judge, qid, key, grade):
            row = {"query": qid, "item": key, "grade": grade, "model": judge.model, "prompt": prompt.hash,
                   "at": header(3)["frozen_at"]}
            if grade is None:
                row["refused"] = reason
            return row

        local = self.root / "primary-judgments.jsonl"
        local.write_text("".join(
            json.dumps(judgment(primary, query.id, key, None if (query.id, key) in ((tuning, ITEM), (held, ITEM))
                                else grade)) + "\n"
            for query in query_set.queries for key, grade in query.pool.items()), encoding="utf-8")
        self.client.routes[f"{index}/second-judgments/versions/1"] = (
            "".join(json.dumps(judgment(second, qid, ITEM, None)) + "\n" for qid in (tuning, held)).encode())
        copy_run = copy_run_test.copy_run
        direct, output = [], []

        def score(argv, **_):
            out, err = io.StringIO(), io.StringIO()
            with redirect_stdout(out), redirect_stderr(err):
                status = main([*argv[2:], "--no-judge", "--judgments", str(local), "--cache", str(self.root / "cache")])
            direct.extend(out.getvalue().splitlines())
            self.assertEqual(err.getvalue(), "")
            return SimpleNamespace(returncode=status, stdout=out.getvalue())

        spec = {"set": {"issue": ISSUE}, "models_under_test": ["none"], "dry_run": None,
                "judge_model": primary.model, "second_judge": second.model,
                "gate": {"issue": CHANGE, "aim": ["short"], "change": "change", "main": "main", "steps": {}}}
        builds = [{"name": "main", "commit": "c" * 40}, {"name": "change", "commit": COMMIT}]
        status = copy_run._score_runs(spec, builds, query_set, self.paths, None, SimpleNamespace(run=score),
                                      output.append, public=copy_run.PublicOutput(output.append))
        self.assertEqual(status, 0, direct)
        self.assertEqual(output[-1:], ["Gate verdict: pass"])
        self.assertIn("  refused pairs, held-out: 2", direct)
        direct_attribution = [line.strip() for line in direct if line.lstrip().startswith("refused tuning pair ")]
        self.assertIn(f"refused tuning pair {tuning}|{ITEM} ({expected_judge})", direct_attribution)
        prefix = "Tuning judgment: "
        records = [json.loads(line.removeprefix(prefix)) for line in output if line.startswith(prefix)]
        self.assertIn({"result": "refused", "judge": expected_judge, "query_id": tuning, "item_key": ITEM}, records,
                      f"direct scorer: {direct_attribution!r}\nprotected copy: {output!r}")
        self.assertNotIn(held, "\n".join(output))
        self.assertNotIn(reason, "\n".join(output))

    def test_v3_copy_reports_primary_judge_tuning_attribution(self):
        self._check_copy_tuning_attribution(OTHER_MODEL)

    def test_v3_copy_reports_second_judge_tuning_attribution(self):
        self._check_copy_tuning_attribution("kimi-k3.1-pro")

    def test_v3_copy_normalizes_tuning_judgment_item_key(self):
        tuning = self.tuning[-1]
        raw_key, checked_key = "issue:acme-3", "issue:ACME-3"
        second = "kimi-k3.1-pro"
        query = sourced(agent(tuning, pool={ITEM: 3, raw_key: 1}))
        query_set = read_set(data(query, meta=header(3)), ISSUE)
        prompt = JudgePrompt.parse(PROMPT)
        reason = "synthetic stored refusal"
        judged = JudgingResult(f"{OTHER_MODEL}@{prompt.hash}", {}, 0, {},
                               {(OTHER_MODEL, tuning, ITEM): reason, (second, tuning, raw_key): reason},
                               second, kappa_text({}, {}))
        copy_run = copy_run_test.copy_run
        output, direct = [], io.StringIO()

        def score(argv, **_):
            with redirect_stdout(direct):
                judged.report(query_set, structured_tuning="--copy-tuning-judgments" in argv)
            return SimpleNamespace(returncode=0, stdout=direct.getvalue() + "Gate verdict: pass\n")

        status = copy_run._score(["gate"], SimpleNamespace(run=score), output.append,
                                 public=copy_run.PublicOutput(output.append), tuning_ids={tuning})
        self.assertEqual(status, 0)
        self.assertIn(f"refused tuning pair {tuning}|{checked_key} ({second})", direct.getvalue())
        self.assertEqual(output[-1:], ["Gate verdict: pass"])
        prefix = "Tuning judgment: "
        records = [json.loads(line.removeprefix(prefix)) for line in output if line.startswith(prefix)]
        self.assertCountEqual(records, [
            {"result": "refused", "judge": OTHER_MODEL, "query_id": tuning, "item_key": ITEM},
            {"result": "refused", "judge": second, "query_id": tuning, "item_key": checked_key},
        ], f"protected copy: {output!r}")

    def test_v3_copy_refuses_unchecked_tuning_judgment_rows(self):
        copy_run = copy_run_test.copy_run
        tuning, held = self.tuning[-1], self.held[2]
        private = "synthetic private judgment reason"
        valid = {"result": "refused", "judge": OTHER_MODEL, "query_id": tuning, "item_key": ITEM}
        for row in (valid | {"query_id": held}, valid | {"reason": private}, valid | {"item_key": private},
                    valid | {"judge": private}):
            with self.subTest(fields=tuple(row)):
                stdout = f"Tuning judgment: {json.dumps(valid)}\nTuning judgment: {json.dumps(row)}\nGate verdict: pass\n"
                runner = SimpleNamespace(run=lambda *_, **__: SimpleNamespace(returncode=0, stdout=stdout))
                output = []
                with self.assertRaises(copy_run.PublicRefused) as refusal:
                    copy_run._score(["gate"], runner, output.append, public=copy_run.PublicOutput(output.append),
                                    tuning_ids={tuning})
                self.assertEqual(output, [])
                self.assertNotIn(private, str(refusal.exception))
                self.assertNotIn(held, str(refusal.exception))

    def placement_answers(self):
        self.version_three()
        keys = [f"issue:ACME-{index}" for index in range(1, 53)]
        source = f"/api/v1/issues/{ISSUE}/artifacts/set-v3-jsonl-gz/versions/1"
        meta, *queries = map(json.loads, gzip.decompress(self.client.routes[source]).splitlines())
        for query in queries:
            query["pool"] = {key: 3 if key == ITEM else 0 for key in keys}
            query["opened" if query["part"] in ("a", "c") else "named"] = [ITEM]
            query["unreadable"] = []
        self.client.routes[source] = gzip.compress(
            "\n".join(json.dumps(row) for row in (meta, *queries)).encode())
        for (side, mode), path in self.paths.items():
            ordered = keys if side == "main" else [*keys[:1], *keys[2:50], keys[1], *keys[50:]]
            self.write_run(path, mode, 3, side, [answer(qid, *ordered) for qid in self.ids])

        def publish(issue, name, path, **_):
            content = Path(path).read_bytes()
            self.records.setdefault((issue, name), []).append(content)
            prefix = f"/api/v1/issues/{issue}/artifacts"
            entries = self.client.routes.setdefault(prefix, [])
            slug = name.removesuffix(".json").replace(".", "-")
            entry = next((row for row in entries if row.get("name") == name), None)
            if entry is None:
                entry = {"kind": "file", "name": name, "slug": slug, "versions": []}
                entries.append(entry)
            version = len(entry["versions"]) + 1
            entry["versions"].append({"number": version})
            self.client.routes[f"{prefix}/{slug}/versions/{version}"] = content

        self.enterContext(patch("quality_gate.write_artifact", side_effect=publish))
        return keys

    def placement_gate(self, *extras, status=0, no_judge=True):
        try:
            return self.gate("--placement-reverse-control", *extras, status=status, no_judge=no_judge)
        except SystemExit as error:
            self.fail(f"placement reverse control CLI is unavailable: {error.code}")

    def test_placement_reverse_control_follows_the_frozen_gate_and_counts_no_run(self):
        reverse = quality_gate.reverse_top_50
        readback = f"/api/v1/issues/{CHANGE}/artifacts/search-gate-record/versions/1"

        def reverse_after_readback(run):
            self.assertIn(readback, self.client.reads)
            self.assertEqual(len(self.records[CHANGE, GATE_RECORD]), 1)
            return reverse(run)

        self.placement_answers()
        with (patch("quality_judge._gateway_grade", side_effect=AssertionError("unexpected judge call")) as gateway,
              patch("score_set._grade_runs", wraps=score_set._grade_runs) as grade,
              patch("quality_gate.compare", wraps=quality_gate.compare) as compare_control,
              patch("quality_gate.reverse_top_50", side_effect=reverse_after_readback)):
            out, err = self.placement_gate()
        self.assertEqual(grade.call_count, 1)
        self.assertEqual(err, "")
        self.assertEqual(gateway.call_count, 0)
        [gate] = self.records[CHANGE, GATE_RECORD]
        [control] = self.records[CHANGE, PLACEMENT_CONTROL_RECORD]
        gate, control = json.loads(gate), json.loads(control)
        self.assertEqual((gate["kind"], gate["verdict"], gate["gate_runs"]), ("gate", "pass", 1))
        self.assertEqual((control["kind"], control["verdict"], control["gate_runs"]), ("dry_run", "fail", 1))
        self.assertEqual(control["control"], "placement-reverse-top-50")
        self.assertEqual(control["frozen_gate_version"], 1)
        self.assertEqual(control["commit"], "c" * 40)
        self.assertEqual(control["gate_commit"], COMMIT)
        self.assertNotIn((CHANGE, "search-gate-dry-run.json"), self.records)
        self.assertIn("Placement reverse control verdict: fail", out)
        self.assertTrue(out.endswith("Gate verdict: pass\n"))
        for mode in MODES:
            self.assertEqual(control["numbers"]["modes"][mode]["verdict"], "fail")
        self.assertEqual(compare_control.call_count, len(MODES))
        for call in compare_control.call_args_list:
            runs = call.args[1]
            baseline = read_saved_run(self.paths["main", runs["main"].mode])
            self.assertEqual(runs["main"].header, baseline.header)
            self.assertEqual(runs["main"].lines[0]["results"], baseline.lines[0]["results"])
            self.assertEqual(runs["change"].lines[0]["results"][0]["id"], "ACME-50")
        self.assertEqual(control["numbers"]["leave_out"], gate["numbers"]["leave_out"])
        self.assertEqual(control["numbers"]["judge"], gate["numbers"]["judge"])
        self.assertEqual(control["numbers"]["judge_stats"]["calls"], 0)

    def test_placement_reverse_control_refuses_before_the_gate_record_is_written(self):
        self.placement_answers()
        self.gate()
        with patch("score_set.save_record"):
            out, err = self.placement_gate(status=1)
        self.assertIn("requires the frozen gate record", err)
        self.assertEqual(len(self.records[CHANGE, GATE_RECORD]), 1)
        self.assertNotIn((CHANGE, PLACEMENT_CONTROL_RECORD), self.records)
        self.assertNotIn("Placement reverse control verdict:", out)

    def test_placement_reverse_control_preserves_ranks_after_50(self):
        keys = self.placement_answers()
        run = read_saved_run(self.paths["main", "full"])
        original = getattr(quality_gate, "reverse_top_50", None)
        self.assertTrue(callable(original), "reverse_top_50 is unavailable")
        reversed_run = original(run)
        self.assertEqual([line["id"] for line in reversed_run.lines], self.ids)
        self.assertEqual(reversed_run.header, run.header)
        for saved, reversed_row in zip(run.lines, reversed_run.lines, strict=True):
            self.assertEqual([row["id"] for row in reversed_row["results"]],
                             [key.removeprefix("issue:") for key in [*reversed(keys[:50]), *keys[50:]]])
            self.assertEqual([row["rank"] for row in reversed_row["results"]], list(range(1, 53)))
            self.assertEqual(reversed_row["results"][50:], saved["results"][50:])
            self.assertEqual([reversed_row["results"][rank - 1]["id"] for rank in (1, 10, 11, 50, 51, 52)],
                             ["ACME-50", "ACME-41", "ACME-40", "ACME-1", "ACME-51", "ACME-52"])
            self.assertEqual(reversed_row["requests"], saved["requests"])
            self.assertEqual([row["id"] for row in saved["results"]], [key.removeprefix("issue:") for key in keys])

    def test_placement_reverse_control_detects_a_disabled_reversal(self):
        self.placement_answers()
        original = getattr(quality_gate, "reverse_top_50", None)
        self.assertTrue(callable(original), "reverse_top_50 is unavailable")
        with patch.object(quality_gate, "reverse_top_50", side_effect=lambda run: run):
            out, err = self.placement_gate(status=1)
        self.assertIn("Placement reverse control verdict: pass", out)
        self.assertIn("reverse control must fail", err)
        [control] = self.records[CHANGE, PLACEMENT_CONTROL_RECORD]
        self.assertEqual(json.loads(control)["verdict"], "pass")
        [gate] = self.records[CHANGE, GATE_RECORD]
        self.assertEqual(json.loads(gate)["verdict"], "pass")
        self.assertEqual(json.loads(gate)["gate_runs"], 1)

    def remove_placement_pool_grades(self, *pairs):
        source = f"/api/v1/issues/{ISSUE}/artifacts/set-v3-jsonl-gz/versions/1"
        meta, *queries = map(json.loads, gzip.decompress(self.client.routes[source]).splitlines())
        by_id = {query["id"]: query for query in queries}
        for qid, item in pairs:
            del by_id[qid]["pool"][item]
        self.client.routes[source] = gzip.compress(
            "\n".join(json.dumps(row) for row in (meta, *queries)).encode())

    def placement_rank_50_gap(self):
        keys = self.placement_answers()
        qid = self.held[2]
        self.remove_placement_pool_grades((qid, "issue:ACME-50"))
        for mode, replacement in (
            ("full", answer(qid, *keys, requests=[request(), request(503)])),
            ("keywords_only", answer(qid, requests=[request(503), request(503)])),
        ):
            self.write_run(self.paths["main", mode], mode, 3, "main", [
                replacement if query_id == qid else answer(query_id, *keys) for query_id in self.ids])
        return qid

    def test_disabling_placement_grade_check_spends_a_counted_gate(self):
        self.placement_rank_50_gap()
        with patch("score_set.require_placement_reverse_grades"):
            out, err = self.placement_gate(status=1)
        self.assertEqual(err, "judgments: Ungraded items (1)\n")
        self.assertIn("Gate runs: 1\n", out)
        [gate] = self.records[CHANGE, GATE_RECORD]
        record = json.loads(gate)
        self.assertEqual((record["verdict"], record["gate_runs"]), ("pass", 1))
        self.assertCountEqual(
            (name for issue, name in self.records if issue == ISSUE),
            ["answers-gate-acme-100-main-full.jsonl.gz", "answers-gate-acme-100-change-full.jsonl.gz",
             "answers-gate-acme-100-main-keywords_only.jsonl.gz", "answers-gate-acme-100-change-keywords_only.jsonl.gz"])
        self.assertNotIn((CHANGE, PLACEMENT_CONTROL_RECORD), self.records)

    def test_placement_reverse_control_refuses_missing_rank_50_before_publication(self):
        qid = self.placement_rank_50_gap()
        index = f"/api/v1/issues/{ISSUE}/artifacts"
        self.client.routes[index].extend([
            {"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"},
            {"kind": "file", "slug": "judge2-sample-v3-jsonl", "name": "judge2-sample-v3.jsonl",
             "versions": [{"number": 1}]},
        ])
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        self.client.routes[f"{index}/judge2-sample-v3-jsonl/versions/1"] = (
            json.dumps({"pair": f"{qid}|{ITEM}", "model": OTHER_MODEL, "score": 3}).encode() + b"\n")
        self.client.routes["/api/v1/issues/ACME-50"] = {"status": "todo", "title": "Synthetic parcel"}
        gateway_token = self.root / "gateway-token"
        gateway_token.write_text("fixture-token", encoding="utf-8")
        with (patch("quality_judge._gateway_grade", side_effect=AssertionError("unexpected judge call")) as gateway,
              patch("score_set._grade_runs", wraps=score_set._grade_runs) as grade,
              patch("quality_gate.reverse_top_50", wraps=quality_gate.reverse_top_50) as reverse,
              patch("quality_gate.compare", wraps=quality_gate.compare) as compare_control):
            out, err = self.placement_gate("--gateway-url", "http://127.0.0.1:1",
                                           "--gateway-token-file", str(gateway_token), status=1, no_judge=False)
        reverse.assert_not_called()
        compare_control.assert_not_called()
        self.assertEqual(grade.call_count, 1)
        gateway.assert_not_called()
        self.assertEqual((out, err), ("", "judgments: Ungraded items (1)\n"))
        self.assertEqual(self.records, {})
        self.assertEqual(self.client.routes[f"/api/v1/issues/{CHANGE}/artifacts"], [])
        self.assert_hidden((qid, "ACME-50"), out, err)

    def test_placement_reverse_grade_check_takes_ten_after_owner_exclusion(self):
        keys = self.placement_answers()
        qid = self.tuning[1]
        self.remove_placement_pool_grades((qid, "issue:ACME-40"))
        self.client.routes[f"/api/v1/issues/{REFERENCE_SET_ISSUE}"]["children"] = [{"key": "acme-52"}]
        self.client.routes["/api/v1/issues/acme-52"] = {"children": []}
        self.write_run(self.paths["main", "keywords_only"], "keywords_only", 3, "main", [
            answer(query_id, *keys[:49], "issue:ACME-52", "issue:ACME-51") if query_id == qid
            else answer(query_id, *keys) for query_id in self.ids])
        out, err = self.placement_gate(status=1)
        self.assertEqual((out, err), ("", "judgments: Ungraded items (1)\n"))
        self.assertEqual(self.records, {})

    def test_placement_reverse_grade_check_ignores_left_out_queries_and_unused_hits(self):
        keys = self.placement_answers()
        left_out, failed, kept = self.held[:3]
        self.remove_placement_pool_grades((left_out, "issue:ACME-50"), (failed, "issue:ACME-50"),
                                          (kept, "issue:ACME-51"))
        for mode in MODES:
            self.write_run(self.paths["main", mode], mode, 3, "main", [
                answer(qid, requests=[request(503)]) if qid == failed else answer(qid, *keys) for qid in self.ids])
        out, err = self.placement_gate()
        self.assertEqual(err, "")
        self.assertIn("Placement reverse control verdict: fail\nGate verdict: pass\n", out)
        [control] = self.records[CHANGE, PLACEMENT_CONTROL_RECORD]
        record = json.loads(control)
        self.assertEqual((record["gate_runs"], record["frozen_gate_version"]), (1, 1))

    def test_placement_reverse_control_carries_a_failing_gate_with_the_first_paired_person(self):
        self.assert_rank_50_person_gate(reverse_available=True)

    def test_copy_preserves_a_failing_gate_when_the_reverse_control_refuses(self):
        with patch.object(quality_gate, "reverse_top_50", side_effect=lambda run: run):
            self.assert_rank_50_person_gate(reverse_available=False)

    def assert_rank_50_person_gate(self, *, reverse_available):
        keys = self.placement_answers()[:50]
        source = f"/api/v1/issues/{ISSUE}/artifacts/set-v3-jsonl-gz/versions/1"
        meta, *queries = map(json.loads, gzip.decompress(self.client.routes[source]).splitlines())
        person = next(query for query in queries if query["part"] == "b")
        self.assertTrue(person["held_out"])
        person["pool"][ITEM] = 0
        del person["pool"][keys[-1]]
        self.client.routes[source] = gzip.compress(
            "\n".join(json.dumps(row) for row in (meta, *queries)).encode())
        saved = self.placement_judgments({"query": person["id"], "item": keys[-1], "grade": 3})
        for (side, mode), path in self.paths.items():
            ordered = keys if side == "main" else keys[::-1]
            self.write_run(path, mode, 3, side, [answer(qid, *ordered) for qid in self.ids])

        copy_run = copy_run_test.copy_run
        output, scorer = [], []

        def score(argv, **_):
            stdout, stderr = io.StringIO(), io.StringIO()
            with redirect_stdout(stdout), redirect_stderr(stderr):
                status = main([*argv[2:], "--no-judge", "--judgments", str(saved),
                               "--cache", str(self.root / "cache")])
            result = SimpleNamespace(returncode=status, stdout=stdout.getvalue(), stderr=stderr.getvalue())
            scorer.append(result)
            return result

        spec = {"set": {"issue": ISSUE}, "models_under_test": ["none"], "dry_run": None,
                "gate": {"issue": CHANGE, "aim": ["short"], "change": "change", "main": "main", "steps": {},
                         "baseline_commit": "c" * 40, "placement_reverse_control": True}}
        builds = [{"name": "main", "commit": "c" * 40}, {"name": "change", "commit": COMMIT}]
        with patch("quality_judge._gateway_grade", side_effect=AssertionError("unexpected judge call")):
            try:
                status = copy_run._score_runs(spec, builds, read_set(self.client.routes[source], ISSUE), self.paths,
                                              None, SimpleNamespace(run=score), output.append,
                                              public=copy_run.PublicOutput(output.append))
            except copy_run.PublicRefused as error:
                self.fail(f"copy lost the frozen gate verdict: {error.detail}")
        self.assertEqual(status, 1)
        self.assertEqual(scorer[0].returncode, 1)
        self.assertEqual(output[-1], "Gate verdict: fail")
        [gate] = self.records[CHANGE, GATE_RECORD]
        gate = json.loads(gate)
        self.assertEqual((gate["verdict"], gate["gate_runs"]), ("fail", 1))
        for mode in MODES:
            for reading in gate["numbers"]["modes"][mode]["readings"].values():
                self.assertEqual(reading["agents"]["mean"], -1.0)
                self.assertEqual(reading["people"]["b"]["n"], 1)
        if reverse_available:
            self.assertEqual(scorer[0].stderr, "")
            self.assertEqual(output[-2], "Placement reverse control verdict: fail")
            [control] = self.records[CHANGE, PLACEMENT_CONTROL_RECORD]
            control = json.loads(control)
            self.assertEqual((control["verdict"], control["gate_runs"], control["frozen_gate_version"]),
                             ("fail", 1, 1))
            self.assertEqual(control["numbers"]["modes"], gate["numbers"]["modes"])
            self.assertEqual(control["numbers"]["judge_stats"]["calls"], 0)
        else:
            self.assertIn("Placement reverse control refused: gate: placement reverse control found no paired ranking loss",
                          output)
            self.assertNotIn((CHANGE, PLACEMENT_CONTROL_RECORD), self.records)

    def placement_judgments(self, *rows):
        index = f"/api/v1/issues/{ISSUE}/artifacts"
        self.client.routes[index].append({"kind": "doc", "name": "judge-prompt.md", "id": "parcel-rubric"})
        self.client.routes["/api/v1/artifacts/parcel-rubric/text"] = {"markdown": PROMPT}
        common = {"model": "claude-opus-5-5", "prompt": JudgePrompt.parse(PROMPT).hash,
                  "at": header(3)["frozen_at"]}
        path = self.root / "placement-judgments.jsonl"
        path.write_text("".join(json.dumps(common | row) + "\n" for row in rows), encoding="utf-8")
        return path

    def test_placement_reverse_control_rejects_missing_pairs_as_the_only_failure(self):
        keys = self.placement_answers()
        source = f"/api/v1/issues/{ISSUE}/artifacts/set-v3-jsonl-gz/versions/1"
        meta, *queries = map(json.loads, gzip.decompress(self.client.routes[source]).splitlines())
        queries[-1]["pool"][ITEM] = 0
        self.client.routes[source] = gzip.compress(
            "\n".join(json.dumps(row) for row in (meta, *queries)).encode())
        novel = "issue:ACME-99"
        for mode in MODES:
            self.write_run(self.paths["change", mode], mode, 3, "change", [
                answer(qid, novel if qid == "P003" else ITEM, *keys[1:]) for qid in self.ids])
        saved = self.placement_judgments({"query": "P003", "item": novel, "grade": 3})
        original = getattr(quality_gate, "reverse_top_50", None)
        self.assertTrue(callable(original), "reverse_top_50 is unavailable")
        with patch.object(quality_gate, "reverse_top_50", side_effect=lambda run: run) as reverse:
            out, err = self.placement_gate("--judgments", str(saved), status=1)
        self.assertIn("placement reverse control found no paired ranking loss", err)
        self.assertNotIn("Placement reverse control verdict:", out)
        self.assertEqual(reverse.call_count, len(MODES))
        self.assertEqual(json.loads(self.records[CHANGE, GATE_RECORD][0])["verdict"], "pass")
        self.assertNotIn((CHANGE, PLACEMENT_CONTROL_RECORD), self.records)

    def test_placement_reverse_control_reports_promoted_saved_judgment_failures(self):
        keys = self.placement_answers()
        source = f"/api/v1/issues/{ISSUE}/artifacts/set-v3-jsonl-gz/versions/1"
        meta, *queries = map(json.loads, gzip.decompress(self.client.routes[source]).splitlines())
        target = queries[2]
        target["pool"].pop(keys[49])
        self.client.routes[source] = gzip.compress(
            "\n".join(json.dumps(row) for row in (meta, *queries)).encode())
        for field, reason in (("unjudged", "synthetic unavailable item"), ("refused", "finish_reason content_filter")):
            with self.subTest(status=field):
                self.records.clear()
                self.client.routes[f"/api/v1/issues/{CHANGE}/artifacts"] = []
                saved = self.placement_judgments({"query": target["id"], "item": keys[49],
                                                  "grade": None, field: reason})
                with patch("quality_judge._gateway_grade", side_effect=AssertionError("unexpected judge call")) as gateway:
                    out, err = self.placement_gate("--judgments", str(saved))
                self.assertEqual(err, "")
                self.assertIn("Placement reverse control verdict: fail", out)
                self.assertEqual(gateway.call_count, 0)
                [gate] = self.records[CHANGE, GATE_RECORD]
                [control] = self.records[CHANGE, PLACEMENT_CONTROL_RECORD]
                self.assertEqual(json.loads(gate)["numbers"]["judge_stats"][field], 0)
                self.assertEqual(json.loads(control)["numbers"]["judge_stats"][field], 1)


if __name__ == "__main__":
    unittest.main()
