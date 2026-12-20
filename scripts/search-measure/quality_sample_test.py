"""Tests of quality_sample: the agent and people's queries of a new set version."""

import gzip
import hashlib
import json
import tempfile
import unittest
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from quality_gate import fold_query
from quality_sample import (
    AgentCall, Chosen, Later, TranscriptStore, agent_rows, choose_calls, click_items, freeze_header, frozen_rows,
    opened_next, people_rows, pool_candidates, query_id, read_clicks, ref_item, resolve_docslugs, search_invocations,
)
from quality_set import ClassRule, classify, held_out, read_set
from quality_set_test import CLASS_RULE

UUID = "171a104a-2b3c-4d5e-8f90-0123456789ab"


class SearchInvocationsTest(unittest.TestCase):
    def test_each_search_in_a_shell_command(self):
        cases = {
            "dispatch search --query 'tile watcher' --project LINUX --limit 6 2>&1 | head -30":
                [{"query": "tile watcher", "project": "LINUX"}],
            'cd /legion && timeout 60 dispatch search --query "rule 12.7" ; dispatch read --ref dispatch://A-1':
                [{"query": "rule 12.7", "project": None}],
            "dispatch search --query=eq-form --kind comment --kind ask":
                [{"query": "eq-form", "project": None}],
            "dispatch search --project INFRA --query 'one' && dispatch search --query two":
                [{"query": "one", "project": "INFRA"}, {"query": "two", "project": None}],
            "dispatch search --query 'line one\nline two'":
                [{"query": "line one\nline two", "project": None}],
        }
        for command, want in cases.items():
            with self.subTest(command=command):
                self.assertEqual(search_invocations(command), want)

    def test_searches_that_name_no_asked_text_are_skipped(self):
        for command in (
            'dispatch search --query "$Q"',
            "dispatch search --query `cat q`",
            "dispatch search --query-file q.txt",
            "dispatch search --help",
            "dispatch search --query 'x y' --dry-run",
            "dispatch search --query 'x y' --offset 20",
            "dispatch search --query 'x y' --as-of 2026-12-01T00:00:00Z",
            "dispatch search --query 'unbalanced",
            "dispatch search",
            "echo dispatch search --query 'not run'",
            "grep -n 'dispatch search --query x' notes.md",
        ):
            with self.subTest(command=command):
                self.assertEqual(search_invocations(command), [])


class ReadClicksTest(unittest.TestCase):
    def test_each_read_becomes_a_click(self):
        command = (f"dispatch read --issue BET-613 2>&1 | head; dispatch read --ref dispatch://LINUX-2281/comment/{UUID}; "
                   "dispatch doc-read --issue BET-790 --artifact bet790-reads.py && "
                   "dispatch doc-read --ref dispatch://INFRA-165/artifact/open-items-md; "
                   "dispatch doc-read --issue INFRA-9; dispatch api --path /api/v1/issues/INFRA-12/events")
        self.assertEqual(read_clicks(command), [
            {"type": "issue", "key": "BET-613"},
            {"type": "ref", "key": "LINUX-2281", "ref": f"dispatch://LINUX-2281/comment/{UUID}"},
            {"type": "doc", "key": "BET-790", "artifact": "bet790-reads.py"},
            {"type": "ref", "key": "INFRA-165", "ref": "dispatch://INFRA-165/artifact/open-items-md"},
            {"type": "doc", "key": "INFRA-9", "artifact": None},
            {"type": "api", "key": "INFRA-12"},
        ])

    def test_a_read_with_no_target_is_no_click(self):
        for command in ("dispatch read --help", 'dispatch read --issue "$K"', "dispatch answers", "dispatch read --ref x"):
            with self.subTest(command=command):
                self.assertEqual(read_clicks(command), [])


