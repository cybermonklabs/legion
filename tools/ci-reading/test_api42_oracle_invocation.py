"""Invocation conformance helpers imported by the public catalogue test owner.

Catalogue handlers run through the real kernel registry and compare complete
results. Separate DERIVED class inventories call pure operation helpers with
contract-native objects. They add no adapter variant, schema or public flag.
No test captures a run or grants production evidence credit.
"""

from collections import Counter
import copy
from datetime import datetime, timedelta, timezone
import importlib
import os
from pathlib import Path
import sys
import unittest

sys.dont_write_bytecode = True

from api42_oracle import kernel  # noqa: E402


PREFIX = "c42-invocation-format-"
READERS = ("producer", "pod", "replay")
ACTUAL_READERS = ("producer", "pod")
# This list is independent of both the catalogue and its expected answers.
SOURCE_CASES = (
    "carry-in-full-original-work", "carry-in-proof-missing", "contradictory-release",
    "cross-list-source-pair", "duplicate-exact-cron", "duplicate-source-association",
    "duplicate-source-pair", "exact-cron-multiset", "finite-bound-count-and-release",
    "missing-association", "opaque-keys", "request-roster-missing",
    "seed-resend-distinct-source-event", "semantic-gaps", "slot-count-proof-missing",
    "slot-double-consumption", "slot-release-contradiction", "slot-release-proof-missing",
)
ACTUAL_CASES = (
    "attempt-binding-unproved", "attempt-census-unclosed", "attempt-start-unproved",
    "call-journal-unclosed", "call-unowned", "capture-control-cost", "capture-marker-exclusion",
    "charge-unproved", "control-tail-unproved", "distinct-slot-consumption",
    "extra-unowned-attempt-paid", "manual-control-cost", "no-part-control-cost",
    "no-part-marker-exclusion", "observed-control-closed", "runtime-fixture-not-captured-proof",
    "scheduled-seeded-continuation", "seed-resend-without-new-source",
)
# K05: the first five classes belong to the acquisition. Shared reader work
# belongs to one invocation, never to each item in a part or each day.
PHYSICAL_CLASSES = (
    ("discovery", "inventory"),
    ("frontier", "inventory"),
    ("jobs", "inventory"),
    ("supplemental", "inventory"),
    ("recovery", "inventory"),
    ("bootstrap", "control"),
    ("rate_limit", "control"),
    ("lookup", "control"),
    ("marker", "control"),
    ("verification", "control"),
    ("upload", "control"),
)


def _expected(outcome="accept", reasons=(), **observations):
    return {
        "outcome": outcome,
        "reasons": [{"code": code, "item_id": item} for code, item in reasons],
        "item_states": [],
        "observations": [{"name": name, "value": observations[name]}
                         for name in sorted(observations, key=lambda name: name.encode("utf-8"))],
    }


def _operation():
    return importlib.import_module("api42_oracle.invocation")


def _family_inventory(bundle):
    """Native QueryPlan families for every K05 physical request class."""
    inputs = bundle.load_case(bundle.case(PREFIX + "observed-control-closed")).inputs
    proof = inputs.document("invocation-proof").json()
    prototype = inputs.document("query-plan").json()["supplemental"][0]
    plan = {slot: [] for slot in ("discovery", "frontier", "jobs", "supplemental", "recovery")}
    shapes = (
        ("discovery", "creation_ranges", None,
         {"kind": "creation_ranges", "slice_seconds": 3600, "page_size": 100, "result_limit": 1000}),
        ("frontier", "frontier_roots", "run", {"kind": "node_batches", "batch_size": 1}),
        ("jobs", "job_roots", "run", {"kind": "page_waves", "page_size": 100, "batch_size": 1}),
        ("supplemental", "run_metadata", "run", {"kind": "node_batches", "batch_size": 1}),
        ("recovery", None, None, {"kind": "extra_reads", "caused_by": "family-3", "max_extra_per_base": 1}),
        *(("supplemental", "reader_invocations", "invocation", {"kind": "node_batches", "batch_size": 1})
          for _ in range(6)),
    )
    for index, (slot, roots, unit, rule) in enumerate(shapes, 1):
        family = copy.deepcopy(prototype)
        family.update(
            family_id=f"family-{index}", roots=roots, connection_unit=unit, count_rule=rule,
            count_basis="upper_bound" if slot == "recovery" else "exact",
        )
        plan[slot].append(family)
    for families in plan.values():
        families.sort(key=lambda family: family["family_id"].encode("utf-8"))
    plan["revision"] = kernel.canonical_digest(plan)
    attempt = proof["observed_attempts"][0]
    acquisition = {
        "execution_digest": "sha256:" + "a" * 64, "item_id": "item-99",
        "root": {name: attempt["identity"][name] for name in ("run_id", "run_attempt")},
    }
    control_owner = {
        "kind": "control", "invocation_key": attempt["invocation_key"], "control_item_id": "item-3",
    }
    return plan, control_owner, acquisition


