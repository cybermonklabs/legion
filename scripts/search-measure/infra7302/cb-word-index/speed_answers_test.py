import contextlib
import copy
import io
import json
from pathlib import Path
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import speed_answers  # noqa: E402

MAIN, OFF = speed_answers.MAIN, speed_answers.OFF_ARM
HITS = [["issue", "SEED1-1", 0.5], ["ask", "a1", 0.25], ["message", "m1", 0.125]]
SLOW = "degraded meaning_timeout: meaning_timeout"


def answer(text, hits=HITS, wordless=False):
    return {"text": text, "wordless": wordless, "shape": "meaning-every", "total": len(hits), "reachable": len(hits),
            "total_capped": False, "hits": copy.deepcopy(hits), "graphs": dict.fromkeys(speed_answers.MEANING_KINDS, 1)}


def records(arm, sets=("list",)):
    """arm's answers to a list of two forms of the full search, one of keywords and the related
    check's two statements, each to a text no item holds a word of and to a word."""
    made = []
    for phase in sets:
        for search, scope in (("full", "every project"), ("full", "one project, past"), ("keywords", "every project"),
                              ("related", "arms"), ("related", "cross-project")):
            wordless = [answer("zqx", wordless=True)] if search == "full" else []
            made.append({"build": arm, "phase": phase, "search": search, "scope": scope, "requests_sha256": "list",
                         "answers": [*wordless, answer("word")]})
    return made


def given(made, search="full", scope="every project", text="word", phase="list"):
    record = next(r for r in made if (r["phase"], r["search"], r["scope"]) == (phase, search, scope))
    return next(one for one in record["answers"] if one["text"] == text)


