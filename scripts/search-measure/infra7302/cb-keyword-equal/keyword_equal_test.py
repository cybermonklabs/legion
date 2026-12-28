"""Tests of cb-keyword-equal's comparer (compare.py) and replacement rule (replace.py).

Run in this directory: python3 -B -m unittest keyword_equal_test
"""

import contextlib
import copy
import io
import json
import os
import pathlib
import tempfile
import unittest
import unittest.mock

import compare
import replace
import shapes

SMOKE = pathlib.Path(__file__).with_name("smoke-sample.jsonl")
VOCABULARY = ["bab", "brab", "dab", "drab", "fab", "flab", "gab", "glab", "kab", "krab", "mab", "nab", "pab", "plab", "rab", "skab"]


def facts():
    """A seed of 1,000 items in three projects, each word rarer than the one before it."""
    words = [[word, max(1, round(1000 * 0.6 ** place))] for place, word in enumerate(VOCABULARY)]
    anchors = []
    for project in ("SEED1", "SEED2", "SEED3"):
        for number in range(1, 9):
            for kind in replace.KINDS:
                text = " ".join(VOCABULARY[(number * step + len(kind)) % len(VOCABULARY)] for step in range(1, 13))
                key = f"{project}-{number}"
                anchors.append({"kind": kind, "id": key if kind == "issue" else f"{kind}-{key}", "project": project,
                                "status": ("todo", "done")[number % 2], "author": "seed@dispatch.invalid",
                                "written": f"2026-01-{number:02}T00:00:00+00:00", "text": text})
    return {"items": 1000, "words": words, "projects": [["SEED1", 700], ["SEED2", 250], ["SEED3", 50]],
            "statuses": [["todo", 500], ["done", 100]], "authors": [["seed@dispatch.invalid", 1000]],
            "written": [f"2026-01-{1 + place // 4:02}T{place % 4 * 6:02}:00:00+00:00" for place in range(101)], "anchors": anchors}


def smoke_records():
    return replace.read_sample(SMOKE.read_bytes(), "smoke")


def answer(record, **changes):
    """A read of a query that names SEED1-1, whose count reached the cap."""
    return {"id": record, "draw": 0, "outcome": "ok", "path": "narrow", "total": 1000, "total_capped": True, "reachable": 3,
            "rows": [{"kind": "issue", "id": "SEED1-1", "score": 3.0}, {"kind": "ask", "id": "a", "score": 0.2}, {"kind": "comment", "id": "c", "score": 0.1}],
            "read": ["keyword issue SEED1-1", "keyword ask a", "keyword comment c"], "broadened": False,
            "words": True, "conditions": True, "negated": False, "key_tested": True, "took_us": 1000, **changes}


class Files(unittest.TestCase):
    """A sample of two records with the files that a Job would have written for them."""

    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.dir = scratch.name
        shape = next(record for record in smoke_records() if record["recorded"]["named_key"] and replace.has_operators(record))
        shape["recorded"]["capped"] = True
        self.sample = [{**copy.deepcopy(shape), "id": name, "population": {"named_key": 2, "capped_count": 2}} for name in ("r1", "r2")]
        self.queries = [{"id": name, "draw": 0, "wants": {}, "draws": [{"text": 'SEED1-1 "bab dab"', "offset": 0, "names": ["SEED1-1"]}]}
                        for name in ("r1", "r2")]
        self.passes = [[answer("r1"), answer("r2")] for _ in range(3)]

    def write(self, name, records):
        path = os.path.join(self.dir, name)
        replace.write_lines(path, records)
        return path

    def run_command(self, *arguments):
        said = io.StringIO()
        with contextlib.redirect_stdout(said), contextlib.redirect_stderr(said):
            code = compare.main(list(arguments))
        self.said = said.getvalue()
        return code

    def verdict(self):
        paths = [self.write(f"pass-{place}", answers) for place, answers in enumerate(self.passes)]
        return self.run_command("verdict", self.write("sample", self.sample), self.write("queries", self.queries), *paths, os.path.join(self.dir, "table"))

    def control(self, name, mutated):
        return self.run_command("control", name, self.write("subset", self.queries), self.write("reference", self.passes[0]), self.write("mutated", mutated))