class ItemKeysTest(unittest.TestCase):
    """Version 1's rules (INFRA-4896 evallib.py click_items and ref_item), so the keys match version 2's."""

    def test_clicks_become_version_ones_item_keys(self):
        results = [
            {"kind": "document", "id": "d-spec", "owner_key": "BET-790", "artifact_slug": "spec", "artifact_name": "spec.md"},
            {"kind": "document", "id": "d-reads", "owner_key": "BET-790", "artifact_slug": "bet790-reads-py",
             "artifact_name": "bet790-reads.py"},
        ]
        clicks = [
            {"type": "issue", "key": "BET-613"},
            {"type": "api", "key": "BET-613"},
            {"type": "ref", "key": "LINUX-2281", "ref": f"dispatch://LINUX-2281/comment/{UUID}"},
            {"type": "ref", "key": "LINUX-2281", "ref": f"dispatch://LINUX-2281/ask/{UUID}"},
            {"type": "ref", "key": "BET-790", "ref": "dispatch://BET-790/spec"},
            {"type": "doc", "key": "BET-790", "artifact": "bet790-reads.py"},
            {"type": "doc", "key": "BET-790", "artifact": None},
            {"type": "doc", "key": "INFRA-9", "artifact": "plan.md"},
            {"type": "ref", "key": "INFRA-3", "ref": "dispatch://INFRA-3"},
        ]
        items, needs = click_items(clicks, results)
        self.assertEqual(items, ["issue:BET-613", f"comment:{UUID}", f"ask:{UUID}", "doc:d-spec", "doc:d-reads",
                                 "docslug:INFRA-9/plan.md", "issue:INFRA-3"])
        self.assertEqual(needs, [{"item": "docslug:INFRA-9/plan.md", "kind": "docslug", "owner_key": "INFRA-9",
                                  "slug": "plan.md"}])
        # With no search results, a document keeps its slug.
        self.assertEqual(click_items([{"type": "doc", "key": "BET-790", "artifact": "spec.md"}], [])[0],
                         ["docslug:BET-790/spec.md"])

    def test_a_persons_link_becomes_version_ones_item_key(self):
        self.assertEqual(ref_item(f"dispatch://LINUX-1564/comment/{UUID}#b-b2"), f"comment:{UUID}")
        self.assertEqual(ref_item("dispatch://INFRA-204"), "issue:INFRA-204")
        self.assertEqual(ref_item("dispatch://INFRA-5540/artifact/plan-md"), "docslug:INFRA-5540/plan-md")
        self.assertEqual(ref_item("dispatch://INFRA-5540/spec"), "docslug:INFRA-5540/spec")
        self.assertIsNone(ref_item("dispatch://INFRA"))
        self.assertIsNone(ref_item("https://example.com"))


def call(session, call_id, at, command, intent="Searching", host="legion-infra"):
    return AgentCall(session_id=session, call_id=call_id, host=host, started_at=at, command=command, intent=intent)


class OpenedNextTest(unittest.TestCase):
    def test_reads_after_the_search_until_the_next_search_or_half_an_hour(self):
        search = call("s1", "c1", "2026-12-01T10:00:00.000Z",
                      "dispatch search --query 'tile watcher'; dispatch read --issue INFRA-1")
        later = [
            Later("c2", "2026-12-01T10:00:30.000Z", "dispatch read --issue INFRA-2"),
            Later("c3", "2026-12-01T10:01:00.000Z", f"dispatch read --ref dispatch://INFRA-2/comment/{UUID}"),
            Later("c4", "2026-12-01T10:02:00.000Z", "dispatch read --issue INFRA-2"),
            Later("c5", "2026-12-01T10:03:00.000Z", "dispatch search --query 'something else'"),
            Later("c6", "2026-12-01T10:04:00.000Z", "dispatch read --issue INFRA-6"),
        ]
        # The read in the search's own command was written before the results came back, so it is
        # not an opened item; reads after the next search belong to that search.
        self.assertEqual(opened_next(search, later), [{"type": "issue", "key": "INFRA-2"},
                                                     {"type": "ref", "key": "INFRA-2",
                                                      "ref": f"dispatch://INFRA-2/comment/{UUID}"}])
        late = [Later("c2", "2026-12-01T10:31:00.000Z", "dispatch read --issue INFRA-2")]
        self.assertEqual(opened_next(search, late), [])


