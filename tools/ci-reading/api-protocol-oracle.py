#!/usr/bin/env python3
"""Run the offline API42 reference oracle over a conformance catalogue.

    api-protocol-oracle.py --catalogue <catalogue.json> [--operation OP]... [--case ID]...
    api-protocol-oracle.py --examples-v5 <legacy-examples-v5.json>
    api-protocol-oracle.py --operational-pair <directory> --expected-context <file> --catalogue <catalogue.json>
    api-protocol-oracle.py --self-test [--examples-v5 <path>] [--catalogue <catalogue.json>]

The first form verifies the bundle, runs the selected cases in catalogue order
(every case by default; --operation and --case each narrow the selection) and
prints one line per case: ``PASS <case_id> <operation>``,
``NOT_IMPLEMENTED <case_id> <operation> -- <why>`` or
``FAIL <case_id> <operation> -- <difference>``. A ``BUNDLE_FAIL`` line names
each catalogue member whose bytes do not match their digest. Per-operation
``TOTAL`` lines follow. The exit status is 0 only when the bundle verifies and
every selected case passes; NOT_IMPLEMENTED counts as a failure.

--self-test runs the registered self-test vectors, one ``PASS <name>`` or
``FAIL <name> -- <error>`` line each. Combined sections run in this order:
self-tests, legacy examples, then catalogue cases. Every enabled section must
pass. Operational-pair mode uses the catalogue for schemas, not case execution.
It prints one canonical JSON report and one TOTAL line. A valid retained pair
is an integration input, never an R5 or two-day production proof.

Usage errors exit 2. The oracle uses the Python standard library and the
api42_oracle package beside this file only.
"""

import argparse
import os
from pathlib import Path
import sys

sys.dont_write_bytecode = True
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from api42_oracle import kernel  # noqa: E402

PROG = "api-protocol-oracle.py"
STATUSES = ("PASS", "FAIL", "NOT_IMPLEMENTED")


def _parser():
    parser = argparse.ArgumentParser(prog=PROG, description="Offline API42 reference oracle.")
    parser.add_argument("--catalogue", help="the catalogue.json of the bundle to run")
    parser.add_argument("--operation", action="append", default=[], choices=kernel.OPERATIONS,
                        help="run only cases of this operation (repeatable)")
    parser.add_argument("--case", action="append", default=[], metavar="CASE_ID",
                        help="run only this case (repeatable)")
    parser.add_argument("--self-test", action="store_true", help="run the registered self-test vectors")
    parser.add_argument("--examples-v5", help="run the complete native legacy v5 example inventory")
    parser.add_argument("--operational-pair", help="validate a retained scheduled operational pair directory")
    parser.add_argument("--expected-context", help="independently supplied operational context JSON")
    return parser


def _self_test():
    results = kernel.run_self_tests()
    if not results:
        print("FAIL self-test -- no self-test is registered")
        return 1
    for name, error in results:
        print(f"PASS {name}" if error is None else f"FAIL {name} -- {error}")
    failed = sum(1 for _, error in results if error is not None)
    print(f"TOTAL self-test PASS={len(results) - failed} FAIL={failed}")
    return 1 if failed else 0


LEGACY_VALID = (
    "window-join", "fixed-cost-dispatch", "accounting-two-streams", "two-item-part",
    "same-record-twice", "rerun-attempt", "no-part-run",
)
LEGACY_INVALID = (
    "mapping-to-consumer-source", "two-roots", "duplicate-report-identity", "fixed-cost-without-slice",
    "item-in-two-parts", "overlap-without-report", "item-twice-in-one-part", "report-missing-item",
    "report-extra-item", "report-repeated-item", "report-reordered-items", "record-requests-missing-item",
    "record-requests-extra-key", "part-item-not-in-projection", "demand-repeated-item-id",
    "roster-names-missing-item", "item-without-roster-entry", "projection-missing-item",
    "projection-extra-item", "projection-repeated-item", "projection-reordered-items", "same-record-second-root",
)