class Verdict(Files):
    def test_equal_reads_pass(self):
        self.assertEqual(self.verdict(), 0, self.said)
        self.assertIn("r1: pass", self.said)
        self.assertIn("minimum of a named issue key: 2 records, at least 2", self.said)

    def test_a_different_order_fails(self):
        self.passes[1][1]["rows"].reverse()
        self.assertEqual(self.verdict(), 1)
        self.assertIn("r2: differs (order)", self.said)

    def test_a_different_order_of_the_read_alone_fails(self):
        self.passes[1][1]["read"].reverse()
        self.assertEqual(self.verdict(), 1)
        self.assertIn("r2: differs (order)", self.said)

    def test_another_row_fails(self):
        self.passes[1][0]["rows"][1]["id"] = "b"
        self.assertEqual(self.verdict(), 1)
        self.assertIn("r1: differs (page)", self.said)

    def test_a_different_count_fails(self):
        for name, value in (("total", 1001), ("total_capped", False), ("reachable", 4)):
            with self.subTest(name):
                self.passes[1] = [answer("r1", **{name: value}), answer("r2")]
                self.assertEqual(self.verdict(), 1)
                self.assertIn(f"r1: differs ({name})", self.said)

    def test_references_that_disagree_give_no_pass(self):
        self.passes[2][0]["total"] = 999
        self.assertEqual(self.verdict(), 5)
        self.assertIn("r1: references disagree (total)", self.said)

    def test_a_missing_record_cannot_be_judged(self):
        del self.passes[1][1]
        self.assertEqual(self.verdict(), 2)
        self.assertIn("no answer for 1 of 2 records, such as r2", self.said)

    def test_a_failed_import_has_its_own_exit(self):
        self.passes[1][0] = answer("r1", outcome="import", rows=[], read=[], total=0)
        self.assertEqual(self.verdict(), 3)
        self.assertIn("r1: import (candidate)", self.said)

    def test_a_cancelled_read_has_its_own_exit_and_gives_no_pass(self):
        for place in range(3):
            self.passes[place][0] = answer("r1", outcome="cancelled", rows=[], read=[], total=0)
        self.assertEqual(self.verdict(), 4)

    def test_a_path_under_its_minimum_gives_no_pass(self):
        for record in self.sample:
            record["population"]["capped_count"] = 3
        self.assertEqual(self.verdict(), 6)
        self.assertIn("minimum of the capped count: 2 records, UNDER 3", self.said)

    def test_the_minimum_is_at_most_fifty(self):
        for record in self.sample:
            record["population"]["capped_count"] = 40_000
        self.verdict()
        self.assertIn("UNDER 50", self.said)

    def test_a_key_that_the_page_neither_holds_nor_tests_is_no_named_key(self):
        for answers in self.passes:
            answers[0] = answer("r1", key_tested=False, rows=[{"kind": "ask", "id": "a", "score": 0.2}])
        self.assertEqual(self.verdict(), 6)
        self.assertIn("minimum of a named issue key: 1 records, UNDER 2", self.said)

    def test_a_record_that_found_no_row_counts_for_no_path(self):
        for answers in self.passes:
            answers[0] = answer("r1", rows=[], read=[], total=0, total_capped=False, reachable=0)
        self.assertEqual(self.verdict(), 6)
        self.assertIn("minimum of a named issue key: 1 records, UNDER 2", self.said)


class Controls(Files):
    def test_a_swap_is_caught_by_order_alone(self):
        mutated = copy.deepcopy(self.passes[1])
        for found in mutated:
            found["read"][:2] = reversed(found["read"][:2])
            found["rows"][:2] = reversed(found["rows"][:2])
        self.assertEqual(self.control("swapped-rows", mutated), 0, self.said)
        mutated = [{**found, "total": 7} for found in mutated]
        self.assertEqual(self.control("swapped-rows", mutated), 1)

    def test_a_mutation_that_changes_nothing_is_not_caught(self):
        for name in compare.CONTROLS:
            with self.subTest(name):
                self.assertEqual(self.control(name, self.passes[1]), 1)
                self.assertIn("NOT CAUGHT", self.said)

    def test_every_record_must_show_the_named_key(self):
        mutated = copy.deepcopy(self.passes[1])
        del mutated[0]["rows"][0]
        self.assertEqual(self.control("named-key", mutated), 1)
        del mutated[1]["rows"][0]
        self.assertEqual(self.control("named-key", mutated), 0, self.said)

    def test_only_a_full_body_list_shows_the_lowered_limit(self):
        full = answer("r1", conditions=False, read=[f"keyword message {place}" for place in range(100)])
        self.passes[0] = [full, answer("r2", conditions=False)]
        subset = os.path.join(self.dir, "subset")
        arguments = ("witnesses", "body-scan-99", self.write("queries", self.queries), self.write("reference", self.passes[0]), subset)
        self.assertEqual(self.run_command(*arguments), 0, self.said)
        self.assertEqual([record["id"] for record in replace.read_lines(subset)], ["r1"])
        full["read"].pop()
        self.write("reference", self.passes[0])
        self.assertEqual(self.run_command(*arguments), 1)


