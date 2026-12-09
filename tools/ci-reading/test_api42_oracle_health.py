"""Health receipt conformance and independent-source boundary controls.

The owner imports HealthOracleTests explicitly. The catalogue inventory below
executes each declared health case/component once. Mutations use NeutralCopy
and rebind transport hashes, never the expected answer or semantic commitments.
No retained workflow, shell, or Runner source is executed by this helper.
"""

import copy
import socket
import sys
from types import SimpleNamespace
import unittest
from unittest import mock
import urllib.request

sys.dont_write_bytecode = True

from api42_oracle import kernel  # noqa: E402


HEALTH_SCHEMA = kernel.SCHEMA_BASE + "sole-health-proof.schema.json"
RECEIPT_SCHEMA = HEALTH_SCHEMA + "#/$defs/SoleHealthSemanticReceipt"
PREFIX = "c42-health-semantic-"

# Appendix: "Retained semantic controls". Keep catalogue order and components.
# suffix, source predicate, wrapper outcome, scope decision, complete private codes
HEALTH_CASES = (
    ("health-only-known", "excluded", "incomplete", "no_anonymous_product_caller", ("not_captured",)),
    ("health-only-unknown", "excluded", "incomplete", "no_anonymous_product_caller", ("not_captured",)),
    ("same-machine-product-known", "combined", "incomplete", "incomplete", ("not_captured",)),
    ("same-machine-product-unknown", "combined", "incomplete", "incomplete", ("not_captured",)),
    ("missing-machine", "unknown", "incomplete", "undetermined", ("machine_unknown", "not_captured")),
    ("missing-census", "unknown", "incomplete", "undetermined", ("not_captured", "source_missing")),
    ("health-only-other-product-unknown", "excluded", "incomplete", "incomplete", ("not_captured",)),
    ("omitted-fallback-obligation", "combined", "incomplete", "incomplete", ("census_unclosed", "not_captured")),
    ("unmatched-trace-request", "unknown", "reject", "undetermined", ("not_captured", "trace_conflict")),
    ("model-unchanged", "excluded_model_derived", "incomplete", "no_anonymous_product_caller",
     ("source_result_invalid",)),
    ("model-changed-workflow-source", "unknown", "incomplete", "undetermined",
     ("source_result_invalid", "workflow_source_changed")),
    ("model-changed-effective-inputs", "unknown", "incomplete", "undetermined",
     ("authentication_paths_changed", "effective_inputs_changed", "source_result_invalid")),
    ("model-changed-matrix", "unknown", "incomplete", "undetermined", ("matrix_changed", "source_result_invalid")),
    ("model-changed-dependency-closure", "unknown", "incomplete", "undetermined",
     ("authentication_paths_changed", "dependency_closure_changed", "source_result_invalid")),
    ("model-changed-runner-build", "unknown", "incomplete", "undetermined",
     ("runner_build_changed", "source_result_invalid")),
    ("model-changed-authentication-path", "unknown", "incomplete", "undetermined",
     ("authentication_paths_changed", "effective_inputs_changed", "source_result_invalid")),
    ("model-cheaper-source-selection", "unknown", "reject", "undetermined",
     ("source_result_invalid", "source_selection_invalid")),
    ("model-missing-source-copy-relation", "unknown", "incomplete", "undetermined",
     ("source_copy_relation_missing", "source_result_invalid")),
    ("model-other-anonymous-step-caller", "combined", "incomplete", "incomplete",
     ("authentication_paths_changed", "other_anonymous_step_caller", "source_result_invalid")),
    ("model-unknown-source-health-count", "excluded_model_derived", "incomplete", "no_anonymous_product_caller",
     ("source_result_invalid",)),
    ("model-certificate-transfer", "unknown", "reject", "undetermined",
     ("source_binding_rewritten", "source_result_invalid")),
)
PREDICATES = (
    "workflow_source_revision", "effective_inputs", "matrix", "action_dependency_closure",
    "runner_build", "authentication_paths",
)