def _legacy_cases(value):
    if not isinstance(value, dict) or type(value.get("schema_version")) is not int or value["schema_version"] != 1:
        raise ValueError("legacy examples must be a version-1 object")
    for group, required in (("valid", LEGACY_VALID), ("invalid", LEGACY_INVALID)):
        cases = value.get(group)
        if not isinstance(cases, list):
            raise ValueError(f"{group} must be a case list")
        names = []
        for case in cases:
            if (not isinstance(case, dict) or not isinstance(case.get("case_id"), str)
                    or not isinstance(case.get("documents"), dict) or not case["documents"]
                    or not isinstance(case.get("expected"), dict)):
                raise ValueError(f"{group} contains a malformed case")
            names.append(case["case_id"])
        if len(names) != len(set(names)) or set(names) != set(required):
            raise ValueError(f"{group} must contain every required case exactly once")
    return next(case for case in value["valid"]
                if case["case_id"] == "window-join")["documents"]["reading_demand"]


def _examples_v5(path):
    from api42_oracle import legacy_v5

    passed = failed = 0
    try:
        examples = kernel.strict_loads(Path(path).read_bytes())
        shared_demand = _legacy_cases(examples)
    except (OSError, ValueError, KeyError) as exc:
        print(f"FAIL examples legacy_v5 -- {' '.join(str(exc).split())}")
        print("TOTAL legacy_v5 PASS=0 FAIL=1 NOT_IMPLEMENTED=0")
        return 1
    for group in ("valid", "invalid"):
        for case in examples[group]:
            try:
                supplied = dict(case["documents"])
                supplied.setdefault("reading_demand", shared_demand)
                inputs = kernel.CaseInputs(
                    "legacy_v5", (),
                    tuple(kernel.Document(name, name, None, kernel.canonical_json(value), name + ".json")
                          for name, value in supplied.items()), None)
                result = legacy_v5.evaluate(inputs)
                answer = case["expected"]
                allowed = {"reasons"} if group == "invalid" else {
                    "reasons", "item_states", "execution_digest", "part_digest", "stream_count", "reading_verdicts"}
                if set(answer) - allowed:
                    raise ValueError("expected contains an unknown member")
                if group == "invalid" and set(answer) != {"reasons"}:
                    raise ValueError("an invalid case must state its complete reasons")
                if group == "valid":
                    required = {"item_states"}
                    if case["case_id"] == "accounting-two-streams":
                        required = {"stream_count", "reading_verdicts"}
                    elif case["case_id"] != "no-part-run":
                        required.add("part_digest")
                    if case["case_id"] == "window-join":
                        required.add("execution_digest")
                    if not required <= set(answer):
                        raise ValueError("a valid case omits a required expected value")
                observations = {}
                if group == "valid":
                    demand = supplied["reading_demand"]
                    fields = ("item_id", "read_mode", "release_at", "window", "selection", "page_sizes")
                    projection = {name: demand[name] for name in
                                  ("schema_version", "week", "caps", "pace_pause_used")}
                    projection["demand_digest"] = demand["source_digest"]
                    projection["items"] = [{name: item[name] for name in fields} for item in demand["items"]]
                    observations["execution_digest"] = kernel.canonical_digest(projection)
                observations.update({name: value for name, value in answer.items()
                                     if name not in ("reasons", "item_states")})
                states = answer.get("item_states", {})
                if not isinstance(states, dict):
                    raise ValueError("expected.item_states must be an ordered object")
                expected = {
                    "outcome": "accept" if group == "valid" else "reject",
                    "reasons": answer.get("reasons", []),
                    "item_states": [{"item_id": name, "state": state} for name, state in states.items()],
                    "observations": [{"name": name, "value": observations[name]} for name in sorted(observations)],
                }
                differences = kernel.compare(result, expected)
                if set(result.observations) != set(observations):
                    differences.append("observations: the complete computed inventory differs from expected")
                if case["case_id"] == "accounting-two-streams":
                    accounting = supplied["accounting"]
                    identities = tuple(stream["run_identity"] for stream in accounting["streams"])
                    selected = [legacy_v5.select_accounting_stream(
                        accounting, identity, expected_run_identities=identities) for identity in identities]
                    if len(selected) != 2:
                        differences.append("accounting must retain both full stream identities")
                    if not kernel.json_equal(
                            [stream["reading_demand_result"]["verdict"] for stream in selected],
                            answer["reading_verdicts"]):
                        differences.append("selected accounting stream verdicts differ")
                if result.receipt is not None:
                    differences.append("legacy evaluation must not produce a receipt")
            except (ValueError, KeyError, TypeError) as exc:
                differences = [f"malformed case: {exc}"]
            if differences:
                failed += 1
                detail = " ".join("; ".join(differences).split())
                print(f"FAIL {case['case_id']} legacy_v5 -- {detail}")
            else:
                passed += 1
                print(f"PASS {case['case_id']} legacy_v5")
    print(f"TOTAL legacy_v5 PASS={passed} FAIL={failed} NOT_IMPLEMENTED=0")
    return 1 if failed else 0


