"""Read, refuse and count neutral fixtures in the frozen-set format."""

import gzip
import hashlib
import io
import json
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from unittest.mock import patch

from dispatch_read import ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_dispatch import SetArtifacts
from quality_score import boot_ci, weighted_kappa
from quality_set import ClassRule, REFERENCE_SET_ISSUE, SetRefused, classify, item_key, read_set, select_half
from score_set import main


ISSUE = "ACME-42"
ITEM = "issue:ACME-1"
DOC = "doc:00000000-0000-0000-0000-000000000002"
DOC_SLUG = "docslug:ACME-2/parcel-notes"
CLASS_RULE = {
    "order": ["key", "exact", "question", "long", "short"],
    "key": r"python re.search(r'\b(' + '|'.join(projects) + r')-\d{1,9}\b', text, re.I), "
           "projects = the project keys that `dispatch projects` lists when the set is frozen: ACME BETA",
    "exact": r"""'"' in text or re.search(r'[/_]|--', text)""",
    "question": r'''text.endswith('?') or re.match(r"^(what|where|when)\b", text, re.I)''',
    "long": "len(text.split()) >= 5",
    "short": "otherwise",
}


def header(version=1, frozen=True):
    meta = {
        "version": version, "judge_model": "claude-opus-5-5", "judge_prompt": "judge-prompt.md",
        "grades": "0 to 3", "held_out_rule": "sha256('infra-4896-set-v1:'+id) even",
        "pool": "search and reference items", "class_rule": CLASS_RULE,
    }
    if frozen:
        meta["frozen_at"] = "2026-01-01T00:00:00Z"
    if version >= 2:
        meta.update(based_on={"version": 1}, note="Context added")
    if version >= 3:
        meta["judge_prompt_hash"] = "6288ad93f06f"
    return meta


def agent(qid="A001", **changes):
    row = {
        "id": qid, "part": "a", "text": "parcel delivery", "cut": False,
        "class": "short", "filters": {}, "caller": "agent", "held_out": held_out(qid),
        "host": "example.invalid", "unreadable": [DOC_SLUG], "opened": [ITEM, DOC, DOC_SLUG],
        "pool": {ITEM: 3, DOC: 1}, **changes,
    }
    if "opened" not in changes:
        row["opened"] = [key for key in row["opened"] if key in row["pool"] or key in row["unreadable"]]
    return row


def person(qid="P001"):
    return {"id": qid, "part": "b", "text": "Where is my parcel", "cut": False,
            "class": "question", "filters": {}, "caller": "person", "held_out": held_out(qid),
            "unreadable": [], "named": [ITEM], "pool": {ITEM: 2}}


def held_out(qid):
    return int(hashlib.sha256(f"infra-4896-set-v1:{qid}".encode()).hexdigest(), 16) % 2 == 0


def context(found=True):
    return {"text": "A parcel must arrive by noon.", "found": found, "session_id": "session-one",
            "call_id": "call-one", "called_at": "2026-01-01T00:00:00Z", "matches": 1}


def json_lines(*records):
    return "".join(json.dumps(record) + "\n" for record in records).encode()


def data(*rows, meta=None):
    return gzip.compress(json_lines({"meta": header() if meta is None else meta}, *rows))


def sourced(row, asked_at="2026-12-01T10:00:00.250Z", source="transcript call session-one/call-one"):
    """A row of set version 3 or later: version 2's row with its asking time and source."""
    return {**row, "context": context(), "asked_at": asked_at, "source": source}


