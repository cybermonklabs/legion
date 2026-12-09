"""Behavioral tests for the separate v5 legacy oracle.

The backend interface is ``api42_oracle.legacy_v5.evaluate(inputs) ->
kernel.Result``. It validates legacy documents, not API42 inventory/control
items. It does not register an API42 operation. ``inputs`` is CaseInputs with
operation ``legacy_v5``. Each Document's ID and role are its original documents
key: reading_demand, reading_execution, dispatch_records, run_reports or
accounting. Arrays remain arrays. Cases that refer to the shared demand receive
window-join's reading_demand as context. No other missing document is supplied.
The backend receives no case wrapper, expected answer, description or case ID.

An accepted document set returns accept, its current item states in part order,
and the applicable original v5 observations: execution_digest, part_digest,
stream_count and reading_verdicts. The execution digest is recomputed from the
demand projection. part_digest applies when there is one distinct assignment.
A refused set returns reject and the complete ordered legacy reasons, without
validated item states. Legacy validation produces no private receipt.

The native accounting helper is ``select_accounting_stream(accounting,
run_identity, *, expected_run_identities) -> dict``. It validates the complete
accounting document and exact stream inventory before selecting by full identity.
Malformed accounting or a missing/non-unique identity raises ValueError. Supplied
workload-derived accounting values are synthetic premises, not quantities that
this legacy validator can recompute without a workload.
"""

from collections import Counter
import copy
from fractions import Fraction
import importlib
import unittest

from api42_oracle import kernel
from test_catalogue_neutral import _canonical, _sha


LEGACY_MEMBER = "legacy-examples-v5.json"
VALID_CASES = (
    ("window-join", (("item-1", "complete"),)),
    ("fixed-cost-dispatch", (("item-2", "complete"),)),
    ("accounting-two-streams", ()),
    ("two-item-part", (("item-1", "partial"), ("item-2", "complete"))),
    ("same-record-twice", (("item-1", "complete"),)),
    ("rerun-attempt", (("item-1", "complete"),)),
    ("no-part-run", ()),
)
INVALID_CASES = (
    "mapping-to-consumer-source",
    "two-roots",
    "duplicate-report-identity",
    "fixed-cost-without-slice",
    "item-in-two-parts",
    "overlap-without-report",
    "item-twice-in-one-part",
    "report-missing-item",
    "report-extra-item",
    "report-repeated-item",
    "report-reordered-items",
    "record-requests-missing-item",
    "record-requests-extra-key",
    "part-item-not-in-projection",
    "demand-repeated-item-id",
    "roster-names-missing-item",
    "item-without-roster-entry",
    "projection-missing-item",
    "projection-extra-item",
    "projection-repeated-item",
    "projection-reordered-items",
    "same-record-second-root",
)


def _digest(value):
    # The existing neutral-fixture checker is independent of the oracle's JCS.
    return _sha(_canonical(value))


def _projection(demand):
    fields = ("item_id", "read_mode", "release_at", "window", "selection", "page_sizes")
    return {
        "schema_version": 1,
        "demand_digest": demand["source_digest"],
        "week": demand["week"],
        "caps": demand["caps"],
        "pace_pause_used": demand["pace_pause_used"],
        "items": [{key: item[key] for key in fields} for item in demand["items"]],
    }


def _replace(value, pointer, replacement):
    parent, _, key = pointer.rpartition("/")
    target = kernel.resolve_pointer(value, parent)
    target[int(key) if isinstance(target, list) else key] = replacement


def _rehash(document):
    document["source_digest"] = _digest({key: value for key, value in document.items()
                                         if key != "source_digest"})


