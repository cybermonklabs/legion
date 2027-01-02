"""What the scorer takes from Dispatch: a set issue's artifacts, and the owner and text of each item."""

import re
import tempfile
import unittest
from urllib.parse import parse_qsl, urlencode, urlsplit

from dispatch_read import _CLI_QUERY_KEYS, DispatchRefused, program_wrong
from quality_dispatch import ItemReads, SetArtifacts, reference_tree, require_issue
from quality_gate import GATE_RECORD, gate_history
from quality_set import SetRefused
from quality_set_test import ISSUE
from stand_in_dispatch import V2Reads, file_id, file_path, file_row

RECORD = "gate-record.json"
SLUG = "gate-record-json"
AT = "2026-11-01T00:00:00Z"


class SetArtifactsTest(unittest.TestCase):
    def test_an_artifact_past_the_first_page_is_found(self):
        rows = [file_row(ISSUE, f"answers-{number}") for number in range(200)]
        client = V2Reads({f"/api/v2/issues/{ISSUE}/artifacts": [
            *rows, file_row(ISSUE, SLUG, name=RECORD), {"kind": "doc", "name": "rubric.md", "id": "rubric"}],
            file_path(ISSUE, SLUG): b"{}", "/api/v2/artifacts/rubric": {"markdown": "The rubric."}})
        artifacts = SetArtifacts(ISSUE, client)
        self.assertEqual(artifacts.read_file(artifacts.files[RECORD]), b"{}")
        self.assertEqual(artifacts.read_document("rubric.md"), "The rubric.")

    def test_versions_and_the_upload_token_stop_at_the_version_listed_at_construction(self):
        versions = [{"number": number, "token": f"token-{number}"} for number in range(1, 203)]
        client = V2Reads({f"/api/v2/issues/{ISSUE}/artifacts": [file_row(ISSUE, SLUG, name=RECORD, version=201)],
                          f"/api/v2/artifacts/{file_id(ISSUE, SLUG)}/versions": versions,
                          file_path(ISSUE, SLUG, 201): b"the listed version"})
        artifacts = SetArtifacts(ISSUE, client)
        self.assertEqual([version["number"] for version in artifacts.file_versions(RECORD)], list(range(1, 202)))
        self.assertEqual(artifacts.read_judgments(RECORD), (b"the listed version", "token-201"))

    def test_a_file_with_no_version_or_no_row_has_no_token(self):
        client = V2Reads({f"/api/v2/issues/{ISSUE}/artifacts": [
            file_row(ISSUE, SLUG, name=RECORD) | {"latest_version": None, "version_count": 0}]})
        artifacts = SetArtifacts(ISSUE, client)
        for name in (RECORD, "absent.json"):
            with self.subTest(name=name):
                self.assertEqual(artifacts.read_judgments(name), (b"", None))
                self.assertIsNone(artifacts.file_token(name))
                self.assertFalse(artifacts.file_versions(name))

    def test_a_file_whose_history_lacks_its_listed_version_is_refused(self):
        for held in ([], [{"number": 1, "token": "token-1"}]):
            client = V2Reads({f"/api/v2/issues/{ISSUE}/artifacts": [file_row(ISSUE, SLUG, name=GATE_RECORD, version=2)],
                              f"/api/v2/artifacts/{file_id(ISSUE, SLUG)}/versions": held,
                              file_path(ISSUE, SLUG, 1): b'{"kind": "gate", "aimed_classes": []}',
                              file_path(ISSUE, SLUG, 2): b"{}"})
            for read in (gate_history, lambda artifacts: artifacts.file_token(GATE_RECORD),
                         lambda artifacts: artifacts.read_judgments(GATE_RECORD)):
                with self.subTest(held=held), self.assertRaisesRegex(SetRefused, "is listed at version 2"):
                    read(SetArtifacts(ISSUE, client))


class RouteOfAnotherBuild(V2Reads):
    """A server whose build serves none of the item routes."""

    def _read(self, target):
        raise DispatchRefused(404, "no route serves the path", "NO_ROUTE")