class ClassRuleTest(unittest.TestCase):
    def test_first_matching_class_wins(self):
        rule = ClassRule.parse(CLASS_RULE)
        for text, expected in (
            ("the beta-2 parcel", "key"),
            ('find "parcel labels"', "exact"),
            ("parcel/labels", "exact"),
            ("  parcel label?  ", "question"),
            ("  WHERE is the parcel  ", "question"),
            ("parcel for the new shelf", "long"),
            ("parcel labels", "short"),
            ("parcel ZZZ-12", "short"),
            ("Where is ACME-1?", "key"),
        ):
            with self.subTest(text=text):
                self.assertEqual(classify(text, rule), expected)

    def test_word_count_comes_from_header(self):
        rule = ClassRule.parse({**CLASS_RULE, "long": "len(text.split()) >= 3"})
        self.assertEqual(classify("new parcel labels", rule), "long")

    def test_rule_reports_every_part_with_the_wrong_shape(self):
        bad = {**CLASS_RULE, "order": ["short"], "key": "projects = ACME", "exact": "True",
               "question": 're.match(r"?", text)', "long": "len(text) >= 5", "short": True}
        with self.assertRaises(SetRefused) as refused:
            ClassRule.parse(bad)
        for name in bad:
            self.assertIn(f"class_rule.{name}:", str(refused.exception))

    def test_invalid_regex_is_refused(self):
        bad = {**CLASS_RULE, "question": '''text.endswith('?') or re.match(r"[", text, re.I)'''}
        with self.assertRaisesRegex(SetRefused, r"class_rule\.question"):
            ClassRule.parse(bad)