class ChooseCallsTest(unittest.TestCase):
    def setUp(self):
        self.rule = ClassRule.parse(CLASS_RULE)

    def calls(self):
        out = []
        for host in ("legion-infra", "legion-linux", "legion-bet"):
            for n in range(40):
                out.append(call(f"{host}-s{n}", f"{host}-c{n}", "2026-12-01T10:00:00.000Z",
                                f"dispatch search --query 'parcel {host} {n}'", host=host))
            for n in range(6):
                out.append(call(f"{host}-q{n}", f"{host}-qc{n}", "2026-12-01T10:00:00.000Z",
                                f"dispatch search --query 'where is the {host} parcel {n}?'", host=host))
        return out

    def test_choice_is_by_class_and_host_and_by_the_hash_of_each_call(self):
        chosen = choose_calls(self.calls(), self.rule, size=30, class_floor=12, after="2026-11-29T19:44:51Z",
                              leave_out=[])
        by_class = {}
        for picked in chosen:
            by_class.setdefault(classify(picked.query, self.rule), []).append(picked)
        # The question class is small, so its floor takes every one of its 18 queries up to 12.
        self.assertEqual(len(by_class["question"]), 12)
        self.assertEqual(len(chosen), 30)
        self.assertEqual({picked.call.host for picked in by_class["question"]},
                         {"legion-infra", "legion-linux", "legion-bet"})
        # The same calls in another order give the same choice.
        again = choose_calls(list(reversed(self.calls())), self.rule, size=30, class_floor=12,
                             after="2026-11-29T19:44:51Z", leave_out=[])
        self.assertEqual([picked.call.call_id for picked in chosen], [picked.call.call_id for picked in again])

    def test_repeats_and_calls_before_the_freeze_are_not_chosen(self):
        calls = [
            call("s1", "c1", "2026-12-01T10:00:00.000Z", "dispatch search --query 'Tile  Watcher!'"),
            call("s2", "c2", "2026-12-02T10:00:00.000Z", "dispatch search --query 'tile watcher'"),
            call("s3", "c3", "2026-11-29T19:44:51.000Z", "dispatch search --query 'before the freeze'"),
            call("s4", "c4", "2026-12-01T10:00:00.000Z", "dispatch search --query 'refcount put_pwq'"),
            call("s5", "c5", "2026-12-01T10:00:00.000Z", "dispatch search --query 'kept query'"),
        ]
        chosen = choose_calls(calls, self.rule, size=10, class_floor=0, after="2026-11-29T19:44:51Z",
                              leave_out=["Refcount PUT_PWQ"])
        texts = sorted(fold_query(picked.query) for picked in chosen)
        self.assertEqual(texts, ["kept query", "tile watcher"])
        # Of two calls with the same folded text, the one whose call id hashes lowest stands.
        kept = next(picked for picked in chosen if fold_query(picked.query) == "tile watcher")
        self.assertEqual(kept.call.call_id, min(("c1", "c2"), key=lambda c: hashlib.sha256(c.encode()).hexdigest()))


