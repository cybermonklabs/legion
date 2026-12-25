#!/usr/bin/env python3
"""Tests of the carry proof's tools (compare_carry.py, compare_physical.py, plan_statements.py).
Run from this directory: python3 -m unittest test_carry_proof -v. No database is needed."""
import contextlib
import hashlib
import io
import json
import os
import sys
import tempfile
import unittest
from unittest import mock

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import compare_carry  # noqa: E402
import compare_physical  # noqa: E402
import plan_statements  # noqa: E402

ART_A, ART_B = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
OTHER_A, OTHER_B = "33333333-3333-4333-8333-333333333333", "44444444-4444-4444-8444-444444444444"


def capture(root, name, artifact_id, other_id, built, body_extra=None, events=(100, 101), status=200):
    """A capture of one copy: an artifact read and an issue events read, as c-v1-same writes them."""
    d = os.path.join(root, name)
    os.makedirs(d)
    json.dump({"dispatch_commit": "base"}, open(os.path.join(d, "build.json"), "w"))
    unserved = hashlib.sha256(f"unserved {artifact_id} 1".encode()).hexdigest()
    artifact = {"id": artifact_id, "kind": "file", "created_at": built,
                "versions": [{"number": 1, "sha256": unserved, "created_at": "2026-11-01T00:00:00Z"},
                             {"number": 2, "sha256": "ab" * 32, "created_at": built}],
                "comments": [{"id": other_id, "body": "one"}, {"id": artifact_id, "body": "two"}]}
    artifact.update(body_extra or {})
    events_body = [{"id": events[0], "seq": 1, "type": "issue.created"}, {"id": events[1], "seq": 2, "type": "check.state_changed"}]
    reads = [("k-art-" + name, "GET /api/v1/artifacts/{id}", "file-1", artifact),
             ("k-ev-" + name, "GET /api/v1/issues/{key}/events", "PRJA-1", events_body),
             ("k-msg-" + name, "GET /api/v1/issues/{key}/messages/{id}", f"PRJA-1/message:{other_id}", {"id": other_id})]
    with open(os.path.join(d, "index.jsonl"), "w") as idx:
        for key, entry, target, body in reads:
            idx.write(json.dumps({"key": key, "entry": entry, "variant": "trees=0", "target": target, "expect": "success"}) + "\n")
            open(os.path.join(d, key + ".status"), "w").write(f"{status if 'art' in key else 200}\napplication/json\n")
            open(os.path.join(d, key + ".body"), "w").write(json.dumps(body))
    targets = os.path.join(root, name + "-targets.json")
    json.dump({"artifacts": {"file-1": {"id": artifact_id, "newest": 2}}}, open(targets, "w"))
    return d, targets


def run_compare(a, at, b, bt, a_built="2026-12-20T05:00:00Z", b_built="2026-12-20T17:00:00Z"):
    argv = ["compare_carry.py", "--a", a, "--a-targets", at, "--a-build-start", a_built, "--a-writes-start", a_built,
            "--b", b, "--b-targets", bt, "--b-build-start", b_built, "--b-writes-start", b_built]
    out = io.StringIO()
    with mock.patch.object(sys, "argv", argv), contextlib.redirect_stdout(out), contextlib.redirect_stderr(io.StringIO()):
        try:
            compare_carry.main()
            code = 0
        except SystemExit as e:
            code = e.code
    return code, out.getvalue()