class SetTest(unittest.TestCase):
    def test_reads_version_one(self):
        query_set = read_set(data(agent(), person()), ISSUE)
        self.assertEqual(query_set.version, 1)
        self.assertEqual([(q.id, q.part, q.query_class) for q in query_set.queries],
                         [("A001", "a", "short"), ("P001", "b", "question")])
        self.assertEqual(query_set.queries[0].pool, {ITEM: 3, DOC: 1})
        self.assertEqual(query_set.queries[0].context_text(), "")

    def test_missing_part_field_names_query_and_field(self):
        row = agent("A012")
        del row["opened"]
        with self.assertRaisesRegex(SetRefused, "A012.*missing opened"):
            read_set(data(row), ISSUE)

    def test_bad_grades_name_the_query(self):
        for grade in (None, True, 2.0, -1, 4):
            with self.subTest(grade=grade):
                with self.assertRaisesRegex(SetRefused, "A045.*grade"):
                    read_set(data(agent("A045", pool={ITEM: grade})), ISSUE)

    def test_wrong_stored_class_names_the_query(self):
        with self.assertRaisesRegex(SetRefused, "A056.*stored class"):
            read_set(data(agent("A056", **{"class": "long"})), ISSUE)

    def test_wrong_held_out_mark_names_the_query(self):
        with self.assertRaisesRegex(SetRefused, "A078.*held_out"):
            read_set(data(agent("A078", held_out=not held_out("A078"))), ISSUE)

    def test_another_held_out_salt_is_refused(self):
        meta = {**header(2), "held_out_rule": "sha256('neutral:'+id) even"}
        with self.assertRaises(SetRefused) as refused:
            read_set(data(meta=meta), ISSUE)
        self.assertEqual(str(refused.exception), "header held_out_rule: expected sha256('infra-4896-set-v1:'+id) even")

    def test_opened_and_named_items_must_be_in_pool_or_unreadable(self):
        key = "issue:ACME-99"
        for row, field in ((agent("A001"), "opened"), (person("P001"), "named"),
                           (agent("C001", part="c"), "opened")):
            with self.subTest(part=row["part"]):
                row[field].append(key)
                with self.assertRaisesRegex(SetRefused, rf"{row['id']}.*{field}.*{key}"):
                    read_set(data(row), ISSUE)
                row["unreadable"].append(key)
                read_set(data(row), ISSUE)

    def test_refusal_collects_header_and_row_faults(self):
        meta = header()
        del meta["judge_model"]
        meta["held_out_rule"] = "not the salt rule"
        missing_named = person("P009")
        del missing_named["named"]
        duplicate = agent("A432", pool={ITEM: None}, **{"class": "exact"})
        with self.assertRaises(SetRefused) as refused:
            read_set(data(agent("A432"), duplicate, missing_named, meta=meta), ISSUE)
        self.assertEqual(len(str(refused.exception).splitlines()), 6)
        for expected in ("missing judge_model", "held_out_rule:", "'A432': duplicate id",
                         "'A432': pool item", "'A432': stored class", "'P009': missing named"):
            self.assertIn(expected, str(refused.exception))

    def test_floor_holds_only_for_frozen_reference_set(self):
        rows = [agent(f"A{i:03d}") for i in range(299)]
        frozen = data(*rows, person())
        with self.assertRaisesRegex(SetRefused, r"part \(a\): 299 queries.*300"):
            read_set(frozen, REFERENCE_SET_ISSUE)
        self.assertEqual(len(read_set(frozen, ISSUE).queries), 300)
        self.assertEqual(len(read_set(data(*rows[:10]), ISSUE).queries), 10)
        self.assertEqual(len(read_set(data(*rows, meta=header(frozen=False)), REFERENCE_SET_ISSUE).queries), 299)
        self.assertEqual(len(read_set(data(*rows, agent("A299")), REFERENCE_SET_ISSUE).queries), 300)

    def test_later_version_requires_context_object_on_every_row(self):
        with self.assertRaisesRegex(SetRefused, "A002.*context object"):
            read_set(data(agent(context=context()), agent("A002"), meta=header(2)), ISSUE)

    def test_context_requires_text_string_and_found_bool(self):
        invalid = context()
        invalid["text"] = 3
        invalid["found"] = 1
        with self.assertRaises(SetRefused) as refused:
            read_set(data(agent(context=invalid), meta=header(2)), ISSUE)
        self.assertRegex(str(refused.exception), r"A001.*context\.text")
        self.assertRegex(str(refused.exception), r"A001.*context\.found")

    def test_context_joins_by_id_and_hides_unfound_text(self):
        old = read_set(data(agent("A001"), agent("A002"), agent("A003")), ISSUE)
        new = read_set(data(agent("A003", context=context()), agent("A001", context=context(False)),
                            meta=header(2)), ISSUE)
        old.attach_context(new)
        self.assertEqual(old.queries[0].context, context(False))
        self.assertEqual(old.queries[0].context_text(), "")
        self.assertIsNone(old.queries[1].context)
        self.assertEqual(old.queries[2].context_text(), context()["text"])

    def test_version_three_rows_carry_time_and_source_and_header_the_prompt_hash(self):
        query_set = read_set(data(sourced(agent()), sourced(person(), source="dispatch://ACME-4/comment/x"),
                                  meta=header(3)), ISSUE)
        self.assertEqual(query_set.version, 3)
        self.assertEqual([query.asked_at for query in query_set.queries], ["2026-12-01T10:00:00.250Z"] * 2)
        self.assertEqual([query.source for query in query_set.queries],
                         ["transcript call session-one/call-one", "dispatch://ACME-4/comment/x"])
        bare = sourced(agent("A002"))
        del bare["asked_at"], bare["source"]
        meta = header(3)
        del meta["judge_prompt_hash"]
        with self.assertRaises(SetRefused) as refused:
            read_set(data(bare, sourced(agent("A003"), asked_at="2026-12-01 10:00"), sourced(agent("A004"), source=""),
                          sourced(agent("A005"), asked_at="2026-13-45T99:99:99Z"), sourced(agent("A006"), source="   "),
                          meta=meta), ISSUE)
        self.assertEqual(str(refused.exception).splitlines(), [
            "header: missing judge_prompt_hash",
            "'A002': missing asked_at",
            "'A002': missing source",
            "'A003': asked_at must be a UTC time such as 2026-12-01T10:00:00Z",
            "'A004': source must not be empty",
            "'A005': asked_at must be a UTC time such as 2026-12-01T10:00:00Z",
            "'A006': source must not be empty",
        ])
        for value in ("6288AD93F06F", "6288ad93f0", 12):
            with self.subTest(hash=value), self.assertRaisesRegex(SetRefused, "header judge_prompt_hash"):
                read_set(data(meta={**header(3), "judge_prompt_hash": value}), ISSUE)

    def test_version_two_rows_need_no_time_or_source(self):
        query_set = read_set(data(agent(context=context()), meta=header(2)), ISSUE)
        self.assertEqual((query_set.queries[0].asked_at, query_set.queries[0].source), (None, None))

    def test_item_keys_and_unreadable_document_slug(self):
        self.assertEqual(item_key("document", DOC.split(":", 1)[1]), DOC)
        self.assertEqual(item_key("issue", "ACME-1"), ITEM)
        self.assertEqual(item_key("ask", "00000000-0000-0000-0000-000000000003"),
                         "ask:00000000-0000-0000-0000-000000000003")
        self.assertEqual(read_set(data(agent()), ISSUE).queries[0].unreadable, [DOC_SLUG])
        project_doc = "docslug:ACME/parcel-notes"
        self.assertEqual(read_set(data(agent(unreadable=[project_doc])), ISSUE).queries[0].unreadable, [project_doc])
        with self.assertRaisesRegex(SetRefused, "A001.*pool item.*not an item key"):
            read_set(data(agent(pool={DOC_SLUG: 2})), ISSUE)

    def test_half_selection_is_only_an_in_memory_view_of_validated_queries(self):
        query_set = read_set(data(*(agent(f"A{n:03d}") for n in range(1, 20))), ISSUE)
        selected = select_half(query_set, "tuning")
        self.assertIs(selected.meta, query_set.meta)
        self.assertEqual(selected.queries, [query for query in query_set.queries if not query.held_out])
        self.assertTrue(selected.queries)
        self.assertTrue(selected.excluded_query_ids)
        self.assertEqual(selected.half, "tuning")
        self.assertEqual(query_set.half, "all")
        self.assertEqual(len(query_set.queries), 19)
        for query in selected.queries:
            self.assertIs(query, next(original for original in query_set.queries if original.id == query.id))
            self.assertFalse(query.held_out)
            self.assertTrue(selected.keeps_query(query.id))
        for qid in selected.excluded_query_ids:
            self.assertFalse(selected.keeps_query(qid))
        # Unknown answers remain in a reader's input for exact-coverage validation to refuse.
        self.assertTrue(selected.keeps_query("not-in-the-set"))
        self.assertIs(select_half(query_set, "all"), query_set)
        self.assertIs(select_half(selected, "tuning"), selected)
        with self.assertRaisesRegex(SetRefused, "half"):
            select_half(query_set, "held-out")
        with self.assertRaisesRegex(SetRefused, "cannot restore"):
            select_half(selected, "all")