class Rule(unittest.TestCase):
    def setUp(self):
        self.seed = replace.Seed(facts())
        self.records = smoke_records()

    def test_two_runs_give_the_same_queries(self):
        first = [replace.draws_of(record, self.seed) for record in self.records]
        again = [replace.draws_of(record, replace.Seed(facts())) for record in reversed(self.records)]
        self.assertEqual(json.dumps(first), json.dumps(again[::-1]))

    def test_the_record_and_the_draw_choose_the_query(self):
        record = next(record for record in self.records if len(record["terms"]) == 2 and not replace.has_operators(record))
        texts = {replace.draw({**record, "id": f"{number}"}, self.seed, 0)["text"] for number in range(30)}
        self.assertGreater(len(texts), 1)
        self.assertGreater(len({replace.draw(record, self.seed, number)["text"] for number in range(replace.DRAWS)}), 1)

    def test_a_word_is_of_the_class_asked_for(self):
        word = self.seed.word(-2, (), "x")
        self.assertEqual(self.seed.word_class[word], -2)
        self.assertEqual(self.seed.word_class[self.seed.word(-40, (), "x")], self.seed.rarest)

    def test_a_phrase_stands_in_the_issue_that_the_query_names(self):
        record = next(record for record in self.records if record["recorded"]["key_answered"]
                      and any(term.get("quoted") and len(term["classes"]) == 2 for term in record["terms"]))
        for number in range(replace.DRAWS):
            query = replace.draw(record, self.seed, number)
            text = next(anchor["text"] for anchor in self.seed.anchors if anchor["id"] == query["names"][0])
            self.assertIn(query["text"].split('"')[1], text)

    def test_every_key_is_one_the_reader_may_read(self):
        for record in self.records:
            for query in replace.draws_of(record, self.seed)["draws"]:
                self.assertTrue(all(key.split("-")[0] in query["reader"]["sees"] for key in query["names"]), query)

    def test_a_plain_query_that_missed_its_issue_names_one_outside_its_project(self):
        record = next(record for record in self.records if record["recorded"]["key_answered"] and len(record["terms"]) == 3)
        record = {**record, "projects": [{"share": 0.4, "readable": True}], "recorded": {**record["recorded"], "key_answered": False}}
        for query in replace.draws_of(record, self.seed)["draws"]:
            self.assertNotEqual(query["names"][0].split("-")[0], query["project"])

    def test_a_reader_has_about_the_callers_share(self):
        self.assertEqual(replace.reader_of({"every": False, "share": 0.72}, self.seed, "x"), ["SEED1"])
        self.assertEqual(len(replace.reader_of({"every": True, "share": 1.0}, self.seed, "x")), 3)

    def test_a_named_project_keeps_its_side_of_the_wide_share(self):
        wide = replace.project_like(self.seed, {"share": 0.09, "readable": True}, ["SEED1", "SEED2", "SEED3"], [], "x")
        narrow = replace.project_like(self.seed, {"share": 0.07, "readable": True}, ["SEED1", "SEED2", "SEED3"], [], "x")
        self.assertEqual((wide, narrow), ("SEED2", "SEED3"))

    def test_a_text_fits_the_route(self):
        record = {**self.records[0], "terms": [{"classes": [-1], "keys": 0, "strangers": 0, "quoted": False, "negated": False, "colon": False}] * 600}
        self.assertLessEqual(len(replace.draw(record, self.seed, 0)["text"]), replace.LONGEST_TEXT)

    def test_settle_keeps_the_draw_that_the_first_pass_kept(self):
        draws = [replace.draws_of(record, self.seed) for record in self.records[:2]]
        kept = replace.settle(draws, [{"id": draws[0]["id"], "draw": 3}, {"id": draws[1]["id"], "draw": 0}])
        self.assertEqual(kept[0]["draws"], [draws[0]["draws"][3]])
        with self.assertRaises(replace.Refused):
            replace.settle(draws, [{"id": draws[0]["id"], "draw": 3}])


