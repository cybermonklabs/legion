"""Behavioral inventory for the independent operational oracle.

The catalogue test executes all 70 unchanged cases, including all 108 declared
component executions. The remaining tests use the existing closed adapters or
contract-native Part, RunReport, ReportContext, CallWitness and InventoryRef
values. They add no wire form, runtime reader or captured-evidence claim.

The future api42_oracle.operational module registers the three operations and
provides these pure helpers:

* mode_marker(served_mode, run, part) -> ModeMarker | None
* selector_assignment(assignment, designated_record) -> kernel.Result
* attempt_start(run_context, report, field) -> timestamp | None
* not_released_before_fence(run_context, report, part_item, field) -> bool
* no_call_evidence_complete(witness, report, scope) -> bool
* paid_core_lower_bound(calls) -> int
* not_released_shape(part_item, entry) -> bool
* can_reuse_acquisition(previous_ref, current_ref, previous_scope, current_scope)
  -> bool

mode_marker receives the already-selected served mode, never a requested mode.
"none" represents no participating work, including capture and legacy no-part.
An empty execution input does not erase a retained seeded part. The native
helpers run after the handler verifies the retained documents and references.
"""

from collections import Counter
import copy
import unittest

from api42_oracle import kernel


PREFIX = "c42-operational-"
CATALOGUE_CASES = {
    "operational_derivation": (
        "day-a-enrollment",
        "day-a-retention-expiry",
        "day-b-pending-continuation",
        "day-b-profile-change-zero-credit",
        "day-c-terminal-next-day",
        "day-c-next-not-due",
        "scheduled-attempt-two-clean-exit",
        "scheduled-seeded-rerun-clean-exit",
        "older-run-clean-exit",
        "equal-run-clean-exit",
        "alternate-after-operational",
        "alternate-after-seeded",
        "only-operational-work",
        "only-seeded-work",
        "unreleased-seed-does-not-consume-tick",
        "currently-paused-seed-does-not-consume-tick",
        "work-test-error-serves-other-mode",
        "operational-work-test-error-serves-seed",
        "marker-valid-at-depth-20",
        "marker-valid-at-depth-21-ignored",
        "forged-marker-wrong-workflow",
        "forged-marker-wrong-branch",
        "forged-marker-wrong-run",
        "forged-marker-payload-run-id",
        "forged-scheduled-attempt-two-marker",
        "marker-without-report-still-rotates",
        "crash-after-marker-no-report",
        "spoofed-cursor-report-ignored",
        "cursor-numeric-newest-run",
        "derivation-report-valid",
        "derivation-report-caps-mismatch",
        "derivation-report-profile-mismatch",
        "pod-artifact-valid",
        "pod-artifact-wrong-repository",
        "pod-artifact-wrong-workflow",
        "pod-artifact-wrong-branch",
        "pod-artifact-wrong-event",
        "pod-artifact-unverified-revision",
        "pod-artifact-attempt-two",
        "pod-artifact-expired",
        "pod-artifact-seeded-report-name",
        "pod-day-artifact-other-run",
        "pod-day-acquisition-root-mismatch",
    ),
    "private_selector_assignment": (
        "selector-private-record-valid",
        "selector-control-private-record-valid",
        "selector-source-authorized",
        "selector-control-source-authorized",
        "selector-producer-quiet-day-refused",
        "selector-producer-early-control-refused",
        "selector-text-does-not-override-record",
        "selector-taken-from-text-refused",
        "selector-other-record-refused",
        "selector-capture-fence-mismatch",
        "selector-repository-mismatch",
        "selector-owner-mismatch",
    ),
    "not_released_evidence": (
        "not-released-inventory-valid",
        "not-released-null-attempt-start",
        "not-released-masked-attempt-start",
        "not-released-created-at-substitution",
        "not-released-unjoined-attempt-start",
        "not-released-missing-independent-calls",
        "not-released-missing-time-and-calls",
        "not-released-control-valid",
        "not-released-control-missing-calls",
        "not-released-control-before-part-gap",
        "not-released-control-after-report-gap",
        "not-released-replay-inventory-shape-valid",
        "not-released-replay-control-shape-valid",
        "not-released-replay-partial-shape-refused",
        "not-released-replay-assignment-refused",
    ),
}