class AgreementTest(unittest.TestCase):
    def test_linear_kappa_matches_hand_computed_value(self):
        # Observed mean distance = 2/3. Across all nine combinations the distances total 14.
        self.assertAlmostEqual(weighted_kappa([0, 1, 3], [0, 3, 3]), 1 - (2 / 3) / (14 / 9))
        self.assertIsNone(weighted_kappa([1, 1], [1, 1]))
        self.assertIsNone(weighted_kappa([], []))

    def test_bootstrap_uses_query_values_and_skips_undefined(self):
        self.assertEqual(boot_ci([0.0, None, 1.0]), (0.5, 0.0, 1.0))
        self.assertEqual(boot_ci([None, 0.25]), (0.25, 0.25, 0.25))
        self.assertEqual(boot_ci([None]), (None, None, None))


class DispatchSetTest(unittest.TestCase):
    def test_latest_frozen_set_and_own_or_based_on_sample(self):
        path = f"/api/v1/issues/{ISSUE}/artifacts"
        routes = {
            f"{path}/set-v10-jsonl-gz/versions/4": data(meta=header(10, frozen=False)),
            f"{path}/set-v2-jsonl-gz/versions/3": data(agent(context=context()), meta=header(2)),
            f"{path}/set-v1-jsonl-gz/versions/2": data(agent()),
            f"{path}/judge2-sample-v1-jsonl/versions/2": json_lines({"model": "judge-two"}),
        }

        def artifact(slug, *versions):
            return {"kind": "file", "slug": slug, "versions": [{"number": n} for n in versions]}

        index = [artifact("set-v1-jsonl-gz", 1, 2), artifact("set-v2-jsonl-gz", 3, 1),
                 artifact("set-v10-jsonl-gz", 4, 1), artifact("judge2-sample-v1-jsonl", 1, 2)]

        def answer(request, *, timeout):
            self.assertEqual(request.method, "GET")
            self.assertEqual(request.get_header("User-agent"), SEARCH_USER_AGENT)
            self.assertEqual(request.get_header("Authorization"), "Bearer stand-in-token")
            route = request.selector
            return io.BytesIO(json.dumps(index).encode() if route == path else routes[route])

        client = ReadOnlyDispatch(base="https://example.invalid", token="stand-in-token",
                                  user_agent=SEARCH_USER_AGENT)
        with patch.object(client.opener, "open", side_effect=answer) as get:
            artifacts = SetArtifacts(ISSUE, client)
            latest = artifacts.read()
            self.assertEqual(latest.version, 2)
            self.assertEqual(latest.queries[0].context_text(), context()["text"])
            self.assertEqual(artifacts.read_sample(latest), routes[f"{path}/judge2-sample-v1-jsonl/versions/2"])
            self.assertEqual(artifacts.read(1).version, 1)
            self.assertEqual(get.call_count, 5)
            self.assertEqual(artifacts.read_context().version, 2)
            self.assertEqual(get.call_count, 5)
            index.append(artifact("judge2-sample-v2-jsonl", 1))
            own = json_lines({"model": "another-judge"})
            routes[f"{path}/judge2-sample-v2-jsonl/versions/1"] = own
            self.assertEqual(SetArtifacts(ISSUE, client).read_sample(latest), own)