class Sample(unittest.TestCase):
    def refused(self, records):
        with self.assertRaises(replace.Refused) as caught:
            replace.read_sample("\n".join(map(json.dumps, records)).encode(), "sample")
        return str(caught.exception)

    def test_a_sample_that_cannot_judge_is_refused(self):
        records = smoke_records()
        self.assertIn("repeats", self.refused(records + records[:1]))
        self.assertIn("no population", self.refused([{key: value for key, value in records[0].items() if key != "population"}]))
        plain = [record for record in records if not (record["recorded"]["named_key"] and replace.has_operators(record))]
        self.assertIn("names an issue key beside", self.refused(plain))

    def test_pack_and_unpack_carry_the_sample(self):
        said = io.StringIO()
        sha256 = replace.hashlib.sha256(SMOKE.read_bytes()).hexdigest()
        with contextlib.redirect_stdout(said), contextlib.redirect_stderr(io.StringIO()):
            replace.pack(str(SMOKE), sha256)
        with tempfile.TemporaryDirectory() as scratch, unittest.mock.patch.dict(
                os.environ, {"KEYWORD_EQUAL_SAMPLE": said.getvalue().strip(), "KEYWORD_EQUAL_SAMPLE_SHA256": sha256}):
            path = os.path.join(scratch, "sample")
            with contextlib.redirect_stdout(io.StringIO()):
                replace.unpack(path)
            self.assertEqual(pathlib.Path(path).read_bytes(), SMOKE.read_bytes())
        with self.assertRaises(replace.Refused):
            replace.pack(str(SMOKE), "0" * 64)


def raw(name, words, **changes):
    """A made-up search record, as GET /api/v1/search-records gives one."""
    path = changes.pop("path", "wide")
    return {"id": name, "searched_at": "2026-01-01T00:00:00Z", "source": "/api/v1/search", "caller_kind": "user", "caller_id": "someone@secret.example",
            "client": "secret-client/1", "words": words, "words_cut": False, "filters": {}, "keywords_only": False, "page_limit": 20,
            "page_offset": 0, "total": 5000, "broadened": False, "shape": "keyword", "status": "ok",
            "steps": [{"name": "keys", "us": 1, "outcome": "ok"}, {"name": "bm25_read", "us": 9, "outcome": "ok", "path": path}],
            "results": [{"rank": 1, "kind": "comment", "id": "secret-id", "owner": {"project": "ABC", "issue_key": "ABC-9"}, "title": "secret title"}], **changes}


def hit(key):
    return {"rank": 1, "kind": "issue", "id": key, "owner": {"project": key.split("-")[0], "issue_key": key}, "title": "secret title"}