class RowsTest(unittest.TestCase):
    def setUp(self):
        self.rule = ClassRule.parse(CLASS_RULE)

    def test_an_agent_row_carries_its_source_time_and_opened_items(self):
        search = call("s1", "c1", "2026-12-01T10:00:00.250Z", "dispatch search --query 'tile watcher' --project LINUX",
                      intent="Finding the tile watcher")
        chosen = choose_calls([search], self.rule, size=1, class_floor=0, after="2026-11-29T19:44:51Z", leave_out=[])
        later = {"s1": [Later("c2", "2026-12-01T10:00:20.000Z", "dispatch doc-read --issue LINUX-7 --artifact spec.md")]}
        before = {"c1": "I need the watcher's design."}
        [row] = agent_rows(chosen, later, before, self.rule)
        qid = query_id("a", "s1/c1")
        self.assertEqual(qid, "a-" + hashlib.sha256(b"s1/c1").hexdigest()[:16])
        self.assertEqual(row, {
            "id": qid, "part": "a", "text": "tile watcher", "cut": False, "class": classify("tile watcher", self.rule),
            "filters": {"project": "LINUX"}, "caller": "agent", "host": "legion-infra", "held_out": held_out(qid),
            "opened": ["docslug:LINUX-7/spec.md"], "unreadable": [],
            "context": {"text": "Intent: Finding the tile watcher\nBefore the search: I need the watcher's design.",
                        "found": True, "session_id": "s1", "call_id": "c1", "called_at": "2026-12-01T10:00:00.250Z",
                        "matches": 1},
            "asked_at": "2026-12-01T10:00:00.250Z", "source": "transcript call s1/c1",
        })

    def test_people_rows_come_from_their_source_and_name_the_item_meant(self):
        sources = [
            {"source": "dispatch://INFRA-4896/comment/5908a735-0b35-4e51-bae1-9fc4c701c740",
             "asked_at": "2026-11-24T01:20:00Z", "text": "legion daemon answers for the architect",
             "named": ["dispatch://INFRA-204"], "kind": "failed search"},
            {"source": "dispatch://INFRA-4896/ask/31cd6e84-e151-4684-9d88-e3fb5fc8dbc8",
             "asked_at": "2026-11-24T03:36:00Z", "text": "earliest risc-v compatible linux",
             "named": [f"dispatch://LINUX-1564/comment/{UUID}#b-b2"], "kind": "failed search"},
        ]
        rows = people_rows(sources, self.rule)
        self.assertEqual([row["id"] for row in rows],
                         [query_id("p", "5908a735-0b35-4e51-bae1-9fc4c701c740"),
                          query_id("p", "31cd6e84-e151-4684-9d88-e3fb5fc8dbc8")])
        self.assertEqual(rows[0]["named"], ["issue:INFRA-204"])
        self.assertEqual(rows[1]["named"], [f"comment:{UUID}"])
        self.assertEqual({row["part"] for row in rows}, {"b"})
        self.assertEqual(rows[1]["source"], sources[1]["source"])
        self.assertEqual(rows[1]["context"], {"text": "earliest risc-v compatible linux", "found": True,
                                              "source": sources[1]["source"]})
        for bad in ({**sources[0], "named": []}, {**sources[0], "named": ["https://x"]}, {**sources[0], "source": "x"}):
            with self.subTest(bad=json.dumps(bad)), self.assertRaises(ValueError):
                people_rows([bad], self.rule)