class ReadSetCommandTest(unittest.TestCase):
    def run_local(self, payload, sample=None, later=None):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        set_file = directory / "set.jsonl.gz"
        set_file.write_bytes(payload)
        args = ["read-set", "--issue", ISSUE, "--file", str(set_file)]
        for flag, content in (("--sample", sample), ("--context-file", later)):
            if content is not None:
                path = directory / flag[2:]
                path.write_bytes(content)
                args.extend([flag, str(path)])
        stdout, stderr = io.StringIO(), io.StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr):
            status = main(args)
        return status, stdout.getvalue(), stderr.getvalue()

    def test_local_counts_kappa_missing_pair_and_attached_context(self):
        sample = json_lines(
            {"pair": f"A001|{ITEM}", "model": "judge-two", "score": 3},
            {"pair": f"A001|{DOC}", "model": "judge-two", "score": 1},
            {"pair": f"P001|{DOC}", "model": "judge-two", "score": 2},
        )
        extra = {**agent("C001"), "part": "c"}
        status, output, errors = self.run_local(data(agent(), person(), extra), sample,
                                                data(agent(context=context()), meta=header(2)))
        self.assertEqual(status, 0)
        self.assertEqual(errors, "")
        self.assertEqual(output.splitlines(), [
            "Set version 1",
            f"Part (a): 1 queries (short 1); {int(held_out('A001'))} held out; 1 with an opened item",
            f"Part (b): 1 queries (question 1); {int(held_out('P001'))} held out; 1 with a named item",
            f"Part (c): 1 queries (short 1); {int(held_out('C001'))} held out; 1 with an opened item",
            "Ungraded items: 2",
            "Opened items graded 2 or 3: 2 of 4 graded",
            "Named items graded 2 or 3: 1 of 1 graded",
            "Second judge: judge-two; linear weighted kappa 1.000 over 2 pairs",
            f"Pair not found: P001|{DOC}",
            "Context attached: 1 of 3 queries",
        ])

    def test_refused_file_exits_one_and_prints_all_faults(self):
        row = agent("A020", pool={ITEM: None}, **{"class": "long"})
        status, output, errors = self.run_local(data(row))
        self.assertEqual(status, 1)
        self.assertEqual(output, "")
        self.assertEqual(len(errors.splitlines()), 2)
        self.assertRegex(errors, "A020.*pool item.*grade")
        self.assertRegex(errors, "A020.*stored class")


if __name__ == "__main__":
    unittest.main()
