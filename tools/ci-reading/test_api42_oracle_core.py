"""Behavioral inventories for the offline core operations.

This file is a helper for test_protocol_catalogue, not another CI entry point.
Catalogue cases keep their documented scopes. Generated values exercise the
same registry handlers, except the full reader-binding and Price predicates,
which take native contract objects rather than extending a pinned adapter.
"""

from collections import Counter
from copy import deepcopy
from importlib import import_module
from itertools import product
import json
import os
from pathlib import Path
import unittest

from api42_oracle import kernel


WIRE = kernel.SCHEMA_BASE + "wire-forms.schema.json#/$defs/"
ADAPTER = kernel.SCHEMA_BASE + "operation-input.schema.json#/$defs/"
SLOTS = ("discovery", "frontier", "jobs", "supplemental", "recovery")
ROOTS = ("creation_ranges", "frontier_roots", "job_roots", "run_metadata",
         "attempt_metadata", "job_metadata", "reader_invocations", None)
RULES = ("creation_ranges", "node_batches", "page_waves", "extra_reads", "per_attempt_reads")
TRANSPORTS = ("rest", "graphql")
UNITS = (None, "run", "attempt", "check_suite", "job", "invocation")
# Absent, scalar, and two distinct non-scalar widths are independent classes.
BATCH_SIZES = (None, 1, 2, 100)

# The legal class list precedes the cross-product executor. It is independent
# of the implementation and the catalogue's canned family-cell examples.
BASE_FAMILY_MAPPINGS = (
    ("discovery", "creation_ranges", "creation_ranges", "rest", None, "range"),
    ("frontier", "frontier_roots", "node_batches", "rest", "run", "run"),
    ("frontier", "frontier_roots", "node_batches", "graphql", "run", "run"),
    ("jobs", "job_roots", "page_waves", "rest", "run", "run"),
    ("jobs", "job_roots", "page_waves", "rest", "attempt", "attempt"),
    ("jobs", "job_roots", "page_waves", "rest", "check_suite", "check_suite"),
    ("jobs", "job_roots", "page_waves", "graphql", "run", "run"),
    ("jobs", "job_roots", "page_waves", "graphql", "attempt", "attempt"),
    ("jobs", "job_roots", "page_waves", "graphql", "check_suite", "check_suite"),
    ("supplemental", "run_metadata", "node_batches", "rest", "run", "run"),
    ("supplemental", "run_metadata", "node_batches", "graphql", "run", "run"),
    ("supplemental", "run_metadata", "page_waves", "rest", "run", "run"),
    ("supplemental", "run_metadata", "page_waves", "graphql", "run", "run"),
    ("supplemental", "attempt_metadata", "node_batches", "rest", "attempt", "attempt"),
    ("supplemental", "attempt_metadata", "node_batches", "graphql", "attempt", "attempt"),
    ("supplemental", "attempt_metadata", "page_waves", "rest", "attempt", "attempt"),
    ("supplemental", "attempt_metadata", "page_waves", "graphql", "attempt", "attempt"),
    ("supplemental", "job_metadata", "node_batches", "rest", "job", "job"),
    ("supplemental", "job_metadata", "node_batches", "graphql", "job", "job"),
    ("supplemental", "job_metadata", "page_waves", "rest", "job", "job"),
    ("supplemental", "job_metadata", "page_waves", "graphql", "job", "job"),
    ("supplemental", "reader_invocations", "node_batches", "rest", "invocation", "invocation"),
)
READER_FAILURE_CLASSES = (
    "non_legion_demand_in_legion_stream", "missing_reader_caller",
    "caller_not_bounded_rolling_hour", "bound_value_not_caps",
    "bound_interval_misses_week", "budget_owner_not_population",
    "repository_mapping_mismatch", "different_or_second_workflow",
    "double_exclusion_or_second_allowance",
)
SELF_TEST_OBLIGATIONS = (
    "core.K01-family-matrix", "core.K02-root-mappings", "core.K04-reader-binding",
    "core.K06-decimal-rfc8785-utf8", "core.K07-family-page-domain-isolation",
    "core.K09-page-waves", "core.K10-physical-caps-price-precedence",
    "core.K21-append-only-refetch", "core.K31-repository-service-isolation",
)
CORE_COUNTS = {"demand_shape": 41, "canonical_connections": 16,
               "report_history": 14, "weekly_completion": 12,
               "population_binding": 10, "family_arithmetic": 6}


