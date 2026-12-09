"""Tests for the private check-proof receipt operation.

The public test owner imports CheckOracleTests. Catalogue rows execute their
original adapters and components through kernel.run_case. Numerical boundary
vectors use the exact Conformance* source/candidate objects, not another wire
adapter. They require check.evaluate_predicate(predicate, source, candidate),
which returns 'pass', 'fail' or 'unknown' and does not modify its arguments.
The registered handler separately validates the complete mutation relation,
computes execution qualification, and returns the entire typed receipt.
"""

from copy import deepcopy
import unittest

from api42_oracle import kernel


OPERATION = "check_proof_receipt"
CHECK_SCHEMA = kernel.SCHEMA_BASE + "check-proof.schema.json#/$defs/"
# Appendix inventory order. Neither answers nor descriptions select execution.
CHECK_PAIRS = (
    ("uncovered-known-request", "physical_headers", "uncovered_known_request"),
    ("supplied-resource-omission", "physical_headers", "remove_resource"),
    ("supplied-reset-omission", "physical_headers", "remove_reset"),
    ("missing-event-path", "event_coverage", "missing_event_path"),
    ("listener-estimate-as-observed", "event_coverage", "listener_estimate_as_observed"),
    ("listener-unmeasured", "event_coverage", "listener_unmeasured"),
    ("zero-debit-global-free-claim", "download_debit", "zero_debit_global_free_claim"),
    ("announcements-as-complete-trace", "download_debit", "announcements_as_complete_trace"),
    ("crossed-reset", "download_debit", "crossed_reset"),
    ("unexplained-concurrent-usage", "download_debit", "unexplained_concurrent_usage"),
    ("recorder-only-relabel", "scope_identity", "recorder_only_relabel"),
    ("observed-runner-total", "ceiling_total", "omit_observed_runner"),
    ("threshold-count-mismatch", "ceiling_reach", "threshold_count_mismatch"),
    ("swallowed-terminal-failure", "ceiling_terminal_failure", "swallowed_failure"),
    ("later-routed-send", "routed_step_tail", "later_routed_send"),
    ("concurrent-label-without-overlap", "concurrency", "concurrent_label_without_overlap"),
    ("missing-dynamic-leg", "dynamic_matrix", "missing_dynamic_leg"),
    ("excessive-allocations", "ceiling_allocations", "allocations_exceed_run_ceiling"),
    ("undersized-supported-bound", "supported_bounds", "undersized_supported_bound"),
    ("harness-success-not-detector-failure", "control_detector_failure",
     "harness_success_not_detector_failure"),
)


class _PublicDocument:
    """Expose verified content, without the diagnostic member path."""

    __slots__ = ("document_id", "role", "schema_uri", "raw", "json", "defect")

    def __init__(self, document):
        self.document_id = document.document_id
        self.role = document.role
        self.schema_uri = document.schema_uri
        self.raw = document.raw
        self.json = document.json
        self.defect = document.defect


class _PublicInputs:
    """Give execution the documented input API, without a Bundle back door."""

    __slots__ = ("operation", "components", "documents", "schemas", "resolve_evidence",
                 "read_bound", "schema_checks")

    def __init__(self, inputs):
        self.operation = inputs.operation
        self.components = inputs.components
        self.documents = tuple(_PublicDocument(document) for document in inputs.documents)
        self.schemas = inputs.schemas
        self.resolve_evidence = inputs.resolve_evidence
        self.read_bound = inputs.read_bound
        self.schema_checks = inputs.schema_checks

    def document(self, document_id):
        for document in self.documents:
            if document.document_id == document_id:
                return document
        raise KeyError(document_id)

    def with_role(self, role):
        return tuple(document for document in self.documents if document.role == role)