def _physical_calls(bundle):
    """Native ObservedCall algebra inputs, not independently qualified evidence.

    The pure accounting helper consumes already-joined calls. Source resolution,
    closure and production qualification remain the catalogue adapter's scope.
    Class labels stay in this test's table and are not operation selectors.
    """
    inputs = bundle.load_case(bundle.case(PREFIX + "observed-control-closed")).inputs
    prototype = inputs.document("invocation-proof").json()["observed_calls"][0]
    _, control_owner, acquisition = _family_inventory(bundle)
    calls = []
    for index, (_, owner_kind) in enumerate(PHYSICAL_CLASSES, 1):
        call = copy.deepcopy(prototype)
        call["request"]["request"] = f"fixture-job/{index}"
        call["owner"] = ({"kind": "inventory", "acquisition": copy.deepcopy(acquisition)}
                         if owner_kind == "inventory" else copy.deepcopy(control_owner))
        calls.append(call)
    return calls


def _schedule(bundle, crons, with_events=False):
    inputs = bundle.load_case(bundle.case(PREFIX + "exact-cron-multiset")).inputs
    schedule = copy.deepcopy(inputs.document("population").json()["reader_schedule"])
    schedule["cron"] = list(crons)
    if with_events:
        schedule["seeds"][0]["release_at"] = "2026-12-07T00:17:00Z"
        schedule["manual_runs"][0]["release_at"] = "2026-12-07T00:17:00Z"
    else:
        schedule["seeds"], schedule["manual_runs"] = [], []
    return schedule


WEEK = {"start": "2026-12-07T00:00:00Z", "end": "2026-12-14T00:00:00Z"}
FIRINGS = tuple(f"2026-12-{day:02d}T{hour:02d}:17:00Z"
                for day in range(7, 14) for hour in (0, 6, 12, 18))


class InvocationOracleTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        value = os.environ.get("API42_NEUTRAL_CATALOGUE")
        if not value or not Path(value).is_file():
            raise AssertionError("API42_NEUTRAL_CATALOGUE must name the selected neutral catalogue.json")
        cls.bundle = kernel.Bundle(Path(value).resolve())
        if cls.bundle.digest_failures:
            raise AssertionError(cls.bundle.digest_failures)
        kernel.load_operation_modules()


    def _assert_result(self, suffix, expected):
        row = self.bundle.case(PREFIX + suffix)
        inputs = self.bundle.load_case(row).inputs
        handler = kernel.REGISTRY.select(inputs)
        first = None
        for component in row.components:
            with self.subTest(case_id=row.case_id, component=component):
                result = handler.function(inputs, component)
                self.assertIsInstance(result, kernel.Result)
                # The catalogue comparison remains whole even when a focused
                # assertion below asks for additional applicable observations.
                self.assertEqual(kernel.compare(result, row.expected,
                                                self.bundle.rules[row.operation].mandatory_observations), [])
                self.assertEqual(kernel.compare(result, expected, ("r5_credit",)), [])
                if first is not None:
                    self.assertTrue(result.same_as(first), "component results differ")
                first = result
        return first

    def test_catalogue_case_component_inventory_and_complete_results(self):
        inventory = sorted(
            [(PREFIX + suffix, READERS, "invocation_multiset") for suffix in SOURCE_CASES]
            + [(PREFIX + suffix, ACTUAL_READERS, "invocation_multiset") for suffix in ACTUAL_CASES]
            + [(PREFIX + "projection-contradiction", READERS, "population_binding")])
        rows = [row for row in self.bundle.cases
                if row.case_id.startswith(PREFIX) and row.operation != "field_schema"]
        self.assertEqual([(row.case_id, row.components, row.operation) for row in rows], inventory)
        self.assertEqual(len(rows), 37)
        self.assertEqual(Counter(row.operation for row in rows),
                         {"invocation_multiset": 36, "population_binding": 1})
        self.assertEqual(Counter(component for row in rows for component in row.components),
                         {"producer": 37, "pod": 37, "replay": 19})
        runs = [kernel.run_case(self.bundle, row) for row in rows]
        self.assertEqual([(run.case_id, run.status, run.detail) for run in runs if run.status != "PASS"], [])
        self.assertEqual(sum(len(row.components) for row in rows), 93)

    def test_k05_every_physical_request_class_has_one_owner(self):
        self.assertEqual(tuple(name for name, _ in PHYSICAL_CLASSES), (
            "discovery", "frontier", "jobs", "supplemental", "recovery", "bootstrap",
            "rate_limit", "lookup", "marker", "verification", "upload"))
        plan, control_owner, acquisition = _family_inventory(self.bundle)
        self.assertTrue(self.bundle.schemas.is_valid(
            plan, kernel.SCHEMA_BASE + "wire-forms.schema.json#/$defs/QueryPlan"))
        owners = _operation().owners_for_families(plan, control_owner, acquisition)
        expected = {
            f"family-{index}": ({"kind": "inventory", "acquisition": acquisition}
                                 if owner_kind == "inventory" else control_owner)
            for index, (_, owner_kind) in enumerate(PHYSICAL_CLASSES, 1)
        }
        self.assertEqual(owners, expected)
        calls = _physical_calls(self.bundle)
        result = _operation().account_calls(calls)
        self.assertIsInstance(result, kernel.Result)
        self.assertEqual(kernel.compare(result, _expected(
            invocation_paid_core_lower_bound=11, observed_core_requests=11, primary_core=11,
            r5_credit=False, unknown_requests=0), ("r5_credit",)), [])

    def test_k05_recovery_inherits_its_base_owner(self):
        plan, control_owner, acquisition = _family_inventory(self.bundle)
        operation = _operation()
        inventory_owners = operation.owners_for_families(plan, control_owner, acquisition)
        plan["recovery"][0]["count_rule"]["caused_by"] = "family-8"
        plan["revision"] = kernel.canonical_digest(
            {name: value for name, value in plan.items() if name != "revision"})
        control_owners = operation.owners_for_families(plan, control_owner, acquisition)
        self.assertEqual(inventory_owners["family-5"], {"kind": "inventory", "acquisition": acquisition})
        self.assertEqual(control_owners, {**inventory_owners, "family-5": control_owner})

    def test_k05_missing_owner_context_never_creates_a_model_allowance(self):
        plan, _, acquisition = _family_inventory(self.bundle)
        run_owned = {"kind": "control", "invocation_key": None, "control_item_id": None}
        owners = _operation().owners_for_families(plan, run_owned, None)
        self.assertEqual(owners, {
            f"family-{index}": ({"kind": "unowned"} if owner_kind == "inventory" else run_owned)
            for index, (_, owner_kind) in enumerate(PHYSICAL_CLASSES, 1)
        })
        # Inventory ownership does not turn a run-owned control call into a
        # second acquisition or a new model invocation.
        self.assertEqual(_operation().owners_for_families(plan, run_owned, acquisition), {
            f"family-{index}": ({"kind": "inventory", "acquisition": acquisition}
                                 if owner_kind == "inventory" else run_owned)
            for index, (_, owner_kind) in enumerate(PHYSICAL_CLASSES, 1)
        })

    def test_k05_missing_owner_keeps_each_class_paid_and_unknown(self):
        for index, (request_class, _) in enumerate(PHYSICAL_CLASSES):
            with self.subTest(request_class=request_class):
                calls = _physical_calls(self.bundle)
                calls[index]["owner"] = {"kind": "unowned"}
                result = _operation().account_calls(calls)
                self.assertIsInstance(result, kernel.Result)
                self.assertEqual(kernel.compare(result, _expected(
                    "incomplete", reasons=[("cost_unknown", None)], invocation_paid_core_lower_bound=11,
                    observed_core_requests=11, primary_core=11, r5_credit=False, unknown_requests=1),
                    ("r5_credit",)), [])

    def test_k05_conflicting_owner_cannot_duplicate_any_physical_class(self):
        for index, (request_class, _) in enumerate(PHYSICAL_CLASSES):
            with self.subTest(request_class=request_class):
                calls = _physical_calls(self.bundle)
                conflict = copy.deepcopy(calls[index])
                conflict["owner"] = {"kind": "unowned"}
                calls.insert(index + 1, conflict)
                result = _operation().account_calls(calls)
                self.assertIsInstance(result, kernel.Result)
                self.assertEqual(kernel.compare(
                    result, _expected("reject", reasons=[("demand_invalid", None)])), [])

    def test_k13_six_hour_utc_calendar_has_28_firings_in_168_hours(self):
        start = datetime(2026, 12, 7, tzinfo=timezone.utc)
        self.assertEqual(datetime(2026, 12, 14, tzinfo=timezone.utc) - start, timedelta(hours=168))
        schedule = _schedule(self.bundle, ["17 */6 * * *"])
        actual = _operation().source_occurrences(schedule, WEEK)
        expected = tuple(({"kind": "cron", "cron": "17 */6 * * *", "at": at}, at) for at in FIRINGS)
        self.assertEqual(actual, expected)
        self.assertEqual(len(actual), 28)

    def test_k13_simultaneous_distinct_cron_seed_and_manual_keep_multiplicity(self):
        crons = ["17 */6 * * *", "17 0,6,12,18 * * *"]
        schedule = _schedule(self.bundle, crons, with_events=True)
        actual = _operation().source_occurrences(schedule, WEEK)
        expected = [({"kind": "cron", "cron": cron, "at": at}, at) for cron in crons for at in FIRINGS]
        for kind, field in (("manual", "manual_runs"), ("seed", "seeds")):
            row = schedule[field][0]
            expected.append(({"kind": kind, "source_id": row["source_id"],
                              "source_event_id": row["source_event_id"]}, FIRINGS[0]))
        self.assertEqual(actual, tuple(expected))
        self.assertEqual(Counter(source["kind"] for source, _ in actual), {"cron": 56, "manual": 1, "seed": 1})
        self.assertEqual(sum(at == FIRINGS[0] for _, at in actual), 4)

    def test_k13_missing_association_is_unknown_not_a_smaller_calendar(self):
        self._assert_result("missing-association", _expected(
            "incomplete", reasons=[("cost_unknown", "item-2")], r5_credit=False, source_population_count=4))

    def test_k13_identical_cron_and_repeated_source_pairs_are_invalid(self):
        for suffix in ("duplicate-exact-cron", "duplicate-source-pair", "cross-list-source-pair",
                       "duplicate-source-association"):
            with self.subTest(case=suffix):
                self._assert_result(suffix, _expected("reject", reasons=[("demand_invalid", None)]))

    def test_k14_independent_events_slots_and_unowned_attempts_keep_paid_bounds(self):
        cases = (
            ("seed-resend-distinct-source-event", _expected(r5_credit=False, source_population_count=5)),
            ("seed-resend-without-new-source", _expected(
                "incomplete", reasons=[("cost_unknown", None)], invocation_paid_core_lower_bound=2,
                observed_core_requests=2, primary_core=2, r5_credit=False, source_population_count=4)),
            ("distinct-slot-consumption", _expected(
                bound_slots_used=2, invocation_paid_core_lower_bound=4, observed_core_requests=4,
                primary_core=4, r5_credit=False, source_population_count=6)),
            ("slot-double-consumption", _expected("reject", reasons=[("demand_invalid", None)])),
            ("extra-unowned-attempt-paid", _expected(
                "incomplete", reasons=[("cost_unknown", None)], invocation_paid_core_lower_bound=3,
                observed_core_requests=3, primary_core=3, r5_credit=False, source_population_count=4,
                unknown_requests=0)),
            ("scheduled-seeded-continuation", _expected(
                observed_core_requests=2, primary_core=2, r5_credit=False, served_mode="seeded",
                source_population_count=4)),
        )
        for suffix, expected in cases:
            with self.subTest(case=suffix):
                self._assert_result(suffix, expected)

    def test_capture_is_one_costed_protocol_invocation_without_runtime_capture(self):
        self._assert_result("capture-control-cost", _expected(
            invocation_declared_control_core_requests=32, observed_core_requests=2, primary_core=2,
            r5_credit=False, report_written=False, source_population_count=4))
        self._assert_result("capture-marker-exclusion", _expected(
            marker_written=False, observed_core_requests=2, primary_core=2, r5_credit=False, report_written=False))
        self._assert_result("runtime-fixture-not-captured-proof", _expected(
            "incomplete", reasons=[("cost_unknown", "item-1"), ("source_coverage", "item-1")],
            invocation_control_complete=False, invocation_paid_core_lower_bound=2, observed_core_requests=2,
            primary_core=2, r5_credit=False, unknown_requests=2))

    def test_control_evidence_gaps_preserve_known_paid_lower_bounds(self):
        cases = (
            ("observed-control-closed", "accept", (), True, 2, 2, 0),
            ("attempt-census-unclosed", "incomplete", (("cost_unknown", None),), False, 2, 2, 0),
            ("attempt-binding-unproved", "incomplete",
             (("cost_unknown", "item-3"), ("source_coverage", "item-3")), False, 2, 2, 2),
            ("call-journal-unclosed", "incomplete", (("cost_unknown", "item-3"),), False, 2, 2, 0),
            ("call-unowned", "incomplete", (("cost_unknown", "item-3"),), False, 2, 2, 1),
            ("charge-unproved", "incomplete", (("cost_unknown", "item-3"),), False, 1, None, 1),
            ("attempt-start-unproved", "incomplete", (("source_coverage", "item-3"),), False, 2, 2, 0),
            ("control-tail-unproved", "incomplete", (("cost_unknown", "item-3"),), False, 2, 2, 0),
        )
        for suffix, outcome, reasons, complete, paid, primary, unknown in cases:
            with self.subTest(case=suffix):
                self._assert_result(suffix, _expected(
                    outcome, reasons=reasons, invocation_control_complete=complete,
                    invocation_declared_control_core_requests=32, invocation_paid_core_lower_bound=paid,
                    observed_core_requests=2, primary_core=primary, r5_credit=False, report_written=False,
                    source_population_count=4, unknown_requests=unknown))