def _doc(document_id, role, schema_uri, value):
    raw = json.dumps(value, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    return kernel.Document(document_id, role, schema_uri, raw, "synthetic/input.json")


def _rehash(value, field):
    value[field] = kernel.canonical_digest({key: item for key, item in value.items() if key != field})


def _plan(family, slot, base=None):
    plan = {name: [] for name in SLOTS}
    plan[slot].append(family)
    if base is not None:
        plan["frontier"].append(base)
    for name in SLOTS:
        plan[name].sort(key=lambda row: row["family_id"].encode("utf-8"))
    _rehash(plan, "revision")
    return plan


def _family(slot, roots, kind, transport, unit, batch_size):
    rule = {
        "creation_ranges": {"kind": kind, "slice_seconds": 86400, "page_size": 37, "result_limit": 999},
        "node_batches": {"kind": kind},
        "page_waves": {"kind": kind, "page_size": 37},
        "extra_reads": {"kind": kind, "caused_by": "family-999", "max_extra_per_base": 3},
        "per_attempt_reads": {"kind": kind, "caused_by": "family-999", "max_per_attempt": 2},
    }[kind]
    if batch_size is not None:
        rule["batch_size"] = batch_size
    price = {"width": 1, "rate_resource": "core" if transport == "rest" else "graphql",
             "charge_class": "charged_rest" if transport == "rest" else "charged_graphql",
             "charged_units": 1 if transport == "rest" else None,
             "graphql_cost": 3 if transport == "graphql" else None,
             "charge_upper_bound": None, "charge_basis": "derived template price"}
    return {"family_id": "family-117", "transport": transport,
            "request_shape_digest": kernel.canonical_digest(["template", slot, roots, kind]),
            "roots": roots, "count_rule": rule, "connection_unit": unit,
            "count_basis": "upper_bound" if kind in ("extra_reads", "per_attempt_reads") else "exact",
            "prices": [dict(price, width=width) for width in range(1, (batch_size or 1) + 1)],
            "evidence_ref": None}


class CoreOracleTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        value = os.environ.get("API42_NEUTRAL_CATALOGUE")
        if not value or not Path(value).is_file():
            raise AssertionError("API42_NEUTRAL_CATALOGUE must name the neutral catalogue.json")
        cls.bundle = kernel.Bundle(Path(value).resolve())
        if cls.bundle.digest_failures:
            raise AssertionError(cls.bundle.digest_failures)
        kernel.load_operation_modules()

    def _values(self, case_id):
        inputs = self.bundle.load_case(self.bundle.case(case_id)).inputs
        return {document.document_id: deepcopy(document.json()) for document in inputs.documents}

    def _execute(self, operation, documents, components):
        inputs = kernel.CaseInputs(operation, components, documents, self.bundle)
        handler = kernel.REGISTRY.select(inputs)
        results = [handler.function(inputs, component) for component in components]
        for result in results:
            self.assertIsInstance(result, kernel.Result)
            self.assertTrue(result.same_as(results[0]), "components compute different results")
        return results[0]

    def _execute_values(self, case_id, values):
        inputs = self.bundle.load_case(self.bundle.case(case_id)).inputs
        metadata = {document.document_id: (document.role, document.schema_uri) for document in inputs.documents}
        documents = [_doc(name, *metadata.get(name, ("run_report", WIRE + "RunReport")), value)
                     for name, value in values.items()]
        return self._execute(inputs.operation, documents, inputs.components)

    def _adapter(self, operation, target, value, components=None):
        if components is None:
            components = ("producer", "pod", "replay", "runtime") if operation == "canonical_connections" else ("producer", "replay")
        return self._execute(operation, (_doc("operation_input", "operation_input", ADAPTER + target, value),), components)

    def _assert_result(self, result, outcome="accept", reasons=(), item_states=(), **observations):
        self.assertIsInstance(result, kernel.Result)
        self.assertEqual(result.outcome, outcome)
        self.assertEqual(result.reasons, kernel.normalize_reasons(reasons))
        self.assertEqual(result.item_states, tuple(item_states))
        for name, expected in observations.items():
            self.assertIn(name, result.observations, f"missing computed observation {name}")
            self.assertTrue(kernel.json_equal(result.observations[name], expected),
                            f"{name}: expected {expected!r}, computed {result.observations[name]!r}")

    def _catalogue_operation(self, operation):
        appendix = self.bundle.parse_bound("core-format-cases.json")
        declared = [entry for entry in appendix["cases"] if entry["operation"] != "field_schema"]
        self.assertEqual(Counter(entry["operation"] for entry in declared), Counter(CORE_COUNTS))
        self.assertEqual(len({entry["case_id"] for entry in declared}), 99)
        selected = [entry for entry in declared if entry["operation"] == operation]
        self.assertEqual(len(selected), CORE_COUNTS[operation])
        failures = []
        for entry in selected:
            row = self.bundle.case(entry["case_id"])
            self.assertEqual((row.operation, row.member, row.components),
                             (entry["operation"], entry["member"], tuple(entry["components"])))
            # run_case executes every declared component and compares the whole
            # reason/state projection, not merely an accepting outcome.
            run = kernel.run_case(self.bundle, row)
            if run.status != "PASS":
                failures.append((run.case_id, row.components, run.status, run.detail))
        self.assertEqual(failures, [])

    def test_catalogue_demand_shape_cases(self):
        self._catalogue_operation("demand_shape")

    def test_catalogue_canonical_connection_cases(self):
        self._catalogue_operation("canonical_connections")

    def test_catalogue_report_history_cases(self):
        self._catalogue_operation("report_history")

    def test_catalogue_weekly_completion_cases(self):
        self._catalogue_operation("weekly_completion")

    def test_catalogue_reader_and_service_binding_cases(self):
        self._catalogue_operation("population_binding")

    def test_catalogue_family_arithmetic_cases(self):
        self._catalogue_operation("family_arithmetic")

    def test_k01_full_family_cell_inventory(self):
        legal = set()
        for slot, roots, kind, transport, unit, _ in BASE_FAMILY_MAPPINGS:
            widths = (None,) if kind == "creation_ranges" else (
                (1,) if transport == "rest" else (1, 2, 100))
            legal.update((slot, roots, kind, transport, unit, width) for width in widths)
        legal.update(("recovery", None, "extra_reads", transport, None, None) for transport in TRANSPORTS)
        legal.add(("recovery", None, "per_attempt_reads", "rest", None, None))
        self.assertEqual(len(BASE_FAMILY_MAPPINGS), 22)
        cells = tuple(product(SLOTS, ROOTS, RULES, TRANSPORTS, UNITS, BATCH_SIZES))
        self.assertEqual(len(cells), 9600)
        # Missing implementation fails once, before the exhaustive subtests.
        probe = _plan(_family("discovery", "creation_ranges", "creation_ranges", "rest", None, None),
                      "discovery")
        self._assert_result(self._execute(
            "demand_shape", (_doc("query_plan", "query_plan", WIRE + "QueryPlan", probe),),
            ("producer", "replay")))
        visited = set()
        for cell in cells:
            with self.subTest(cell=cell):
                slot, roots, kind, transport, unit, batch_size = cell
                family = _family(*cell)
                base = None
                if kind in ("extra_reads", "per_attempt_reads"):
                    base = _family("frontier", "frontier_roots", "node_batches", transport, "run", 1)
                    base["family_id"] = "family-999"
                    family["request_shape_digest"] = base["request_shape_digest"]
                plan = _plan(family, slot, base)
                result = self._execute("demand_shape", (_doc("query_plan", "query_plan", WIRE + "QueryPlan", plan),), ("producer", "replay"))
                if cell in legal:
                    self._assert_result(result)
                else:
                    self._assert_result(result, "reject", (("demand_invalid", None),))
                    self.assertEqual(result.observations, {})
                visited.add(cell)
        self.assertEqual(visited, set(cells))
        self.assertTrue(legal <= visited)

    def test_k02_six_root_encodings_cover_every_base_mapping(self):
        repository, run = "9007199254744997", "18446744073709551619"
        roots = {
            "range": ["range", repository, "2027-04-01T00:00:00.000000Z", "2027-04-02T00:00:00.000000Z", "half_open"],
            "run": ["run", repository, run],
            "attempt": ["attempt", repository, run, "13"],
            "check_suite": ["check_suite", repository, run, "suite-\u03bb"],
            "job": ["job", repository, run, "13", "compile", {"z": [2, 1], "a": {"x": True}}, "9"],
            "invocation": ["invocation", repository, "invocation-\u00e9"],
        }
        seen = set()
        for slot, root_name, rule, transport, unit, encoding in BASE_FAMILY_MAPPINGS:
            with self.subTest(slot=slot, roots=root_name, rule=rule, transport=transport, unit=unit):
                family = _family(slot, root_name, rule, transport, unit, None if rule == "creation_ranges" else 1)
                plan = _plan(family, slot)
                self._assert_result(self._execute("demand_shape", (_doc("query_plan", "query_plan", WIRE + "QueryPlan", plan),), ("producer", "replay")))
                root = roots[encoding]
                value = {"domain": "runtime", "owner_item_id": "item-77", "known": True,
                         "entries": [{"family": family["family_id"], "connection": root, "source_domain": "runtime"}]}
                result = self._adapter("canonical_connections", "CanonicalConnections", value)
                self._assert_result(result, connections_digest=kernel.canonical_digest([[family["family_id"], root]]), core_connection_count=1)
                for recovery_rule in ("extra_reads", "per_attempt_reads"):
                    with self.subTest(recovery_rule=recovery_rule):
                        recovery_transport = transport if recovery_rule == "extra_reads" else "rest"
                        recovery = _family("recovery", None, recovery_rule, recovery_transport, None, None)
                        recovery["family_id"] = "family-118"
                        recovery["count_rule"]["caused_by"] = family["family_id"]
                        if recovery_rule == "extra_reads":
                            recovery["request_shape_digest"] = family["request_shape_digest"]
                        recovered_plan = deepcopy(plan)
                        recovered_plan["recovery"] = [recovery]
                        _rehash(recovered_plan, "revision")
                        self._assert_result(self._execute(
                            "demand_shape",
                            (_doc("query_plan", "query_plan", WIRE + "QueryPlan", recovered_plan),),
                            ("producer", "replay")))
                        documents = (
                            _doc("operation_input", "operation_input", ADAPTER + "CanonicalConnections", value),
                            _doc("query_plan", "query_plan", WIRE + "QueryPlan", recovered_plan),
                        )
                        result = self._execute("canonical_connections", documents,
                                               ("producer", "pod", "replay", "runtime"))
                        self._assert_result(
                            result, connections_digest=kernel.canonical_digest([[family["family_id"], root]]),
                            core_connection_count=1)
                        # Recovery owns paid requests, never an independent
                        # connection, for every one of the base mappings.
                        independent = deepcopy(value)
                        independent["entries"].append({
                            "family": recovery["family_id"], "connection": root,
                            "source_domain": "runtime"})
                        documents = (
                            _doc("operation_input", "operation_input", ADAPTER + "CanonicalConnections", independent),
                            _doc("query_plan", "query_plan", WIRE + "QueryPlan", recovered_plan),
                        )
                        result = self._execute("canonical_connections", documents,
                                               ("producer", "pod", "replay", "runtime"))
                        self._assert_result(result, "reject", (("demand_invalid", "item-77"),))
                seen.add((slot, root_name, rule, transport, unit, encoding))
        self.assertEqual(seen, set(BASE_FAMILY_MAPPINGS))
        self.assertEqual({entry[-1] for entry in seen}, set(roots))
        case_id = "c42-valid-history-recovery-base-page-ownership"
        values = self._values(case_id)
        result = self._execute_values(case_id, values)
        self._assert_result(result, item_states=({"item_id": "item-2", "state": "complete"}, {"item_id": "item-101", "state": "complete"}), history_retained_requests=2, history_completed_pages=1, r5_credit=False)
        # A paid recovery call cannot become a second page-owning family.
        recovery = values["query_plan"]["recovery"][0]["family_id"]
        inventory = values["run_report"]["items"][0]["inventory"]
        inventory["pages"][0]["family"] = recovery
        result = self._execute_values(case_id, values)
        self._assert_result(result, "unserved", (("demand_invalid", "item-101"), ("demand_invalid", "item-2")), r5_credit=False)

    def test_k04_all_nine_reader_binding_failure_classes(self):
        # The full predicate is intentionally separate from the narrower
        # ReaderBindingContext catalogue adapter.
        predicate = import_module("api42_oracle.core").reader_binding
        values = self._values("c42-valid-reader-binding-context")
        demand, population = values["reading_demand"], values["population"]
        workflow = demand["reader"]["workflow_path"]
        caller_ids = [demand["reader"]["callers"][resource] for resource in ("core", "graphql")]
        callers = []
        for resource, caller_id in zip(("core", "graphql"), caller_ids):
            callers.append({
                "caller_id": caller_id, "budget_owner_kind": "actions_repository",
                "budget_owner_id": population["repository_id"], "rate_resource": resource,
                "load_relation": "bounded",
                "evidence_ref": deepcopy(population["reader_schedule"]["evidence_ref"]),
                "observed_events": [], "observation_coverage": [],
                "bound": {"value": demand["caps"][resource], "interval": deepcopy(demand["week"]),
                          "justification": "derived enforced reader cap", "recurrence": "rolling_hour"},
                "content_creating_units": 0, "arrival_mapping": None,
            })
        manifest = {"schema_version": 1, "producer_revision": "3" * 40, "callers": callers}
        _rehash(manifest, "source_digest")
        arguments = {
            "demand": demand, "population": population, "background_manifest": manifest,
            "stream_repository": demand["repository"]["name"],
            "source_mapping": values["operation_input"]["source_mapping"],
            "excluded_workflow_paths": [workflow], "excluded_caller_ids": caller_ids,
        }
        self._assert_result(predicate(**deepcopy(arguments)), r5_credit=False)
        failures = {name: [] for name in READER_FAILURE_CLASSES}

        def add(name, variant, *changes):
            failures[name].append((variant, changes))

        add("non_legion_demand_in_legion_stream", "other_repository",
            (("demand", "repository", "name"), "example/another"),
            (("source_mapping", 0, "repository"), "example/another"))
        for index, resource in enumerate(("core", "graphql")):
            caller = ("background_manifest", "callers", index)
            add("missing_reader_caller", resource,
                (("background_manifest", "callers"), [callers[1 - index]]))
            add("caller_not_bounded_rolling_hour", resource + "_load",
                (caller + ("load_relation",), "fixed"),
                (caller + ("bound",), None),
                (caller + ("content_creating_units",), None))
            add("caller_not_bounded_rolling_hour", resource + "_recurrence",
                (caller + ("bound", "recurrence"), "once"))
            add("bound_value_not_caps", resource,
                (caller + ("bound", "value"), 1001))
            add("bound_interval_misses_week", resource + "_start",
                (caller + ("bound", "interval", "start"), "2026-01-05T00:00:01Z"))
            add("bound_interval_misses_week", resource + "_end",
                (caller + ("bound", "interval", "end"), "2026-01-11T23:59:59Z"))
            add("budget_owner_not_population", resource,
                (caller + ("budget_owner_id",), "9007199254744997"))
        for field, replacement in (("repository", "example/another"),
                                   ("repository_id", "9007199254744997"),
                                   ("default_branch", "another-branch")):
            add("repository_mapping_mismatch", field,
                (("source_mapping", 0, field), replacement))
        add("different_or_second_workflow", "population_workflow",
            (("population", "reader_schedule", "workflow_path"), ".github/workflows/second-reader.yaml"))
        add("different_or_second_workflow", "reader_workflow",
            (("demand", "reader", "workflow_path"), ".github/workflows/second-reader.yaml"))
        add("different_or_second_workflow", "second_workflow",
            (("excluded_workflow_paths",), [workflow, ".github/workflows/second-reader.yaml"]))
        add("double_exclusion_or_second_allowance", "arrival_twice",
            (("excluded_workflow_paths",), [workflow, workflow]))
        add("double_exclusion_or_second_allowance", "other_use_twice",
            (("excluded_caller_ids",), caller_ids + [caller_ids[0]]))
        second_allowance = deepcopy(callers[0])
        second_allowance["caller_id"] = "actions-run/second-reader.yaml/core"
        add("double_exclusion_or_second_allowance", "second_allowance",
            (("background_manifest", "callers"), callers + [second_allowance]),
            (("excluded_caller_ids",), caller_ids + [second_allowance["caller_id"]]))
        self.assertEqual(tuple(failures), READER_FAILURE_CLASSES)
        self.assertEqual(len(failures), 9)
        self.assertTrue(all(failures.values()))
        visited = set()
        for name, variants in failures.items():
            for variant, changes in variants:
                with self.subTest(failure_class=name, variant=variant):
                    changed = deepcopy(arguments)
                    for path, replacement in changes:
                        target = changed
                        for key in path[:-1]:
                            target = target[key]
                        target[path[-1]] = deepcopy(replacement)
                    for document in ("demand", "population", "background_manifest"):
                        _rehash(changed[document], "source_digest")
                    self._assert_result(predicate(**changed), "incomplete",
                                        (("reader_binding", None),), r5_credit=False)
                    visited.add(name)
        self.assertEqual(visited, set(READER_FAILURE_CLASSES))
        # Coverage is interval containment, not timestamp-text equality.
        wider = deepcopy(arguments)
        for caller in wider["background_manifest"]["callers"]:
            caller["bound"]["interval"] = {
                "start": "2026-01-04T23:00:00Z", "end": "2026-01-12T01:00:00Z"}
        _rehash(wider["background_manifest"], "source_digest")
        self._assert_result(predicate(**wider), r5_credit=False)

    def test_k06_big_decimal_ids_rfc8785_and_utf8_root_order(self):
        # These keys reverse UTF-8 and UTF-16 order. J(matrix) uses UTF-16,
        # while the surrounding roots sort by the resulting UTF-8 bytes.
        matrix = {"\ufb33": 3, "\U0001f600": 2, "nested": {"z": -0.0, "a": 1e-7}}
        matrix_bytes = '{"nested":{"a":1e-7,"z":0},"\U0001f600":2,"\ufb33":3}'.encode("utf-8")
        self.assertEqual(kernel.canonical_json(matrix), matrix_bytes)
        first = ["job", "9007199254744997", "18446744073709551619", "13", "\ufb33", matrix, "10"]
        second = ["job", "9007199254744997", "18446744073709551619", "13", "\U0001f600", matrix, "2"]
        value = {"domain": "pricing", "owner_item_id": "item-77", "known": True,
                 "entries": [{"family": "family-9", "connection": deepcopy(root), "source_domain": "pricing"} for root in (second, first, second)]}
        expected = kernel.canonical_digest([["family-9", first], ["family-9", second]])
        result = self._adapter("canonical_connections", "CanonicalConnections", value)
        self._assert_result(result, connections_digest=expected, core_connection_count=2)
        changed = deepcopy(value)
        changed["entries"][0]["connection"][2] = "18446744073709551620"
        result = self._adapter("canonical_connections", "CanonicalConnections", changed)
        self.assertNotEqual(result.observations["connections_digest"], expected)
        changed_digest = kernel.canonical_digest([
            ["family-9", first], ["family-9", second],
            ["family-9", changed["entries"][0]["connection"]],
        ])
        self._assert_result(result, connections_digest=changed_digest, core_connection_count=3)
        for field, invalid in ((1, 9007199254744997), (2, "018446744073709551619"), (3, 13), (6, "-1")):
            with self.subTest(field=field, invalid=invalid):
                bad = deepcopy(value)
                bad["entries"][0]["connection"][field] = invalid
                self._assert_result(self._adapter("canonical_connections", "CanonicalConnections", bad), "reject", (("demand_invalid", "item-77"),))

    def test_k07_family_page_result_scope_and_domain_isolation(self):
        root = ["run", "9007199254744997", "18446744073709551619"]
        value = {"domain": "runtime", "owner_item_id": "item-77", "known": True,
                 "entries": [{"family": family, "connection": root, "source_domain": "runtime"} for family in ("family-2", "family-10", "family-2")]}
        self._assert_result(self._adapter("canonical_connections", "CanonicalConnections", value), connections_digest=kernel.canonical_digest([["family-10", root], ["family-2", root]]), core_connection_count=2)
        mixed = deepcopy(value)
        mixed["entries"][1]["source_domain"] = "pricing"
        self._assert_result(self._adapter("canonical_connections", "CanonicalConnections", mixed), "reject", (("demand_invalid", "item-77"),))
        case_id = "c42-valid-key-result-digest"
        values = self._values(case_id)
        report = values["run_report"]
        inventory = report["items"][0]["inventory"]
        template = deepcopy(inventory["pages"][0])
        pages, requests = [], []
        request_template = deepcopy(inventory["requests"][0])
        for index in range(12):
            request = deepcopy(request_template)
            request["request"] = f"00000000-0000-4000-8000-000000000001/{index + 1}"
            request["units"] = [[deepcopy(template["connection"]), index]]
            request["k"] = 1
            requests.append(request)
            page = deepcopy(template)
            page["index"] = index
            page["completed_by"] = request["request"]
            page["digest"] = kernel.canonical_digest(["fresh-page", index])
            page["next"] = None if index == 11 else {"kind": "page", "value": index + 2}
            pages.append(page)
        inventory["pages"], inventory["requests"] = pages, requests
        selector = report["part"]["items"][0]["inventory"]
        def result_digest():
            return kernel.canonical_digest(dict(selector, connections_digest=inventory["frontier"]["connections_digest"], pages=[{name: page[name] for name in ("family", "connection", "index", "digest")} for page in pages]))
        expected = result_digest()
        inventory["result_digest"] = expected
        self._assert_result(self._execute_values(case_id, values), result_digest=expected)
        # Request evidence and payload locations are not result identities.
        for page, request in zip(pages, requests):
            request["request"] = f"00000000-0000-4000-8000-000000000099/{page['index'] + 27}"
            page["completed_by"] = request["request"]
            page["payload"]["member"] = f"payload/relocated-{page['index']}.json"
        self._assert_result(self._execute_values(case_id, values), result_digest=expected)
        for field, replacement in (("repository_id", "9007199254744997"), ("capture_at", "2026-02-04T00:00:00Z")):
            with self.subTest(scope_field=field):
                changed = deepcopy(values)
                changed_report = changed["run_report"]
                changed_selector = changed_report["part"]["items"][0]["inventory"]
                changed_selector[field] = replacement
                changed["dispatch_record"]["part"] = deepcopy(changed_report["part"])
                for document in (changed_report, changed["dispatch_record"]):
                    document["part_digest"] = kernel.canonical_digest(document["part"])
                changed_inventory = changed_report["items"][0]["inventory"]
                if field == "repository_id":
                    for entry in changed["operation_input"]["entries"]:
                        entry["connection"][1] = replacement
                    for page in changed_inventory["pages"]:
                        page["connection"][1] = replacement
                    for request in changed_inventory["requests"]:
                        request["units"][0][0][1] = replacement
                    connection = changed_inventory["pages"][0]["connection"]
                    changed_inventory["frontier"]["connections_digest"] = kernel.canonical_digest(
                        [[template["family"], connection]])
                identities = [{name: page[name] for name in ("family", "connection", "index", "digest")}
                              for page in changed_inventory["pages"]]
                scope = dict(changed_selector,
                             connections_digest=changed_inventory["frontier"]["connections_digest"],
                             pages=identities)
                digest = kernel.canonical_digest(scope)
                self.assertNotEqual(digest, expected)
                changed_inventory["result_digest"] = digest
                self._assert_result(self._execute_values(case_id, changed), result_digest=digest)
        corrupted = deepcopy(values)
        corrupted["run_report"]["items"][0]["inventory"]["result_digest"] = kernel.canonical_digest("wrong result")
        self._assert_result(self._execute_values(case_id, corrupted), "reject",
                            (("demand_invalid", "item-2"),))

    def test_k09_page_waves_repack_connections_not_pages(self):
        # Explicit independent answers include the 101-connection control and
        # new non-100 page sizes, tail widths, and deeper continuation waves.
        cases = (([1] * 100 + [201], 100, 100, 4), ([0] * 101, 100, 100, 2),
                 ([], 100, 100, 0), ([0, 1, 3, 4, 7], 3, 2, 5),
                 ([0, 5, 10, 11, 26, 1, 6], 5, 3, 9))
        for rows, page_size, batch_size, requests in cases:
            with self.subTest(rows=rows, page_size=page_size, batch_size=batch_size):
                value = {"owner_item_id": "item-77", "raw_rows_per_connection": rows,
                         "page_size": page_size, "batch_size": batch_size, "transport": "graphql",
                         "graphql_points_per_request": 7, "primary_units_per_request": 0}
                self._assert_result(self._adapter("family_arithmetic", "FamilyArithmetic", value), graphql_requests=requests, graphql_points=requests * 7, demand_core_requests=0, primary_core=0, r5_credit=False)
                value["raw_rows_per_connection"] = list(reversed(rows))
                self._assert_result(self._adapter("family_arithmetic", "FamilyArithmetic", value), graphql_requests=requests, graphql_points=requests * 7, r5_credit=False)

    def test_k10_free_rest_uses_physical_caps_and_known_failure_precedence(self):
        case_id = "c42-queue-complete-input-one-request"
        original = self._values(case_id)["operation_input"]
        for requests, charge, outcome, reasons in (
                (1000, 0, "accept", ()),
                (1001, 0, "fail", (("unread_at_week_end", "item-77"),)),
                (2007, 0, "fail", (("unread_at_week_end", "item-77"),)),
                (37, 11, "accept", ())):
            with self.subTest(requests=requests, charge=charge):
                value = deepcopy(original)
                value["items"] = [dict(value["items"][0], item_id="item-77", required={"core": requests, "graphql": 0}, primary_core_units_per_request=charge)]
                result = self._adapter("weekly_completion", "WeeklyQueue", value, ("replay",))
                self._assert_result(result, outcome, reasons, demand_core_requests=requests, primary_core=requests * charge, r5_credit=False)
        value = deepcopy(original)
        value["items"][0].update(item_id="item-77", required={"core": 1001, "graphql": 0},
                                 primary_core_units_per_request=0)
        value["other_use"][167]["core"] = None
        self._assert_result(self._adapter("weekly_completion", "WeeklyQueue", value, ("replay",)),
                            "fail", (("headroom_unknown", None), ("unread_at_week_end", "item-77")),
                            demand_core_requests=1001, primary_core=0, r5_credit=False)

    def test_k10_graphql_price_precedence_and_width_specific_tails(self):
        # Reuse the one native QueryPlan predicate owned by the opening slice.
        price_query_plan = import_module("api42_oracle.opening").price_query_plan
        family = _family("frontier", "frontier_roots", "node_batches", "graphql", "run", 2)
        evidence = self._values("c42-valid-reader-binding-context")["population"]["reader_schedule"]["evidence_ref"]
        family["evidence_ref"] = deepcopy(evidence)
        cases = (
            ("exact_before_bound", 3, None, 90, 9),
            ("proved_same_query_charge", None, 5, None, 15),
            ("finite_bound", None, None, 11, 33),
            ("equal_exact_not_added", 3, 3, 90, 9),
            ("conflicting_exact_not_cheapest", 3, 5, 90, None),
            ("unknown_not_zero", None, None, None, None),
        )
        for name, cost, charged, bound, points in cases:
            with self.subTest(price_class=name):
                selected = deepcopy(family)
                for price in selected["prices"]:
                    price.update(graphql_cost=cost, charged_units=charged, charge_upper_bound=bound,
                                 charge_basis="derived source proof of this query's GraphQL point charge")
                plan = _plan(selected, "frontier")
                result = price_query_plan(plan, {"family-117": [1, 1, 1, 1, 1]},
                                          owner_item_id="item-77")
                outcome = "incomplete" if points is None else "accept"
                reasons = (("cost_unknown", "item-77"),) if points is None else ()
                self._assert_result(result, outcome, reasons, demand_core_requests=0,
                                    primary_core=0, graphql_requests=3,
                                    graphql_points=points, r5_credit=False)
        for price, points in zip(family["prices"], (2, 7)):
            price.update(graphql_cost=points, charged_units=None, charge_upper_bound=None)
        result = price_query_plan(_plan(family, "frontier"), {"family-117": [1, 1, 1, 1, 1]},
                                  owner_item_id="item-77")
        self._assert_result(result, demand_core_requests=0, primary_core=0,
                            graphql_requests=3, graphql_points=16, r5_credit=False)

    def test_k21_append_only_requests_page_regression_and_paid_refetch(self):
        case_id = "c42-valid-history-paid-refetch"
        values = self._values(case_id)
        reports = [values["run_report_1"], values["run_report_2"]]
        for offset in (3, 4):
            previous = reports[-1]
            previous["items"][0]["state"] = "partial"
            previous["items"][0]["unread_reason"] = "failed"
            previous["items"][0]["slices"][0]["state"] = "pending"
            previous["items"][0]["inventory"]["request_journal_complete"] = False
            report = deepcopy(previous)
            report["continues"] = {"run_id": previous["run_id"], "run_attempt": previous["run_attempt"]}
            report["run_id"] = str(9007199254741000 + offset)
            entry = report["items"][0]
            entry.update(state="complete", unread_reason=None)
            entry["slices"][0]["state"] = "complete"
            inventory = entry["inventory"]
            request = deepcopy(inventory["requests"][-1])
            request.update(run_id=report["run_id"], request=f"00000000-0000-4000-8000-00000000000{offset}/17")
            inventory["requests"].append(request)
            inventory["pages"][0]["completed_by"] = request["request"]
            inventory["pages"][0]["payload"]["run_id"] = report["run_id"]
            inventory["request_journal_complete"] = True
            values[f"run_report_{offset}"] = report
            reports.append(report)
        states = ({"item_id": "item-2", "state": "complete"}, {"item_id": "item-101", "state": "complete"})
        result = self._execute_values(case_id, values)
        self._assert_result(result, item_states=states, history_retained_requests=5, history_completed_pages=1, r5_credit=False)
        for defect in ("delete_paid_request", "change_paid_request", "pending_after_attempt", "unpaid_refetch"):
            with self.subTest(defect=defect):
                bad = deepcopy(values)
                inventory = bad["run_report_4"]["items"][0]["inventory"]
                if defect == "delete_paid_request":
                    del inventory["requests"][0]
                elif defect == "change_paid_request":
                    inventory["requests"][0]["request"] = "00000000-0000-4000-8000-000000000001/99"
                elif defect == "unpaid_refetch":
                    inventory["requests"].pop()
                else:
                    page = inventory["pages"][0]
                    page.update(state="pending", digest=None, completed_by=None, next=None, payload=None)
                    inventory["frontier"].update(state="open", read_completed_at=None, connections_digest=None)
                    inventory["result_digest"] = None
                    inventory["request_journal_complete"] = False
                    entry = bad["run_report_4"]["items"][0]
                    entry.update(state="partial", unread_reason="failed")
                    entry["slices"][0]["state"] = "pending"
                self._assert_result(self._execute_values(case_id, bad), "unserved", (("demand_invalid", "item-101"), ("demand_invalid", "item-2")), r5_credit=False)

    def test_k31_service_recomputes_new_workload_rates_and_repository_binding(self):
        case_id = "c42-valid-service-binding-local"
        values = self._values(case_id)
        demand, context = (values[name] for name in ("reading_demand", "operation_input"))
        demand["items"] = list(reversed(demand["items"]))
        measurement = demand["proven_service"]["measurement"]
        measurement.update(end="2026-02-03T01:30:00Z", core_units=1001, graphql_units=701,
                           run_ids=["18446744073709551619", "18446744073709551623"], slice_transitions=3,
                           items_digest=kernel.canonical_digest(demand["items"]))
        demand["proven_service"].update(core=667, graphql=467)
        context["measured"].update(measurement)
        def bind(documents):
            supplied = documents["operation_input"]
            supplied["measurement_ref"]["files"][0]["digest"] = kernel.canonical_digest(supplied["measured"])
            supplied["measurement_ref"]["digest"] = kernel.canonical_digest(supplied["measurement_ref"]["files"])
            documents["reading_demand"]["proven_service"]["evidence_ref"] = deepcopy(supplied["measurement_ref"])
            _rehash(documents["reading_demand"], "source_digest")
        bind(values)
        expected_digest = kernel.canonical_digest(demand["items"])
        self._assert_result(self._execute_values(case_id, values), core_expanded_items_digest=expected_digest, core_service_interval_seconds=5400, core_service_recomputed_rate={"core": 667, "graphql": 467}, r5_credit=False)
        for field, replacement in (("repository_id", "9007199254744997"),
                                   ("workflow_path", ".github/workflows/another-reader.yaml"),
                                   ("source_revision", "2" * 40),
                                   ("query_profile_digest", kernel.canonical_digest("another profile")),
                                   ("items_digest", kernel.canonical_digest([])),
                                   ("run_ids", ["18446744073709551629"]),
                                   ("slice_transitions", 0)):
            with self.subTest(field=field):
                bad = deepcopy(values)
                bad["operation_input"]["measured"][field] = replacement
                # Rebind the frozen record so each failure is semantic, not a
                # stale file/reference/demand digest short circuit.
                bind(bad)
                self._assert_result(self._execute_values(case_id, bad), "incomplete", (("service_unproven", None),), core_expanded_items_digest=expected_digest, core_service_interval_seconds=5400, core_service_recomputed_rate={"core": 667, "graphql": 467}, r5_credit=False)
        # Even an otherwise matching old measurement does not follow new items.
        bad = deepcopy(values)
        bad["reading_demand"]["items"] = list(reversed(bad["reading_demand"]["items"]))
        bind(bad)
        self._assert_result(self._execute_values(case_id, bad), "incomplete", (("service_unproven", None),), core_expanded_items_digest=kernel.canonical_digest(bad["reading_demand"]["items"]), r5_credit=False)

    def test_core_self_test_obligations(self):
        outcomes = dict(kernel.run_self_tests())
        self.assertEqual(
            {name: outcomes.get(name, "NOT_REGISTERED") for name in SELF_TEST_OBLIGATIONS},
            dict.fromkeys(SELF_TEST_OBLIGATIONS),
            "the registered offline vectors must all execute and pass",
        )