def _operational_pair(args):
    from api42_oracle.operational_pair import validate_operational_pair

    report = validate_operational_pair(args.operational_pair, args.expected_context, args.catalogue)
    print(kernel.canonical_json(report).decode("utf-8"))
    passed = report["valid"]
    print(f"TOTAL operational_pair PASS={int(passed)} FAIL={int(not passed)} NOT_IMPLEMENTED=0")
    return 0 if passed else 1


def _run(parser, args):
    try:
        bundle = kernel.Bundle(args.catalogue)
    except kernel.BundleError as exc:
        print(f"BUNDLE_FAIL {' '.join(str(exc).split())}")
        return 1
    known = {row.case_id for row in bundle.cases}
    unknown = [case_id for case_id in args.case if case_id not in known]
    if unknown:
        parser.error(f"unknown case IDs: {', '.join(unknown)}")
    rows = [row for row in bundle.cases
            if (not args.operation or row.operation in args.operation)
            and (not args.case or row.case_id in args.case)]
    if not rows:
        parser.error("no case matches the selection")

    for failure in bundle.digest_failures:
        print(f"BUNDLE_FAIL {failure}")
    totals = {}
    for row in rows:
        run = kernel.run_case(bundle, row)
        counts = totals.setdefault(run.operation, dict.fromkeys(STATUSES, 0))
        counts[run.status] += 1
        line = f"{run.status} {run.case_id} {run.operation}"
        print(f"{line} -- {run.detail}" if run.detail else line)
    for operation in kernel.OPERATIONS:
        if operation in totals:
            counts = totals[operation]
            print(f"TOTAL {operation} " + " ".join(f"{status}={counts[status]}" for status in STATUSES))
    overall = {status: sum(counts[status] for counts in totals.values()) for status in STATUSES}
    print("TOTAL all " + " ".join(f"{status}={overall[status]}" for status in STATUSES))
    passed = overall["PASS"] == len(rows) and not bundle.digest_failures
    return 0 if passed else 1


def main(argv=None):
    parser = _parser()
    args = parser.parse_args(argv)
    kernel.load_operation_modules()
    if args.operational_pair and (not args.expected_context or not args.catalogue):
        parser.error("--operational-pair requires --expected-context and --catalogue")
    if args.expected_context and not args.operational_pair:
        parser.error("--expected-context requires --operational-pair")
    if (args.operation or args.case) and (not args.catalogue or args.operational_pair):
        parser.error("--operation and --case require catalogue case execution")
    if not (args.self_test or args.examples_v5 or args.catalogue or args.operational_pair):
        parser.error("enable --self-test, --examples-v5, --catalogue or --operational-pair")
    statuses = []
    if args.self_test:
        statuses.append(_self_test())
    if args.examples_v5:
        statuses.append(_examples_v5(args.examples_v5))
    if args.operational_pair:
        statuses.append(_operational_pair(args))
    elif args.catalogue:
        statuses.append(_run(parser, args))
    return 1 if any(statuses) else 0


if __name__ == "__main__":
    sys.exit(main())