class CompareCarryTest(unittest.TestCase):
    def test_two_correct_copies_are_equal_under_the_masks(self):
        with tempfile.TemporaryDirectory() as root:
            a, at = capture(root, "a", ART_A, OTHER_A, "2026-12-20T06:00:00Z", events=(100, 101))
            b, bt = capture(root, "b", ART_B, OTHER_B, "2026-12-20T18:00:00Z", events=(100, 102))
            code, out = run_compare(a, at, b, bt)
            self.assertEqual(code, 0, out)
            self.assertIn("different=0", out)
            self.assertIn("M4=2", out)  # each side's unserved hash
            self.assertIn("M5=", out)

    def test_a_changed_seed_field_is_named(self):
        with tempfile.TemporaryDirectory() as root:
            a, at = capture(root, "a", ART_A, OTHER_A, "2026-12-20T06:00:00Z")
            b, bt = capture(root, "b", ART_B, OTHER_B, "2026-12-20T18:00:00Z", body_extra={"kind": None})
            code, out = run_compare(a, at, b, bt)
            self.assertEqual(code, 1)
            self.assertIn("differ at $.kind", out)

    def test_a_production_time_is_compared(self):
        with tempfile.TemporaryDirectory() as root:
            a, at = capture(root, "a", ART_A, OTHER_A, "2026-12-20T06:00:00Z")
            b, bt = capture(root, "b", ART_B, OTHER_B, "2026-12-20T18:00:00Z",
                            body_extra={"versions": [{"number": 1, "sha256": hashlib.sha256(f"unserved {ART_B} 1".encode()).hexdigest(),
                                                      "created_at": "2026-11-02T00:00:00Z"},
                                                     {"number": 2, "sha256": "ab" * 32, "created_at": "2026-12-20T18:00:00Z"}]})
            code, out = run_compare(a, at, b, bt)
            self.assertEqual(code, 1)
            self.assertIn("versions", out)

    def test_another_hash_is_compared(self):
        with tempfile.TemporaryDirectory() as root:
            a, at = capture(root, "a", ART_A, OTHER_A, "2026-12-20T06:00:00Z")
            b, bt = capture(root, "b", ART_B, OTHER_B, "2026-12-20T18:00:00Z",
                            body_extra={"versions": [{"number": 1, "sha256": "cd" * 32, "created_at": "2026-11-01T00:00:00Z"},
                                                     {"number": 2, "sha256": "ab" * 32, "created_at": "2026-12-20T18:00:00Z"}]})
            code, out = run_compare(a, at, b, bt)
            self.assertEqual(code, 1)
            self.assertIn("sha256", out)

    def test_a_503_is_a_difference(self):
        with tempfile.TemporaryDirectory() as root:
            a, at = capture(root, "a", ART_A, OTHER_A, "2026-12-20T06:00:00Z")
            b, bt = capture(root, "b", ART_B, OTHER_B, "2026-12-20T18:00:00Z", status=503)
            code, out = run_compare(a, at, b, bt)
            self.assertEqual(code, 1)
            self.assertIn("status 200 and 503", out)

    def test_plan_shape_drops_costs_and_keeps_tree(self):
        plan = {"Node Type": "Aggregate", "Strategy": "Plain", "Total Cost": 1.0, "Plan Rows": 1,
                "Plans": [{"Node Type": "Index Only Scan", "Parent Relationship": "Outer", "Relation Name": "comments",
                           "Schema": "public", "Index Name": "comments_issue_created", "Total Cost": 9.0, "Plan Rows": 50}]}
        cheaper = json.loads(json.dumps(plan))
        cheaper["Plans"][0]["Total Cost"], cheaper["Plans"][0]["Plan Rows"] = 2.0, 7
        self.assertEqual(compare_carry.plan_shape(plan), compare_carry.plan_shape(cheaper))
        self.assertEqual(compare_carry.plan_shape(plan)[1],
                         "0.0 Index Only Scan relation=public.comments parent_relationship=Outer index_name=comments_issue_created")
        seq = json.loads(json.dumps(plan))
        seq["Plans"][0] = {"Node Type": "Seq Scan", "Parent Relationship": "Outer", "Relation Name": "comments", "Schema": "public"}
        self.assertNotEqual(compare_carry.plan_shape(plan), compare_carry.plan_shape(seq))

    def test_compare_plans_names_the_statement_and_node(self):
        with tempfile.TemporaryDirectory() as root:
            a, b = os.path.join(root, "a.jsonl"), os.path.join(root, "b.jsonl")
            with open(a, "w") as f:
                f.write(json.dumps({"statement": "s1", "shape": ["0 Aggregate", "0.0 Index Only Scan relation=public.c"], "error": None}) + "\n")
            with open(b, "w") as f:
                f.write(json.dumps({"statement": "s1", "shape": ["0 Aggregate", "0.0 Seq Scan relation=public.c"], "error": None}) + "\n")
            out = io.StringIO()
            with contextlib.redirect_stdout(out):
                self.assertFalse(compare_carry.compare_plans(a, b))
                self.assertTrue(compare_carry.compare_plans(a, a))
            self.assertIn("PLAN-DIFFERENT s1 at node 1", out.getvalue())