class TranscriptStoreTest(unittest.TestCase):
    """The store reads tq's JSON rows, writes times in UTC with a T and a Z, and keeps each call's
    latest thinking before it."""

    def store(self, answers):
        self.sqls = []

        class Done:
            def __init__(self, stdout, returncode=0):
                self.stdout, self.stderr, self.returncode = stdout, "boom", returncode

        def run(argv, **_):
            self.assertEqual(argv[:2], ["tq", "sql"])
            self.sqls.append(argv[2])
            for prefix, rows in answers.items():
                if argv[2].startswith(prefix):
                    return Done("".join(json.dumps(row) + "\n" for row in rows))
            return Done("", 2)

        return TranscriptStore(run=run)

    def test_searches_later_calls_and_thinking_before(self):
        store = self.store({
            "SELECT session_id, call_id, host": [{"session_id": "s1", "call_id": "c1", "host": "h",
                                                  "at": "2026-12-01 10:00:00.250", "command": "dispatch search --query x",
                                                  "intent": "Finding x"}],
            "SELECT session_id, call_id, toString": [{"session_id": "s1", "call_id": "c2",
                                                      "at": "2026-12-01 10:00:20.000",
                                                      "command": "dispatch read --issue A-1"}],
            "SELECT session_id, toString(ts)": [
                {"session_id": "s1", "at": "2026-12-01 09:59:00.000", "text": "older"},
                {"session_id": "s1", "at": "2026-12-01 10:00:00.100", "text": "  latest before  "},
                {"session_id": "s1", "at": "2026-12-01 10:00:01.000", "text": "after the call"},
            ],
        })
        [found] = store.searches("2026-11-29T19:44:51Z")
        self.assertEqual(found, AgentCall("s1", "c1", "h", "2026-12-01T10:00:00.250Z", "dispatch search --query x",
                                          "Finding x"))
        self.assertIn("parseDateTime64BestEffort('2026-11-29T19:44:51Z', 3, 'UTC')", self.sqls[0])
        # Each time column is read under another name, so the filter compares the column itself.
        self.assertIn("toString(started_at) AS at", self.sqls[0])
        chosen = [Chosen(found, "x", None)]
        self.assertEqual(store.later(chosen),
                         {"s1": [Later("c2", "2026-12-01T10:00:20.000Z", "dispatch read --issue A-1")]})
        self.assertIn("session_id = 's1' AND started_at BETWEEN", self.sqls[1])
        self.assertEqual(store.before(chosen), {"c1": "latest before"})
        with self.assertRaises(ValueError):
            store.searches("2026-11-29'; DROP")
        with self.assertRaisesRegex(RuntimeError, "tq sql exited 2"):
            self.store({}).searches("2026-11-29T19:44:51Z")