class LegacyV5OracleTests(unittest.TestCase):
    def setUp(self):
        # Import at test time: the public test owner will import this class.
        from test_protocol_catalogue import _neutral_catalogue

        bundle = kernel.Bundle(_neutral_catalogue(self))
        self.assertEqual(bundle.digest_failures, ())
        self.examples = bundle.parse_bound(LEGACY_MEMBER)
        self.valid = {case["case_id"]: case for case in self.examples["valid"]}
        self.demand = self.valid["window-join"]["documents"]["reading_demand"]

    def _documents(self, name):
        return copy.deepcopy(self.valid[name]["documents"])

    def _evaluate(self, documents):
        supplied = copy.deepcopy(documents)
        supplied.setdefault("reading_demand", copy.deepcopy(self.demand))
        inputs = kernel.CaseInputs(
            "legacy_v5", (),
            tuple(kernel.Document(name, name, None, _canonical(value),
                                  "legacy-inputs/" + name + ".json")
                  for name, value in supplied.items()),
            None,
        )
        operation = importlib.import_module("api42_oracle.legacy_v5")
        return operation.evaluate(inputs)

    def _compare(self, result, outcome, *, reasons=(), states=(), observations=None):
        expected = {
            "outcome": outcome,
            "reasons": list(reasons),
            "item_states": [{"item_id": item_id, "state": state} for item_id, state in states],
            "observations": [{"name": name, "value": value}
                             for name, value in sorted((observations or {}).items())],
        }
        self.assertEqual(kernel.compare(result, expected), [])
        self.assertIsNone(result.receipt)

    def _accept(self, documents, states):
        result = self._evaluate(documents)
        observations = {"execution_digest": _digest(_projection(
            documents.get("reading_demand", self.demand)))}
        records = documents.get("dispatch_records", [])
        distinct = {_digest(record["part"]) for record in records}
        if len(distinct) == 1:
            observations["part_digest"] = distinct.pop()
        self._compare(result, "accept", states=states, observations=observations)
        return result

    def _reject(self, documents, item_ids, code="demand_invalid"):
        result = self._evaluate(documents)
        self._compare(result, "reject", reasons=[{"code": code, "item_id": item_id}
                                                for item_id in item_ids])

    def test_all_seven_valid_legacy_cases(self):
        cases = self.examples["valid"]
        self.assertEqual(Counter(case["case_id"] for case in cases),
                         Counter(name for name, _ in VALID_CASES))
        states_by_case = dict(VALID_CASES)
        for case in cases:
            with self.subTest(case=case["case_id"]):
                documents = case["documents"]
                result = self._accept(documents, states_by_case[case["case_id"]])
                expected = case["expected"]
                self._compare(
                    result, "accept", reasons=expected.get("reasons", []),
                    states=tuple(expected.get("item_states", {}).items()),
                    observations={key: value for key, value in expected.items()
                                  if key not in ("item_states", "reasons")},
                )

    def test_all_twenty_two_invalid_legacy_cases_have_exact_reasons(self):
        cases = self.examples["invalid"]
        self.assertEqual(Counter(case["case_id"] for case in cases), Counter(INVALID_CASES))
        for case in cases:
            with self.subTest(case=case["case_id"]):
                result = self._evaluate(case["documents"])
                self._compare(result, "reject", reasons=case["expected"]["reasons"])

    def test_chain_order_is_numeric_and_independent_of_input_order(self):
        documents = self._documents("window-join")
        root, child = documents["run_reports"]
        root["run_id"] = "9"
        child["run_id"] = "10"
        child["continues"] = {"run_id": "9", "run_attempt": 1}
        documents["run_reports"] = [child, root]
        self._accept(documents, (("item-1", "complete"),))

        documents = self._documents("rerun-attempt")
        documents["run_reports"].reverse()
        self._accept(documents, (("item-1", "complete"),))

        for predecessor in ({"run_id": "2001", "run_attempt": 2},
                            {"run_id": "2001", "run_attempt": 3},
                            {"run_id": "2009", "run_attempt": 1}):
            with self.subTest(predecessor=predecessor):
                documents = self._documents("rerun-attempt")
                documents["run_reports"][1]["continues"] = predecessor
                self._reject(documents, ("item-1",))

    def test_forks_missing_predecessors_and_cross_part_chains_are_refused(self):
        documents = self._documents("window-join")
        fork = copy.deepcopy(documents["run_reports"][1])
        fork["run_id"] = "2006"
        documents["run_reports"].append(fork)
        self._reject(documents, ("item-1",))

        documents = self._documents("window-join")
        documents["run_reports"].append(copy.deepcopy(documents["run_reports"][0]))
        self._reject(documents, ("item-1",))

        documents = self._documents("window-join")
        documents["run_reports"][1]["continues"]["run_id"] = "1999"
        self._reject(documents, ("item-1",))

        documents = self._documents("window-join")
        fixed = self._documents("fixed-cost-dispatch")
        # The fixed report cannot use the root of another part as its predecessor.
        fixed["run_reports"][0]["continues"] = {"run_id": "2001", "run_attempt": 1}
        documents["dispatch_records"] += fixed["dispatch_records"]
        documents["run_reports"] += fixed["run_reports"]
        self._reject(documents, ("item-2",))

    def test_part_and_report_bindings_are_verified_before_history(self):
        for fault in ("part-digest", "record-execution-digest", "report-part", "shared-selection", "caps"):
            with self.subTest(fault=fault):
                documents = self._documents("window-join")
                record = documents["dispatch_records"][0]
                if fault == "part-digest":
                    record["part_digest"] = "sha256:" + "0" * 64
                    for report in documents["run_reports"]:
                        report["part_digest"] = record["part_digest"]
                elif fault == "record-execution-digest":
                    record["execution_digest"] = "sha256:" + "0" * 64
                elif fault == "report-part":
                    documents["run_reports"][1]["part"]["items"][0]["read_mode"] = "skip_archives"
                else:
                    if fault == "shared-selection":
                        record["part"]["items"][0]["selection"]["classes"][1]["take"] += 1
                    else:
                        record["part"]["caps"]["core"] -= 1
                    record["part_digest"] = _digest(record["part"])
                    for report in documents["run_reports"]:
                        report["part"] = copy.deepcopy(record["part"])
                        report["part_digest"] = record["part_digest"]
                self._reject(documents, ("item-1",))

    def test_slice_boundaries_and_summary_faults_refuse_the_whole_part(self):
        edits = (
            ("gap", "/slices/1/start", "2026-12-07T04:48:31Z"),
            ("overlap", "/slices/1/start", "2026-12-07T04:48:29Z"),
            ("short-final-slice", "/slices/2/end", "2026-12-07T14:02:10Z"),
            ("wrong-unreadable-sum", "/unreadable_jobs", 0),
            ("boolean-unreadable-count", "/slices/1/unreadable_jobs", True),
            ("pending-with-unreadable-jobs", "/slices/2/unreadable_jobs", 1),
            ("complete-with-pending-slice", "/state", "complete"),
            ("partial-without-reason", "/unread_reason", None),
        )
        for name, pointer, value in edits:
            with self.subTest(fault=name):
                documents = self._documents("two-item-part")
                entry = documents["run_reports"][0]["items"][0]
                _replace(entry, pointer, value)
                self._reject(documents, ("item-1", "item-2"))

        documents = self._documents("two-item-part")
        slices = documents["run_reports"][0]["items"][0]["slices"]
        slices[0], slices[1] = slices[1], slices[0]
        self._reject(documents, ("item-1", "item-2"))

        for slices in ([], [{"start": None, "end": None, "state": "complete", "unreadable_jobs": 0}] * 2,
                       [{"start": "2026-12-07T00:00:00Z", "end": None,
                         "state": "complete", "unreadable_jobs": 0}]):
            with self.subTest(fixed_slices=slices):
                documents = self._documents("fixed-cost-dispatch")
                documents["run_reports"][0]["items"][0]["slices"] = slices
                self._reject(documents, ("item-2",))

    def test_continuation_keeps_completed_slices_and_can_clear_unreadable_jobs(self):
        documents = self._documents("window-join")
        root, child = documents["run_reports"]
        current = child["items"][0]
        current["slices"][1] = copy.deepcopy(root["items"][0]["slices"][1])
        current["state"] = "partial"
        current["unreadable_jobs"] = 1
        current["unread_reason"] = "unreadable_job"
        self._accept(documents, (("item-1", "partial"),))

        recovery = copy.deepcopy(child)
        recovery["run_id"] = "2007"
        recovery["continues"] = {"run_id": child["run_id"], "run_attempt": child["run_attempt"]}
        entry = recovery["items"][0]
        entry["slices"][1]["state"] = "complete"
        entry["slices"][1]["unreadable_jobs"] = 0
        entry["state"] = "complete"
        entry["unreadable_jobs"] = 0
        entry["unread_reason"] = None
        documents["run_reports"].insert(0, recovery)
        self._accept(documents, (("item-1", "complete"),))

        for state, count in (("pending", 0), ("unreadable", 1)):
            with self.subTest(regression=state):
                documents = self._documents("window-join")
                entry = documents["run_reports"][1]["items"][0]
                entry["slices"][0]["state"] = state
                entry["slices"][0]["unreadable_jobs"] = count
                entry["state"] = "partial"
                entry["unreadable_jobs"] = count
                entry["unread_reason"] = "timeout" if not count else "unreadable_job"
                self._reject(documents, ("item-1",))

    def test_no_report_is_not_a_root_or_a_completed_assignment(self):
        documents = self._documents("two-item-part")
        documents["run_reports"] = []
        self._accept(documents, ())

        # Both legal disjoint parts remain assigned even with no reports.
        fixed = self._documents("fixed-cost-dispatch")
        documents = self._documents("window-join")
        documents["dispatch_records"] += fixed["dispatch_records"]
        documents["run_reports"] = []
        self._accept(documents, ())

    def test_demand_and_projection_refusals_stop_dependent_checks(self):
        documents = self._documents("window-join")
        documents["reading_demand"]["source_digest"] = "sha256:" + "0" * 64
        documents["reading_execution"]["items"].reverse()
        documents["dispatch_records"][0]["requests"]["item-3"] = "missing-owner"
        documents["run_reports"][0]["items"] = []
        self._reject(documents, (None,))

        documents = self._documents("window-join")
        documents["reading_execution"]["items"].pop()
        documents["dispatch_records"][0]["requests"]["item-3"] = "missing-owner"
        documents["run_reports"][0]["items"] = []
        self._reject(documents, (None,))

        # A validly rehashed demand mutation must change the execution binding.
        documents = self._documents("window-join")
        documents["reading_demand"]["items"][1]["fixed_cost"]["core"] += 1
        demand = documents["reading_demand"]
        demand["proven_service"]["measurement"]["items_digest"] = _digest(demand["items"])
        _rehash(demand)
        self._reject(documents, (None,))

    def test_accounting_selects_full_identity_and_preserves_exact_values(self):
        operation = importlib.import_module("api42_oracle.legacy_v5")
        accounting = self._documents("accounting-two-streams")["accounting"]
        identities = tuple(stream["run_identity"] for stream in accounting["streams"])
        for identity, core, peak in ((identities[1], 2640, "11602"),
                                     (identities[0], 2540, "401761/36")):
            with self.subTest(stream=identity):
                stream = operation.select_accounting_stream(
                    copy.deepcopy(accounting), identity, expected_run_identities=identities)
                self.assertEqual(stream["run_identity"], identity)
                result = stream["reading_demand_result"]
                self.assertEqual(result["required"], {"core": core, "graphql": 305})
                self.assertEqual(result["completed"], {"core": core, "graphql": 305})
                self.assertEqual(result["unread"], {"core": 0, "graphql": 0})
                self.assertEqual(result["claim_scope"], "weekly_throughput")
                self.assertEqual(result["service_model"], "measured_unit_time")
                self.assertEqual(len(result["hours"]), 168)
                self.assertEqual(sum(hour["served"]["core"] for hour in result["hours"]), core)
                self.assertEqual(result["reasons"], [])
                self.assertEqual(result["verdict"], "pass")
                self.assertEqual(stream["budgets"][0]["rolling_peak"]["units_or_bound"], peak)
                self.assertEqual(Fraction(peak), Fraction(11602) if core == 2640 else Fraction(401761, 36))

    def test_accounting_refuses_bad_stream_inventory_digests_and_wire_values(self):
        operation = importlib.import_module("api42_oracle.legacy_v5")
        baseline = self._documents("accounting-two-streams")["accounting"]
        identities = tuple(stream["run_identity"] for stream in baseline["streams"])
        for fault in ("missing-stream", "duplicate-stream", "unexpected-stream", "reordered-streams",
                      "stale-digest", "decimal-peak", "unreduced-peak", "integer-fraction",
                      "zero-denominator", "negative-peak", "numeric-peak", "boolean-count",
                      "missing-without-modeled", "unknown-member"):
            with self.subTest(fault=fault):
                accounting = copy.deepcopy(baseline)
                budget = accounting["streams"][0]["budgets"][0]
                bad_peaks = {"decimal-peak": "11160.027778", "unreduced-peak": "803522/72",
                             "integer-fraction": "20/1", "zero-denominator": "1/0",
                             "negative-peak": "-1", "numeric-peak": 20}
                if fault == "missing-stream":
                    accounting["streams"].pop()
                elif fault == "duplicate-stream":
                    accounting["streams"].append(copy.deepcopy(accounting["streams"][0]))
                elif fault == "unexpected-stream":
                    extra = copy.deepcopy(accounting["streams"][1])
                    extra["run_identity"] = "sha256:" + "f" * 64
                    accounting["streams"].append(extra)
                elif fault == "reordered-streams":
                    accounting["streams"].reverse()
                elif fault == "stale-digest":
                    budget["raw_requests"] += 1
                elif fault in bad_peaks:
                    budget["rolling_peak"]["units_or_bound"] = bad_peaks[fault]
                elif fault == "boolean-count":
                    budget["raw_requests"] = True
                elif fault == "missing-without-modeled":
                    budget["rolling_peak_without_modeled"] = None
                else:
                    budget["extra"] = 0
                if fault != "stale-digest":
                    _rehash(accounting)
                with self.assertRaises(ValueError):
                    operation.select_accounting_stream(
                        accounting, identities[0], expected_run_identities=identities)

        with self.assertRaises(ValueError):
            operation.select_accounting_stream(
                baseline, "sha256:" + "e" * 64, expected_run_identities=identities)