class ComparePhysicalTest(unittest.TestCase):
    def test_tolerances_on_the_faster_side(self):
        f = {"pages": 10000, "bytes": 10000 * 8192, "all_visible": 9000, "dead": 5000}
        self.assertTrue(all(v[3] in ("SAME", "WITHIN") for v in compare_physical.judge(f, dict(f, pages=9901))))
        self.assertIn("FAIL", [v[3] for v in compare_physical.judge(f, dict(f, pages=9899))])
        share = {v[0]: v[3] for v in compare_physical.judge(f, dict(f, all_visible=9101))}
        self.assertEqual(share["share"], "FAIL")
        self.assertEqual({v[0]: v[3] for v in compare_physical.judge(f, dict(f, all_visible=9099))}["share"], "WITHIN")
        self.assertEqual({v[0]: v[3] for v in compare_physical.judge(f, dict(f, dead=3999))}["dead"], "FAIL")
        self.assertEqual({v[0]: v[3] for v in compare_physical.judge(f, dict(f, dead=4000))}["dead"], "WITHIN")
        self.assertEqual({v[0]: v[3] for v in compare_physical.judge(f, dict(f, pages=20000))}["pages"], "RECORDED")

    def test_small_relations_use_the_floor(self):
        f = {"pages": 100, "bytes": 100 * 8192}
        self.assertEqual({v[0]: v[3] for v in compare_physical.judge(f, dict(f, pages=84, bytes=84 * 8192))}["pages"], "WITHIN")
        self.assertEqual({v[0]: v[3] for v in compare_physical.judge(f, dict(f, pages=83, bytes=83 * 8192))}["pages"], "FAIL")

    def test_a_missing_relation_fails_and_names_are_qualified(self):
        with tempfile.TemporaryDirectory() as root:
            fresh, carried, lst = (os.path.join(root, n) for n in ("f", "c", "l"))
            open(fresh, "w").write("TABLE refs pages=100 all_visible=90 bytes=819200 dead=0\n"
                                   "INDEX public.refs_to on=public.refs pages=10 bytes=81920\n"
                                   "TABLE toast:public.refs pages=5 all_visible=5 bytes=40960 dead=0\n")
            open(carried, "w").write("TABLE public.refs pages=100 all_visible=90 bytes=819200 dead=0\n"
                                     "TABLE toast:public.refs pages=5 all_visible=5 bytes=40960 dead=0\n")
            open(lst, "w").write("# list\npublic.refs\nrefs_to\ntoast:public.refs\n")
            out = io.StringIO()
            with contextlib.redirect_stdout(out):
                self.assertFalse(compare_physical.compare(fresh, carried, lst))
            self.assertIn("FAIL public.refs_to: the carried copy lacks it", out.getvalue())
            self.assertIn("compared=2 fails=1", out.getvalue())