class _PublicInputs:
    """Expose only the handler API, without a CaseInputs or Bundle back door."""

    __slots__ = (
        "operation", "components", "documents", "schemas", "document",
        "with_role", "resolve_evidence", "read_bound", "schema_checks",
    )

    def __init__(self, inputs):
        for name in self.__slots__:
            setattr(self, name, getattr(inputs, name))


class OperationalOracleTests(unittest.TestCase):
    def _bundle(self):
        # Import lazily: the public owner imports this class during discovery.
        from test_protocol_catalogue import _neutral_catalogue

        if not hasattr(self, "bundle"):
            self.bundle = kernel.Bundle(_neutral_catalogue(self))
            self.assertEqual(self.bundle.digest_failures, ())
        return self.bundle

    def _loaded(self, suffix):
        bundle = self._bundle()
        return bundle.load_case(bundle.case(PREFIX + suffix))

    def _value(self, suffix):
        documents = self._loaded(suffix).inputs.with_role("operation_input")
        self.assertEqual(len(documents), 1)
        return copy.deepcopy(documents[0].json())

    def _runtime(self, value):
        """Keep RuntimeSelection's schema and use the real registry selection."""
        loaded = self._loaded("day-a-enrollment")
        original = loaded.inputs.with_role("operation_input")[0]
        self.assertIsNone(self._bundle().schemas.first_error(value, original.schema_uri))
        document = kernel.Document(original.document_id, original.role, original.schema_uri,
                                   kernel.canonical_json(value), "derived-runtime-selection.json")
        inputs = kernel.CaseInputs(loaded.inputs.operation, loaded.inputs.components,
                                   (document,), self._bundle())
        kernel.load_operation_modules()
        public = _PublicInputs(inputs)
        result = kernel.REGISTRY.select(public).function(public, "runtime")
        self.assertIsInstance(result, kernel.Result)
        return result

    def _assert_result(self, result, outcome, observations, reasons=(), item_states=()):
        from test_protocol_catalogue import _expected

        expected = _expected(outcome, reasons, item_states,
                             sorted(observations.items(), key=lambda pair: pair[0].encode("utf-8")))
        self.assertEqual(kernel.compare(result, expected), [])
        self.assertIsNone(result.receipt)

    @staticmethod
    def _rebind_assignment(assignment):
        """Recompute unchanged wire digests after an isolated selector mutation."""
        record = assignment["dispatch_record"]
        record["execution_digest"] = kernel.canonical_digest(assignment["projection"])
        record["part"]["execution_digest"] = record["execution_digest"]
        record["part_digest"] = kernel.canonical_digest(record["part"])
        report = assignment["report"]
        report["part"] = copy.deepcopy(record["part"])
        report["part_digest"] = record["part_digest"]
        entry = report["items"][0]
        if "inventory" in entry:
            inventory = entry["inventory"]
            inventory["acquisition"]["execution_digest"] = record["execution_digest"]
            if inventory["result_digest"] is not None:
                scope = copy.deepcopy(record["part"]["items"][0]["inventory"])
                scope["connections_digest"] = inventory["frontier"]["connections_digest"]
                scope["pages"] = [{key: page[key] for key in ("family", "connection", "index", "digest")}
                                  for page in inventory["pages"]]
                inventory["result_digest"] = kernel.canonical_digest(scope)

    def test_every_operational_catalogue_case_and_component(self):
        bundle = self._bundle()
        manifest = bundle.parse_bound("operational-format-cases.json")
        declared = manifest["cases"]
        inventory = [(PREFIX + suffix, operation)
                     for operation, suffixes in CATALOGUE_CASES.items() for suffix in suffixes]
        self.assertEqual(Counter(row["case_id"] for row in declared),
                         Counter(case_id for case_id, _ in inventory))
        self.assertEqual(Counter(row["operation"] for row in declared), {
            "operational_derivation": 43,
            "private_selector_assignment": 12,
            "not_released_evidence": 15,
        })
        self.assertEqual(len(set(case_id for case_id, _ in inventory)), 70)
        selected = [row for row in bundle.cases if row.member.startswith("cases/operational-format/")]
        self.assertEqual(Counter((row.case_id, row.operation) for row in selected), Counter(inventory))
        self.assertEqual(Counter(component for row in selected for component in row.components),
                         {"producer": 30, "pod": 34, "replay": 15, "runtime": 29})

        kernel.load_operation_modules()
        registry = kernel.OperationRegistry()
        executed = Counter()

        def guarded_handler(function, operation):
            def execute(inputs, component):
                public = _PublicInputs(inputs)
                result = function(public, component)
                executed[operation, component] += 1
                self.assertIsInstance(result, kernel.Result)
                self.assertIsNone(result.receipt)
                predicate = public.with_role("operation_input")[0].json()["predicate"]
                forbidden = set()
                if predicate == "not_released_shape_assignment":
                    forbidden.update(("operational_attempt_start", "operational_no_call_evidence_complete",
                                      "operational_not_released_authorized", "operational_paid_core_lower_bound"))
                if predicate == "selector_binding":
                    forbidden.add("operational_source_selector_matches")
                self.assertEqual(set(result.observations) & forbidden, set())
                return result
            return execute

        for operation in CATALOGUE_CASES:
            for handler in kernel.REGISTRY.handlers(operation):
                selector = handler.selector
                guarded_selector = (None if selector is None else
                                    lambda inputs, choose=selector: choose(_PublicInputs(inputs)))
                registry.register(operation, handler.name, selector=guarded_selector)(
                    guarded_handler(handler.function, operation))

        for declared_row in declared:
            row = bundle.case(declared_row["case_id"])
            self.assertEqual(row.components, tuple(declared_row["components"]))
            self.assertEqual(row.operation, declared_row["operation"])
            self.assertTrue(kernel.json_equal(row.expected, declared_row["expected"]))
            with self.subTest(case=row.case_id, components=row.components):
                run = kernel.run_case(bundle, row, registry)
                self.assertEqual((run.status, run.detail), ("PASS", ""))
        self.assertEqual(executed, Counter((row.operation, component)
                                         for row in selected for component in row.components))

    def test_runtime_due_day_changes_at_the_capture_fence(self):
        for start, day in (
                ("2026-02-05T23:59:59.999999Z", {"start": "2026-02-03T00:00:00.000000Z",
                                               "end": "2026-02-04T00:00:00.000000Z"}),
                ("2026-02-06T00:00:00.000000Z", {"start": "2026-02-04T00:00:00.000000Z",
                                               "end": "2026-02-05T00:00:00.000000Z"})):
            with self.subTest(run_start=start):
                value = self._value("day-a-enrollment")
                value["run_start"] = start
                value["run_context"]["attempt_metadata"]["run_started_at"] = start
                capture = ("2026-02-05T00:00:00.000000Z" if day["start"].startswith("2026-02-03")
                           else "2026-02-06T00:00:00.000000Z")
                identity = {"schema_version": 1, "kind": "operational_inventory_day",
                            "repository_id": value["pinned"]["repository_id"], "read_day": day,
                            "capture_at": capture,
                            "query_profile_digest": value["pinned"]["query_profile_digest"]}
                result = self._runtime(value)
                self._assert_result(result, "accept", {
                    "marker_written": True, "operational_continues": None,
                    "operational_cursor_rule": "a", "operational_execution_digest": kernel.canonical_digest(identity),
                    "operational_last_served_mode": "none", "operational_marker_candidates_inspected": 0,
                    "operational_reused_pages": 0, "operational_selected_day": day,
                    "operational_work_units": 1, "r5_credit": False, "report_written": True,
                    "served_mode": "operational",
                })

    def test_runtime_refuses_non_schedule_and_unpinned_run_provenance(self):
        changes = (
            ("event", "push"),
            ("repository", "acme/other"),
            ("repository_id", "9007199254741002"),
            ("workflow_path", ".github/workflows/other.yaml"),
            ("default_branch", "topic"),
            ("head_branch", "topic"),
        )
        for field, replacement in changes:
            with self.subTest(field=field):
                value = self._value("day-a-enrollment")
                context = value["run_context"]
                if field == "head_branch":
                    context["attempt_metadata"][field] = replacement
                else:
                    context[field] = replacement
                result = self._runtime(value)
                self._assert_result(result, "reject", {
                    "marker_written": False, "operational_execution_digest": None,
                    "operational_selected_day": None, "operational_work_units": 0,
                    "r5_credit": False, "report_written": False, "served_mode": "none",
                })

    def test_seeded_pause_uses_all_remaining_resources_at_run_start(self):
        seeded = self._value("alternate-after-operational")
        for resources, core, graphql, fence, mode in (
                (("core",), 11999, 15000, "2026-02-06T12:00:00.000000Z", "seeded"),
                (("core",), 12000, 0, "2026-02-06T12:00:00.000000Z", "none"),
                (("core", "graphql"), 12000, 11999, "2026-02-06T12:00:00.000000Z", "seeded"),
                (("core", "graphql"), 11999, 12000, "2026-02-06T12:00:00.000000Z", "seeded"),
                (("core", "graphql"), 12000, 12000, "2026-02-06T12:00:00.000000Z", "none"),
                (("core",), 0, 0, "2026-02-06T12:00:00.000001Z", "none")):
            with self.subTest(resources=resources, core=core, graphql=graphql, fence=fence):
                value = self._value("day-a-enrollment")
                value["seeded_report"] = copy.deepcopy(seeded["seeded_report"])
                value["seeded_availability"] = copy.deepcopy(seeded["seeded_availability"])
                availability = value["seeded_availability"][0]
                availability["resources_still_needed"] = list(resources)
                availability["used_at_run_start"] = {"core": core, "graphql": graphql}
                availability["production_fence"] = fence
                value["work_test_errors"]["operational"] = "retained synthetic work-test error"
                result = self._runtime(value)
                has_work = mode == "seeded"
                self._assert_result(result, "accept", {
                    "marker_written": has_work, "operational_continues": None,
                    "operational_execution_digest": None, "operational_reused_pages": 0,
                    "operational_selected_day": None, "operational_work_units": int(has_work),
                    "r5_credit": False, "report_written": has_work, "served_mode": mode,
                })

    def test_marker_uses_served_mode_and_retained_part_not_execution_input(self):
        from api42_oracle import operational

        seeded = self._value("alternate-after-operational")["seeded_report"]["part"]
        operational_part = self._value("pod-artifact-valid")["report"]["part"]
        for label, mode, part, attempt, expected in (
                ("explicit capture", "none", None, 1, None),
                ("genuine legacy no-part", "none", None, 1, None),
                ("seeded without a part", "seeded", None, 1, None),
                ("empty execution continuing retained seeded work", "seeded", seeded, 1,
                 {"mode": "seeded", "run_id": "9007199254741003", "run_attempt": 1}),
                ("workflow-dispatch seeded rerun", "seeded", seeded, 3,
                 {"mode": "seeded", "run_id": "9007199254741003", "run_attempt": 3}),
                ("operational attempt one", "operational", operational_part, 1,
                 {"mode": "operational", "run_id": "9007199254741003", "run_attempt": 1})):
            with self.subTest(case=label):
                run = {"run_id": "9007199254741003", "run_attempt": attempt}
                self.assertTrue(kernel.json_equal(operational.mode_marker(mode, run, part), expected))

    def test_private_selector_uses_a_utc_day_and_at_least_the_production_fence(self):
        from api42_oracle import operational

        for label, day, capture, accepted in (
                ("exact fence", {"start": "2026-02-04T00:00:00.000000Z", "end": "2026-02-05T00:00:00.000000Z"},
                 "2026-02-06T00:00:00.000000Z", True),
                ("later authorized fence", {"start": "2026-02-04T00:00:00.000000Z", "end": "2026-02-05T00:00:00.000000Z"},
                 "2026-02-06T00:00:01.000000Z", True),
                ("one microsecond early", {"start": "2026-02-04T00:00:00.000000Z", "end": "2026-02-05T00:00:00.000000Z"},
                 "2026-02-05T23:59:59.999999Z", False),
                ("two days", {"start": "2026-02-03T00:00:00.000000Z", "end": "2026-02-05T00:00:00.000000Z"},
                 "2026-02-06T00:00:00.000000Z", False),
                ("non-midnight day", {"start": "2026-02-04T01:00:00.000000Z", "end": "2026-02-05T01:00:00.000000Z"},
                 "2026-02-06T01:00:00.000000Z", False)):
            with self.subTest(case=label):
                assignment = self._value("selector-private-record-valid")["assignment"]
                selector = assignment["dispatch_record"]["part"]["items"][0]["inventory"]
                selector["read_day"] = day
                selector["capture_at"] = capture
                self._rebind_assignment(assignment)
                self.assertIsNone(self._bundle().schemas.first_error(
                    assignment, kernel.SCHEMA_BASE + "operational-input.schema.json#/$defs/Assignment"))
                result = operational.selector_assignment(assignment, copy.deepcopy(assignment["dispatch_record"]))
                self._assert_result(result, "accept" if accepted else "unserved", {
                    "operational_assigned_selector": selector,
                    "operational_assignment_matches": accepted, "r5_credit": False,
                }, () if accepted else (("demand_invalid", "item-1"),))

    def test_private_result_digest_cannot_substitute_the_replay_pricing_day(self):
        from api42_oracle import operational

        assignment = self._value("selector-private-record-valid")["assignment"]
        inventory = assignment["report"]["items"][0]["inventory"]
        selector = assignment["dispatch_record"]["part"]["items"][0]["inventory"]
        wrong_scope = copy.deepcopy(selector)
        wrong_scope["read_day"] = copy.deepcopy(assignment["projection"]["items"][0]["inventory"]["day"])
        wrong_scope["connections_digest"] = inventory["frontier"]["connections_digest"]
        wrong_scope["pages"] = []
        inventory["result_digest"] = kernel.canonical_digest(wrong_scope)
        result = operational.selector_assignment(assignment, copy.deepcopy(assignment["dispatch_record"]))
        self._assert_result(result, "unserved", {
            "operational_assigned_selector": selector, "operational_assignment_matches": False,
            "r5_credit": False,
        }, (("demand_invalid", "item-1"),))

    def test_attempt_start_requires_unambiguous_independent_actual_attempt_metadata(self):
        from api42_oracle import operational

        value = self._value("not-released-inventory-valid")
        report = value["assignment"]["report"]
        valid = value["run_context"]["attempt_metadata"]["run_started_at"]
        for label, field, metadata_field, replacement, expected in (
                ("actual attempt", "run_started_at", None, None, valid),
                ("null", "run_started_at", "run_started_at", None, None),
                ("masked", "run_started_at", "run_started_at", "***", None),
                ("ambiguous", "run_started_at", "run_started_at", valid + " / " + valid, None),
                ("wrong attempt", "run_started_at", "run_attempt", 2, None),
                ("wrong run", "run_started_at", "run_id", "701", None),
                ("created_at is not a start", "created_at", None, None, None),
                ("unproved legacy alias", "run_attempt_started_at", None, None, None),
                ("no attempt metadata", "run_started_at", "attempt_metadata", None, None)):
            with self.subTest(case=label):
                context = copy.deepcopy(value["run_context"])
                if metadata_field == "attempt_metadata":
                    context[metadata_field] = replacement
                elif metadata_field is not None:
                    context["attempt_metadata"][metadata_field] = replacement
                self.assertEqual(operational.attempt_start(context, report, field), expected)

    def test_not_released_compares_strictly_before_each_production_fence(self):
        from api42_oracle import operational

        for suffix in ("not-released-inventory-valid", "not-released-control-valid"):
            value = self._value(suffix)
            assignment = value["assignment"]
            report = assignment["report"]
            item = assignment["dispatch_record"]["part"]["items"][0]
            for start, authorized in (("2026-02-05T23:59:59.999999Z", True),
                                      ("2026-02-06T00:00:00.000000Z", False),
                                      ("2026-02-06T00:00:00.000001Z", False)):
                with self.subTest(branch=suffix, start=start):
                    context = copy.deepcopy(value["run_context"])
                    context["attempt_metadata"]["run_started_at"] = start
                    self.assertIs(operational.not_released_before_fence(
                        context, report, item, "run_started_at"), authorized)

    def test_no_call_witness_requires_complete_closed_independent_scope(self):
        from api42_oracle import operational

        for suffix, scope in (("not-released-inventory-valid", "inventory_item"),
                              ("not-released-control-valid", "control_invocation")):
            value = self._value(suffix)
            report = value["assignment"]["report"]
            baseline = value["call_witness"]
            variants = [("complete", copy.deepcopy(baseline), True), ("missing", None, False)]
            for field, replacement in (
                    ("run", {"run_id": "701", "run_attempt": 1}),
                    ("run", {"run_id": "700", "run_attempt": 2}),
                    ("scope", "control_invocation" if scope == "inventory_item" else "inventory_item"),
                    ("coverage", {"start": "2026-02-05T23:00:00.000001Z", "end": baseline["coverage"]["end"]}),
                    ("coverage", {"start": baseline["coverage"]["start"], "end": "2026-02-05T23:29:59.999999Z"}),
                    ("expected_call_count", 1),
                    ("close_digest", kernel.sha256_digest(b"not the call array")),
                    ("unacknowledged_ids", ["lost-1"]),
                    ("missing_intervals", [copy.deepcopy(baseline["required_interval"])])):
                witness = copy.deepcopy(baseline)
                witness[field] = replacement
                variants.append((field + repr(replacement), witness, False))
            for phase in baseline["phases"]:
                witness = copy.deepcopy(baseline)
                witness["phases"].remove(phase)
                variants.append(("missing " + phase, witness, False))
            for owner in ("selected_item", "run_control", "other_item"):
                witness = copy.deepcopy(baseline)
                witness["calls"] = [{"request_id": "physical-1", "owner": owner, "charged_core": 2}]
                witness["expected_call_count"] = 1
                witness["close_digest"] = kernel.canonical_digest(witness["calls"])
                allowed = scope == "inventory_item" and owner != "selected_item"
                variants.append(("paid " + owner, witness, allowed))
            for label, witness, complete in variants:
                with self.subTest(branch=scope, case=label):
                    self.assertIs(operational.no_call_evidence_complete(witness, report, scope), complete)

    def test_known_paid_lower_bounds_deduplicate_physical_request_ids(self):
        from api42_oracle import operational

        calls = self._value("not-released-inventory-valid")["retained_calls"]
        self.assertEqual(operational.paid_core_lower_bound(calls + copy.deepcopy(calls)), 3)
        mixed = [{"request_id": "same", "owner": "selected_item", "charged_core": 5},
                 {"request_id": "same", "owner": "selected_item", "charged_core": 5},
                 {"request_id": "other", "owner": "run_control", "charged_core": 2},
                 {"request_id": "zero", "owner": "other_item", "charged_core": 0}]
        self.assertEqual(operational.paid_core_lower_bound(mixed), 7)

    def test_not_released_shape_rejects_legacy_and_non_pending_progress(self):
        from api42_oracle import operational

        for suffix in ("not-released-inventory-valid", "not-released-control-valid"):
            assignment = self._value(suffix)["assignment"]
            part_item = assignment["dispatch_record"]["part"]["items"][0]
            entry = assignment["report"]["items"][0]
            variants = [("new branch", copy.deepcopy(part_item), copy.deepcopy(entry), True)]
            for field, replacement in (("state", "partial"), ("unread_reason", "budget_paused"),
                                       ("unreadable_jobs", 1), ("slices", []),
                                       ("slices", entry["slices"] * 2)):
                changed = copy.deepcopy(entry)
                changed[field] = replacement
                variants.append((field + repr(replacement), part_item, changed, False))
            for field, replacement in (("start", "2026-02-04T00:00:00.000000Z"),
                                       ("end", "2026-02-05T00:00:00.000000Z"),
                                       ("state", "complete"), ("unreadable_jobs", 1)):
                changed = copy.deepcopy(entry)
                changed["slices"][0][field] = replacement
                variants.append(("slice " + field, part_item, changed, False))
            if "inventory" in entry:
                changed = copy.deepcopy(entry)
                changed["inventory"]["requests"] = self._value("selector-private-record-valid")[
                    "assignment"]["report"]["items"][0]["inventory"]["requests"]
                variants.append(("inventory made a call", part_item, changed, False))
                changed = copy.deepcopy(entry)
                changed["inventory"]["pages"] = self._value("day-b-pending-continuation")[
                    "cursor_candidates"][0]["report"]["items"][0]["inventory"]["pages"]
                variants.append(("inventory has a page", part_item, changed, False))
            legacy_item = {key: val for key, val in part_item.items() if key not in ("inventory", "control")}
            legacy_entry = {key: val for key, val in entry.items() if key not in ("inventory", "control")}
            variants.append(("legacy cannot use not_released", legacy_item, legacy_entry, False))
            for label, item, candidate, valid in variants:
                with self.subTest(branch=suffix, case=label):
                    self.assertIs(operational.not_released_shape(item, candidate), valid)

    def test_reuse_cannot_cross_mode_profile_fence_execution_or_root(self):
        from api42_oracle import operational

        assignment = self._value("selector-private-record-valid")["assignment"]
        inventory = assignment["report"]["items"][0]["inventory"]
        previous = dict(inventory["acquisition"], result_digest=inventory["result_digest"])
        scope = assignment["dispatch_record"]["part"]["items"][0]["inventory"]
        current = copy.deepcopy(previous)
        current["result_digest"] = None
        self.assertIs(operational.can_reuse_acquisition(previous, current, scope, copy.deepcopy(scope)), True)
        operational_identity = {"schema_version": 1, "kind": "operational_inventory_day", **scope}
        variants = []
        for field, replacement in (
                ("execution_digest", kernel.canonical_digest(operational_identity)),
                ("execution_digest", kernel.canonical_digest({"different": "execution"})),
                ("item_id", "item-2"), ("root", {"run_id": "701", "run_attempt": 1})):
            changed = copy.deepcopy(current)
            changed[field] = replacement
            variants.append(("acquisition " + field, changed, copy.deepcopy(scope)))
        for field, replacement in (
                ("capture_at", "2026-02-06T00:00:01.000000Z"),
                ("query_profile_digest", kernel.canonical_digest({"different": "profile"})),
                ("repository_id", "9007199254741002"),
                ("read_day", {"start": "2026-02-05T00:00:00.000000Z", "end": "2026-02-06T00:00:00.000000Z"})):
            changed_scope = copy.deepcopy(scope)
            changed_scope[field] = replacement
            variants.append(("scope " + field, copy.deepcopy(current), changed_scope))
        for label, candidate, candidate_scope in variants:
            with self.subTest(case=label):
                self.assertIs(operational.can_reuse_acquisition(previous, candidate, scope, candidate_scope), False)