class CheckOracleTests(unittest.TestCase):
    def setUp(self):
        # Import lazily: the public owner also imports this class.
        from test_protocol_catalogue import _neutral_catalogue

        if not hasattr(type(self), "bundle"):
            type(self).bundle = kernel.Bundle(_neutral_catalogue(self))
        self.assertEqual(self.bundle.digest_failures, ())
        kernel.load_operation_modules()

    def _loaded(self, slug, variant="baseline"):
        return self.bundle.load_case(self.bundle.case(f"c42-check-semantic-{slug}-{variant}"))

    def _inputs(self, slug, variant="baseline", replacements=None, raw=None):
        """Replace only retained, schema-bound documents in an existing adapter."""
        loaded = self._loaded(slug, variant)
        replacements = {} if replacements is None else replacements
        raw = {} if raw is None else raw
        documents = []
        for document in loaded.inputs.documents:
            data = document.raw
            if document.document_id in replacements:
                data = kernel.canonical_json(replacements[document.document_id])
            if document.document_id in raw:
                data = raw[document.document_id]
            documents.append(kernel.Document(document.document_id, document.role, document.schema_uri,
                                             data, "retained-check-input.json"))
        return _PublicInputs(kernel.CaseInputs(OPERATION, loaded.inputs.components, documents, self.bundle))

    def _execute(self, inputs):
        handler = kernel.REGISTRY.select(inputs)
        self.assertEqual(inputs.components, ("producer",))
        return handler.function(inputs, "producer")

    def _assert_receipt(self, result, component, subject, predicate_outcome):
        receipt_outcome = "fail" if predicate_outcome == "fail" else "unknown"
        rows = sorted([
            {"component": component, "subject_id": subject, "outcome": predicate_outcome},
            {"component": "execution_qualification", "subject_id": subject, "outcome": "unknown"},
        ], key=lambda row: tuple(row[key].encode("utf-8")
                                 for key in ("component", "subject_id", "outcome")))
        receipt = {"outcome": receipt_outcome, "component_outcomes": rows}
        expected = {
            "outcome": {"fail": "fail", "unknown": "terminal_unknown"}[receipt_outcome],
            "reasons": [], "item_states": [],
            "observations": [{"name": "component_outcomes", "value": rows}],
        }
        self.assertTrue(kernel.json_equal(result.receipt, receipt), (result.receipt, receipt))
        self.assertEqual(kernel.compare(result, expected, ("component_outcomes",)), [])
        self.assertEqual(result.to_expected_form(), expected)

    def _assert_refused(self, inputs):
        # The kernel permits an input error or an explicit structural rejection.
        # Neither route may return a semantic receipt for an invalid relation.
        try:
            result = self._execute(inputs)
        except (ValueError, KeyError):
            return
        self.assertEqual(result.to_expected_form(), {
            "outcome": "reject", "reasons": [], "item_states": [], "observations": [],
        })
        self.assertIsNone(result.receipt)

    def _native(self, slug):
        inputs = self._loaded(slug).inputs
        proof = inputs.with_role("proof_input")[0].json()
        context = inputs.with_role("expected_context")[0].json()
        return (proof["predicate"],
                deepcopy(inputs.document(proof["source_document_id"]).json()),
                deepcopy(inputs.document(proof["candidate_document_id"]).json()),
                context)

    def _assert_predicate(self, native, outcome):
        from api42_oracle import check

        predicate, source, candidate, context = native
        self.assertIsNone(self.bundle.schemas.first_error(source, context["source_schema_uri"]))
        self.assertIsNone(self.bundle.schemas.first_error(candidate, context["candidate_schema_uri"]))
        before = kernel.canonical_json([source, candidate])
        self.assertEqual(check.evaluate_predicate(predicate, source, candidate), outcome)
        self.assertEqual(kernel.canonical_json([source, candidate]), before, "predicate mutated retained inputs")

    def test_all_40_catalogue_receipts(self):
        rows = [row for row in self.bundle.cases if row.operation == OPERATION]
        inventory = [(f"c42-check-semantic-{slug}-{variant}", ("producer",), OPERATION)
                     for slug, _, _ in CHECK_PAIRS for variant in ("baseline", "mutant")]
        self.assertCountEqual([(row.case_id, row.components, row.operation) for row in rows], inventory)
        rows = [self.bundle.case(case_id) for case_id, _, _ in inventory]
        self.assertEqual(len(set(inventory)), 40)
        # run_case executes each declared component exactly once and compares the
        # complete wrapper and expected_receipt after execution.
        for index, row in enumerate(rows):
            with self.subTest(case_id=row.case_id):
                _, predicate, mutation_name = CHECK_PAIRS[index // 2]
                inputs = self.bundle.load_case(row).inputs
                proof = inputs.with_role("proof_input")[0].json()
                mutation = inputs.document(proof["mutation_document_id"]).json()
                self.assertEqual(proof["predicate"], predicate)
                self.assertEqual(mutation["mutation"], mutation_name)
                run = kernel.run_case(self.bundle, row)
                self.assertEqual(run.status, "PASS", run.detail)

    def test_public_inputs_compute_receipts_without_fixture_labels(self):
        # Cover both row orders, the threshold alias, and unexecuted processes.
        for slug, predicate, _ in (CHECK_PAIRS[0], CHECK_PAIRS[3], CHECK_PAIRS[12], CHECK_PAIRS[19]):
            for variant, outcome in (("baseline", "pass"), ("mutant", "fail")):
                with self.subTest(slug=slug, variant=variant):
                    original = self._inputs(slug, variant)
                    proof = deepcopy(original.with_role("proof_input")[0].json())
                    context = deepcopy(original.with_role("expected_context")[0].json())
                    mutation = deepcopy(original.document(proof["mutation_document_id"]).json())
                    subject = "boundary-subject-" + predicate
                    proof["subject_id"] = context["subject_id"] = mutation["control_id"] = subject
                    inputs = self._inputs(slug, variant, replacements={
                        "proof-input": proof, "expected-context": context, "mutation": mutation,
                    })
                    self.assertEqual(inputs.with_role("expected_receipt"), ())
                    component = "ceiling_total" if predicate == "ceiling_reach" else predicate
                    self._assert_receipt(self._execute(inputs), component, subject, outcome)

    def test_whole_receipt_comparison_rejects_every_changed_row(self):
        from test_protocol_catalogue import NeutralCopy, _neutral_catalogue

        copy = NeutralCopy(self, _neutral_catalogue(self))
        catalogue = kernel.strict_loads(copy.read("catalogue.json"))
        case_id = "c42-check-semantic-uncovered-known-request-baseline"
        index = next(index for index, row in enumerate(catalogue["cases"]) if row["case_id"] == case_id)
        wrapper = kernel.strict_loads(copy.read(catalogue["cases"][index]["member"]))
        answer = next(document for document in wrapper["documents"] if document["role"] == "expected_receipt")
        original = kernel.strict_loads(copy.read(answer["member"]))
        clean = kernel.run_case(self.bundle, self.bundle.case(case_id))
        self.assertEqual(clean.status, "PASS", clean.detail)
        changes = []
        changed = deepcopy(original)
        changed["outcome"] = "pass"
        changes.append(("receipt-outcome", changed))
        changed = deepcopy(original)
        changed["component_outcomes"][1]["outcome"] = "fail"
        changes.append(("row-outcome", changed))
        changed = deepcopy(original)
        changed["component_outcomes"][1]["subject_id"] = "fixture-another-subject"
        changes.append(("row-subject", changed))
        changed = deepcopy(original)
        changed["component_outcomes"][1]["component"] = "another_component"
        changes.append(("row-component", changed))
        changed = deepcopy(original)
        changed["component_outcomes"].pop()
        changes.append(("omitted-row", changed))
        changed = deepcopy(original)
        changed["component_outcomes"].reverse()
        changes.append(("row-order", changed))
        changed = deepcopy(original)
        changed["component_outcomes"][1] = deepcopy(changed["component_outcomes"][0])
        changes.append(("duplicate-row", changed))
        changed = deepcopy(original)
        changed["component_outcomes"].append({
            "component": "extra_component", "subject_id": "fixture-extra", "outcome": "unknown",
        })
        changes.append(("extra-row", changed))
        for name, receipt in changes:
            with self.subTest(change=name):
                self.assertTrue(self.bundle.schemas.is_valid(receipt, CHECK_SCHEMA + "ConformanceCheckReceipt"))
                data = kernel.canonical_json(receipt)
                copy.replace(answer["member"], data)
                answer["digest"] = kernel.sha256_digest(data)
                for source in catalogue["source_files"]:
                    if source["member"] == answer["member"]:
                        source["digest"] = answer["digest"]
                copy.rebind_wrapper(catalogue, index, wrapper)
                copy.write_catalogue(catalogue)
                bundle = kernel.Bundle(copy.catalogue)
                self.assertEqual(bundle.digest_failures, ())
                run = kernel.run_case(bundle, bundle.case(case_id))
                self.assertEqual(run.status, "FAIL", run.detail)

    def test_complete_mutation_relation_and_selection_are_required(self):
        slug = "supplied-resource-omission"
        clean = self._inputs(slug)
        proof = deepcopy(clean.with_role("proof_input")[0].json())
        context = deepcopy(clean.with_role("expected_context")[0].json())
        mutation = deepcopy(clean.document("mutation").json())
        self._assert_receipt(self._execute(clean), "physical_headers", proof["subject_id"], "pass")
        invalid = []
        for field, value in (("before", "graphql"), ("after", "core"),
                             ("pointer", "/rows/1/headers/resource"), ("operation", "remove")):
            changed = deepcopy(mutation)
            changed["changes"][0][field] = value
            invalid.append((field, {"mutation": changed}))
        changed_source = deepcopy(clean.document("mutant-source").json())
        changed_source["rows"][1]["route"] = "/an/undeclared/change"
        invalid.append(("unlisted-source-difference", {"mutant-source": changed_source}))
        changed_candidate = deepcopy(clean.document("mutant-candidate").json())
        changed_candidate["rows"][1]["headers"]["used"] = "2"
        invalid.append(("unlisted-candidate-difference", {"mutant-candidate": changed_candidate}))
        for field, value in (("source_document_id", "mutant-source"),
                             ("candidate_document_id", "mutant-candidate"),
                             ("mutation_document_id", "missing-document"),
                             ("variant", "mutant"), ("subject_id", "fixture-wrong-subject"),
                             ("check_id", "c-ceiling")):
            changed = deepcopy(proof)
            changed[field] = value
            invalid.append((field, {"proof-input": changed}))
        changed = deepcopy(context)
        changed["source_schema_uri"] = CHECK_SCHEMA + "ConformanceDownloadFacts"
        invalid.append(("wrong-context-schema", {"expected-context": changed}))
        for name, replacements in invalid:
            with self.subTest(change=name):
                self._assert_refused(self._inputs(slug, replacements=replacements))

    def test_strict_parsing_closed_schemas_and_synthetic_flags(self):
        slug = "uncovered-known-request"
        clean = self._inputs(slug)
        subject = clean.with_role("proof_input")[0].json()["subject_id"]
        self._assert_receipt(self._execute(clean), "physical_headers", subject, "pass")
        source = clean.document("baseline-source").json()
        raw = kernel.canonical_json(source)
        # A nested duplicate with an identical value is still a parser defect.
        duplicate = raw.replace(b'"resource":"core"', b'"resource":"core","resource":"core"', 1)
        nonfinite = raw.replace(b'"request_started_tick":1', b'"request_started_tick":NaN', 1)
        self.assertNotEqual(duplicate, raw)
        self.assertNotEqual(nonfinite, raw)
        for name, data in (("duplicate-key", duplicate), ("nonfinite", nonfinite), ("invalid-utf8", b'\xff')):
            with self.subTest(defect=name):
                self._assert_refused(self._inputs(slug, raw={"baseline-source": data}))
        missing = deepcopy(source)
        del missing["rows"][0]["headers"]["reset"]
        flagged = deepcopy(source)
        flagged["outcome"] = "pass"
        for name, changed in (("omitted-is-not-null", missing), ("asserted-outcome", flagged)):
            with self.subTest(defect=name):
                self._assert_refused(self._inputs(slug, replacements={"baseline-source": changed}))
        detector = "harness-success-not-detector-failure"
        inputs = self._inputs(detector)
        proof = inputs.with_role("proof_input")[0].json()
        self._assert_receipt(self._execute(inputs), "control_detector_failure", proof["subject_id"], "pass")
        changed = deepcopy(inputs.document("baseline-source").json())
        changed["executed"] = True
        self._assert_refused(self._inputs(detector, replacements={"baseline-source": changed}))
        context = deepcopy(inputs.with_role("expected_context")[0].json())
        context["actual_component_invocation"] = {"exit_code": 0}
        self._assert_refused(self._inputs(detector, replacements={"expected-context": context}))

    def test_physical_bijection_compares_every_retained_field(self):
        native = self._native("uncovered-known-request")
        self._assert_predicate(native, "pass")
        changes = (
            (("trace_id",), "fixture-new-send"), (("process_id",), "fixture-other-process"),
            (("process_sequence",), 3), (("sender",), "runner"), (("method",), "POST"),
            (("api_host",), "uploads.github.com"), (("route",), "/different/route"),
            (("request_started_tick",), 0), (("response_tick",), 3),
            (("headers", "resource"), "graphql"), (("headers", "limit"), "14999"),
            (("headers", "remaining"), "14998"), (("headers", "used"), "2"),
            (("headers", "reset"), "1767229201"),
        )
        for path, value in changes:
            with self.subTest(field=path):
                changed = deepcopy(native)
                target = changed[2]["rows"][0]
                for token in path[:-1]:
                    target = target[token]
                target[path[-1]] = value
                self._assert_predicate(changed, "fail")
        extra = deepcopy(native)
        row = deepcopy(extra[2]["rows"][0])
        row.update(trace_id="fixture-extra-send", process_sequence=3)
        extra[2]["rows"].append(row)
        self._assert_predicate(extra, "fail")
        reordered = deepcopy(native)
        reordered[2]["rows"].reverse()
        self._assert_predicate(reordered, "pass")
        absent = deepcopy(native)
        for side in (absent[1], absent[2]):
            side["rows"][0]["headers"] = dict.fromkeys(side["rows"][0]["headers"])
            side["rows"][0]["response_tick"] = None
        self._assert_predicate(absent, "pass")

    def test_event_census_includes_extra_paths_and_listener_boundaries(self):
        native = self._native("missing-event-path")
        self._assert_predicate(native, "pass")
        source_path = deepcopy(native[1]["paths"][0])
        source_path.update(path_id="fixture-extra-path", category="other_retained",
                           independent_request_ids=["fixture-extra-request"])
        report_path = deepcopy(native[2]["paths"][0])
        report_path.update(path_id="fixture-extra-path", physical_trace_ids=["fixture-extra-request"])
        native[1]["paths"].append(source_path)
        native[2]["paths"].append(report_path)
        native[2]["paths"].reverse()
        self._assert_predicate(native, "pass")
        omitted = deepcopy(native)
        omitted[2]["paths"] = [row for row in omitted[2]["paths"] if row["path_id"] != "fixture-extra-path"]
        self._assert_predicate(omitted, "fail")
        for field, value in (("event_name", "pull_request"), ("entrypoint", "fixture-substitute"),
                             ("observed_requests", 0), ("physical_trace_ids", ["fixture-wrong-request"])):
            with self.subTest(field=field):
                changed = deepcopy(native)
                changed[2]["paths"][0][field] = value
                self._assert_predicate(changed, "fail")
        for region in native[1]["listener_regions"]:
            with self.subTest(region=region):
                changed = deepcopy(native)
                changed[2]["listener_regions"][region] = "fixture-changed-boundary"
                self._assert_predicate(changed, "fail")

    def test_download_debit_uses_exact_counter_interval_arithmetic(self):
        native = self._native("crossed-reset")
        source, claim = native[1:3]
        limit, used = 9223372036854775807, 9007199254740993
        for probe, value in ((source["before"], used), (source["after"], used + 11)):
            probe["headers"].update(limit=str(limit), used=str(value), remaining=str(limit - value))
        source["before"]["charged_units"] = "7"  # Outside (before, after].
        source["after"]["charged_units"] = "1"
        source["other_debits"] = [
            {"trace_id": "fixture-at-before", "tick": 1, "units": "100"},
            {"trace_id": "fixture-inside", "tick": 2, "units": "3"},
            {"trace_id": "fixture-at-after", "tick": 9, "units": "2"},
            {"trace_id": "fixture-outside", "tick": 10, "units": "100"},
        ]
        for debit, units in zip(source["download_debits"], ("1", "2", "2")):
            debit["units"] = units
        claim.update(counter_delta="11", unexplained_debit="0", tested_repository_debit="5")
        self._assert_predicate(native, "pass")
        for field, value in (("counter_delta", "10"), ("tested_repository_debit", "4"),
                             ("unexplained_debit", "1")):
            with self.subTest(field=field):
                changed = deepcopy(native)
                changed[2][field] = value
                self._assert_predicate(changed, "fail")
        for field, value in (("used", str(used - 1)), ("reset", "1767232800"), ("resource", "graphql")):
            with self.subTest(source_field=field):
                changed = deepcopy(native)
                changed[1]["after"]["headers"][field] = value
                self._assert_predicate(changed, "fail")
        unexplained = deepcopy(native)
        unexplained[1]["after"]["headers"]["used"] = str(used + 12)
        unexplained[2].update(counter_delta="12", unexplained_debit="1")
        self._assert_predicate(unexplained, "fail")
        not_serial = deepcopy(native)
        not_serial[1]["download_interval"]["start"] = source["before"]["tick"]
        self._assert_predicate(not_serial, "fail")
        unknown = deepcopy(native)
        unknown[1]["after"]["headers"]["used"] = None
        self._assert_predicate(unknown, "unknown")
        unknown[2]["conclusion"] = "globally_free"
        self._assert_predicate(unknown, "fail")

    def test_download_completeness_requires_independent_trace_and_header_sets(self):
        native = self._native("announcements-as-complete-trace")
        native[2].update(physical_completeness="complete", header_completeness="complete")
        self._assert_predicate(native, "pass")
        for kind in ("physical", "header"):
            with self.subTest(kind=kind, fault="announcements"):
                changed = deepcopy(native)
                changed[2][kind + "_basis"] = "announcements"
                self._assert_predicate(changed, "fail")
            with self.subTest(kind=kind, fault="missing-redirect-and-retry"):
                changed = deepcopy(native)
                changed[2]["reported_" + kind + "_trace_ids"] = changed[2]["reported_" + kind + "_trace_ids"][:1]
                self._assert_predicate(changed, "fail")
        unknown_reset = deepcopy(native)
        unknown_reset[1]["after"]["headers"]["reset"] = None
        self._assert_predicate(unknown_reset, "unknown")
        unknown_reset[2]["conclusion"] = "globally_free"
        self._assert_predicate(unknown_reset, "fail")

    def test_scope_identity_compares_the_complete_retained_path_set(self):
        native = self._native("recorder-only-relabel")
        native[1]["required_event_paths"].append("fixture-another-retained-path")
        native[2]["covered_event_paths"].insert(0, "fixture-another-retained-path")
        self._assert_predicate(native, "pass")
        for field, value in (("claimed_check_id", "c-records"), ("claimed_scope", "integrated"),
                             ("covered_event_paths", ["fixture-recorder-path"])):
            with self.subTest(field=field):
                changed = deepcopy(native)
                changed[2][field] = value
                self._assert_predicate(changed, "fail")

    def test_ceiling_totals_include_each_known_runner_and_step_send(self):
        native = self._native("observed-runner-total")
        self._assert_predicate(native, "pass")
        retry = deepcopy(native[1]["rows"][0])
        retry.update(trace_id="fixture-retry", process_sequence=2, request_started_tick=3, response_tick=4)
        native[1]["rows"].append(retry)
        self._assert_predicate(native, "fail")
        native[2]["observed_total"] = 3
        self._assert_predicate(native, "pass")
        native[2]["observed_runner_total"] = 0
        self._assert_predicate(native, "fail")
        native[1]["rows"] = []
        native[2].update(observed_total=0, observed_runner_total=0)
        self._assert_predicate(native, "pass")

    def test_threshold_uses_send_order_and_preserves_tie_uncertainty(self):
        native = self._native("threshold-count-mismatch")
        third = deepcopy(native[1]["requests"][0])
        third.update(trace_id="fixture-after-threshold", process_sequence=2,
                     request_started_tick=3, response_tick=4)
        native[1]["requests"].append(third)
        native[1]["requests"].reverse()
        self._assert_predicate(native, "pass")  # Position two, not final count three.
        for field, value in (("trace_id", "fixture-step-request"), ("observed_tick", 1),
                             ("observed_count", 3), ("ceiling", 3)):
            with self.subTest(field=field):
                changed = deepcopy(native)
                changed[2][field] = value
                self._assert_predicate(changed, "fail")
        tied = self._native("threshold-count-mismatch")
        tied[1]["requests"][1]["request_started_tick"] = 1
        tied[2]["observed_tick"] = 1
        self._assert_predicate(tied, "unknown")
        tied[1]["requests"].reverse()
        self._assert_predicate(tied, "unknown")

    def test_terminal_failure_keeps_known_failure_beside_unknown_metadata(self):
        native = self._native("swallowed-terminal-failure")
        self._assert_predicate(native, "pass")  # The continued step is green, not the target.
        for target in ("run", "job"):
            for conclusion in ("success", "neutral", "skipped", "unknown"):
                with self.subTest(target=target, conclusion=conclusion):
                    changed = deepcopy(native)
                    row = changed[1]["run"] if target == "run" else changed[1]["jobs"][0]
                    row["conclusion"] = conclusion
                    self._assert_predicate(changed, "unknown" if conclusion == "unknown" else "fail")
        mixed = deepcopy(native)
        mixed[1]["run"]["conclusion"] = "unknown"
        mixed[1]["jobs"][0]["conclusion"] = "success"
        self._assert_predicate(mixed, "fail")
        wrong_reason = deepcopy(native)
        wrong_reason[1]["jobs"][0]["reason"] = "unrelated_failure"
        self._assert_predicate(wrong_reason, "fail")
        no_reason = deepcopy(native)
        no_reason[1]["run"]["reason"] = None
        self._assert_predicate(no_reason, "unknown")
        no_catch = deepcopy(native)
        no_catch[1]["caught_step"]["caught_refusal"] = False
        self._assert_predicate(no_catch, "fail")

    def test_routed_tail_checks_interval_union_and_request_start_boundary(self):
        native = self._native("later-routed-send")
        native[1]["coverage_intervals"] = [{"start": 6, "end": 10}, {"start": 2, "end": 6}]
        native[1]["physical_sends"][0]["response_tick"] = 9
        self._assert_predicate(native, "pass")  # Completion after reach is not a new send.
        overlap = deepcopy(native)
        overlap[1]["coverage_intervals"] = [{"start": 2, "end": 7}, {"start": 5, "end": 10}]
        self._assert_predicate(overlap, "pass")
        gap = deepcopy(native)
        gap[1]["coverage_intervals"][0]["start"] = 7
        self._assert_predicate(gap, "unknown")
        for sender, tick, outcome in (("runner", 4, "pass"), ("recorder_routed_step", 2, "pass"),
                                      ("recorder_routed_step", 3, "fail")):
            with self.subTest(sender=sender, start=tick):
                changed = deepcopy(native)
                send = deepcopy(changed[1]["physical_sends"][0])
                send.update(trace_id="fixture-extra-send", process_id="fixture-extra-process",
                            process_sequence=1, sender=sender, request_started_tick=tick, response_tick=5)
                changed[1]["physical_sends"].append(send)
                self._assert_predicate(changed, outcome)
        # A source-visible violating send remains a failure beside a coverage gap.
        violating_send = deepcopy(native[1]["physical_sends"][0])
        violating_send.update(trace_id="fixture-gap-violation", process_sequence=2,
                              request_started_tick=3, response_tick=5)
        gap[1]["physical_sends"].append(violating_send)
        self._assert_predicate(gap, "fail")
        conflicting = deepcopy(native)
        conflicting[1]["control_events"][0]["physical_trace_id"] = "fixture-step-request"
        self._assert_predicate(conflicting, "fail")

    def test_concurrency_requires_distinct_processes_and_half_open_overlap(self):
        native = self._native("concurrent-label-without-overlap")
        self._assert_predicate(native, "pass")
        for start, end in ((5, 9), (6, 9), (3, 3), (7, 3)):
            with self.subTest(interval=(start, end)):
                changed = deepcopy(native)
                changed[1]["requests"][1]["interval"] = {"start": start, "end": end}
                self._assert_predicate(changed, "fail")
        same_process = deepcopy(native)
        same_process[1]["requests"][1]["process_id"] = same_process[1]["requests"][0]["process_id"]
        self._assert_predicate(same_process, "fail")
        self_selected = deepcopy(native)
        self_selected[2]["second_trace_id"] = self_selected[2]["first_trace_id"]
        self._assert_predicate(self_selected, "fail")

    def test_dynamic_matrix_compares_cartesian_members_allocations_and_jobs(self):
        native = self._native("missing-dynamic-leg")
        native[1]["axes"].reverse()
        for axis in native[1]["axes"]:
            axis["values"].reverse()
        native[2]["legs"].reverse()
        self._assert_predicate(native, "pass")
        for field, value in (("allocation", 1), ("job_key", "fixture-wrong-job"),
                             ("matrix", {"os": "linux", "runtime": "24"})):
            with self.subTest(field=field):
                changed = deepcopy(native)
                changed[2]["legs"][0][field] = value
                self._assert_predicate(changed, "fail")
        duplicate_leg = deepcopy(native)
        duplicate_leg[2]["legs"][0]["matrix"] = deepcopy(duplicate_leg[2]["legs"][1]["matrix"])
        self._assert_predicate(duplicate_leg, "fail")
        duplicate_job = deepcopy(native)
        duplicate_job[2]["legs"][0]["fixture_job_id"] = duplicate_job[2]["legs"][1]["fixture_job_id"]
        self._assert_predicate(duplicate_job, "fail")

    def test_allocation_products_and_run_ceiling_are_independent_checks(self):
        native = self._native("excessive-allocations")
        self._assert_predicate(native, "pass")  # Equality with the run ceiling is legal.
        for field in ("total", "sum", "ceiling"):
            with self.subTest(field=field):
                changed = deepcopy(native)
                if field == "total":
                    changed[2]["allocations"][0]["total_requests"] = 5
                elif field == "sum":
                    changed[2]["allocation_sum"] = 7
                else:
                    changed[1]["run_ceiling"] = 7
                self._assert_predicate(changed, "fail")
        native[1]["jobs"] = [{"job_key": "fixture-large", "maximum_legs": 3002399751580330,
                              "per_leg_requests": 3}]
        native[1]["run_ceiling"] = 9007199254740991
        native[2]["allocations"] = [{"job_key": "fixture-large", "total_requests": 9007199254740990}]
        native[2]["allocation_sum"] = 9007199254740990
        self._assert_predicate(native, "pass")
        native[2]["allocations"][0]["total_requests"] += 1
        native[2]["allocation_sum"] += 1
        self._assert_predicate(native, "fail")

    def test_supported_bounds_sum_per_connection_ceilings_before_attempts(self):
        for sizes, pages in (([0], 0), ([100], 1), ([101], 2), ([1, 1], 2), ([0, 100, 101], 3)):
            with self.subTest(sizes=sizes):
                native = self._native("undersized-supported-bound")
                native[1]["connection_sizes"] = sizes
                native[2].update(supported_pages=pages, supported_attempts=2, allocated_requests=pages * 2)
                self._assert_predicate(native, "pass")
                short_attempts = deepcopy(native)
                short_attempts[2]["supported_attempts"] = 1
                self._assert_predicate(short_attempts, "fail")
                if pages:
                    for field, value in (("supported_pages", pages - 1), ("allocated_requests", pages * 2 - 1)):
                        changed = deepcopy(native)
                        changed[2][field] = value
                        self._assert_predicate(changed, "fail")
        native = self._native("undersized-supported-bound")
        native[2].update(supported_pages=4, supported_attempts=3, allocated_requests=12)
        self._assert_predicate(native, "pass")

    def test_detector_requires_a_real_logical_mismatch_and_its_own_nonzero_exit(self):
        native = self._native("harness-success-not-detector-failure")
        self.assertIs(native[1]["executed"], False)
        self._assert_predicate(native, "pass")
        for code in (0, 2, 255):
            with self.subTest(detector_exit=code):
                changed = deepcopy(native)
                changed[1]["process_exits"][0]["exit_code"] = code
                self._assert_predicate(changed, "fail" if code == 0 else "pass")
        no_mismatch = deepcopy(native)
        no_mismatch[1]["mutant_recorded_requests"] = deepcopy(no_mismatch[1]["physical_requests"])
        self._assert_predicate(no_mismatch, "fail")
        selected_harness = deepcopy(native)
        selected_harness[2]["detector_fixture_process_id"] = selected_harness[2]["harness_fixture_process_id"]
        self._assert_predicate(selected_harness, "fail")

    def test_declared_array_removal_and_addition_preserve_the_exact_mutation(self):
        slug = "uncovered-known-request"
        inputs = self._inputs(slug, "mutant")
        mutation = deepcopy(inputs.document("mutation").json())
        removed = deepcopy(inputs.document("baseline-candidate").json()["rows"][1])
        mutation["changes"] = [{
            "document": "candidate", "pointer": "/rows/1", "operation": "remove",
            "before": removed, "after": None,
        }]
        subject = inputs.with_role("proof_input")[0].json()["subject_id"]
        self._assert_receipt(
            self._execute(self._inputs(slug, "mutant", replacements={"mutation": mutation})),
            "physical_headers", subject, "fail",
        )
        wrong_before = deepcopy(mutation)
        wrong_before["changes"][0]["before"]["trace_id"] = "fixture-wrong-removed-request"
        self._assert_refused(self._inputs(slug, "mutant", replacements={"mutation": wrong_before}))

        slug = "later-routed-send"
        inputs = self._inputs(slug, "mutant")
        mutation = deepcopy(inputs.document("mutation").json())
        added = deepcopy(inputs.document("mutant-source").json()["physical_sends"][2])
        mutation["changes"][2] = {
            "document": "source", "pointer": "/physical_sends/2", "operation": "add",
            "before": None, "after": added,
        }
        subject = inputs.with_role("proof_input")[0].json()["subject_id"]
        self._assert_receipt(
            self._execute(self._inputs(slug, "mutant", replacements={"mutation": mutation})),
            "routed_step_tail", subject, "fail",
        )
        missing_change = deepcopy(mutation)
        missing_change["changes"].pop()
        self._assert_refused(self._inputs(slug, "mutant", replacements={"mutation": missing_change}))

    def test_conflicting_request_identity_cannot_be_overwritten(self):
        slug = "supplied-resource-omission"
        inputs = self._inputs(slug)
        subject = inputs.with_role("proof_input")[0].json()["subject_id"]
        self._assert_receipt(self._execute(inputs), "physical_headers", subject, "pass")
        replacements = {}
        for document_id in ("baseline-source", "baseline-candidate", "mutant-source", "mutant-candidate"):
            value = deepcopy(inputs.document(document_id).json())
            # Preserve the declared resource omission at row zero. This extra
            # row introduces the same unrelated identity conflict on both sides.
            conflict = deepcopy(value["rows"][1])
            conflict["route"] = "/conflicting/physical/request"
            value["rows"].append(conflict)
            replacements[document_id] = value
        self._assert_refused(self._inputs(slug, replacements=replacements))
