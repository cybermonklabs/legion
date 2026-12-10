"""Behavioral helpers for the offline index population_binding operation.

The public test_protocol_catalogue owner imports IndexOracleTests. This file
adds no runner. These synthetic checks prove neither a production reader nor
an HTTP surface, actual provenance, census closure, request coverage or R5
credit. They check the index slice's route, bytes, views and witness projection.
"""

from contextlib import ExitStack, redirect_stderr, redirect_stdout
from copy import deepcopy
import builtins
from io import StringIO
import json
import os
from pathlib import Path
import sys
import unittest
from unittest import mock

sys.dont_write_bytecode = True

from api42_oracle import kernel  # noqa: E402


MODES = ("seeded", "operational")
INDEX_SUFFIXES = (
    "valid",
    "missing-part",
    "duplicate-part",
    "part-order",
    "source-digest",
    "part-digest",
    "standalone-proof",
    "public-evidence-ref",
    "index-locator",
    "view-verdict-mismatch",
)
READERS = ("producer", "pod", "replay")
OTHER_DIGEST = "sha256:" + "0" * 64
WITNESS = {"requests": 1, "responses": 1, "projection_matches": True}


def _expected(outcome="accept", **observations):
    observations.setdefault("r5_credit", False)
    return {
        "outcome": outcome,
        "reasons": ([{"code": "source_coverage", "item_id": "item-1"}]
                    if outcome == "incomplete" else []),
        "item_states": [],
        "observations": [{"name": name, "value": observations[name]}
                         for name in sorted(observations)],
    }


def _set_path(value, path, replacement):
    for key in path[:-1]:
        value = value[key]
    value[path[-1]] = deepcopy(replacement)


class IndexOracleTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        selected = os.environ.get("API42_NEUTRAL_CATALOGUE")
        if not selected or not Path(selected).is_file():
            raise AssertionError("API42_NEUTRAL_CATALOGUE must name the neutral catalogue.json")
        cls.catalogue_path = Path(selected).resolve()
        cls.catalogue = kernel.strict_loads(cls.catalogue_path.read_bytes())
        cls.bundle = kernel.Bundle(cls.catalogue_path)
        if cls.bundle.digest_failures:
            raise AssertionError(cls.bundle.digest_failures)
        kernel.load_operation_modules()

    def _assert_pass(self, bundle, row):
        run = kernel.run_case(bundle, row)
        self.assertEqual(run.status, "PASS", f"{run.case_id}: {run.status}: {run.detail}")

    def _derived(self, mode, label, mutate, expected, *, omit=(), invalid_schema=()):
        """Rebind a real copied case without repairing its selected semantic fault.

        Only transport digests are updated: report references, part bytes,
        source manifest, artifact manifest and its private EvidenceRef. Data
        results, acquisition references and witness projections are never
        computed here. Each control still runs the real registered operation.
        """
        # Import lazily so the public owner can import this helper class.
        from test_protocol_catalogue import NeutralCopy

        if not hasattr(self, "neutral_copy"):
            self.neutral_copy = NeutralCopy(self, self.catalogue_path)
        copy = self.neutral_copy
        original_row = self.bundle.case(f"c42-index-{mode}-valid")
        wrapper = kernel.strict_loads(self.bundle.bound_bytes(original_row.member))
        descriptors = {row["document_id"]: row for row in wrapper["documents"]}
        original_raw = {name: self.bundle.read_member(row["member"], row["digest"])
                        for name, row in descriptors.items()}
        original_values = {}
        for name, raw in original_raw.items():
            try:
                original_values[name] = kernel.strict_loads(raw)
            except kernel.JSONDefect:
                # The external four-line recorder log is deliberately not JSON.
                pass
        values = deepcopy(original_values)
        mutate(values)
        raw = dict(original_raw)

        def encode(name):
            if not kernel.json_equal(values[name], original_values[name]):
                raw[name] = kernel.canonical_json(values[name])
            return kernel.sha256_digest(raw[name])

        report = values["selected-report"]
        report_digest = encode("selected-report")
        census = values["census-part"]
        verification = values["verification-part"]
        census["produced_by"]["report"]["digest"] = report_digest
        verification["verifier"]["report"]["digest"] = report_digest
        verification["census"]["digest"] = encode("census-part")
        encode("verification-part")
        for name in values:
            if name not in ("inventory-index", "inventory-artifact", "view-pair", "source-mapping"):
                encode(name)

        mapping = values["source-mapping"]
        old_mapping = original_values["source-mapping"]
        index_member = descriptors["inventory-index"]["member"]
        index_location = next(row for row in old_mapping["members"] if row["member"] == index_member)
        same_artifact = {
            row["payload"]["member"]: row for row in old_mapping["members"]
            if row["artifact_name"] == index_location["artifact_name"]
            and (row["payload"]["run_id"], row["payload"]["run_attempt"])
            == (index_location["payload"]["run_id"], index_location["payload"]["run_attempt"])
        }
        member_ids = {row["member"]: name for name, row in descriptors.items()}

        def rebind_member_rows(rows):
            for row in rows:
                old = same_artifact.get(row["name"])
                if old is not None and row["digest"] == old["digest"]:
                    row["digest"] = kernel.sha256_digest(raw[member_ids[old["member"]]])

        index = values["inventory-index"]
        rebind_member_rows(index["parts"])
        index["source_digest"] = kernel.canonical_digest(index["parts"])
        encode("inventory-index")
        artifact = values["inventory-artifact"]
        rebind_member_rows(artifact["members"])
        artifact_digest = encode("inventory-artifact")
        old_artifact_digest = descriptors["inventory-artifact"]["digest"]
        pair = values["view-pair"]
        locator = pair.get("inventory_artifact_ref", {})
        if artifact_digest != old_artifact_digest and "files" in locator:
            changed = False
            for file in locator["files"]:
                if file["digest"] == old_artifact_digest:
                    file["digest"] = artifact_digest
                    changed = True
            if changed:
                locator["digest"] = kernel.canonical_digest(locator["files"])
        encode("view-pair")
        for row in mapping["members"]:
            name = member_ids.get(row["member"])
            if name is not None:
                row["digest"] = kernel.sha256_digest(raw[name])
        omitted_members = {descriptors[name]["member"] for name in omit}
        mapping["controlled_source_members"] = [
            member for member in mapping["controlled_source_members"] if member not in omitted_members
        ]
        encode("source-mapping")

        fixture_map = deepcopy(self.bundle.parse_bound(kernel.FIXTURE_MEMBER))
        for entry in fixture_map["entries"]:
            if entry["member"] == descriptors["inventory-artifact"]["member"]:
                entry["digest"] = artifact_digest
        written = {row["member"]: raw[name] for name, row in descriptors.items()}
        written[kernel.FIXTURE_MEMBER] = kernel.canonical_json(fixture_map)
        wrapper["case_id"] = f"c42-derived-index-{mode}-{label}"
        wrapper["description"] = "Derived binding control, not production or runtime evidence."
        wrapper["documents"] = [row for row in wrapper["documents"] if row["document_id"] not in omit]
        for row in wrapper["documents"]:
            row["digest"] = kernel.sha256_digest(written[row["member"]])
        wrapper["expected"] = expected
        written[original_row.member] = kernel.canonical_json(wrapper)
        catalogue = {key: deepcopy(value) for key, value in self.catalogue.items()
                     if key not in ("cases", "source_files")}
        catalogue["cases"] = [{
            "case_id": wrapper["case_id"], "components": list(READERS),
            "operation": "population_binding", "member": original_row.member,
            "digest": kernel.sha256_digest(written[original_row.member]), "expected": expected,
        }]
        prefix = original_row.member.rsplit("/", 1)[0] + "/"
        # The original inventory test runs every assigned case. A derived
        # catalogue needs only this case, its schema/observation registries and
        # its resolver. Keep unrelated source files out of repeated hashing.
        catalogue["source_files"] = [
            deepcopy(row) for row in self.catalogue["source_files"]
            if row["member"].startswith((prefix, "observations/"))
            or row["member"] == kernel.FIXTURE_MEMBER
        ]
        for row in catalogue["source_files"]:
            if row["member"] in written:
                row["digest"] = kernel.sha256_digest(written[row["member"]])
        for member, data in written.items():
            copy.replace(member, data)
        copy.write_catalogue(catalogue)
        bundle = kernel.Bundle(copy.catalogue)
        self.assertEqual(bundle.digest_failures, ())
        row = bundle.case(wrapper["case_id"])
        loaded = bundle.load_case(row)
        checks = loaded.inputs.schema_checks()
        self.assertEqual({check.document_id for check in checks if not check.valid}, set(invalid_schema))
        return bundle, row

    def test_all_twenty_index_cases_match_complete_expected_results(self):
        inventory = self.bundle.parse_bound("index-format-cases.json")
        expected = [(f"c42-index-{mode}-{suffix}", READERS, "population_binding")
                    for mode in MODES for suffix in INDEX_SUFFIXES]
        listed = [(row["case_id"], tuple(row["components"]), row["operation"])
                  for row in inventory["cases"] if row["operation"] != "field_schema"]
        rows = [row for row in self.bundle.cases
                if row.case_id.startswith("c42-index-") and row.operation != "field_schema"]
        self.assertEqual(listed, expected)
        self.assertCountEqual([(row.case_id, row.components, row.operation) for row in rows], expected)
        self.assertEqual(sum(len(row.components) for row in rows), 60)
        # run_case executes every listed reader and compares the entire outcome,
        # reasons and item-state projection, plus all eight declared observations.
        for row in rows:
            with self.subTest(case_id=row.case_id, components=row.components):
                self._assert_pass(self.bundle, row)

    def test_private_verdict_compares_every_canonical_reference_field(self):
        changes = (
            (("execution_digest",), OTHER_DIGEST),
            (("item_id",), "item-2"),
            (("root", "run_id"), "201"),
            (("root", "run_attempt"), 2),
            (("result_digest",), OTHER_DIGEST),
            (("result_digest",), None),
        )
        for mode in MODES:
            for number, (path, replacement) in enumerate(changes):
                with self.subTest(mode=mode, field=path, value=replacement):
                    def mutate(documents):
                        _set_path(documents["view-pair"]["day_verdict_inventory_ref"], path, replacement)
                    bundle, row = self._derived(
                        mode, f"verdict-field-{number}", mutate,
                        _expected("incomplete", index_view_matches_report=True,
                                  index_views_equal=False, index_witness=WITNESS),
                    )
                    self._assert_pass(bundle, row)

    def test_missing_views_roots_results_and_locators_are_incomplete(self):
        controls = (
            ("stored-view", "inventory-index", ("request_inventory_view",), False, False, ()),
            ("stored-reference", "inventory-index", ("request_inventory_view", "inventory_ref"), False, False, ()),
            ("stored-root", "inventory-index", ("request_inventory_view", "inventory_ref", "root"), False, False, ()),
            ("stored-result", "inventory-index", ("request_inventory_view", "inventory_ref", "result_digest"), False, False, ()),
            ("private-view", "view-pair", ("request_inventory_view",), True, False, ("view-pair",)),
            ("private-verdict", "view-pair", ("day_verdict_inventory_ref",), True, False, ("view-pair",)),
            ("private-root", "view-pair", ("day_verdict_inventory_ref", "root"), True, False, ("view-pair",)),
            ("private-result", "view-pair", ("day_verdict_inventory_ref", "result_digest"), True, False, ("view-pair",)),
            ("artifact-locator", "view-pair", ("inventory_artifact_ref",), True, False, ("view-pair",)),
        )
        for mode in MODES:
            for label, document_id, path, matches_report, equal, invalid in controls:
                with self.subTest(mode=mode, missing=label):
                    def mutate(documents):
                        value = documents[document_id]
                        for key in path[:-1]:
                            value = value[key]
                        del value[path[-1]]
                    bundle, row = self._derived(
                        mode, f"missing-{label}", mutate,
                        _expected("incomplete", index_view_matches_report=matches_report,
                                  index_views_equal=equal, index_witness=WITNESS),
                        invalid_schema=invalid,
                    )
                    self._assert_pass(bundle, row)

    def test_equal_views_cannot_transplant_another_acquisition(self):
        controls = (
            ("execution", ("execution_digest",), OTHER_DIGEST),
            ("item", ("item_id",), "item-2"),
            ("root", ("root", "run_id"), "400"),
            ("root-attempt", ("root", "run_attempt"), 2),
            ("result", ("result_digest",), OTHER_DIGEST),
            ("null-result", ("result_digest",), None),
        )
        for mode in MODES:
            for label, path, replacement in controls:
                with self.subTest(mode=mode, transplant=label):
                    def mutate(documents):
                        reference = documents["inventory-index"]["request_inventory_view"]["inventory_ref"]
                        _set_path(reference, path, replacement)
                        documents["view-pair"]["request_inventory_view"] = {"inventory_ref": deepcopy(reference)}
                        documents["view-pair"]["day_verdict_inventory_ref"] = deepcopy(reference)
                    bundle, row = self._derived(
                        mode, f"equal-view-{label}", mutate,
                        _expected("incomplete", index_view_matches_report=False,
                                  index_views_equal=True, index_witness=WITNESS),
                    )
                    self._assert_pass(bundle, row)

    def test_scope_and_profile_mismatches_cannot_receive_binding_credit(self):
        controls = (
            ("repository", "inventory-index", ("repository_id",), "43"),
            ("day", "inventory-index", ("day",), "2026-12-02"),
            ("capture", "inventory-index", ("capture_at",), "2026-12-04T00:00:00.000000Z"),
            ("profile", "selected-report", ("items", 0, "inventory", "query_profile_digest"), OTHER_DIGEST),
        )
        for mode in MODES:
            for label, document_id, path, replacement in controls:
                with self.subTest(mode=mode, scope=label):
                    def mutate(documents):
                        _set_path(documents[document_id], path, replacement)
                    bundle, row = self._derived(
                        mode, f"scope-{label}", mutate,
                        _expected("incomplete", index_view_matches_report=False, index_witness=WITNESS),
                    )
                    self._assert_pass(bundle, row)

    def test_report_result_and_connection_digests_are_recomputed(self):
        for mode in MODES:
            for label in ("null-result", "consistent-false-result", "connections", "page-identity"):
                with self.subTest(mode=mode, defect=label):
                    def mutate(documents):
                        inventory = documents["selected-report"]["items"][0]["inventory"]
                        if label in ("null-result", "consistent-false-result"):
                            result = None if label == "null-result" else OTHER_DIGEST
                            inventory["result_digest"] = result
                            documents["inventory-index"]["request_inventory_view"]["inventory_ref"]["result_digest"] = result
                            pair = documents["view-pair"]
                            pair["request_inventory_view"]["inventory_ref"]["result_digest"] = result
                            pair["day_verdict_inventory_ref"]["result_digest"] = result
                        elif label == "connections":
                            inventory["frontier"]["connections_digest"] = OTHER_DIGEST
                        else:
                            inventory["pages"][0]["index"] = 1
                    bundle, row = self._derived(
                        mode, f"recompute-{label}", mutate,
                        _expected("incomplete", index_view_matches_report=False, index_witness=WITNESS),
                    )
                    self._assert_pass(bundle, row)

    def test_canonical_inventory_reference_is_not_an_evidence_ref_alias(self):
        for mode in MODES:
            for alias in ("verdict", "locator"):
                with self.subTest(mode=mode, alias=alias):
                    def mutate(documents):
                        pair = documents["view-pair"]
                        if alias == "verdict":
                            pair["day_verdict_inventory_ref"] = deepcopy(pair["inventory_artifact_ref"])
                        else:
                            pair["inventory_artifact_ref"] = deepcopy(pair["day_verdict_inventory_ref"])
                    bundle, row = self._derived(
                        mode, f"alias-{alias}", mutate,
                        _expected("incomplete", index_view_matches_report=True,
                                  index_views_equal=False, index_witness=WITNESS),
                        invalid_schema=("view-pair",),
                    )
                    self._assert_pass(bundle, row)

    def test_artifact_locator_must_resolve_and_bind_the_actual_index(self):
        for mode in MODES:
            for label in ("unknown-version", "outer-digest", "file-digest", "missing-index", "wrong-index-bytes"):
                with self.subTest(mode=mode, locator=label):
                    def mutate(documents):
                        locator = documents["view-pair"]["inventory_artifact_ref"]
                        if label == "unknown-version":
                            locator["files"][0]["version"] = "2"
                            locator["digest"] = kernel.canonical_digest(locator["files"])
                        elif label == "outer-digest":
                            locator["digest"] = OTHER_DIGEST
                        elif label == "file-digest":
                            locator["files"][0]["digest"] = OTHER_DIGEST
                            locator["digest"] = kernel.canonical_digest(locator["files"])
                        else:
                            members = documents["inventory-artifact"]["members"]
                            name = "inventory/item-1/index.json" if mode == "seeded" else "index.json"
                            if label == "missing-index":
                                members[:] = [member for member in members if member["name"] != name]
                            else:
                                next(member for member in members if member["name"] == name)["digest"] = OTHER_DIGEST
                    bundle, row = self._derived(
                        mode, f"locator-{label}", mutate,
                        _expected("incomplete", index_view_matches_report=True,
                                  index_views_equal=False, index_witness=WITNESS),
                    )
                    self._assert_pass(bundle, row)

    def test_old_retained_page_is_not_a_current_artifact_part(self):
        for mode in MODES:
            with self.subTest(mode=mode):
                original = self.bundle.load_case(self.bundle.case(f"c42-index-{mode}-valid")).inputs
                old = next(member for member in original.document("source-mapping").json()["members"]
                           if member["payload"]["run_id"] == "200"
                           and "proof/source/" in member["payload"]["member"])
                parts = deepcopy(original.document("inventory-index").json()["parts"])
                parts.append({"name": old["payload"]["member"], "digest": old["digest"]})
                parts.sort(key=lambda part: part["name"].encode("utf-8"))

                def mutate(documents):
                    documents["inventory-index"]["parts"] = deepcopy(parts)

                expected = _expected("incomplete", index_manifest={
                    "part_count": 5, "missing_parts": 1, "mismatched_parts": 0,
                    "duplicate_parts": 0, "ordered": True, "source_digest_matches": True,
                    "recomputed_source_digest": kernel.canonical_digest(parts),
                }, index_view_matches_report=True, index_views_equal=True, index_witness=WITNESS)
                bundle, row = self._derived(mode, "old-page-not-current-part", mutate, expected)
                self._assert_pass(bundle, row)


    def test_public_bytes_reject_recorder_rows_and_private_references(self):
        for mode in MODES:
            for label in ("recorder", "private-reference"):
                with self.subTest(mode=mode, exported=label):
                    def mutate(documents):
                        rows = documents["identity-rows"]
                        if label == "recorder":
                            rows["jobs"].append({"nested": {"kind": "request_start", "request_seq": "1"}})
                        else:
                            rows["jobs"].append({"source": "dispatch://ACME-9/artifact/private-test-input"})
                    bundle, row = self._derived(
                        mode, f"public-{label}", mutate,
                        _expected("reject", index_public_shape_valid=False,
                                  index_exported_recorder_rows=1 if label == "recorder" else 0,
                                  index_witness=WITNESS),
                    )
                    self._assert_pass(bundle, row)

    def test_every_witness_projection_binding_is_checked(self):
        paths = (
            ("target_attempts", 0, "fallback", "witness_digests"),
            ("target_attempts", 0, "fallback", "evidence", "witness_digests"),
            ("target_attempts", 0, "evidence", "witness_digests"),
            ("targets", 0, "attempts", 0, "evidence", "witness_digests"),
            ("jobs", 0, "evidence", "witness_digests"),
        )
        for mode in MODES:
            for number, path in enumerate(paths):
                with self.subTest(mode=mode, binding=path):
                    def mutate(documents):
                        _set_path(documents["verification-part"], path, [OTHER_DIGEST])
                    bundle, row = self._derived(
                        mode, f"witness-binding-{number}", mutate,
                        _expected("incomplete", index_witness={
                            "requests": 1, "responses": 1, "projection_matches": False,
                        }),
                    )
                    self._assert_pass(bundle, row)

    def test_witness_counts_are_computed_and_excluded_evidence_is_not_hashed(self):
        for mode in MODES:
            for label in ("changed-count", "excluded-source-rows"):
                with self.subTest(mode=mode, change=label):
                    def mutate(documents):
                        witness = documents["verification-part"]["jobs"][0]
                        if label == "changed-count":
                            witness["observed_request_count"] = 2
                        else:
                            witness["evidence"]["source_rows"] = []
                            witness["inventory_join"]["sources"] = []
                    changed_count = label == "changed-count"
                    bundle, row = self._derived(
                        mode, f"witness-{label}", mutate,
                        _expected("incomplete" if changed_count else "accept", index_witness={
                            "requests": 2 if changed_count else 1, "responses": 1,
                            "projection_matches": not changed_count,
                        }),
                    )
                    self._assert_pass(bundle, row)

    def test_offline_components_validate_without_job_logs_or_acquisition(self):
        for mode in MODES:
            with self.subTest(mode=mode):
                bundle, row = self._derived(
                    mode, "offline-without-job-log", lambda documents: None,
                    _expected(index_route_valid=True, index_public_shape_valid=True,
                              index_exported_recorder_rows=0, index_view_matches_report=True,
                              index_views_equal=True, index_witness=WITNESS),
                    omit=("original-job-log",),
                )
                inputs = bundle.load_case(row).inputs
                self.assertNotIn("original-job-log", {document.document_id for document in inputs.documents})
                original = self.bundle.load_case(self.bundle.case(f"c42-index-{mode}-valid"))
                self.assertEqual(len(original.inputs.document("selected-report").json()["items"][0]
                                     ["inventory"]["requests"]), 1)
                self.assertEqual(inputs.document("identity-rows").json(), {"jobs": [], "run_attempts": []})
                log_members = [member for member in self.bundle.parse_bound("index-format-cases.json")["source_files"]
                               if member["member"].endswith("/controlled-inputs/original-job-log.jsonl")]
                forbidden = {str(root / member["member"]) for root in
                             (self.catalogue_path.parent, self.neutral_copy.bundle) for member in log_members}
                open_file = builtins.open

                def offline_open(file, *args, **kwargs):
                    if isinstance(file, (str, bytes, os.PathLike)) and os.fsdecode(file) in forbidden:
                        raise AssertionError("an offline index predicate tried to read a producer job log")
                    return open_file(file, *args, **kwargs)

                with ExitStack() as guards:
                    guards.enter_context(mock.patch("builtins.open", side_effect=offline_open))
                    guards.enter_context(mock.patch("io.open", side_effect=offline_open))
                    for target in ("urllib.request.urlopen", "socket.socket", "socket.create_connection", "subprocess.Popen"):
                        guards.enter_context(mock.patch(target, side_effect=AssertionError(
                            "an offline index predicate tried to acquire external evidence")))
                    self._assert_pass(bundle, row)
                self.assertEqual(inputs.document("selected-report").json()["items"][0]["inventory"]["requests"],
                                 original.inputs.document("selected-report").json()["items"][0]["inventory"]["requests"])

    def test_unspecified_nested_cost_encoding_does_not_change_binding(self):
        for mode in MODES:
            with self.subTest(mode=mode):
                def mutate(documents):
                    documents["inventory-index"]["cost"] = {
                        "rest": {"raw_requests": 1, "primary_units": None},
                        "graphql": {"requests": 0, "points": 0}, "unknown_requests": None,
                    }
                bundle, row = self._derived(
                    mode, "alternate-private-cost-projection", mutate,
                    _expected(index_public_shape_valid=True, index_view_matches_report=True,
                              index_views_equal=True, index_witness=WITNESS),
                )
                self._assert_pass(bundle, row)

    def test_public_metadata_distinguishes_evidence_refs_from_ordinary_json(self):
        evidence_schema = kernel.SCHEMA_BASE + "common.schema.json#/$defs/EvidenceRef"
        files = [{"artifact": "fixture-opaque-artifact", "version": "1", "digest": OTHER_DIGEST}]
        controls = (
            ("ordinary-json", {"files": ["unit", "e2e"], "digest": ["sha256", "sha512"]}, "accept"),
            ("evidence-ref", {"files": files, "digest": kernel.canonical_digest(files)}, "reject"),
        )
        for mode in MODES:
            original = self.bundle.load_case(self.bundle.case(f"c42-index-{mode}-valid")).inputs
            for label, extension, outcome in controls:
                with self.subTest(mode=mode, extension=label):
                    self.assertEqual(self.bundle.schemas.is_valid(extension, evidence_schema), outcome == "reject")
                    changed = {
                        name: deepcopy(original.document(name).json())
                        for name in ("retained-job-metadata", "verification-part")
                    }
                    metadata = changed["retained-job-metadata"]
                    metadata["extensions"] = {"configuration": [deepcopy(extension)]}
                    metadata_digest = kernel.canonical_digest(metadata)
                    witness = changed["verification-part"]["jobs"][0]
                    # Rebind only byte references excluded from the witness projection.
                    for source in witness["evidence"]["source_rows"] + witness["inventory_join"]["sources"]:
                        source["member"]["digest"] = metadata_digest
                        source["value_digest"] = metadata_digest
                    digests = {
                        kernel.sha256_digest(original.document(name).raw): kernel.canonical_digest(value)
                        for name, value in changed.items()
                    }
                    parts = deepcopy(original.document("inventory-index").json()["parts"])
                    for part in parts:
                        part["digest"] = digests.get(part["digest"], part["digest"])
                    expected = _expected(
                        outcome, index_exported_recorder_rows=0,
                        index_manifest={
                            "part_count": 4, "missing_parts": 0, "mismatched_parts": 0,
                            "duplicate_parts": 0, "ordered": True, "source_digest_matches": True,
                            "recomputed_source_digest": kernel.canonical_digest(parts),
                        },
                        index_public_shape_valid=outcome == "accept", index_route_valid=True,
                        index_view_matches_report=True, index_views_equal=True, index_witness=WITNESS,
                    )

                    def mutate(documents):
                        for name, value in changed.items():
                            documents[name] = deepcopy(value)

                    bundle, row = self._derived(mode, f"metadata-{label}", mutate, expected)
                    self._assert_pass(bundle, row)

    def test_github_origin_text_and_inventory_join_pass_unchanged(self):
        branches = ("build (JDK-17)", "legion/PROJ-1234", "legion/LEGION-1234")
        for mode in MODES:
            original = self.bundle.load_case(self.bundle.case(f"c42-index-{mode}-valid")).inputs
            for number, branch in enumerate(branches):
                with self.subTest(mode=mode, branch=branch):
                    changed = {name: deepcopy(original.document(name).json())
                               for name in ("retained-job-metadata", "verification-part")}
                    metadata = changed["retained-job-metadata"]
                    metadata.update(
                        name="build (JDK-17)", head_branch=branch,
                        head_commit={"message": "Fix PROJ-99 with Test Bearer auth (UTF-8)"},
                        matrix={"toolchain": "JDK-17"},
                    )
                    metadata_digest = kernel.canonical_digest(metadata)
                    verification = changed["verification-part"]
                    witness = verification["jobs"][0]
                    witness["inventory_join"]["rendered_job_name"] = metadata["name"]
                    witness["inventory_join"]["matrix"] = deepcopy(metadata["matrix"])
                    for source in witness["evidence"]["source_rows"] + witness["inventory_join"]["sources"]:
                        source["member"]["digest"] = metadata_digest
                        source["value_digest"] = metadata_digest
                    # The changed GitHub-origin join participates in the
                    # contract's witness projection, unlike its source locators.
                    projection = {key: value for key, value in witness.items()
                                  if key not in ("evidence", "reused_from")}
                    projection["inventory_join"] = {
                        key: value for key, value in witness["inventory_join"].items() if key != "sources"
                    }
                    witness_digest = kernel.canonical_digest(projection)
                    for path in (
                        ("target_attempts", 0, "fallback", "witness_digests"),
                        ("target_attempts", 0, "fallback", "evidence", "witness_digests"),
                        ("target_attempts", 0, "evidence", "witness_digests"),
                        ("targets", 0, "attempts", 0, "evidence", "witness_digests"),
                    ):
                        _set_path(verification, path, [witness_digest])
                    digests = {
                        kernel.sha256_digest(original.document(name).raw): kernel.canonical_digest(value)
                        for name, value in changed.items()
                    }
                    parts = deepcopy(original.document("inventory-index").json()["parts"])
                    for part in parts:
                        part["digest"] = digests.get(part["digest"], part["digest"])
                    expected = _expected(
                        index_exported_recorder_rows=0, index_public_shape_valid=True,
                        index_route_valid=True, index_view_matches_report=True,
                        index_views_equal=True, index_witness=WITNESS,
                        index_manifest={
                            "part_count": 4, "missing_parts": 0, "mismatched_parts": 0,
                            "duplicate_parts": 0, "ordered": True, "source_digest_matches": True,
                            "recomputed_source_digest": kernel.canonical_digest(parts),
                        },
                    )
                    self.assertEqual(len(expected["observations"]), 8)

                    def mutate(documents):
                        for name, value in changed.items():
                            documents[name] = deepcopy(value)

                    bundle, row = self._derived(mode, f"github-text-{number}", mutate, expected)
                    self._assert_pass(bundle, row)

    def test_computed_fields_and_extra_members_refuse_private_origin_values(self):
        private_link = "dispatch://PROJ-9/artifact/private-test-input"
        controls = (
            ("revision-text", "inventory-index", ("producer_revision",), "private-origin-revision"),
            ("revision-link", "inventory-index", ("producer_revision",), private_link),
            ("item-text", "inventory-index", ("request_inventory_view", "inventory_ref", "item_id"),
             "private-origin-item"),
            ("item-link", "inventory-index", ("request_inventory_view", "inventory_ref", "item_id"),
             private_link),
            ("reason-link", "inventory-index", ("unknown_reasons",), [private_link]),
            ("cost-link", "inventory-index", ("cost",), {"nested": {"source": private_link}}),
            ("identity-text", "identity-rows", ("jobs",), [["42", "200", "1", "private-origin-job"]]),
            ("identity-link", "identity-rows", ("run_attempts",), [["42", "200", private_link]]),
            ("identity-extra", "identity-rows", ("source",), private_link),
            ("index-extra", "inventory-index", ("extra",), "private-origin-value"),
            ("family-text", "selected-report", ("items", 0, "inventory", "pages", 0, "family"),
             "private-origin-family"),
            ("family-link", "selected-report", ("items", 0, "inventory", "pages", 0, "family"),
             private_link),
            ("completed-by", "selected-report", ("items", 0, "inventory", "pages", 0, "completed_by"),
             "private-origin-job/1"),
            ("instance-id", "verification-part", ("jobs", 0, "inventory_join", "job_instance_id"),
             "private-origin-instance"),
        )
        for mode in MODES:
            for label, document_id, path, replacement in controls:
                with self.subTest(mode=mode, field=label):
                    def mutate(documents):
                        _set_path(documents[document_id], path, replacement)

                    bundle, row = self._derived(
                        mode, f"computed-{label}", mutate,
                        _expected("reject", index_public_shape_valid=False,
                                  index_exported_recorder_rows=0, index_route_valid=True),
                    )
                    self._assert_pass(bundle, row)
            with self.subTest(mode=mode, field="extra-member"):
                def mutate(documents):
                    members = documents["source-mapping"]["members"]
                    extra = deepcopy(next(member for member in members
                                          if "/proof/source/" in "/" + member["payload"]["member"]))
                    extra["payload"]["member"] = "notes.json"
                    members.append(extra)

                bundle, row = self._derived(
                    mode, "extra-public-member", mutate,
                    _expected("reject", index_public_shape_valid=False,
                              index_exported_recorder_rows=0, index_route_valid=True),
                )
                self._assert_pass(bundle, row)

    def test_held_credentials_match_exact_raw_and_json_escaped_values_without_echo(self):
        from api42_oracle import index as operation

        sentinel = 'held-sentinel-"quoted"\\path\ncaf\u00e9'
        binary_sentinel = b"\xffheld-binary-sentinel"
        members = {
            "raw.bin": b"prefix " + sentinel.encode("utf-8") + b" suffix",
            "escaped.json": json.dumps({"value": sentinel}, ensure_ascii=False).encode("utf-8"),
            "ascii.json": json.dumps({"value": sentinel}, ensure_ascii=True).encode("utf-8"),
            "binary.bin": binary_sentinel,
            "ordinary.json": b'{"message":"Test Bearer auth"}',
        }
        stdout, stderr = StringIO(), StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr):
            offending = operation.check_held_credentials(
                members, iter(("", b"", sentinel, binary_sentinel)),
            )
            ordinary = operation.check_held_credentials(
                {"ordinary.json": members["ordinary.json"]}, (sentinel, binary_sentinel),
            )
        self.assertEqual(offending, ["raw.bin", "escaped.json", "ascii.json", "binary.bin"])
        self.assertEqual(ordinary, [])
        self.assertEqual(stdout.getvalue(), "")
        self.assertEqual(stderr.getvalue(), "")
        self.assertNotIn(sentinel, repr(offending))
        self.assertNotIn(binary_sentinel.decode("latin-1"), repr(offending))
        self.assertEqual(operation.check_held_credentials(members, ("", b"")), [])
        for mode in MODES:
            with self.subTest(mode=mode):
                inputs = self.bundle.load_case(self.bundle.case(f"c42-index-{mode}-valid")).inputs
                public = operation._load_members(inputs, inputs.document("source-mapping").json())
                metadata_member = operation._location(inputs.document("retained-job-metadata"), public)["member"]
                planted = deepcopy(inputs.document("retained-job-metadata").json())
                planted["extensions"] = {"held_value": sentinel}
                public = [(member, kernel.canonical_json(planted)
                           if member["member"] == metadata_member else raw)
                          for member, raw in public]
                index = inputs.document("inventory-index").json()
                report = inputs.document("selected-report").json()
                self.assertEqual(operation._public_boundary(inputs, index, report, public), (True, 0, False))
                self.assertEqual(operation._public_boundary(
                    inputs, index, report, public, held_credentials=(sentinel,),
                ), (False, 0, True))

    def _github_metadata_case(self, mode, label, text, outcome="accept"):
        """Bind changed GitHub bytes independently of the credential declaration."""
        original = self.bundle.load_case(self.bundle.case(f"c42-index-{mode}-valid")).inputs
        changed = {name: deepcopy(original.document(name).json())
                   for name in ("retained-job-metadata", "verification-part")}
        metadata = changed["retained-job-metadata"]
        metadata["head_commit"] = {"message": text}
        metadata_digest = kernel.canonical_digest(metadata)
        witness = changed["verification-part"]["jobs"][0]
        for source in witness["evidence"]["source_rows"] + witness["inventory_join"]["sources"]:
            source["member"]["digest"] = metadata_digest
            source["value_digest"] = metadata_digest
        digests = {kernel.sha256_digest(original.document(name).raw): kernel.canonical_digest(value)
                   for name, value in changed.items()}
        parts = deepcopy(original.document("inventory-index").json()["parts"])
        for part in parts:
            part["digest"] = digests.get(part["digest"], part["digest"])
        expected = _expected(
            outcome, index_exported_recorder_rows=0, index_public_shape_valid=outcome == "accept",
            index_route_valid=True, index_view_matches_report=True, index_views_equal=True,
            index_witness=WITNESS, index_manifest={
                "part_count": 4, "missing_parts": 0, "mismatched_parts": 0,
                "duplicate_parts": 0, "ordered": True, "source_digest_matches": True,
                "recomputed_source_digest": kernel.canonical_digest(parts),
            },
        )

        def mutate(documents):
            for name, value in changed.items():
                documents[name] = deepcopy(value)

        bundle, row = self._derived(mode, label, mutate, expected)
        inputs = bundle.load_case(row).inputs
        self.assertEqual(inputs.document("inventory-index").json()["parts"], parts)
        self.assertEqual(inputs.document("inventory-index").json()["source_digest"],
                         kernel.canonical_digest(parts))
        self.assertEqual(inputs.document("retained-job-metadata").json()["head_commit"]["message"], text)
        return bundle, row

    def _declare_held_credentials(self, bundle, row, declarations, *, expected=None):
        """Add digest-bound private inputs without changing any public bytes."""
        copy = self.neutral_copy
        catalogue = kernel.strict_loads(copy.catalogue.read_bytes())
        wrapper = kernel.strict_loads(bundle.bound_bytes(row.member))
        prefix = row.member.rsplit("/", 1)[0]
        for document_id, role, raw in declarations:
            member = f"{prefix}/controlled-inputs/{row.case_id}-input-{len(wrapper['documents'])}.json"
            copy.add(member, raw)
            digest = kernel.sha256_digest(raw)
            wrapper["documents"].append({
                "document_id": document_id, "role": role, "schema_uri": None,
                "member": member, "digest": digest,
            })
            catalogue["source_files"].append({"member": member, "digest": digest})
        if expected is not None:
            wrapper["expected"] = deepcopy(expected)
            catalogue["cases"][0]["expected"] = deepcopy(expected)
        copy.rebind_wrapper(catalogue, 0, wrapper)
        copy.write_catalogue(catalogue)
        declared = kernel.Bundle(copy.catalogue)
        self.assertEqual(declared.digest_failures, ())
        return declared, declared.case(row.case_id)

    def _run_kernel_and_cli(self, bundle, row, status, forbidden):
        """Run one case through kernel.run_case and the real CLI; return the CaseRun.

        Check the status, the CLI's machine counts and that no declared value
        reaches a diagnostic.
        """
        from test_protocol_catalogue import _oracle

        stdout, stderr = StringIO(), StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr):
            run = kernel.run_case(bundle, row)
        cli = _oracle("--catalogue", str(self.neutral_copy.catalogue), "--case", row.case_id)
        diagnostics = run.detail + stdout.getvalue() + stderr.getvalue() + cli.stdout + cli.stderr
        for value in forbidden:
            self.assertNotIn(value, diagnostics)
        self.assertEqual((run.case_id, run.operation, run.status), (row.case_id, "population_binding", status))
        self.assertEqual((stdout.getvalue(), stderr.getvalue(), cli.stderr), ("", "", ""))
        self.assertEqual(cli.returncode, 0 if status == "PASS" else 1, cli.stdout)
        line = f"{status} {row.case_id} population_binding"
        totals = f"PASS={int(status == 'PASS')} FAIL={int(status == 'FAIL')} NOT_IMPLEMENTED=0"
        self.assertEqual(cli.stdout, (
            (f"{line} -- {run.detail}" if run.detail else line) + "\n"
            f"TOTAL population_binding {totals}\n"
            f"TOTAL all {totals}\n"
        ))
        return run

    def _assert_kernel_and_cli(self, bundle, row, *, forbidden=()):
        """A valid case: each reader computes the exact expected result, and both surfaces pass."""
        stdout, stderr = StringIO(), StringIO()
        with redirect_stdout(stdout), redirect_stderr(stderr):
            inputs = bundle.load_case(row).inputs
            handler = kernel.REGISTRY.select(inputs)
            results = [handler.function(inputs, component).to_expected_form() for component in READERS]
        self.assertEqual(results, [row.expected] * len(READERS))
        self.assertEqual((stdout.getvalue(), stderr.getvalue()), ("", ""))
        for value in forbidden:
            self.assertNotIn(value, json.dumps(results))
        self.assertEqual(self._run_kernel_and_cli(bundle, row, "PASS", forbidden).detail, "")

    def _assert_wrapper_refused(self, bundle, row, *, forbidden):
        """An invalid wrapper: the loader raises CaseError, and both surfaces fail that case."""
        with self.assertRaises(kernel.CaseError) as refused:
            bundle.load_case(row)
        self.assertEqual(refused.exception.case_id, row.case_id)
        run = self._run_kernel_and_cli(bundle, row, "FAIL", forbidden)
        # Both surfaces report this loader refusal, not a handler or comparison result.
        self.assertEqual(run.detail, " ".join(str(refused.exception).split()))
        return refused.exception

    def test_declared_held_credentials_refuse_public_github_bytes_through_kernel_and_cli(self):
        sentinel = "sentinel-index-public-value"
        absent = "sentinel-index-other-value"
        for mode in MODES:
            with self.subTest(mode=mode):
                bundle, row = self._github_metadata_case(
                    mode, "held-present", f"Test Bearer auth with {sentinel}", "reject",
                )
                bundle, row = self._declare_held_credentials(bundle, row, (
                    ("held-credentials", "proof_input", kernel.canonical_json({"values": [absent, sentinel]})),
                ))
                self._assert_kernel_and_cli(bundle, row, forbidden=(sentinel, absent))

    def test_declared_held_credentials_absent_pass_through_kernel_and_cli(self):
        minimum, maximum = "sentinel-abcdefgh", "sentinel-" + "a" * 64
        controls = (("bounds", [minimum, maximum]), ("empty", []), ("repeated", [minimum, minimum]))
        for mode in MODES:
            for label, values in controls:
                with self.subTest(mode=mode, declaration=label):
                    bundle, row = self._github_metadata_case(
                        mode, f"held-absent-{label}", "Test Bearer auth with sentinel-abcdefgi",
                    )
                    bundle, row = self._declare_held_credentials(bundle, row, (
                        ("held-credentials", "proof_input", kernel.canonical_json({"values": values})),
                    ))
                    self._assert_kernel_and_cli(bundle, row, forbidden=values)

    def test_undeclared_token_shaped_github_text_passes_without_credential_inference(self):
        text = "Test Bearer auth " + "ghp_" + "x" * 36 + " sentinel-index-undeclared"
        for mode in MODES:
            with self.subTest(mode=mode):
                bundle, row = self._github_metadata_case(mode, "held-undeclared", text)
                self.assertNotIn("held-credentials", {
                    document.document_id for document in bundle.load_case(row).inputs.documents
                })
                # The public text also occurs in the process environment. It
                # is not a declaration, in either the kernel or the real CLI.
                with mock.patch.dict(os.environ, {"GITHUB_TOKEN": text}):
                    self._assert_kernel_and_cli(bundle, row, forbidden=(text,))

    def test_held_credentials_declaration_requires_exact_values_object(self):
        sentinel = "sentinel-index-malformed-value"
        controls = (
            ("null", b"null"),
            ("array", b"[]"),
            ("string", kernel.canonical_json(sentinel)),
            ("missing", b"{}"),
            ("extra", kernel.canonical_json({"values": [sentinel], "extra": sentinel})),
            ("null-values", b'{"values":null}'),
            ("string-values", kernel.canonical_json({"values": sentinel})),
            ("object-values", kernel.canonical_json({"values": {"value": sentinel}})),
            ("null-entry", b'{"values":[null]}'),
            ("boolean-entry", b'{"values":[true]}'),
            ("number-entry", b'{"values":[42]}'),
            ("object-entry", kernel.canonical_json({"values": [{"value": sentinel}]})),
            ("array-entry", kernel.canonical_json({"values": [[sentinel]]})),
            ("duplicate-key", ('{"values":["' + sentinel + '"],"values":[]}').encode("utf-8")),
            ("nonfinite", b'{"values":[NaN]}'),
            ("syntax", ('{"values":["' + sentinel + '"]').encode("utf-8")),
            ("utf8", b'{"values":["\xff"]}'),
        )
        for mode in MODES:
            for label, raw in controls:
                with self.subTest(mode=mode, defect=label):
                    bundle, row = self._github_metadata_case(mode, f"held-shape-{label}", "ordinary GitHub text")
                    bundle, row = self._declare_held_credentials(
                        bundle, row, (("held-credentials", "proof_input", raw),), expected=_expected("reject"),
                    )
                    self._assert_kernel_and_cli(bundle, row, forbidden=(sentinel,))

    def test_held_credentials_declaration_enforces_synthetic_sentinel_grammar(self):
        controls = (
            ("empty", ""), ("prefix", "ordinary-index-value"), ("upper", "sentinel-ABCDEFGH"),
            ("short", "sentinel-abcdefg"), ("long", "sentinel-" + "a" * 65),
            ("underscore", "sentinel-abcd_efgh"), ("unicode", "sentinel-abcdefg\u00e9"),
            ("leading-space", " sentinel-abcdefgh"), ("newline", "sentinel-abcdefgh\n"),
        )
        for mode in MODES:
            for label, value in controls:
                with self.subTest(mode=mode, defect=label):
                    bundle, row = self._github_metadata_case(mode, f"held-grammar-{label}", "ordinary GitHub text")
                    bundle, row = self._declare_held_credentials(
                        bundle, row, (("held-credentials", "proof_input",
                                       kernel.canonical_json({"values": ["sentinel-valid-value", value]})),),
                        expected=_expected("reject"),
                    )
                    self._assert_kernel_and_cli(bundle, row, forbidden=tuple(
                        item for item in ("sentinel-valid-value", value) if item
                    ))

    def test_held_credentials_descriptor_requires_proof_input_role(self):
        sentinel = "sentinel-index-role-value"
        raw = kernel.canonical_json({"values": [sentinel]})
        for mode in MODES:
            for role in ("proof_input", "raw_response", "producer_source", "operation_input", "expected_context"):
                with self.subTest(mode=mode, role=role):
                    bundle, row = self._github_metadata_case(
                        mode, f"held-role-{role.replace('_', '-')}", "ordinary GitHub text",
                    )
                    bundle, row = self._declare_held_credentials(bundle, row, (("held-credentials", role, raw),))
                    # Only the role differs from the proof_input control.
                    if role == "proof_input":
                        self._assert_kernel_and_cli(bundle, row, forbidden=(sentinel,))
                    else:
                        refusal = self._assert_wrapper_refused(bundle, row, forbidden=(sentinel,))
                        self.assertIsNone(refusal.__cause__)

    def test_unrelated_proof_inputs_supply_no_held_credentials(self):
        planted = "sentinel-index-unrelated-value"
        other = "sentinel-index-declared-value"

        def values(*items):
            return kernel.canonical_json({"values": list(items)})

        controls = (
            ("unrelated-values", "accept", (("other-proof-input", values(planted)),)),
            ("unrelated-invalid-values", "accept", (("other-proof-input", b'{"values":[42]}'),)),
            ("unrelated-not-json", "accept", (("other-proof-input", planted.encode("utf-8")),)),
            ("beside-absent", "accept", (("other-proof-input", values(planted)),
                                         ("held-credentials", values(other)))),
            ("beside-present", "reject", (("other-proof-input", values(other)),
                                          ("held-credentials", values(planted)))),
        )
        for mode in MODES:
            for label, outcome, documents in controls:
                with self.subTest(mode=mode, inputs=label):
                    bundle, row = self._github_metadata_case(
                        mode, f"held-{label}", f"Test Bearer auth with {planted}", outcome,
                    )
                    bundle, row = self._declare_held_credentials(bundle, row, tuple(
                        (document_id, "proof_input", raw) for document_id, raw in documents
                    ))
                    self.assertEqual(
                        [document.document_id for document in bundle.load_case(row).inputs.with_role("proof_input")],
                        [document_id for document_id, _ in documents],
                    )
                    self._assert_kernel_and_cli(bundle, row, forbidden=(planted, other))

    def test_duplicate_held_credentials_descriptors_fail_input_contract_without_echo(self):
        sentinel = "sentinel-index-duplicate-value"
        declaration = (("held-credentials", "proof_input", kernel.canonical_json({"values": [sentinel]})),)
        for mode in MODES:
            with self.subTest(mode=mode):
                bundle, row = self._github_metadata_case(mode, "held-duplicate", "ordinary GitHub text")
                bundle, row = self._declare_held_credentials(bundle, row, declaration)
                self._assert_kernel_and_cli(bundle, row, forbidden=(sentinel,))
                # A second, identical descriptor is the only change.
                bundle, row = self._declare_held_credentials(bundle, row, declaration)
                self.assertIsNone(self._assert_wrapper_refused(bundle, row, forbidden=(sentinel,)).__cause__)

    def test_held_credentials_descriptor_digest_must_match_input_bytes(self):
        sentinel = "sentinel-index-digest-value"
        raw = kernel.canonical_json({"values": [sentinel]})
        for mode in MODES:
            with self.subTest(mode=mode):
                bundle, row = self._github_metadata_case(mode, "held-digest", "ordinary GitHub text")
                bundle, row = self._declare_held_credentials(bundle, row, (
                    ("held-credentials", "proof_input", raw),
                ))
                self._assert_kernel_and_cli(bundle, row, forbidden=(sentinel,))
                # Only the descriptor's digest changes. The catalogue still
                # binds the true bytes, so the bundle itself verifies.
                copy = self.neutral_copy
                catalogue = kernel.strict_loads(copy.catalogue.read_bytes())
                wrapper = kernel.strict_loads(bundle.bound_bytes(row.member))
                descriptor = wrapper["documents"][-1]
                descriptor["digest"] = OTHER_DIGEST
                copy.rebind_wrapper(catalogue, 0, wrapper)
                copy.write_catalogue(catalogue)
                bundle = kernel.Bundle(copy.catalogue)
                self.assertEqual(bundle.digest_failures, ())
                row = bundle.case(row.case_id)
                cause = self._assert_wrapper_refused(bundle, row, forbidden=(sentinel,)).__cause__
                self.assertIsInstance(cause, kernel.DigestMismatch)
                self.assertEqual((cause.member, cause.bound, cause.actual),
                                 (descriptor["member"], OTHER_DIGEST, kernel.sha256_digest(raw)))

    def test_held_credentials_descriptor_cannot_hide_in_withheld_answer_role(self):
        sentinel = "sentinel-index-withheld-value"
        raw = kernel.canonical_json({"values": [sentinel]})
        for mode in MODES:
            # As proof_input, the declaration refuses the planted bytes. As a
            # withheld answer it would leave the case at accept, so that wrapper
            # expects accept and only the loader can refuse it.
            for role, outcome in (("proof_input", "reject"), ("expected_receipt", "accept")):
                with self.subTest(mode=mode, role=role):
                    bundle, row = self._github_metadata_case(
                        mode, f"held-withheld-{role.replace('_', '-')}", sentinel, outcome,
                    )
                    bundle, row = self._declare_held_credentials(bundle, row, (("held-credentials", role, raw),))
                    if role == "proof_input":
                        self._assert_kernel_and_cli(bundle, row, forbidden=(sentinel,))
                    else:
                        refusal = self._assert_wrapper_refused(bundle, row, forbidden=(sentinel,))
                        self.assertIsNone(refusal.__cause__)

    def test_declared_held_credentials_refusal_diagnostics_do_not_echo_values(self):
        sentinel = "sentinel-index-diagnostic-value"
        for mode in MODES:
            with self.subTest(mode=mode):
                bundle, row = self._github_metadata_case(mode, "held-diagnostics", sentinel, "reject")
                computed = deepcopy(row.expected)
                incorrect = deepcopy(computed)
                incorrect["outcome"] = "accept"
                next(observation for observation in incorrect["observations"]
                     if observation["name"] == "index_public_shape_valid")["value"] = True
                bundle, row = self._declare_held_credentials(bundle, row, (
                    ("held-credentials", "proof_input", kernel.canonical_json({"values": [sentinel]})),
                ), expected=incorrect)
                inputs = bundle.load_case(row).inputs
                handler = kernel.REGISTRY.select(inputs)
                results = [handler.function(inputs, component) for component in READERS]
                self.assertEqual([result.to_expected_form() for result in results], [computed] * len(READERS))
                run = self._run_kernel_and_cli(bundle, row, "FAIL", (sentinel,))
                # The failure is the comparison: the outcome and one observation differ.
                differences = kernel.compare(results[0], row.expected,
                                             bundle.rules["population_binding"].mandatory_observations)
                self.assertEqual(len(differences), 2)
                for difference in differences:
                    self.assertIn(" ".join(difference.split()), run.detail)
