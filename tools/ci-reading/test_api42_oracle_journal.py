"""Tests first for API42 journal verification, census and finalization.

The catalogue test executes journal-format rows 03 through 72 exactly once,
with their declared adapters and every declared component. ``kernel.run_case``
compares the complete outcome, ordered reasons, item states, registered
observation projection and any applicable private receipt after execution.
Rows 01 and 02 belong to FieldSchemaCases, not this helper.

Class inventory:
* K22: numeric oldest-live-target order, per-invocation archive/fallback bounds,
  verified-job reuse and no total target cap.
* K23: permanent T1 failure does not stop T2/T3. Terminal UNKNOWN requires every
  target AND every census cause. Operational cursor and seeded unread differ.
* K24: one first-verifier fence, B0, pre-root/unreported/old-run attempts and
  independently justified verifier exclusions.
* K25: invalidate before a paid refetch, reopen explicitly, retain paid rows,
  and establish a new first verifier and census.
* K26: three or more successful progress runs are not failures. Failure counts
  belong to a cause and distinct same-mode served pairs, not to an acquisition.
* K27: other-mode/no-work/pause/nonattempt events give no failure credit.
  Data-closed journal work stays partial with the specific unread reason.
* K28: retain independently proved R7 bytes/result without granting R5 credit.

The additional vectors call pure helpers on native schema objects. Their
precondition is prior source/call/served-run validation, not mere schema
acceptance. They do not add an operation_input variant or public protocol flag.
The catalogue cases exercise that validation, including negative controls.
"""

from collections import Counter
from copy import deepcopy
import unittest

from api42_oracle import kernel


class _PublicDocument:
    """Expose the documented Document API, without its private member path."""

    __slots__ = ("document_id", "role", "schema_uri", "raw", "json", "defect")

    def __init__(self, document):
        self.document_id = document.document_id
        self.role = document.role
        self.schema_uri = document.schema_uri
        self.raw = document.raw
        self.json = document.json
        self.defect = document.defect


class _PublicInputs:
    """Keep handlers inside CaseInputs' documented evidence capabilities."""

    __slots__ = (
        "operation", "components", "documents", "schemas", "read_bound",
        "resolve_evidence", "schema_checks",
    )

    def __init__(self, inputs):
        self.operation = inputs.operation
        self.components = inputs.components
        self.documents = tuple(_PublicDocument(document) for document in inputs.documents)
        self.schemas = inputs.schemas
        self.read_bound = inputs.read_bound
        self.resolve_evidence = inputs.resolve_evidence
        self.schema_checks = inputs.schema_checks

    def with_role(self, role):
        return tuple(document for document in self.documents if document.role == role)

    def document(self, document_id):
        for document in self.documents:
            if document.document_id == document_id:
                return document
        raise KeyError(document_id)


def _execute_public_inputs(inputs, component):
    public = _PublicInputs(inputs)
    handler = kernel.REGISTRY.select(public)
    return handler.function(public, component)