class WholeIssues(V2Reads):
    """A server that answers each issue whole, as a read with no exclude= is answered."""

    def _read(self, target):
        parts = urlsplit(target)
        kept = [(name, value) for name, value in parse_qsl(parts.query) if name != "exclude"]
        return super()._read(parts.path + (f"?{urlencode(kept, safe=',')}" if kept else ""))


class ItemReadsTest(unittest.TestCase):
    def reads(self, client):
        return ItemReads(client, self.enterContext(tempfile.TemporaryDirectory()))

    def test_every_issue_read_leaves_out_the_artifacts_and_the_answers_used_stay_the_same(self):
        person = {"kind": "user", "id": "someone"}
        files = [{"kind": "doc", "id": "spec", "name": "spec.md"}, {"kind": "file", "id": "f", "name": "a.gz"}]
        table = {
            "/api/v2/issues/ACME-1": {"key": "ACME-1", "status": "todo", "title": "Parcel label",
                                      "primary_artifact_id": "spec", "created_at": AT, "artifacts": files,
                                      "children": [{"key": "ACME-2"}]},
            "/api/v2/issues/ACME-2": {"key": "ACME-2", "status": "done", "title": "Parcel box",
                                      "primary_artifact_id": "", "created_at": AT, "artifacts": [], "children": []},
            "/api/v2/artifacts/spec": {"kind": "doc", "name": "spec.md", "issue_key": "ACME-1", "project": "ACME",
                                       "created_at": AT, "version": 1, "markdown": "The spec."},
            "/api/v2/comments/c-1": {"id": "c-1", "issue_key": "ACME-2", "author": person, "body": "The comment.",
                                     "created_at": AT, "replies": []},
        }
        keys = ("issue:ACME-1", "issue:ACME-2", "doc:spec", "comment:c-1")
        excluding, whole = V2Reads(table), WholeIssues(table)
        answers = []
        for client in (excluding, whole):
            items = self.reads(client)
            require_issue(client, "ACME-2")
            answers.append(([(items.gone(key), items.metadata(key), items.text(key)) for key in keys],
                            reference_tree(client, "ACME-1")))
        self.assertEqual(answers[0], answers[1])
        items_read, _ = answers[0]
        self.assertEqual(items_read[0][2],
                         "Issue ACME-1 [todo]: Parcel label\nIts primary document (start):\nThe spec.")
        issue_reads = [parts for parts in map(urlsplit, excluding.targets)
                       if re.fullmatch(r"/api/v2/issues/[^/]+", parts.path)]
        self.assertEqual([("exclude", "artifacts") in parse_qsl(parts.query) for parts in issue_reads], [True] * 5)
        for target in excluding.targets:
            self.assertLessEqual({name for name, _ in parse_qsl(urlsplit(target).query)}, _CLI_QUERY_KEYS, target)
        self.assertNotIn("artifacts", V2Reads(table).get("/api/v2/issues/ACME-1?exclude=artifacts"))
        self.assertEqual(WholeIssues(table).get("/api/v2/issues/ACME-1?exclude=artifacts")["artifacts"], files)

    def test_each_kind_of_item_is_read_with_its_owner_and_its_text(self):
        person = {"kind": "user", "id": "someone"}
        root = {"id": "m-1", "issue_key": "ACME-1", "author": person, "body": "The root.", "created_at": AT}
        reply = root | {"id": "m-2", "body": "The reply.", "in_reply_to": "m-1"}
        client = V2Reads({
            "/api/v2/issues/ACME-1": {"key": "ACME-1", "status": "todo", "title": "Parcel label",
                                      "primary_artifact_id": "spec", "created_at": AT},
            "/api/v2/artifacts/spec": {"kind": "doc", "name": "spec.md", "issue_key": "ACME-1", "project": "ACME",
                                       "created_at": AT, "version": 1, "markdown": "The spec."},
            "/api/v2/artifacts/plan": {"kind": "doc", "name": "plan.md", "issue_key": None, "project": "ACME",
                                       "created_at": AT, "version": 1, "markdown": "The plan."},
            "/api/v2/comments/c-1": {"id": "c-1", "issue_key": None, "artifact_id": "plan", "author": person,
                                     "body": "The comment.", "created_at": AT, "replies": []},
            "/api/v2/messages/m-1": root | {"replies": [reply]},
            "/api/v2/messages/m-2": root | {"replies": [reply]},
            "/api/v2/asks/a-1": {"id": "a-1", "issue_key": "ACME-1", "created_at": AT, "state": "answered",
                                 "question": "Which label?", "options": [{"id": "x", "label": "Blue"}],
                                 "answer": {"selected": ["x"], "text": "the blue one"}},
        })
        items = self.reads(client)
        issue = "issue ACME-1 [todo]: Parcel label"
        for key, owner, text in (
            ("issue:ACME-1", "ACME-1", "Issue ACME-1 [todo]: Parcel label\nIts primary document (start):\nThe spec."),
            ("doc:spec", "ACME-1", f"Document spec.md of {issue}\nSearch snippet: \n"
                                   "Text around the matched block:\nThe spec."),
            ("doc:plan", "ACME", "Project document plan.md of project ACME\nSearch snippet: \n"
                                 "Text around the matched block:\nThe plan."),
            ("comment:c-1", "ACME", "Comment on project ACME\nAuthor kind: user\nThe comment."),
            ("message:m-1", "ACME-1", f"Message on {issue}\nAuthor kind: user\nThe root."),
            ("message:m-2", "ACME-1", f"Message on {issue}\nAuthor kind: user\nThe reply."),
            ("ask:a-1", "ACME-1", f"Ask on {issue}\nState: answered\nQuestion: Which label?\nOptions:\nx: Blue\n"
                                  "Latest answer: x the blue one"),
        ):
            with self.subTest(key=key):
                metadata = items.metadata(key)
                self.assertEqual((metadata.owner, metadata.created_at), (owner, AT))
                self.assertEqual(items.text(key), text)

    def test_an_item_dispatch_does_not_hold_has_no_owner_and_no_text(self):
        items = self.reads(V2Reads())
        for key in ("issue:ACME-1", "doc:plan", "comment:c-1", "message:m-1", "ask:a-1"):
            with self.subTest(key=key):
                self.assertIsNone(items.metadata(key).owner)
                self.assertIsNone(items.text(key))

    def test_a_route_the_server_lacks_is_never_a_missing_item(self):
        client = RouteOfAnotherBuild()
        items = self.reads(client)
        for read in (lambda: items.metadata("doc:plan"), lambda: items.text("doc:plan"),
                     lambda: require_issue(client, "ACME-1"), lambda: SetArtifacts(ISSUE, client)):
            with self.assertRaises(DispatchRefused) as refused:
                read()
            self.assertTrue(program_wrong(refused.exception))
        with self.assertRaisesRegex(SetRefused, "ACME-1: no such issue"):
            require_issue(V2Reads(), "ACME-1")

    def test_the_text_of_an_image_is_refused_by_name(self):
        items = self.reads(V2Reads({"/api/v2/artifacts/diagram": {
            "kind": "image", "name": "diagram.png", "issue_key": None, "project": "ACME", "created_at": AT}}))
        with self.assertRaisesRegex(SetRefused, "doc:diagram"):
            items.text("doc:diagram")

    def test_a_reference_tree_holds_every_descendant(self):
        client = V2Reads({"/api/v2/issues/ACME-1": {"children": [{"key": "ACME-2"}, {"key": "ACME-3"}]},
                          "/api/v2/issues/ACME-2": {"children": [{"key": "ACME-4"}]},
                          "/api/v2/issues/ACME-3": {"children": []}, "/api/v2/issues/ACME-4": {"children": None}})
        self.assertEqual(reference_tree(client, "ACME-1"), {"ACME-1", "ACME-2", "ACME-3", "ACME-4"})


if __name__ == "__main__":
    unittest.main()