class SpeedAnswersTests(unittest.TestCase):
    def run_main(self, *arms, arguments=()):
        with tempfile.TemporaryDirectory() as directory:
            root, paths = Path(directory), []
            for index, made in enumerate(arms):
                paths.append(str(root / f"{index}.jsonl"))
                Path(paths[-1]).write_text("".join(json.dumps(record) + "\n" for record in made))
            out, err = io.StringIO(), io.StringIO()
            argv = ["speed_answers.py", "--verdict", str(root / "v.json"), *arguments, *paths]
            with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                code = speed_answers.main()
            verdict = json.loads((root / "v.json").read_text()) if (root / "v.json").exists() else None
            return code, verdict, out.getvalue() + err.getvalue()

    def row(self, verdict, search, scope, phase="list"):
        return next(r for r in verdict["forms"] if (r["phase"], r["search"], r["scope"]) == (phase, search, scope))

    def test_the_same_answers_pass_and_name_what_meaning_alone_found(self):
        code, verdict, out = self.run_main(records(MAIN), records(OFF))
        self.assertEqual((code, verdict["outcome"], verdict["failures"]), (0, "same", []), out)
        self.assertEqual([(r["compared"], r["same"], r["differ"]) for r in verdict["forms"] if r["search"] == "full"], [(2, 2, 0)] * 2)
        self.assertEqual({kind: found["id"] for kind, found in verdict["main_found_by_meaning_alone"].items()},
                         {"issue": "SEED1-1", "ask": "a1", "message": "m1"})
        self.assertIn("main found the ask a1 by meaning alone", out)
        self.assertIn("VERDICT of the answers: the same", out)

    def test_each_part_of_an_answer_can_differ(self):
        for name, change in (
                ("order", lambda one: one["hits"].reverse()),
                ("another item", lambda one: one["hits"][2].__setitem__(1, "m2")),
                ("one fewer", lambda one: one["hits"].pop()),
                ("score", lambda one: one["hits"][0].__setitem__(2, 0.6)),
                ("total", lambda one: one.update(total=4)),
                ("reachable", lambda one: one.update(reachable=2)),
                ("total_capped", lambda one: one.update(total_capped=True))):
            for search, scope in (("full", "one project, past"), ("related", "cross-project")):
                with self.subTest(name, search=search):
                    head = records(OFF)
                    change(given(head, search, scope))
                    code, verdict, out = self.run_main(records(MAIN), head)
                    self.assertEqual((code, verdict["outcome"], len(verdict["failures"])), (1, "different", 1), out)
                    self.assertEqual((self.row(verdict, search, scope)["differ"], self.row(verdict, search, scope)["first_that_differ"][0]["text"]), (1, "word"))
                    self.assertIn("VERDICT of the answers: different", out)

    def test_a_score_that_differs_in_its_last_bits_is_the_same(self):
        head = records(OFF)
        given(head)["hits"][0][2] = 0.5 + 1e-16
        self.assertEqual(self.run_main(records(MAIN), head)[0], 0)

    def test_two_whole_answers_with_no_hit_are_the_same(self):
        main, head = records(MAIN), records(OFF)
        for made in (main, head):
            given(made, "related", "cross-project").update(hits=[], total=0, reachable=0)
        code, verdict, out = self.run_main(main, head)
        self.assertEqual((code, self.row(verdict, "related", "cross-project")["same"]), (0, 1), out)
        self.assertIn("related, cross-project: 1 of 1 answers", out)

    def test_two_answers_that_both_failed_are_not_the_same(self):
        main, head = records(MAIN), records(OFF)
        for made in (main, head):
            given(made).update(mark="failed 504", hits=[], total=None, reachable=None)
        code, verdict, out = self.run_main(main, head)
        self.assertEqual((code, verdict["outcome"], self.row(verdict, "full", "every project")["same"]), (3, "void", 1), out)

    def test_a_failed_or_degraded_answer_of_the_head_is_a_difference(self):
        for mark in ("failed 500", SLOW):
            with self.subTest(mark):
                head = records(OFF)
                given(head)["mark"] = mark
                code, verdict, out = self.run_main(records(MAIN), head)
                row = self.row(verdict, "full", "every project")
                self.assertEqual((code, row["differ"], row["head_failed_or_degraded"], row["same"]), (1, 0, 1, 1), out)
                self.assertIn(mark, out)

    def test_the_list_is_void_without_each_kind_found_by_meaning_alone(self):
        for kind in ("issue", "ask", "message"):
            with self.subTest(kind):
                main, head = records(MAIN), records(OFF)
                for made in (main, head):
                    for record in made:
                        for one in record["answers"]:
                            if one["wordless"]:
                                one["hits"] = [hit for hit in one["hits"] if hit[0] != kind]
                code, verdict, out = self.run_main(main, head)
                self.assertEqual((code, verdict["outcome"], verdict["failures"]), (3, "void", []), out)
                self.assertIn(f"no {kind} by meaning alone", out)

    def test_a_void_list_still_shows_what_differs(self):
        main, head = records(MAIN), records(OFF)
        given(main)["mark"] = SLOW
        given(head, "related", "arms")["hits"].reverse()
        code, verdict, out = self.run_main(main, head)
        self.assertEqual((code, len(verdict["failures"])), (3, 1), out)
        self.assertIn("FAIL: related", out)

    def test_the_lists_keyword_forms_are_printed_and_not_judged(self):
        head = records(OFF)
        given(head, "keywords")["hits"].reverse()
        code, verdict, out = self.run_main(records(MAIN), head)
        self.assertEqual((code, verdict["outcome"], self.row(verdict, "keywords", "every project")["differ"]), (0, "same", 1), out)
        self.assertIn(f"not judged: list, keywords in every project: 0 of 1 answers of {OFF} are main's", out)

    def test_the_rounds_are_compared_and_never_judged(self):
        rounds = [[r for r in records(arm, ("round-1", "round-2")) if r["search"] != "related"] for arm in (MAIN, "head", OFF)]
        given(rounds[1], phase="round-1")["hits"].reverse()
        given(rounds[2], phase="round-1")["hits"].reverse()
        given(rounds[0], text="zqx", phase="round-2")["mark"] = SLOW
        given(rounds[2], text="zqx", phase="round-2")["mark"] = SLOW
        code, verdict, out = self.run_main(*rounds, arguments=("--rounds",))
        self.assertEqual(code, 0, out)
        full = {(r["arm"], r["phase"]): (r["same"], r["differ"], r["main_failed_or_degraded"])
                for r in verdict["forms"] if (r["search"], r["scope"]) == ("full", "every project")}
        self.assertEqual(full, {(OFF, "round-1"): (1, 1, 0), (OFF, "round-2"): (1, 0, 1)})
        self.assertEqual({r["arm"] for r in verdict["forms"] if r["search"] == "keywords"}, {"head", OFF})
        self.assertNotIn("VERDICT", out)
        self.assertEqual(self.run_main(rounds[0], rounds[2][1:], arguments=("--rounds",))[0], 2)
        self.assertEqual(self.run_main(rounds[0], arguments=("--rounds",))[0], 2)

    def test_the_control_judges_the_arm_it_names(self):
        arms_on = records("head")
        given(arms_on)["hits"].append(["comment", "c1", 0.1])
        code, verdict, out = self.run_main(records(MAIN), records(OFF), arms_on, arguments=("--arm", "head"))
        self.assertEqual((code, verdict["arm"], verdict["full_searches_that_differ"]), (1, "head", 1), out)
        code, verdict, _ = self.run_main(records(MAIN), records("head"), arguments=("--arm", "head"))
        self.assertEqual((code, verdict["full_searches_that_differ"]), (0, 0))

    def test_a_failed_answer_is_no_difference_that_the_control_can_count(self):
        arms_on = records("head")
        given(arms_on)["mark"] = "failed 500"
        code, verdict, _ = self.run_main(records(MAIN), arms_on, arguments=("--arm", "head"))
        self.assertEqual((code, verdict["full_searches_that_differ"]), (1, 0))

    def scanned(self, made, kind, scans):
        for record in made:
            for one in record["answers"]:
                one["graphs"][kind] = scans
        return made

    def test_a_graph_that_one_side_alone_walked_is_a_fault(self):
        for main, head in ((1, 0), (0, 1)):
            with self.subTest(main=main, head=head):
                code, verdict, out = self.run_main(self.scanned(records(MAIN), "ask", main) + self.scanned(records(OFF), "ask", head))
                self.assertEqual((code, verdict["outcome"]), (1, "different"))
                self.assertIn("the graph of ask was scanned by one side alone for 2 of 2 requests", out)

    def test_one_request_that_one_side_walked_is_not_hidden_by_those_that_both_did(self):
        made = records(OFF)
        given(made)["graphs"]["issue"] = 0
        code, verdict, _ = self.run_main(records(MAIN) + made)
        self.assertEqual((code, len(verdict["failures"])), (1, 1))

    def test_equal_answers_prove_nothing_for_a_kind_whose_graph_neither_walked(self):
        code, verdict, out = self.run_main(self.scanned(records(MAIN), "message", 0) + self.scanned(records(OFF), "message", 0))
        self.assertEqual((code, verdict["outcome"], verdict["kinds_no_search_counts_for"]), (4, "unwalked", ["message"]))
        self.assertIn("the same, which proves nothing for message", out)

    def test_a_kind_counts_where_one_search_of_the_list_walked_it(self):
        mains, theirs = (self.scanned(records(arm), "message", 0) for arm in (MAIN, OFF))
        for made in (mains, theirs):
            given(made)["graphs"]["message"] = 2
        self.assertEqual(self.run_main(mains + theirs)[0], 0)

    def test_answers_that_name_no_scans_cannot_be_judged(self):
        made = records(OFF)
        del given(made)["graphs"]
        self.assertEqual(self.run_main(records(MAIN) + made)[0], 2)

    def test_missing_answers_cannot_be_judged(self):
        short = records(OFF)
        short[0]["answers"].pop()
        other = records(OFF)
        other[1]["requests_sha256"] = "another"
        for name, arms in (("an arm", (records(MAIN),)), ("main", (records(OFF),)), ("a form", (records(MAIN), records(OFF)[1:])),
                           ("a form of main", (records(MAIN)[1:], records(OFF))), ("a text", (records(MAIN), short)),
                           ("another list", (records(MAIN), other)), ("the list", (records(MAIN, ("round-1",)), records(OFF, ("round-1",)))),
                           ("the related check", tuple([r for r in records(arm) if r["search"] != "related"] for arm in (MAIN, OFF)))):
            with self.subTest(name):
                code, verdict, out = self.run_main(*arms)
                self.assertEqual((code, verdict), (2, None), out)
                self.assertIn("cannot judge the answers", out)


if __name__ == "__main__":
    unittest.main()