class PlanStatementsTest(unittest.TestCase):
    LOG = ("2026-12-22 14:20:00.440 UTC [98147] [unknown] LOG:  duration: 421.431 ms  execute stmtcache_ab: select count(*)\n"
           "\tfrom comments where issue_key = $1\n"
           "2026-12-22 14:20:00.441 UTC [98147] [unknown] DETAIL:  Parameters: $1 = 'PRJA-1'\n"
           "2026-12-22 14:20:00.442 UTC [98147] [unknown] LOG:  duration: 0.1 ms  statement: begin\n"
           "2026-12-22 14:20:00.443 UTC [98147] [unknown] LOG:  statement: select 1 from issues where key = $1\n"
           "2026-12-22 14:20:00.444 UTC [98147] [unknown] LOG:  checkpoint starting: time\n")

    def test_statement_texts_from_the_log(self):
        texts = plan_statements.statement_texts(io.StringIO(self.LOG))
        self.assertEqual(texts, ["select count(*)\n\tfrom comments where issue_key = $1", "select 1 from issues where key = $1"])

    def test_statement_rows_read_the_capture_modes_text(self):
        with tempfile.TemporaryDirectory() as root:
            p = os.path.join(root, "s.jsonl")
            open(p, "w").write(json.dumps({"text": "select 1", "kind": "execute", "count": 3}) + "\n"
                               + json.dumps({"query": "select 2", "sha256": "given"}) + "\n")
            rows = list(plan_statements.statement_rows(p))
            self.assertEqual(rows[0], (hashlib.sha256(b"select 1").hexdigest(), "select 1"))
            self.assertEqual(rows[1], ("given", "select 2"))

    def test_plan_relations_map_bitmap_indexes_and_arbiters(self):
        plan = {"Node Type": "ModifyTable", "Relation Name": "people", "Schema": "public",
                "Conflict Arbiter Indexes": ["people_pkey"],
                "Plans": [{"Node Type": "Bitmap Heap Scan", "Relation Name": "comments", "Schema": "public",
                           "Plans": [{"Node Type": "Bitmap Index Scan", "Index Name": "comments_issue_created"}]}]}
        indexes = {"comments_issue_created": ("public.comments_issue_created", "public.comments"),
                   "people_pkey": ("public.people_pkey", "public.people")}
        found = plan_statements.plan_relations(plan, indexes, set())
        self.assertEqual(found, {("public.people", "public.people", "table"), ("public.people_pkey", "public.people", "index"),
                                 ("public.comments", "public.comments", "table"),
                                 ("public.comments_issue_created", "public.comments", "index")})

    def test_a_catalog_table_keeps_its_schema_and_a_node_with_none_is_refused(self):
        scan = {"Node Type": "Seq Scan", "Relation Name": "pg_rewrite", "Schema": "pg_catalog"}
        found = plan_statements.plan_relations(scan, {}, set())
        self.assertEqual(found, {("pg_catalog.pg_rewrite", "pg_catalog.pg_rewrite", "table")})
        self.assertEqual(compare_carry.plan_shape(scan), ["0 Seq Scan relation=pg_catalog.pg_rewrite"])
        unnamed = {"Node Type": "Seq Scan", "Relation Name": "pg_rewrite"}
        with self.assertRaisesRegex(ValueError, "names no schema"):
            plan_statements.plan_relations(unnamed, {}, set())
        with self.assertRaisesRegex(ValueError, "names no schema"):
            compare_carry.plan_shape(unnamed)

    @unittest.skipUnless(os.environ.get("LEGION_TEST_PG_DSN"), "needs a PostgreSQL to explain on")
    def test_explain_names_the_schema_of_a_catalog_table(self):
        node, err = plan_statements.explain_json(["psql", os.environ["LEGION_TEST_PG_DSN"]],
                                                 "select ev_class from pg_rewrite where rulename = $1")
        self.assertIsNone(err)
        found = plan_statements.plan_relations(node, {}, set())
        self.assertIn(("pg_catalog.pg_rewrite", "pg_catalog.pg_rewrite", "table"), found)

    COMMENT_ONLY = ("-- ping", "/* a block */\n  -- and a line\n")
    ALTER_SYSTEM = ("alter system reset log_min_duration_statement", "ALTER SYSTEM SET log_min_duration_statement = 0")
    AFTER_COMMENT = "-- note\n\tselect 1 from refs where to_key = $1"

    @staticmethod
    def log_of(texts):
        """Postgres log lines that logged each of texts as a statement, its later lines continuing it."""
        lines = []
        for i, text in enumerate(texts):
            first, *rest = text.split("\n")
            lines.append(f"2026-12-22 14:21:{i:02d}.000 UTC [98148] [unknown] LOG:  duration: 0.012 ms  statement: {first}\n")
            lines += [line + "\n" for line in rest if line]
        return "".join(lines)

    def extracted(self, texts):
        with tempfile.TemporaryDirectory() as root:
            log, out = os.path.join(root, "postgresql.log"), os.path.join(root, "statements.jsonl")
            with open(log, "w") as f:
                f.write(self.log_of(texts))
            with contextlib.redirect_stdout(io.StringIO()):
                plan_statements.extract(out, [log])
            with open(out) as f:
                return [json.loads(line)["query"] for line in f]

    def planned(self, texts):
        """plan() over a statements file of texts: its result, the texts it sent to EXPLAIN, the texts
        plan-left-out.tsv names and its output."""
        explained = []

        def explain(psql, text):
            explained.append(text)
            return {"Node Type": "Seq Scan", "Relation Name": "refs", "Schema": "public"}, None
        with tempfile.TemporaryDirectory() as root:
            path = os.path.join(root, "statements.jsonl")
            with open(path, "w") as f:
                f.writelines(json.dumps({"text": t}) + "\n" for t in texts)
            out = io.StringIO()
            with mock.patch.object(plan_statements, "psql_rows", return_value=[]), \
                    mock.patch.object(plan_statements, "explain_json", side_effect=explain), contextlib.redirect_stdout(out):
                ok = plan_statements.plan(path, root, ["psql"])
            with open(os.path.join(root, "plan-left-out.tsv")) as f:
                left_out = [json.loads(line.rstrip("\n").split("\t", 1)[1]) for line in f]
        return ok, explained, left_out, out.getvalue()

    def test_a_text_of_comments_alone_is_left_out(self):
        self.assertEqual(self.extracted([*self.COMMENT_ONLY, "select 2"]), ["select 2"])
        ok, explained, left_out, out = self.planned([*self.COMMENT_ONLY, "select 2"])
        self.assertEqual((ok, explained, left_out), (True, ["select 2"], list(self.COMMENT_ONLY)))
        self.assertIn("PLAN-SUMMARY statements=3 left_out=2 failed=0", out)

    def test_alter_system_is_left_out_with_the_utility_commands(self):
        self.assertEqual(self.extracted([*self.ALTER_SYSTEM, "select 2"]), ["select 2"])
        ok, explained, left_out, _ = self.planned([*self.ALTER_SYSTEM, "select 2"])
        self.assertEqual((ok, explained, left_out), (True, ["select 2"], list(self.ALTER_SYSTEM)))

    def test_a_statement_after_a_comment_line_is_planned(self):
        self.assertEqual(self.extracted([self.AFTER_COMMENT, "select '-- not a comment'"]), [self.AFTER_COMMENT, "select '-- not a comment'"])
        ok, explained, left_out, _ = self.planned([self.AFTER_COMMENT, "select '-- not a comment'"])
        self.assertEqual((ok, explained, left_out), (True, [self.AFTER_COMMENT, "select '-- not a comment'"], []))


if __name__ == "__main__":
    unittest.main()
