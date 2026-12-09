"""Behavioral inventory for the offline opening oracle.

The public catalogue cases retain their original adapters and run through
kernel.run_case. The additional arithmetic vectors are conditional synthetic
calculations, not source-completeness or measured-price certificates.

The opening module must register the opening population_binding and
family_arithmetic variants on import. PredicateScope selects those variants.
No case ID, description, expected value or member path selects a handler.

The class inventory also requires three pure opening-module functions:

* price_query_plan(query_plan, raw_rows_by_family, *, owner_item_id) -> Result.
  The plan is the contract-native QueryPlan. The mapping supplies complete
  per-connection raw counts for non-recovery families. [] means a known empty
  root set, [0] means an empty queried connection, and [None] means one
  connection without a proved finite row count. Recovery has no new roots.
  Unknown contributions keep cost_unknown and the known physical lower bound.
* price_creation_ranges(population, inventory_item, target_runs, family)
  -> Result. Population, InventoryDemandItem and Family use their existing
  native forms. target_runs is the independently derived replay population,
  including mapped opening runs, as ordinary {run_id, created_at} arguments.
  Clip at B0 and that item's capture, then price every wire occurrence.
  Preserve a paid unresolved probe and source_coverage if splitting stops.
* job_connection_rows(population, target_runs, family) -> list | None.
  Each ordinary target record supplies run_id and its independently derived
  attempts, each with attempt and layout_id. Return ordered (R, raw_count)
  pairs, using the contract's nested-array roots and J(R) byte order. Return
  None when a required layout or suite mapping is unavailable. This function
  does not claim source qualification or invent runtime API identities.

The tests assert complete outcome/reason/state and declared-observation
projections. Extra computable observations remain legal, as in the kernel's
comparison contract. No test runner or additional public CI owner is added.
"""

from collections import Counter
from copy import deepcopy
import importlib
import unittest

from api42_oracle import kernel


BASE = kernel.SCHEMA_BASE
WIRE = BASE + "wire-forms.schema.json#/$defs/"
OPENING = BASE + "opening-proof.schema.json#/$defs/"
DEFAULT_PRIMARY = object()

# This list is independent of catalogue discovery. A dropped case cannot make
# the inventory pass merely because the remaining cases execute successfully.
OPENING_CASE_SUFFIXES = (
    "04-source-unavailable", "05-minimum-not-b0", "06-receipt-frontier",
    "07-old-run-rerun", "08-attempt-page-missing", "09-capped-midpoint",
    "10-unsplittable-cap", "11-empty-first", "13-terminal-missing",
    "14-wire-closed", "15-wire-half-open", "16-two-captures", "17-deleted",
    "18-nested-403", "19-nested-404", "20-raw-rows", "21-job-check-swapped",
    "22-latest-attempt-join", "23-exact-layout", "25-unbounded-dynamic",
    "26-wrong-layout-revision", "27-wrong-layout-event", "28-all-jobs",
    "29-transitive-closure", "30-edge-unproved", "31-three-attempt-copy-chain",
    "32-origin-unproved", "34-baseline-times-ten", "35-calendar-multiplicity",
    "36-parent-child", "37-simulated-queue", "38-finite-carry",
    "39-carry-bound-missing", "40-carry-placement-missing", "41-time-map-missing",
    "42-time-offset-conflict", "44-unfinished-legacy",
    "45-unfinished-projection-conflict", "46-root-scope-conflict",
    "47-bytes-digest-conflict", "48-projection-digest-conflict",
    "49-runtime-fixture-only", "50-layout-missing", "51-materialization-unproved",
    "52-copied-row-filtered", "53-rerun-policy-unproved",
    "54-empty-terminal-semantic", "55-finite-maximum-semantic",
    "56-two-copies-semantic", "57-unfinished-inventory-semantic",
)
ARITHMETIC_SUFFIXES = frozenset((
    "09-capped-midpoint", "11-empty-first", "14-wire-closed",
    "15-wire-half-open", "31-three-attempt-copy-chain",
    "54-empty-terminal-semantic",
))


class OpeningOracleTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        from test_protocol_catalogue import _neutral_catalogue

        super().setUpClass()
        probe = cls("test_catalogue_case_component_inventory")
        cls.bundle = kernel.Bundle(_neutral_catalogue(probe))
        if cls.bundle.digest_failures:
            raise AssertionError(cls.bundle.digest_failures)
        kernel.load_operation_modules()

    def _opening(self):
        return importlib.import_module("api42_oracle.opening")

    def _loaded(self, suffix):
        return self.bundle.load_case(self.bundle.case("c42-opening-format-" + suffix))

    def _assert_result(self, result, expected):
        self.assertIsInstance(result, kernel.Result)
        self.assertEqual(kernel.compare(result, expected), [])
        self.assertIsNone(result.receipt)
        for name, value in result.observations.items():
            spec = self.bundle.observations[name]
            self.assertIsNone(self.bundle.schemas.inline_first_error(value, spec.value_schema, BASE), name)

    def _arithmetic_answer(self, core, *, primary=DEFAULT_PRIMARY, graphql=0, points=0,
                           outcome="accept", reasons=(), extra=()):
        from test_protocol_catalogue import _expected

        observations = {
            "demand_core_requests": core,
            "graphql_points": points,
            "graphql_requests": graphql,
            "primary_core": core if primary is DEFAULT_PRIMARY else primary,
            "r5_credit": False,
        }
        observations.update(extra)
        return _expected(outcome, reasons=reasons,
                         observations=sorted(observations.items()))

    def _native(self, value, target):
        self.assertIsNone(self.bundle.schemas.first_error(value, WIRE + target), target)
        return value

    def _family(self, family_id, *, transport="rest", kind="page_waves",
                page_size=100, batch_size=1, roots="job_roots", unit="run",
                charged_units=1, points=None, count_basis="upper_bound", rule=None,
                prices=None):
        native = self._loaded("20-raw-rows").inputs.document("query").json()["jobs"][0]
        family = deepcopy(native)
        family.update(family_id=family_id, transport=transport, roots=roots,
                      connection_unit=unit, count_basis=count_basis)
        family["request_shape_digest"] = kernel.canonical_digest([family_id, page_size, kind])
        if rule is None:
            rule = {"kind": kind, "batch_size": batch_size}
            if kind == "page_waves":
                rule["page_size"] = page_size
        family["count_rule"] = rule
        family["prices"] = prices if prices is not None else [{
            "width": 1,
            "rate_resource": "core" if transport == "rest" else "graphql",
            "charge_class": "charged_rest" if transport == "rest" else "charged_graphql",
            "charged_units": charged_units,
            "graphql_cost": points,
            "charge_upper_bound": None,
            "charge_basis": "controlled derived arithmetic premise",
        }]
        return self._native(family, "Family")

    def _plan(self, *, jobs=(), recovery=(), supplemental=(), discovery=()):
        value = {
            "discovery": list(discovery), "frontier": [], "jobs": list(jobs),
            "supplemental": list(supplemental), "recovery": list(recovery),
        }
        for families in value.values():
            families.sort(key=lambda family: family["family_id"].encode("utf-8"))
        value["revision"] = kernel.canonical_digest(value)
        return self._native(value, "QueryPlan")

    def _recovery(self, family_id, caused_by, maximum, *, kind="extra_reads",
                  transport="rest", charge=1, prices=None):
        bound = "max_extra_per_base" if kind == "extra_reads" else "max_per_attempt"
        return self._family(
            family_id, transport=transport, roots=None, unit=None,
            charged_units=charge, prices=prices,
            rule={"kind": kind, "caused_by": caused_by, bound: maximum},
        )

    def _price(self, plan, rows):
        before = kernel.canonical_digest([plan, rows])
        result = self._opening().price_query_plan(plan, rows, owner_item_id="item-1")
        self.assertEqual(kernel.canonical_digest([plan, rows]), before)
        return result

    def _bind_population(self, population):
        population["source_digest"] = kernel.canonical_digest({
            name: value for name, value in population.items() if name != "source_digest"
        })
        return self._native(population, "Population")

    def _discovery_inputs(self, ranges, *, day_start="2026-02-01T00:00:00Z",
                          day_end="2026-02-02T00:00:00Z",
                          covered_through="2026-02-05T00:00:00Z",
                          page_size=1, result_limit=1000, slice_seconds=604800):
        loaded = self._loaded("14-wire-closed")
        population = deepcopy(loaded.inputs.document("population").json())
        population.update(creation_ranges=deepcopy(ranges), covered_through=covered_through)
        item = deepcopy(loaded.inputs.document("item-1").json())
        item["inventory"]["day"] = {"start": day_start, "end": day_end}
        family = self._family("family-1", roots="creation_ranges", unit=None,
                              rule={"kind": "creation_ranges", "slice_seconds": slice_seconds,
                                    "page_size": page_size, "result_limit": result_limit})
        plan = self._plan(discovery=(family,))
        item["inventory"]["query_profile_digest"] = plan["revision"]
        item["cost_rule"]["query_profile_digest"] = plan["revision"]
        self._bind_population(population)
        self._native(item, "InventoryDemandItem")
        return population, item, family

    def _price_discovery(self, population, item, runs, family):
        before = kernel.canonical_digest([population, item, runs, family])
        result = self._opening().price_creation_ranges(population, item, runs, family)
        self.assertEqual(kernel.canonical_digest([population, item, runs, family]), before)
        return result

    def test_catalogue_case_component_inventory(self):
        declared = self.bundle.parse_bound("opening-format-cases.json")["cases"]
        semantic = [entry for entry in declared if entry["operation"] != "field_schema"]
        self.assertEqual([entry["case_id"] for entry in semantic],
                         ["c42-opening-format-" + suffix for suffix in OPENING_CASE_SUFFIXES])
        self.assertEqual(Counter(entry["operation"] for entry in semantic),
                         {"population_binding": 44, "family_arithmetic": 6})
        expected_matrix = []
        for suffix in OPENING_CASE_SUFFIXES:
            components = ("pod",) if suffix == "49-runtime-fixture-only" else ("producer", "replay")
            operation = "family_arithmetic" if suffix in ARITHMETIC_SUFFIXES else "population_binding"
            expected_matrix.append(("c42-opening-format-" + suffix, components, operation))
        rows = [self.bundle.case(entry["case_id"]) for entry in semantic]
        self.assertEqual([(row.case_id, row.components, row.operation) for row in rows], expected_matrix)
        self.assertEqual(sum(len(row.components) for row in rows), 99)
        for row in rows:
            with self.subTest(case=row.case_id, operation=row.operation):
                # run_case executes every listed component and compares all
                # reasons, states and declared observations. NOT_IMPLEMENTED
                # and any component disagreement are failures, not skips.
                run = kernel.run_case(self.bundle, row)
                self.assertEqual((run.status, run.detail), ("PASS", ""))

    def test_discovery_clips_each_day_and_preserves_wire_overlap(self):
        # The old candidate predates the day by more than
        # 35 days. No cutoff removes it. Each day has its own capture fence.
        runs = [
            {"run_id": "9007199254740993", "created_at": "2025-12-01T12:00:00Z"},
            {"run_id": "9007199254740994", "created_at": "2026-02-03T00:00:00Z"},
            {"run_id": "9007199254740995", "created_at": "2026-02-03T12:00:00Z"},
            {"run_id": "9007199254740996", "created_at": "2026-02-04T12:00:00Z"},
        ]
        ranges = [{"start": "2025-12-01T00:00:00Z", "end": "2026-02-09T00:00:00Z",
                   "bounds": "closed"}]
        for start, end, bounds, requests in (
                ("2026-02-01T00:00:00Z", "2026-02-02T00:00:00Z", "closed", 2),
                ("2026-02-02T00:00:00Z", "2026-02-03T00:00:00Z", "closed", 3),
                ("2026-02-01T00:00:00Z", "2026-02-02T00:00:00Z", "half_open", 1)):
            with self.subTest(day=start, bounds=bounds):
                scoped = deepcopy(ranges)
                scoped[0]["bounds"] = bounds
                population, item, family = self._discovery_inputs(
                    scoped, day_start=start, day_end=end, slice_seconds=7776000)
                self._assert_result(self._price_discovery(population, item, runs, family),
                                    self._arithmetic_answer(requests))

        population, item, family = self._discovery_inputs(ranges, slice_seconds=7776000)
        self._assert_result(self._price_discovery(population, item, [], family),
                            self._arithmetic_answer(1))

        # Distinct closed queries pay their shared row twice. A half-open
        # completion filter cannot remove that closed-wire occurrence.
        for bounds, requests, counts in (("closed", 4, [2, 2]), ("half_open", 3, [1, 2])):
            with self.subTest(overlap=bounds):
                scoped = [
                    {"start": "2026-02-01T00:00:00Z", "end": "2026-02-02T00:00:00Z", "bounds": bounds},
                    {"start": "2026-02-02T00:00:00Z", "end": "2026-02-03T00:00:00Z", "bounds": bounds},
                ]
                overlap_runs = [
                    {"run_id": "101", "created_at": "2026-02-01T12:00:00Z"},
                    {"run_id": "102", "created_at": "2026-02-02T00:00:00Z"},
                    {"run_id": "103", "created_at": "2026-02-02T12:00:00Z"},
                ]
                expected = self._arithmetic_answer(requests, extra=(
                    ("opening_root_row_counts", counts),
                    ("opening_wire_occurrences", sum(counts)),
                    ("opening_deduplicated_candidates", 3),
                ))
                single_range = [{"start": scoped[0]["start"], "end": scoped[1]["end"], "bounds": bounds}]
                for declared, seconds in ((scoped, 604800), (single_range, 86400)):
                    with self.subTest(slice_seconds=seconds):
                        population, item, family = self._discovery_inputs(declared, slice_seconds=seconds)
                        self._assert_result(
                            self._price_discovery(population, item, overlap_runs, family), expected)

    def test_discovery_bisects_above_1000_at_floored_utc_second(self):
        ranges = [{"start": "2026-02-02T00:00:00Z", "end": "2026-02-02T00:00:03Z",
                   "bounds": "closed"}]
        population, item, family = self._discovery_inputs(ranges, page_size=100)
        times = (["2026-02-02T00:00:00.5Z"] * 500 + ["2026-02-02T00:00:01Z"] +
                 ["2026-02-02T00:00:01.25Z"] * 500)
        runs = [{"run_id": str(9007199254740993 + index), "created_at": instant}
                for index, instant in enumerate(times)]
        # Parent 1001 > 1000. Floor(1.5 seconds) = 1 second. Each closed
        # child has 501 rows, so one probe + six pages + six pages = 13.
        self._assert_result(self._price_discovery(population, item, runs, family),
                            self._arithmetic_answer(13, extra=(
                                ("opening_split_midpoint", "2026-02-02T00:00:01Z"),
                                ("opening_parent_probe_requests", 1),
                                ("opening_child_requests", 12),
                                ("opening_child_wire_occurrences", 1002),
                                ("opening_deduplicated_candidates", 1001),
                            )))
        # Equality to the cap is not a subdivision: retain page one and
        # read the nine remaining pages, without charging page one twice.
        self._assert_result(self._price_discovery(population, item, runs[:1000], family),
                            self._arithmetic_answer(10))

    def test_discovery_keeps_paid_unsplittable_probe(self):
        ranges = [{"start": "2026-02-02T00:00:00Z", "end": "2026-02-02T00:00:01Z",
                   "bounds": "closed"}]
        population, item, family = self._discovery_inputs(ranges, page_size=100)
        runs = [{"run_id": str(9007199254740993 + index), "created_at": "2026-02-02T00:00:00.5Z"}
                for index in range(1001)]
        self._assert_result(self._price_discovery(population, item, runs, family),
                            self._arithmetic_answer(1, outcome="incomplete",
                                                    reasons=(("source_coverage", "item-1"),)))

    def test_fallback_prices_100_and_30_as_distinct_retry_families(self):
        jobs = [self._family("family-100", page_size=100, charged_units=2),
                self._family("family-30", page_size=30, charged_units=7)]
        recovery = [self._recovery("family-101", "family-100", 3, charge=2),
                    self._recovery("family-31", "family-30", 3, charge=7)]
        plan = self._plan(jobs=jobs, recovery=recovery)
        # Fixed answers exercise empty, exact-boundary and partial pages.
        # Different prices ensure the two page-size families cannot merge.
        for n, requests, primary in (
                (0, 8, 36), (30, 8, 36), (31, 12, 64), (100, 20, 120),
                (101, 24, 128), (300, 52, 304), (301, 60, 340)):
            with self.subTest(raw_jobs=n):
                rows = {"family-100": [n], "family-30": [n]}
                self._assert_result(self._price(plan, rows),
                                    self._arithmetic_answer(requests, primary=primary))
        self._assert_result(self._price(plan, {"family-100": [], "family-30": []}),
                            self._arithmetic_answer(0))

    def test_recovery_probes_count_base_retries_at_width_one(self):
        def graphql_price(width, points):
            return {"width": width, "rate_resource": "graphql", "charge_class": "charged_graphql",
                    "charged_units": points, "graphql_cost": points, "charge_upper_bound": None,
                    "charge_basis": "controlled derived arithmetic premise"}

        prices = [graphql_price(1, 2), graphql_price(100, 10)]
        base = self._family("family-1", transport="graphql", page_size=100,
                            batch_size=100, charged_units=2, prices=deepcopy(prices))
        unrelated_prices = [graphql_price(5, 7)]
        unrelated = self._family("family-2", transport="graphql", kind="node_batches",
                                 batch_size=5, roots="run_metadata", unit="run",
                                 prices=deepcopy(unrelated_prices))
        recovery = [
            self._recovery("family-3", "family-1", 3, transport="graphql", prices=deepcopy(prices)),
            self._recovery("family-4", "family-2", 2, transport="graphql", prices=deepcopy(unrelated_prices)),
            self._recovery("family-5", "family-1", 2, kind="per_attempt_reads", charge=3),
        ]
        plan = self._plan(jobs=(base,), supplemental=(unrelated,), recovery=recovery)
        rows = {"family-1": [1] * 100 + [201], "family-2": [0] * 5}
        # Base: widths [100,1,1,1], four requests and 16 points. Three
        # retries add 12 requests and 48 points. The scalar probes cost
        # 2*(4+12)=32 REST calls at width one, not GraphQL batch width.
        # The unrelated family's three calls cost 21 points, not probes.
        self._assert_result(self._price(plan, rows),
                            self._arithmetic_answer(32, primary=96, graphql=19, points=85))

    def test_unknown_counts_prices_and_recovery_bounds_keep_cost_unknown(self):
        base = self._family("family-1", page_size=100)
        retry = self._recovery("family-2", "family-1", 3)
        missing_price = deepcopy(base)
        missing_price["prices"] = []
        vectors = (
            ("unbounded raw jobs", self._plan(jobs=(base,), recovery=(retry,)), {"family-1": [None]}, 4),
            ("unproved retry maximum", self._plan(jobs=(base,), recovery=(
                self._recovery("family-2", "family-1", None),)), {"family-1": [101]}, 2),
            ("unproved scalar maximum", self._plan(jobs=(base,), recovery=(
                self._recovery("family-2", "family-1", None, kind="per_attempt_reads"),)),
             {"family-1": [101]}, 2),
            ("unproved primary charge", self._plan(jobs=(missing_price,)), {"family-1": [101]}, 2),
        )
        for label, plan, rows, known_requests in vectors:
            with self.subTest(missing=label):
                expected = self._arithmetic_answer(
                    known_requests, primary=None, outcome="incomplete",
                    reasons=(("cost_unknown", "item-1"),))
                self._assert_result(self._price(plan, rows), expected)
        # A price for a nonexistent request is not a missing contribution.
        self._assert_result(self._price(self._plan(jobs=(missing_price,)), {"family-1": []}),
                            self._arithmetic_answer(0))

    def test_completion_membership_is_half_open_and_independent_of_parents(self):
        from test_protocol_catalogue import _expected

        loaded = self._loaded("20-raw-rows")
        inputs = loaded.inputs
        interval_schema = BASE + "common.schema.json#/$defs/Interval"
        scope = next(document.json() for document in inputs.with_role("operation_input")
                     if document.schema_uri == OPENING + "PredicateScope")
        day_id = scope["completion_day_document_id"]
        # All ten raw rows remain in scope. The first day has two actual
        # executions, not three after counting its retained copy again.
        # The next day's three completed jobs have an open parent attempt.
        for start, end, jobs, attempts in (
                ("2026-02-01T00:00:00Z", "2026-02-02T00:00:00Z", 2, 1),
                ("2026-02-02T00:00:00Z", "2026-02-03T00:00:00Z", 3, 0),
                ("2026-02-02T06:01:00Z", "2026-02-02T06:03:00Z", 2, 0),
                ("2026-02-03T00:00:00Z", "2026-02-04T00:00:00Z", 0, 0)):
            with self.subTest(start=start, end=end):
                interval = {"start": start, "end": end}
                self.assertIsNone(self.bundle.schemas.first_error(interval, interval_schema))
                documents = [kernel.Document(document.document_id, document.role, document.schema_uri,
                                             kernel.canonical_json(interval), "derived-interval.json")
                             if document.document_id == day_id else document for document in inputs.documents]
                scoped = kernel.CaseInputs(inputs.operation, inputs.components, documents, self.bundle)
                expected = _expected(observations=sorted({
                    "opening_copied_rows": 1, "opening_day_completed_attempts": attempts,
                    "opening_day_originating_jobs": jobs, "opening_executed_rows": 5,
                    "opening_originating_executions": 5, "opening_raw_resource_rows": 10,
                    "opening_skipped_rows": 2, "opening_unstarted_rows": 2, "r5_credit": False,
                }.items()))
                handler = kernel.REGISTRY.select(scoped)
                for component in inputs.components:
                    with self.subTest(component=component):
                        self._assert_result(handler.function(scoped, component), expected)

    def test_job_connections_keep_all_raw_rows_and_require_suite_mapping(self):
        opening = self._opening()
        population = deepcopy(self._loaded("20-raw-rows").inputs.document("population").json())
        runs = [{"run_id": "9007199254740993", "attempts": [
            {"attempt": 1, "layout_id": "layout-first"},
            {"attempt": 2, "layout_id": "layout-rerun"},
        ]}]
        repository = population["repository_id"]
        expected = {
            "run": [(["run", repository, "9007199254740993"], 10)],
            "attempt": [(["attempt", repository, "9007199254740993", "1"], 5),
                        (["attempt", repository, "9007199254740993", "2"], 5)],
            "check_suite": [(["check_suite", repository, "9007199254740993", "suite-ci"], 10)],
        }
        for unit, connections in expected.items():
            with self.subTest(unit=unit):
                family = self._family("family-1", unit=unit)
                self.assertEqual(opening.job_connection_rows(population, runs, family), connections)

        # A missing required suite slot cannot become an attempt/run root,
        # an invented slot, a skipped row or an empty successful connection.
        for layout_index in range(2):
            with self.subTest(null_suite_layout=layout_index):
                missing = deepcopy(population)
                missing["layouts"][layout_index]["jobs"][0]["suite_slot"] = None
                self._bind_population(missing)
                self.assertIsNone(opening.job_connection_rows(
                    missing, runs, self._family("family-1", unit="check_suite")))
                self.assertEqual(opening.job_connection_rows(
                    missing, runs, self._family("family-1", unit="run")), expected["run"])
        missing = deepcopy(population)
        missing["layouts"] = [layout for layout in missing["layouts"] if layout["layout_id"] != "layout-rerun"]
        self._bind_population(missing)
        self.assertIsNone(opening.job_connection_rows(missing, runs, self._family("family-1")))

    def test_populated_provenance_claims_remain_unqualified_without_false_demand_fault(self):
        from test_protocol_catalogue import _expected

        inputs = self._loaded("49-runtime-fixture-only").inputs
        scope_document = next(document for document in inputs.with_role("operation_input")
                              if document.schema_uri == OPENING + "PredicateScope")
        scope = scope_document.json()
        qualification_document = inputs.document(scope["qualification_context_document_id"])
        qualification = qualification_document.json()
        source = inputs.document("raw")
        run = {"run_id": "9007199254740993", "run_attempt": 1}
        member = {"payload": dict(run, member="derived-inventory.json"),
                  "digest": kernel.sha256_digest(source.raw)}
        second_item = deepcopy(inputs.document("item-1").json())
        second_item["item_id"] = "item-2"

        def derived(claim, selected_sources):
            selected = deepcopy(scope)
            selected["item_ids"] = ["item-1", "item-2"]
            selected["source_document_ids"] = list(selected_sources)
            if claim is None:
                selected["qualification_context_document_id"] = None
            replacements = {scope_document.document_id: selected,
                            qualification_document.document_id: claim}
            documents = [
                kernel.Document(document.document_id, document.role, document.schema_uri,
                                kernel.canonical_json(replacements[document.document_id]),
                                "derived-provenance.json")
                if document.document_id in replacements else document
                for document in inputs.documents
                if document.document_id != qualification_document.document_id or claim is not None
            ]
            documents.append(kernel.Document(
                "item-2", "reading_demand", WIRE + "InventoryDemandItem",
                kernel.canonical_json(second_item), "derived-provenance-item.json"))
            result = kernel.CaseInputs(inputs.operation, inputs.components, documents, self.bundle)
            self.assertTrue(all(check.valid for check in result.schema_checks()))
            return result

        incomplete = _expected(
            "incomplete", reasons=(("source_coverage", "item-1"), ("source_coverage", "item-2")),
            observations=(("r5_credit", False),))
        invalid = _expected("reject", reasons=(("demand_invalid", None),),
                            observations=(("r5_credit", False),))

        def check(claim, selected_sources, expected):
            scoped = derived(claim, selected_sources)
            handler = kernel.REGISTRY.select(scoped)
            for component in scoped.components:
                with self.subTest(component=component):
                    result = handler.function(scoped, component)
                    self._assert_result(result, expected)
                    self.assertEqual(result.observations, {"r5_credit": False})

        # Matching claimed identities and retained bytes still provide no
        # actual own-token authority. Missing evidence is not a demand fault.
        for supplied_run, supplied_member in (
                (run, member), (None, member), (run, None), (None, None)):
            for selected_sources in ((), ("raw",)):
                with self.subTest(run=supplied_run, member=supplied_member,
                                  sources=selected_sources):
                    claim = dict(qualification, producer_run=supplied_run,
                                 inventory_member=supplied_member)
                    check(claim, selected_sources, incomplete)
        with self.subTest(authority="no qualification context"):
            check(None, (), incomplete)

        # A contradiction stays invalid even when source authority is absent.
        for field, value in (("run_id", "9007199254740994"), ("run_attempt", 2)):
            conflicting_member = deepcopy(member)
            conflicting_member["payload"][field] = value
            for selected_sources in ((), ("raw",)):
                with self.subTest(conflicting_identity=field, sources=selected_sources):
                    check(dict(qualification, producer_run=run,
                               inventory_member=conflicting_member), selected_sources, invalid)
        with self.subTest(boundary="different repository"):
            check(dict(qualification, producer_run=run, inventory_member=member,
                       repository_id="9007199254740996"), ("raw",), invalid)
        with self.subTest(reference="dangling selected source"):
            check(dict(qualification, producer_run=run, inventory_member=member),
                  ("absent-source",), invalid)