def _catalogue(test):
    # Import lazily: the public owner imports this class after defining helpers.
    from test_protocol_catalogue import _neutral_catalogue

    return _neutral_catalogue(test)


def _without_process_metadata(receipt):
    value = copy.deepcopy(receipt)
    for name in ("checker_revision", "checked_at"):
        value["result"].pop(name, None)
    return value


def _public_inputs(inputs):
    """Expose the documented API without an answer, member path, or Bundle."""
    documents = tuple(SimpleNamespace(document_id=document.document_id, role=document.role,
                                      schema_uri=document.schema_uri, raw=document.raw,
                                      json=document.json, defect=document.defect)
                      for document in inputs.documents)
    originals = {id(public): original for public, original in zip(documents, inputs.documents)}

    def resolve_evidence(reference, *, referrer=None, artifact_prefix=None):
        original = originals[id(referrer)] if referrer is not None else None
        return inputs.resolve_evidence(reference, referrer=original, artifact_prefix=artifact_prefix)

    return SimpleNamespace(
        operation=inputs.operation, components=inputs.components, documents=documents, schemas=inputs.schemas,
        document=lambda name: next(document for document in documents if document.document_id == name),
        with_role=lambda role: tuple(document for document in documents if document.role == role),
        resolve_evidence=resolve_evidence, read_bound=inputs.read_bound, schema_checks=inputs.schema_checks,
    )


class _HealthVariant:
    """Copy one existing graph and rebind only its transport references.

    SourceBytes and EvidenceRef hashes follow changed bytes by artifact/version,
    not by matching digest strings. This leaves semantic commitments such as a
    trace-entry digest, a projection digest, or a certificate assertion untouched.
    A test that intends to change those must change them explicitly.
    """

    def __init__(self, test, suffix):
        from test_protocol_catalogue import NeutralCopy

        self.test = test
        self.tree = NeutralCopy(test, _catalogue(test))
        self.catalogue = kernel.strict_loads(self.tree.read("catalogue.json"))
        self.index, self.row = next((index, row) for index, row in enumerate(self.catalogue["cases"])
                                    if row["case_id"] == PREFIX + suffix)
        self.wrapper = kernel.strict_loads(self.tree.read(self.row["member"]))
        self.resolution = kernel.strict_loads(self.tree.read(kernel.FIXTURE_MEMBER))
        self.entries = {(entry["artifact"], entry["version"]): entry for entry in self.resolution["entries"]}
        self.raw = {document["member"]: self.tree.read(document["member"])
                    for document in self.wrapper["documents"]}
        self.values = {}
        for member, raw in self.raw.items():
            try:
                self.values[member] = kernel.strict_loads(raw)
            except kernel.JSONDefect:
                pass
        self.original_values = copy.deepcopy(self.values)
        self.expected = copy.deepcopy(self.value("expected_receipt"))

    def member(self, role):
        return next(document["member"] for document in self.wrapper["documents"] if document["role"] == role)

    def value(self, role):
        return self.values[self.member(role)]

    def source_member(self, source):
        self.test.assertIsNone(source["member"], "these mutations use standalone retained files")
        file = source["evidence_ref"]["files"][source["file_index"]]
        return self.entries[(file["artifact"], file["version"])]["member"]

    def source_value(self, source):
        value = self.values[self.source_member(source)]
        selector = source["selector"]
        if selector["kind"] == "whole":
            return value
        self.test.assertEqual(selector["kind"], "json_pointer")
        return kernel.resolve_pointer(value, selector["pointer"])

    def finish(self):
        emitted, visiting = {}, set()

        def rewrite(value):
            if isinstance(value, list):
                return [rewrite(child) for child in value]
            if not isinstance(value, dict):
                return value
            if set(value) == {"digest", "files"}:
                files = copy.deepcopy(value["files"])
                for file in files:
                    entry = self.entries.get((file["artifact"], file["version"]))
                    if entry is not None and entry["member"] in self.raw:
                        file["digest"] = kernel.sha256_digest(emit(entry["member"]))
                return {"files": files, "digest": kernel.canonical_digest(files)}
            result = {name: rewrite(child) for name, child in value.items()}
            if set(value) == {"evidence_ref", "file_index", "member", "digest", "selector", "origin"}:
                if value["member"] is None:
                    result["digest"] = result["evidence_ref"]["files"][value["file_index"]]["digest"]
            return result

        def emit(member):
            if member in emitted:
                return emitted[member]
            self.test.assertNotIn(member, visiting, "a variant introduced a digest cycle")
            visiting.add(member)
            raw = self.raw[member]
            if member in self.values:
                value = self.values[member]
                if member != self.member("expected_receipt"):
                    value = rewrite(value)
                if not kernel.json_equal(value, self.original_values[member]):
                    raw = kernel.canonical_json(value)
            emitted[member] = raw
            visiting.remove(member)
            return raw

        for member in self.raw:
            emit(member)
        changed = {member: raw for member, raw in emitted.items() if raw != self.raw[member]}
        for member, raw in changed.items():
            self.tree.replace(member, raw)
        for entry in self.resolution["entries"]:
            if entry["member"] in emitted:
                entry["digest"] = kernel.sha256_digest(emitted[entry["member"]])
        mapping = kernel.canonical_json(self.resolution)
        self.tree.replace(kernel.FIXTURE_MEMBER, mapping)
        digests = {member: kernel.sha256_digest(raw) for member, raw in emitted.items()}
        digests[kernel.FIXTURE_MEMBER] = kernel.sha256_digest(mapping)
        for descriptor in self.wrapper["documents"]:
            descriptor["digest"] = digests[descriptor["member"]]
        for source in self.catalogue["source_files"]:
            if source["member"] in digests:
                source["digest"] = digests[source["member"]]
        self.tree.rebind_wrapper(self.catalogue, self.index, self.wrapper)
        self.tree.write_catalogue(self.catalogue)
        bundle = kernel.Bundle(self.tree.catalogue)
        self.test.assertEqual(bundle.digest_failures, ())
        row = bundle.case(self.row["case_id"])
        return bundle, row, bundle.load_case(row)


class HealthOracleTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        kernel.load_operation_modules()

    def _bundle(self):
        bundle = kernel.Bundle(_catalogue(self))
        self.assertEqual(bundle.digest_failures, ())
        return bundle

    def _compute(self, loaded, component="producer", *, public_only=False):
        inputs = _public_inputs(loaded.inputs) if public_only else loaded.inputs
        handler = kernel.REGISTRY.select(inputs)
        result = handler.function(inputs, component)
        self.assertIsInstance(result, kernel.Result)
        self.assertEqual(result.reasons, ())
        self.assertEqual(result.item_states, ())
        self.assertEqual(set(result.observations), {"source_classification"})
        self.assertIsNotNone(result.receipt)
        self.assertIsNone(loaded.inputs.schemas.first_error(result.receipt, RECEIPT_SCHEMA))
        self.assertEqual(result.outcome, result.receipt["outcome"])
        self.assertEqual(result.observations["source_classification"], result.receipt["source_classification"])
        return result

    def _assert_receipt(self, actual, expected):
        self.assertTrue(kernel.json_equal(_without_process_metadata(actual), _without_process_metadata(expected)),
                        f"whole receipt differs:\nexpected {expected!r}\ncomputed {actual!r}")

    def _expected_after_transport(self, variant, loaded):
        # These are expected transport facts, not a second semantic classifier.
        expected = copy.deepcopy(variant.expected)
        candidate = loaded.inputs.with_role("proof_input")[0]
        context = loaded.inputs.with_role("expected_context")[0].json()
        result = expected["result"]
        if expected["operation_kind"] == "actual_source":
            result["proof_digest"] = kernel.sha256_digest(candidate.raw)
            result["proof_ref"] = copy.deepcopy(context["proof_source"]["evidence_ref"])
            result["input_digests"] = sorted({kernel.sha256_digest(document.raw)
                                               for document in loaded.inputs.documents})
        else:
            result["input_digest"] = kernel.sha256_digest(candidate.raw)
        expected["scope1"]["background_manifest_digest"] = context["background_manifest_source"]["digest"]
        expected["scope1"]["raw_api42_digest"] = context["raw_api42_source"]["digest"]
        return expected

    def test_all_health_cases_compare_complete_receipts_in_declared_component_order(self):
        bundle = self._bundle()
        manifest = bundle.parse_bound("health-format-cases.json")
        declared = [row for row in manifest["cases"] if row["operation"] == "sole_health_receipt"]
        rows = [row for row in bundle.cases if row.operation == "sole_health_receipt"]
        inventory = [(PREFIX + suffix, ("producer", "replay") if suffix.startswith("model-") else ("producer",))
                     for suffix, *_ in HEALTH_CASES]
        self.assertCountEqual([(row.case_id, row.components) for row in rows], inventory)
        rows = [bundle.case(case_id) for case_id, _ in inventory]
        self.assertEqual([(row["case_id"], tuple(row["components"])) for row in declared], inventory)
        self.assertEqual(sum(row["operation"] == "field_schema" for row in manifest["cases"]), 39)
        visited = []
        for row, (suffix, classification, outcome, decision, codes) in zip(rows, HEALTH_CASES):
            with self.subTest(case_id=row.case_id):
                loaded = bundle.load_case(row)
                before = tuple(document.raw for document in loaded.inputs.documents)
                first = None
                for component in row.components:
                    with self.subTest(component=component):
                        result = self._compute(loaded, component, public_only=True)
                        visited.append((row.case_id, component))
                        self.assertEqual(kernel.compare(result, row.expected,
                                                        bundle.rules[row.operation].mandatory_observations), [])
                        # Independent equality does not trust the operation's comparator.
                        self._assert_receipt(result.receipt, loaded.answers[0].json())
                        self.assertEqual(result.outcome, outcome)
                        self.assertEqual(result.receipt["source_classification"], classification)
                        self.assertEqual(result.receipt["scope1"]["decision"], decision)
                        private = result.receipt["result"]
                        self.assertEqual(tuple(reason["code"] for reason in private["reasons"]), codes)
                        self.assertEqual(private["classification"], "unknown")
                        self.assertEqual(private["excluded_health_caller_ids"], [])
                        self.assertEqual(result.receipt["scope1"]["contract_verdict"], "incomplete")
                        if suffix.startswith("model-"):
                            candidate = loaded.inputs.with_role("proof_input")[0].json()
                            source = candidate["source_eligibility"]
                            self.assertEqual(private["original_actual_subject"],
                                             loaded.inputs.with_role("expected_context")[0].json()["expected_subject"])
                            self.assertEqual(private["source_eligibility_result_digest"], source["result_digest"])
                            self.assertEqual(private["health_count"]["provenance"], "source_trace_model")
                        else:
                            self.assertEqual(private["input_digests"], sorted({kernel.sha256_digest(document.raw)
                                                                              for document in loaded.inputs.documents}))
                        if first is not None:
                            self.assertTrue(result.same_as(first), "component labels changed the computation")
                        first = result
                self.assertEqual(tuple(document.raw for document in loaded.inputs.documents), before)
        self.assertEqual(visited, [(case_id, component) for case_id, components in inventory for component in components])
        self.assertEqual(len(set(visited)), 33)

    def test_receipt_comparison_checks_every_member_and_ignores_only_process_metadata(self):
        bundle = self._bundle()
        comparison = kernel.REGISTRY.receipt_comparison("sole_health_receipt")
        self.assertIsNotNone(comparison, "health must register its whole-receipt comparison")

        def paths(value, prefix=()):
            if isinstance(value, dict):
                for name, child in value.items():
                    yield from paths(child, prefix + (name,))
            elif isinstance(value, list) and value:
                yield prefix
                for index, child in enumerate(value):
                    yield from paths(child, prefix + (index,))
            else:
                yield prefix

        for suffix in ("health-only-known", "health-only-unknown", "omitted-fallback-obligation",
                       "model-unchanged", "model-other-anonymous-step-caller"):
            loaded = bundle.load_case(bundle.case(PREFIX + suffix))
            computed = self._compute(loaded).receipt
            expected = loaded.answers[0].json()
            self.assertEqual(comparison(computed, expected), [])
            metadata = copy.deepcopy(expected)
            metadata["result"]["checker_revision"] = "1" * 40
            metadata["result"]["checked_at"] = "2026-12-09T00:00:00Z"
            self.assertEqual(comparison(computed, metadata), [])
            self.assertEqual(comparison(metadata, computed), [])
            for path in paths(expected):
                if path in (("result", "checker_revision"), ("result", "checked_at")):
                    continue
                changed = copy.deepcopy(expected)
                parent = changed
                for key in path[:-1]:
                    parent = parent[key]
                old = parent[path[-1]]
                if isinstance(old, list):
                    new = list(reversed(old)) if len(old) > 1 else []
                    if kernel.json_equal(old, new):
                        new = old + ["unexpected"]
                elif old is None:
                    new = 0
                elif isinstance(old, bool):
                    new = 0 if old else 1
                elif isinstance(old, int):
                    new = True if old == 1 else old + 1
                else:
                    new = old + "-changed"
                parent[path[-1]] = new
                with self.subTest(case_id=suffix, path=path):
                    self.assertTrue(comparison(computed, changed), "a changed receipt member compared equal")
                    self.assertTrue(comparison(changed, computed), "comparison ignored a computed member")
                if isinstance(path[-1], str):
                    missing = copy.deepcopy(expected)
                    parent = missing
                    for key in path[:-1]:
                        parent = parent[key]
                    del parent[path[-1]]
                    with self.subTest(case_id=suffix, missing=path):
                        self.assertTrue(comparison(computed, missing), "a missing member compared equal")
                        self.assertTrue(comparison(missing, computed), "an incomplete computation compared equal")
            for path in ((), ("result",), ("scope1",)):
                for name in ("unexpected", "checked_at", "checker_revision"):
                    if path == ("result",) and name != "unexpected":
                        continue
                    changed = copy.deepcopy(expected)
                    target = changed
                    for key in path:
                        target = target[key]
                    target[name] = True
                    with self.subTest(case_id=suffix, extra_at=path, name=name):
                        self.assertTrue(comparison(computed, changed))
                        self.assertTrue(comparison(changed, computed))

    def test_rebound_answer_changes_fail_without_changing_the_computed_receipt(self):
        variant = _HealthVariant(self, "model-unchanged")
        answer = variant.value("expected_receipt")
        answer["scope1"]["contract_verdict"] = "pass"
        answer["result"]["original_actual_machine"]["machine_id"] = "another-machine"
        bundle, row, loaded = variant.finish()
        computed = self._compute(loaded)
        self._assert_receipt(computed.receipt, variant.expected)
        run = kernel.run_case(bundle, row)
        self.assertEqual(run.status, "FAIL", run.detail)
        self.assertIn("receipt", run.detail.lower())

    def test_each_model_predicate_requires_its_own_source_bytes(self):
        for predicate in PREDICATES:
            with self.subTest(predicate=predicate):
                variant = _HealthVariant(self, "model-unchanged")
                variant.value("proof_input")["compared_predicates"][predicate]["copy_bytes"] = []
                _, _, loaded = variant.finish()
                computed = self._compute(loaded)
                expected = self._expected_after_transport(variant, loaded)
                expected["source_classification"] = "unknown"
                expected["scope1"]["decision"] = "undetermined"
                expected["scope1"]["excluded_health_manifest_caller_ids"] = []
                expected["result"]["reasons"] = [
                    {"code": "predicate_unproven", "item_id": None},
                    {"code": "source_result_invalid", "item_id": None},
                ]
                self._assert_receipt(computed.receipt, expected)

    def test_equal_projections_do_not_replace_the_independent_model_context(self):
        variant = _HealthVariant(self, "model-unchanged")
        context = variant.value("expected_context")
        raw_copy = variant.source_value(context["copy_model_context"])
        raw_copy["auth_presence"] = "absent"
        # The equal, sourced comparison projections deliberately remain unchanged.
        _, _, loaded = variant.finish()
        computed = self._compute(loaded)
        self.assertEqual(computed.receipt["source_classification"], "unknown")
        self.assertEqual(computed.receipt["scope1"]["decision"], "undetermined")
        self.assertEqual(computed.receipt["result"]["classification"], "unknown")
        self.assertEqual(computed.receipt["result"]["excluded_health_caller_ids"], [])
        codes = [reason["code"] for reason in computed.receipt["result"]["reasons"]]
        self.assertIn("digest_mismatch", codes)
        self.assertIn("source_result_invalid", codes)

    def test_model_relation_needs_the_recorder_instance_not_a_github_job_id(self):
        for instance in (None, "6e5d4c3b-2a19-4f08-9e7d-000000000002"):
            with self.subTest(instance=instance):
                variant = _HealthVariant(self, "model-unchanged")
                relation = variant.source_value(variant.value("proof_input")["source_to_copy_relation"])
                relation["source_job_instance_id"] = instance
                _, _, loaded = variant.finish()
                computed = self._compute(loaded)
                expected = self._expected_after_transport(variant, loaded)
                expected["source_classification"] = "unknown"
                expected["scope1"]["decision"] = "undetermined"
                expected["scope1"]["excluded_health_manifest_caller_ids"] = []
                expected["result"]["reasons"] = [
                    {"code": "source_copy_relation_invalid", "item_id": None},
                    {"code": "source_result_invalid", "item_id": None},
                ]
                self._assert_receipt(computed.receipt, expected)
                self.assertEqual(computed.receipt["result"]["original_actual_subject"]["job_id"],
                                 "900719925474099399003")

    def test_unknown_health_count_cannot_be_replaced_with_an_observed_zero(self):
        variant = _HealthVariant(self, "model-unknown-source-health-count")
        health = variant.value("proof_input")["health_count"]
        health["state"], health["request_count"] = "observed", 0
        _, _, loaded = variant.finish()
        computed = self._compute(loaded)
        self.assertEqual(computed.receipt["source_classification"], "unknown")
        self.assertEqual(computed.receipt["result"]["classification"], "unknown")
        self.assertEqual(computed.receipt["result"]["excluded_health_caller_ids"], [])
        self.assertEqual(computed.receipt["result"]["reasons"], [
            {"code": "health_count_mismatch", "item_id": None},
            {"code": "source_result_invalid", "item_id": None},
        ])
        self.assertEqual(computed.receipt["scope1"]["health_state"], "UNKNOWN")
        self.assertIsNone(computed.receipt["scope1"]["health_request_count"])

    def test_gap_labels_do_not_supply_the_missing_source_obligation(self):
        variant = _HealthVariant(self, "omitted-fallback-obligation")
        variant.value("proof_input")["gaps"] = []
        _, _, loaded = variant.finish()
        computed = self._compute(loaded)
        expected = self._expected_after_transport(variant, loaded)
        self._assert_receipt(computed.receipt, expected)
        self.assertEqual(computed.receipt["result"]["reasons"], [
            {"code": "census_unclosed", "caller_id": "caller-step-fallback", "obligation_id": None},
            {"code": "not_captured", "caller_id": None, "obligation_id": None},
        ])

    def test_captured_label_does_not_turn_synthetic_machine_sources_into_capture(self):
        variant = _HealthVariant(self, "health-only-known")
        variant.value("proof_input")["evidence_kind"] = "captured"
        _, _, loaded = variant.finish()
        computed = self._compute(loaded)
        self.assertEqual(computed.receipt["source_classification"], "excluded")
        self.assertEqual(computed.receipt["result"]["classification"], "unknown")
        self.assertEqual(computed.receipt["result"]["excluded_health_caller_ids"], [])
        self.assertTrue(computed.receipt["result"]["reasons"], "a changed label cannot supply actual provenance")
        self.assertNotEqual(computed.outcome, "accept")
        self.assertEqual(computed.receipt["scope1"]["contract_verdict"], "incomplete")

    def test_scope_uses_independent_product_selection_and_manifest_budget_owners(self):
        for change in ("outside-scope", "background-other-owner"):
            with self.subTest(change=change):
                variant = _HealthVariant(self, "health-only-other-product-unknown")
                context, candidate = variant.value("expected_context"), variant.value("proof_input")
                if change == "outside-scope":
                    context["other_in_scope_product_manifest_caller_ids"] = []
                else:
                    manifest = variant.source_value(context["background_manifest_source"])
                    background = next(caller for caller in manifest["callers"]
                                      if caller["caller_id"] == "manifest-shared-background")
                    # This is an explicit unknown source label, not inferred egress.
                    background["budget_owner_id"] = "anonymous-source/other-background"
                    projection = copy.deepcopy(manifest)
                    for caller in projection["callers"]:
                        caller.pop("evidence_ref")
                        for interval in caller["observation_coverage"]:
                            interval.pop("evidence_ref")
                        if caller["arrival_mapping"] is not None:
                            caller["arrival_mapping"].pop("evidence_ref")
                    projection_member = variant.source_member(candidate["manifest_binding"]["projection_source"])
                    variant.values[projection_member] = projection
                    candidate["manifest_binding"]["projection_digest"] = kernel.canonical_digest(projection)
                _, _, loaded = variant.finish()
                computed = self._compute(loaded)
                expected = self._expected_after_transport(variant, loaded)
                if change == "outside-scope":
                    expected["scope1"]["decision"] = "no_anonymous_product_caller"
                    expected["scope1"]["included_manifest_caller_ids"] = []
                    expected["scope1"]["other_in_scope_unknown_ids"] = []
                else:
                    expected["scope1"]["included_manifest_caller_ids"] = ["manifest-other-product"]
                self._assert_receipt(computed.receipt, expected)
                self.assertEqual(computed.receipt["scope1"]["preserved_unbounded_background_ids"],
                                 ["manifest-shared-background"])
                self.assertEqual(computed.receipt["scope1"]["raw_api42_digest"],
                                 variant.expected["scope1"]["raw_api42_digest"])

    def test_retained_source_is_inspected_without_process_or_network_execution(self):
        bundle = self._bundle()
        for suffix in ("health-only-known", "same-machine-product-known", "model-unchanged"):
            loaded = bundle.load_case(bundle.case(PREFIX + suffix))
            # Load the resolver before the guard. The operation still reads all
            # evidence through the real resolver, not a mocked result provider.
            bundle.fixtures
            with self.subTest(case_id=suffix), \
                    mock.patch("subprocess.Popen", side_effect=AssertionError("source execution is forbidden")), \
                    mock.patch("os.system", side_effect=AssertionError("source execution is forbidden")), \
                    mock.patch("os.popen", side_effect=AssertionError("source execution is forbidden")), \
                    mock.patch.object(socket, "socket", side_effect=AssertionError("network is forbidden")), \
                    mock.patch.object(socket, "create_connection", side_effect=AssertionError("network is forbidden")), \
                    mock.patch.object(urllib.request, "urlopen", side_effect=AssertionError("network is forbidden")):
                computed = self._compute(loaded, public_only=True)
                self._assert_receipt(computed.receipt, loaded.answers[0].json())
