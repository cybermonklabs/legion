"""The gate leaves out of its scoring each query a measurement scored, by id or by folded text."""

import hashlib
import io
import itertools
import json
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from unittest.mock import patch

from quality_gate import GATE_RECORD, case_wordings, compare, fold_query, leave_out_queries
from quality_gate_test import CHANGE, DispatchFixture
from quality_judge_test import OTHER_MODEL
from quality_run import MODES, SavedRun, write_saved_run
from quality_score import ScoreRefused
from quality_score_test import answer, request
from quality_set import ClassRule, classify, read_set
from quality_set_test import CLASS_RULE, ISSUE, ITEM, agent, data, held_out, person
from score_set import main

BAD = "issue:ACME-2"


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
        self.routes[f"/api/v1/issues/{ITEM.split(':', 1)[1]}?referenced_by_count=none"] = {
            "status": "todo", "title": "Parcel label", "created_at": "2026-11-01T00:00:00Z"}


class LeaveOutGateTest(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        ids = (f"H{n:04d}" for n in itertools.count())
        self.held = list(itertools.islice(filter(held_out, ids), 100))
        tuning = next(qid for n in itertools.count() if not held_out(qid := f"T{n:04d}"))
        self.ids = [*self.held, tuning]
        self.client = GateDispatch([agent(qid, pool={ITEM: 3, BAD: 0}) for qid in self.ids])
        self.records = {}
        self.enterContext(patch("score_set.ReadOnlyDispatch", return_value=self.client))
        self.enterContext(patch("quality_gate.ReadOnlyDispatch", return_value=self.client))

        def write_artifact(issue, name, path, **_):
            self.records.setdefault((issue, name), []).append(Path(path).read_bytes())

        self.enterContext(patch("quality_gate.write_artifact", side_effect=write_artifact))
        self.enterContext(patch("score_set.write_artifact", side_effect=write_artifact))
        self.run_options = []
        for mode, suffix in zip(MODES, ("full", "keywords"), strict=True):
            for side in ("main", "change"):
                path = self.root / f"{side}-{suffix}.jsonl.gz"
                write_saved_run(path, {"label": f"{side}-{suffix}", "mode": mode, "set_version": 2},
                                [answer(qid, ITEM) for qid in self.ids])
                self.run_options.extend((f"--{side}-{suffix}", str(path)))

    def gate(self, *extras, status=0):
        args = ["gate", "--issue", CHANGE, "--commit", "deadbeef", "--set-issue", ISSUE,
                "--cache", str(self.root / "cache"), "--model-under-test", "none",
                "--no-judge", "--aim", "short", *self.run_options, *extras]
        out, err = io.StringIO(), io.StringIO()
        with redirect_stdout(out), redirect_stderr(err):
            result = main(args)
        self.assertEqual(result, status, err.getvalue() + out.getvalue())
        return out.getvalue(), err.getvalue()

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
        self.client.routes[f"/api/v1/issues/{cases_issue}?referenced_by_count=none"] = {"key": cases_issue}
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

    def test_gate_without_a_list_records_every_held_out_query_as_scored(self):
        out, _ = self.gate()
        self.assertIn("Left out of scoring: 0 queries\n", out)
        record = json.loads(self.records[CHANGE, GATE_RECORD][-1])
        self.assertEqual(record["numbers"]["leave_out"]["scored"]["count"], 100)
        self.assertEqual(record["numbers"]["leave_out"]["sources"], [])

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


if __name__ == "__main__":
    unittest.main()