class FreezeTest(unittest.TestCase):
    """The freeze resolves document slugs, pools each query's top 10 of both searches with its opened
    or named items, and writes the graded rows a set reader accepts."""

    def setUp(self):
        self.rule = ClassRule.parse(CLASS_RULE)

    def test_pool_search_replays_author_and_since(self):
        from urllib.parse import parse_qs, urlsplit
        from quality_sample import _search_hits

        class Client:
            def __init__(self):
                self.queries = []

            def get(self, path):
                self.queries.append(parse_qs(urlsplit(path).query))
                return {"results": []}

        client = Client()
        author = {"id": "A", "text": "parcel", "filters": {"project": "ACME", "author": "sami@theorem.dev"}}
        since = {"id": "B", "text": "parcel", "filters": {"since": "2026-12-17T08:00:00Z"}}
        for row in (author, since):
            for keywords in (False, True):
                self.assertEqual(_search_hits(client, row, keywords), ([], None))
        self.assertEqual(client.queries, [
            {"q": ["parcel"], "limit": ["10"], "project": ["ACME"], "author": ["sami@theorem.dev"]},
            {"q": ["parcel"], "limit": ["10"], "project": ["ACME"], "author": ["sami@theorem.dev"],
             "keywords_only": ["true"]},
            {"q": ["parcel"], "limit": ["10"], "since": ["2026-12-17T08:00:00Z"]},
            {"q": ["parcel"], "limit": ["10"], "since": ["2026-12-17T08:00:00Z"], "keywords_only": ["true"]},
        ])


    def test_document_slugs_resolve_against_their_owners_documents(self):
        listings = {"ACME-7": [{"id": "d1", "kind": "doc", "slug": "spec", "name": "spec.md"},
                               {"id": "d2", "kind": "doc", "slug": "notes-md", "name": "notes.md"},
                               {"id": "f1", "kind": "file", "slug": "data-json", "name": "data.json"}]}
        self.assertEqual(resolve_docslugs(["docslug:ACME-7/spec.md", "docslug:ACME-7/notes.md", "docslug:ACME-7/data.json",
                                           "docslug:ACME-9/spec", "issue:ACME-7"], listings),
                         {"docslug:ACME-7/spec.md": "doc:d1", "docslug:ACME-7/notes.md": "doc:d2"})

    def test_pool_and_rows(self):
        agent_row = agent_rows(choose_calls(
            [call("s1", "c1", "2026-12-01T10:00:00.000Z", "dispatch search --query 'parcel label'")], self.rule,
            size=1, class_floor=0, after="2026-11-29T19:44:51Z", leave_out=[]),
            {"s1": [Later("c2", "2026-12-01T10:00:10.000Z", "dispatch doc-read --issue ACME-7 --artifact spec.md"),
                    Later("c3", "2026-12-01T10:00:20.000Z", "dispatch doc-read --issue ACME-8 --artifact gone.md")]},
            {}, self.rule)[0]

        def hit(kind, item_id, rank):
            return {"kind": kind, "id": item_id, "rank": rank, "block_id": None}

        doc = "00000000-0000-4000-8000-0000000000d1"
        full = [hit("issue", f"ACME-{n}", n) for n in range(1, 13)]
        keywords = [hit("comment", UUID, 1), hit("issue", "ACME-1", 2)]
        resolved = {"docslug:ACME-7/spec.md": f"doc:{doc}"}
        candidates = pool_candidates(agent_row, full, keywords, resolved)
        # The top 10 of each search, then the opened items, each once.
        self.assertEqual(list(candidates), [f"issue:ACME-{n}" for n in range(1, 11)] + [f"comment:{UUID}", f"doc:{doc}",
                                                                                         "docslug:ACME-8/gone.md"])
        grades = {"issue:ACME-1": 3, "issue:ACME-2": 0, f"comment:{UUID}": 1, f"doc:{doc}": 2}
        [row] = frozen_rows([agent_row], {agent_row["id"]: candidates}, {agent_row["id"]: grades}, resolved)
        self.assertEqual(row["pool"], {"issue:ACME-1": 3, "issue:ACME-2": 0, f"comment:{UUID}": 1, f"doc:{doc}": 2})
        self.assertEqual(row["opened"], [f"doc:{doc}", "docslug:ACME-8/gone.md"])
        # An opened item the judge could not read is listed as unreadable; an ungraded search hit is left out.
        self.assertEqual(row["unreadable"], ["docslug:ACME-8/gone.md"])
        header = freeze_header(CLASS_RULE, "2026-12-20T00:00:00Z", prompt_hash="6288ad93f06f",
                               based_on_sha256="ab" * 32)
        data = gzip.compress("".join(json.dumps(line) + "\n" for line in [{"meta": header}, row]).encode())
        query_set = read_set(data, "ACME-1")
        self.assertEqual(query_set.version, 3)
        self.assertEqual(query_set.queries[0].asked_at, "2026-12-01T10:00:00.000Z")
        self.assertEqual(header["judge_prompt_hash"], "6288ad93f06f")

    def test_unresolved_document_slug_is_not_sent_to_judge(self):
        from quality_sample import judge_candidates

        candidates = {"a1": {"issue:ACME-1": {"kind": "issue", "id": "ACME-1"},
                             "docslug:JASON-15/trials-html": None,
                             f"doc:{UUID}": None}}
        pairs = judge_candidates(candidates)
        self.assertEqual(pairs, {("a1", "issue:ACME-1"): {"kind": "issue", "id": "ACME-1"},
                                 ("a1", f"doc:{UUID}"): None})
        row = {"id": "a1", "part": "a", "text": "x", "source": "test",
               "opened": ["docslug:JASON-15/trials-html", f"doc:{UUID}"]}
        [frozen] = frozen_rows([row], candidates, {"a1": {f"doc:{UUID}": 2}}, {})
        self.assertEqual(frozen["unreadable"], ["docslug:JASON-15/trials-html"])
        self.assertEqual(frozen["pool"], {f"doc:{UUID}": 2})


    def test_a_part_c_row_gains_its_context(self):
        row = {"id": "r1", "part": "c", "text": "parcel label", "cut": False, "class": "short", "filters": {},
               "caller": "person", "held_out": False, "unreadable": [], "opened": ["issue:ACME-1"],
               "asked_at": "2026-12-01T10:00:00Z", "source": "search record r1"}
        [frozen] = frozen_rows([row], {"r1": {"issue:ACME-1": None}}, {"r1": {"issue:ACME-1": 3}}, {})
        self.assertEqual(frozen["context"], {"text": "parcel label", "found": True, "source": "search record r1"})
        self.assertEqual(frozen["pool"], {"issue:ACME-1": 3})

    def test_freeze_checkpoints_both_judges_and_writes_the_readable_sample(self):
        from quality_judge import JudgePrompt, sample_grades
        from quality_sample import freeze
        from quality_set_test import data, header

        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            prompt = JudgePrompt("system", "{query}|{project}|{context}|{item_text}")
            row = {"id": "q1", "part": "a", "text": "parcel", "cut": False, "class": "short",
                   "filters": {}, "caller": "agent", "host": "host", "held_out": held_out("q1"),
                   "opened": [], "unreadable": [], "asked_at": "2026-12-01T10:00:00Z", "source": "test",
                   "context": {"text": "parcel", "found": True, "session_id": "s", "call_id": "c",
                               "called_at": "2026-12-01T10:00:00Z", "matches": 1}}
            draft = root / "draft.jsonl"
            draft.write_text(json.dumps(row) + "\n", encoding="utf-8")
            pool = root / "pool.json"
            pool.write_text(json.dumps({"failed": 0, "candidates": {"q1": [
                [f"issue:ACME-{n}", None] for n in range(1, 211)]}}), encoding="utf-8")
            record = root / "record.json"
            record.write_text(json.dumps({"reason": "replayed", "records": ["q1"]}), encoding="utf-8")
            args = SimpleNamespace(draft=[str(draft)], based_on=2, prompt_hash=prompt.hash, pool_file=str(pool),
                                   pool_record=str(record), model_under_test=(), gateway_url=None,
                                   gateway_key_env="TEST_KEY", workers=2, pace=0, checkpoint=str(root / "grades.sqlite"),
                                   out=str(root / "set.gz"), sample_out=str(root / "sample.jsonl"), upload=False)

            class Artifacts:
                files = {"set-v2.jsonl.gz": "set-v2-jsonl-gz"}

                def __init__(self, *args):
                    pass

                def read_file(self, name):
                    return data(meta=header(2))

            class Items:
                def __init__(self, *args):
                    pass

                def text(self, key, block_id=None, snippet=None):
                    return key

            calls = []

            def grade(judge, filled, url, key):
                calls.append((judge.model, filled))
                return {"grade": int(filled.rsplit("-", 1)[1]) % 4}, 1

            setup = SimpleNamespace(set_judge=True, prompt=prompt, model="claude-opus-5-5",
                                    second_model="openai/gpt-6.2-sol", gateway=SimpleNamespace(url="x", key="x"),
                                    workers=2)
            with patch("quality_sample.REFERENCE_SET_ISSUE", "ACME-1"), \
                    patch("quality_sample.ReadOnlyDispatch"), patch("quality_sample.SetArtifacts", Artifacts), \
                    patch("quality_sample.ItemReads", Items), patch("quality_sample.check_judging", return_value=setup), \
                    patch("quality_freeze_judge._gateway_grade", side_effect=grade):
                freeze(args)
                self.assertEqual(len(calls), 410)
                frozen = read_set((root / "set.gz").read_bytes(), "ACME-1")
                self.assertEqual(frozen.meta["pool_replay"], {"reason": "replayed", "records": ["q1"]})
                self.assertEqual(len(frozen.queries[0].pool), 210)
                model, sample = sample_grades((root / "sample.jsonl").read_bytes(), query_set=frozen)
                self.assertEqual(model, "openai/gpt-6.2-sol")
                self.assertEqual(len(sample), 200)
                freeze(args)
                self.assertEqual(len(calls), 410, "rerun must reuse every exact-input judgment")


if __name__ == "__main__":
    unittest.main()