class JournalOracleTests(unittest.TestCase):
    """The public test owner imports this class after defining its helpers."""

    def setUp(self):
        # Import lazily: test_protocol_catalogue owns public discovery and will
        # import this class. Its fixture helper must exist before we use it.
        from test_protocol_catalogue import _neutral_catalogue

        cls = type(self)
        if not hasattr(cls, "bundle"):
            cls.bundle = kernel.Bundle(_neutral_catalogue(self))
        self.assertEqual(self.bundle.digest_failures, ())
        kernel.load_operation_modules()

    def _loaded(self, number):
        prefix = f"c42-journal-format-{number:02d}-"
        rows = [row for row in self.bundle.cases if row.case_id.startswith(prefix)]
        self.assertEqual(len(rows), 1, prefix)
        return self.bundle.load_case(rows[0])

    def _native(self, number, role, run_id=None):
        documents = self._loaded(number).inputs.with_role(role)
        values = [document.json() for document in documents]
        if run_id is not None:
            key = "verifier" if role == "verification_part" else "produced_by"
            values = [value for value in values if value[key]["run"]["run_id"] == run_id]
        self.assertEqual(len(values), 1, (number, role, run_id))
        return deepcopy(values[0])

    def _assert_native(self, value, schema):
        error = self.bundle.schemas.first_error(value, kernel.SCHEMA_BASE + schema)
        self.assertIsNone(error, str(error))

    def test_k22_k28_all_70_catalogue_cases(self):
        inventory = self.bundle.parse_bound("journal-format-cases.json")["cases"]
        selected = [row for row in inventory if row["operation"] != "field_schema"]
        numbers = [int(row["case_id"].split("-")[3]) for row in selected]
        self.assertEqual(numbers, list(range(3, 73)))
        self.assertEqual(Counter(row["operation"] for row in selected),
                         {"journal_progress": 69, "weekly_completion": 1})
        rows = [row for row in self.bundle.cases
                if row.case_id.startswith("c42-journal-format-") and row.operation != "field_schema"]
        self.assertEqual(
            [(row.case_id, row.operation, list(row.components)) for row in rows],
            [(row["case_id"], row["operation"], row["components"]) for row in selected],
        )
        pairs = [(row.case_id, component) for row in rows for component in row.components]
        self.assertEqual(len(pairs), 271)
        self.assertEqual(len(set(pairs)), 271)

        # No answer, wrapper metadata, Bundle or private Document path reaches
        # selection or execution. The kernel still does the full comparison.
        registry = kernel.OperationRegistry()
        for operation in ("journal_progress", "weekly_completion"):
            registry.register(operation, "journal-public-inputs")(_execute_public_inputs)
        for row in rows:
            with self.subTest(case_id=row.case_id, components=row.components):
                run = kernel.run_case(self.bundle, row, registry)
                self.assertEqual(run.status, "PASS", f"{run.status}: {run.detail}")

    def test_k22_numeric_target_order_has_no_total_cap(self):
        from api42_oracle import journal

        # select_target consumes already validated native Target rows. Proof
        # admission and failure counting remain the catalogue handler's job.
        template = self._native(16, "verification_part", "300")["targets"][1]
        targets = []
        identities = [("2", 10), ("10", 1), ("2", 2),
                      ("9007199254740993", 1), ("9007199254740992", 1)]
        identities += [(str(number), 1) for number in range(1000, 1128)]
        for run_id, attempt in reversed(identities):
            target = deepcopy(template)
            target["target"] = {"run_id": run_id, "run_attempt": attempt}
            self._assert_native(target, "verification-part.schema.json#/$defs/Target")
            targets.append(target)
        before = deepcopy(targets)
        wanted = [{"run_id": run_id, "run_attempt": attempt}
                  for run_id, attempt in sorted(identities, key=lambda pair: (int(pair[0]), pair[1]))]
        visited = []
        for identity in wanted:
            with self.subTest(target=identity):
                before_selection = deepcopy(targets)
                selected = journal.select_target(targets)
                self.assertEqual(targets, before_selection)
                self.assertEqual(selected, identity)
                visited.append(deepcopy(selected))
                chosen = next(target for target in targets if target["target"] == identity)
                chosen["state"] = "verified"
        self.assertEqual(visited, wanted)
        self.assertIsNone(journal.select_target(targets))
        self.assertEqual([target["target"] for target in targets],
                         [target["target"] for target in before])
        self.assertTrue(all(target["attempts"] == original["attempts"]
                            for target, original in zip(targets, before)))

        # A verified target and a terminal-unresolved target both leave the
        # work queue, but terminal-unresolved is never completion credit.
        targets[0]["state"] = "terminal_unresolved"
        self.assertIsNone(journal.select_target(targets))
        self.assertIsNone(journal.select_target([]))

    def test_k23_terminal_unknown_requires_every_target_and_cause(self):
        from api42_oracle import journal

        part = self._native(16, "verification_part", "303")
        census = self._native(16, "census_proof")
        targets, causes = part["targets"], census["causes"]
        self.assertIs(journal.terminal_unknown(targets, causes), True)
        self.assertIsNone(journal.select_target(targets))
        before = deepcopy((targets, causes))

        # Each possible position is live in turn. An any(target terminal)
        # predicate, or a predicate that ignores causes, must fail these rows.
        for index in range(len(targets)):
            live = deepcopy(targets)
            live[index]["state"] = "pending"
            live[index]["attempts"] = []
            live[index]["pending_jobs"] = deepcopy(live[index]["relevant_jobs"])
            live[index]["verified_jobs"] = []
            self._assert_native(live[index], "verification-part.schema.json#/$defs/Target")
            with self.subTest(live_target=index):
                self.assertIs(journal.terminal_unknown(live, causes), False)
                self.assertEqual(journal.select_target(live), live[index]["target"])
        live_cause = deepcopy(causes[0])
        live_cause["state"] = "pending"
        live_cause["attempts"] = live_cause["attempts"][:1]
        self._assert_native(live_cause, "census-proof.schema.json#/$defs/Cause")
        self.assertIs(journal.terminal_unknown(targets, [live_cause]), False)
        self.assertIs(journal.terminal_unknown([], [live_cause]), False)

        closed_cause = deepcopy(causes[0])
        closed_cause["state"] = "closed"
        self.assertIs(journal.terminal_unknown(targets, [closed_cause]), True)
        verified = [deepcopy(target) for target in targets[1:]]
        self.assertIs(journal.terminal_unknown(verified, [closed_cause]), False)
        self.assertIs(journal.terminal_unknown(verified, causes), True)
        self.assertIs(journal.terminal_unknown([], causes), True)
        self.assertIs(journal.terminal_unknown([], []), False)
        self.assertEqual((targets, causes), before)

    def test_k26_progress_and_failures_stay_distinct_and_cause_local(self):
        from api42_oracle import journal

        progress_census = self._native(39, "census_proof", "303")
        failure_census = self._native(16, "census_proof")
        advancing = progress_census["causes"][0]
        failed = failure_census["causes"][0]
        for length in (1, 2, 3, 4):
            cause = deepcopy(advancing)
            cause["attempts"] = cause["attempts"][:length]
            self._assert_native(cause, "census-proof.schema.json#/$defs/Cause")
            with self.subTest(progress_runs=length):
                self.assertEqual(journal.cause_attempt_counts(cause, "seeded"), ([], length))
        repeated_progress = deepcopy(advancing)
        repeated_progress["attempts"] = [deepcopy(advancing["attempts"][0])] * 3
        self.assertEqual(journal.cause_attempt_counts(repeated_progress, "seeded"), ([], 1))

        failures = [{"run_id": "300", "run_attempt": 1},
                    {"run_id": "301", "run_attempt": 1}]
        self.assertEqual(journal.cause_attempt_counts(failed, "seeded"), (failures, 0))
        duplicate = deepcopy(failed)
        duplicate["attempts"] = [deepcopy(failed["attempts"][0])] * 3
        self.assertEqual(journal.cause_attempt_counts(duplicate, "seeded"), (failures[:1], 0))
        self.assertEqual(journal.cause_attempt_counts(failed, "operational"), ([], 0))

        # This is a pure reduction AFTER eligibility/source adjudication.
        # Actual pause/no-work/scheduled-rerun eligibility is tested by cases
        # 09-11, 18-23 and 41, not by invented fields on CauseAttempt.
        a = deepcopy(advancing)
        a["attempts"] = [deepcopy(failed["attempts"][0]), deepcopy(advancing["attempts"][1])]
        a["state"] = "closed"
        b = deepcopy(failed)
        b["attempts"] = [deepcopy(failed["attempts"][1])]
        b["state"] = "pending"
        self.assertNotEqual(a["cause_digest"], b["cause_digest"])
        before = deepcopy((a, b))
        self.assertEqual(journal.cause_attempt_counts(a, "seeded"), (failures[:1], 1))
        self.assertEqual(journal.cause_attempt_counts(b, "seeded"), (failures[1:], 0))
        self.assertEqual(journal.cause_attempt_counts(a, "seeded"), (failures[:1], 1))
        self.assertEqual((a, b), before)
        empty = deepcopy(b)
        empty["attempts"] = []
        self.assertEqual(journal.cause_attempt_counts(empty, "seeded"), ([], 0))

    def test_k27_data_closed_journal_work_preserves_partial_and_unread_reason(self):
        from api42_oracle import journal

        report = self._loaded(16).inputs.document("report-303-1").json()
        template = deepcopy(report["items"][0])
        rows = [
            ("open", None, "failed"),
            ("open", "failed", "failed"),
            ("open", "budget_paused", "budget_paused"),
            ("open", "timeout", "timeout"),
            ("open", "cancelled", "cancelled"),
            ("terminal_unknown", None, "failed"),
            ("terminal_unknown", "failed", "failed"),
        ]
        for journal_state, original_reason, expected_reason in rows:
            entry = deepcopy(template)
            entry["unread_reason"] = original_reason
            self._assert_native(entry, "wire-forms.schema.json#/$defs/InventoryReportEntry")
            before = deepcopy(entry)
            expected = deepcopy(entry)
            expected["state"] = "partial"
            expected["slices"][0]["state"] = "pending"
            expected["unread_reason"] = expected_reason
            expected["inventory"]["request_journal_complete"] = False
            with self.subTest(journal_state=journal_state, unread_reason=original_reason):
                projected = journal.project_entry(entry, journal_state)
                self.assertEqual(projected, expected)
                self._assert_native(projected, "wire-forms.schema.json#/$defs/InventoryReportEntry")
                self.assertEqual(entry, before)

        entry = deepcopy(template)
        before = deepcopy(entry)
        expected = deepcopy(entry)
        expected["state"] = "complete"
        expected["slices"][0]["state"] = "complete"
        expected["unread_reason"] = None
        expected["inventory"]["request_journal_complete"] = True
        projected = journal.project_entry(entry, "complete")
        self.assertEqual(projected, expected)
        self._assert_native(projected, "wire-forms.schema.json#/$defs/InventoryReportEntry")
        self.assertEqual(entry, before)

    def test_k22_archive_and_fallback_read_each_job_at_most_once(self):
        from api42_oracle import journal

        # This helper checks only read eligibility after source validation.
        # Whole-invocation physical archive/fallback counts, redirects and
        # retries still come from paid call evidence in catalogue cases 26/27.
        attempt = self._native(16, "verification_part", "303")["target_attempts"][0]
        first = deepcopy(attempt["archive"]["held_jobs"][0])
        second = {"run": deepcopy(first["run"]), "job_id": "8104"}
        unrelated = {"run": deepcopy(first["run"]), "job_id": "8105"}
        fallback = deepcopy(attempt["archive"])
        fallback["kind"] = "job_fallback"
        fallback["selected_job"] = deepcopy(second)
        fallback["held_jobs"] = [deepcopy(second)]
        fallback["witness_digests"] = []
        fallback["evidence"]["witness_digests"] = []
        request = fallback["request_ids"][0]
        request["request"] = request["request"].rsplit("/", 1)[0] + "/21"
        attempt["fallback"] = fallback
        attempt["new_verified_jobs"] = [deepcopy(first), deepcopy(second)]
        self._assert_native(attempt, "verification-part.schema.json#/$defs/TargetAttempt")
        before = deepcopy(attempt)
        self.assertIs(journal.log_read_plan_valid(attempt, []), True)
        self.assertIs(journal.log_read_plan_valid(attempt, [unrelated]), True)
        self.assertIs(journal.log_read_plan_valid(attempt, [first]), False)
        self.assertIs(journal.log_read_plan_valid(attempt, [second]), False)
        self.assertEqual(attempt, before)

        archive_only = deepcopy(attempt)
        archive_only["fallback"] = None
        archive_only["new_verified_jobs"] = [deepcopy(first)]
        archive_only["pending_jobs"] = [deepcopy(second)]
        archive_only["outcome"] = "progress"
        self._assert_native(archive_only, "verification-part.schema.json#/$defs/TargetAttempt")
        self.assertIs(journal.log_read_plan_valid(archive_only, []), True)

        overlap = deepcopy(attempt)
        overlap["fallback"]["selected_job"] = deepcopy(first)
        overlap["fallback"]["held_jobs"] = [deepcopy(first)]
        self._assert_native(overlap, "verification-part.schema.json#/$defs/TargetAttempt")
        self.assertIs(journal.log_read_plan_valid(overlap, []), False)

        wrong_attempt = deepcopy(attempt)
        wrong_job = wrong_attempt["fallback"]["selected_job"]
        wrong_job["run"]["run_attempt"] += 1
        wrong_attempt["fallback"]["held_jobs"] = [deepcopy(wrong_job)]
        self._assert_native(wrong_attempt, "verification-part.schema.json#/$defs/TargetAttempt")
        self.assertIs(journal.log_read_plan_valid(wrong_attempt, []), False)