class Shapes(unittest.TestCase):
    def shapes(self, *records):
        day = shapes.Day(list(records))
        return [shapes.shape_of(record, day) for record in records]

    def shape(self, *arguments, **changes):
        return self.shapes(raw("one", *arguments, **changes))[0]

    def test_a_query_becomes_counts_and_classes(self):
        shape = self.shape('the scheduler "retry storm" -flag drain OR a:b lib/pool.go')
        self.assertEqual([term.get("or") or (len(term["classes"]), term["quoted"], term["negated"], term["colon"]) for term in shape["terms"]],
                         [(0, False, False, False), (1, False, False, False), (2, True, False, False), (1, False, True, False), (1, False, False, False),
                          True, (1, False, False, True), (3, False, False, False)])

    def test_the_total_tells_a_rare_word_and_an_unknown_one(self):
        self.assertEqual(self.shape("scheduler", total=12)["terms"][0]["classes"], [shapes.RARE])
        self.assertEqual(self.shape("scheduler", total=0, results=[])["terms"][0]["classes"], [None])
        self.assertEqual(self.shape("scheduler", total=12, filters={"projects": ["ABC"], "project_count": 1})["terms"][0]["classes"], [-3])

    def test_a_key_names_an_issue_only_of_a_known_project(self):
        shape = self.shape("ABC-7 utf-8", results=[hit("ABC-7")])
        self.assertEqual([(term["keys"], term["strangers"]) for term in shape["terms"]], [(1, 0), (0, 1)])
        self.assertEqual((shape["recorded"]["named_key"], shape["recorded"]["key_answered"]), (True, True))

    def test_a_plain_query_that_does_not_lead_with_the_issue_names_none(self):
        self.assertFalse(self.shape("ABC-7 drain")["recorded"]["named_key"])
        beside = self.shape('ABC-7 "drain"')["recorded"]
        self.assertEqual((beside["named_key"], beside["key_answered"]), (True, False))
        self.assertIsNone(self.shape("ABC-7 drain", page_offset=20)["recorded"]["key_answered"])
        self.assertIsNone(self.shape('ABC-7 "drain"', results=[{"rank": 1}])["recorded"]["key_answered"])

    def test_a_whole_query_that_is_a_key(self):
        for words, form in (("ABC 7", "space"), ("abc7", "compact"), ("7", "number"), ("ABC-7", None), ("sha256", None)):
            with self.subTest(words):
                self.assertEqual(self.shape(words, results=[hit("ABC-7")])["whole_key"], form)

    def test_the_paths_tell_a_large_project_and_a_restricted_caller(self):
        scoped = {"projects": ["ABC"], "project_count": 1}
        found = self.shapes(raw("1", "drain", filters=scoped), raw("2", "drain", filters=scoped, path="narrow"),
                            raw("3", "drain", filters={"projects": ["XYZ"], "project_count": 1}, path="narrow"),
                            raw("4", "drain", path="narrow", caller_id="limited"), raw("5", '"drain it"', path="narrow"), raw("6", "drain"))
        self.assertEqual([shape["projects"][0]["share"] for shape in found[:3]], [0.4, 0.4, 0.05])
        self.assertEqual([shape["reach"]["restricted"] for shape in found[3:]], [True, False, False])

    def test_a_record_without_a_read_is_left_out(self):
        self.assertIsNone(shapes.left_out(raw("1", "drain")))
        for changes in ({"steps": []}, {"steps": [{"name": "bm25_read", "us": 1, "outcome": "timed_out"}]}, {"words_cut": True}, {"words": " "},
                        {"filters": {"as_of": "2026-01-01T00:00:00Z"}}):
            with self.subTest(changes):
                self.assertIsNotNone(shapes.left_out({**raw("1", "drain"), **changes}))

    def run_shapes(self, records):
        with tempfile.TemporaryDirectory() as scratch:
            source, target = os.path.join(scratch, "raw"), os.path.join(scratch, "shapes")
            pathlib.Path(source).write_text("".join(json.dumps(record) + "\n" if isinstance(record, dict) else record for record in records), encoding="utf-8")
            said = io.StringIO()
            with contextlib.redirect_stdout(said), contextlib.redirect_stderr(said):
                code = shapes.main([source, target])
            written = pathlib.Path(target).read_text(encoding="utf-8") if os.path.exists(target) else ""
        return code, said.getvalue(), written

    def day(self):
        records = [raw(f"plain-{number}", f"secretword{number} drain") for number in range(150)]
        records += [raw(f"key-{number}", f'ABC-{number + 1} "secretword drain"', path="narrow", results=[hit(f"ABC-{number + 1}")], total=3) for number in range(8)]
        return records + [raw("author", "drain", filters={"author": "secret-author", "kinds": ["issue"]}, path="narrow"), raw("failed", "drain", steps=[])]

    def test_nothing_written_or_said_holds_text_of_a_record(self):
        code, said, written = self.run_shapes(self.day())
        self.assertEqual(code, 0, said)
        self.assertGreater(len(written.splitlines()), 100)
        for text in ("secret", "drain", "ABC", "plain-", "key-", "someone"):
            self.assertNotIn(text, written)
            self.assertNotIn(text, said)
        self.assertIn("1 with no bm25_read step", said)
        self.assertIn("named_key: 8, 8", said)
        self.assertRegex(said, r"capped_count: 151, 10\d\b")
        with self.assertRaises(replace.Refused):
            shapes.hold_no_text({"terms": [{"classes": ["drain"]}]})

    def test_the_sample_does_not_depend_on_the_order_of_the_records(self):
        self.assertEqual(self.run_shapes(self.day())[2], self.run_shapes(self.day()[::-1])[2])

    def test_a_broken_line_is_refused_without_its_text(self):
        for broken in ('{"id": "secret", \n', '["secret"]\n', '{"id": "x", "steps": "secret"}\n'):
            with self.subTest(broken):
                code, said, written = self.run_shapes([*self.day(), broken])
                self.assertEqual((code, written), (2, ""))
                self.assertNotIn("secret", said)

    def test_the_rule_takes_the_sample(self):
        records = replace.read_sample(self.run_shapes(self.day())[2].encode(), "sample")
        seed = replace.Seed(facts())
        self.assertTrue(all(len(replace.draws_of(record, seed)["draws"]) == replace.DRAWS for record in records))


if __name__ == "__main__":
    unittest.main()
