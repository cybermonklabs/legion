#!/usr/bin/env python3
"""Run the offline API42 reference oracle over a conformance catalogue.

    api-protocol-oracle.py --catalogue <catalogue.json> [--operation OP]... [--case ID]...
    api-protocol-oracle.py --self-test

The first form verifies the bundle, runs the selected cases in catalogue order
(every case by default; --operation and --case each narrow the selection) and
prints one line per case: ``PASS <case_id> <operation>``,
``NOT_IMPLEMENTED <case_id> <operation> -- <why>`` or
``FAIL <case_id> <operation> -- <difference>``. A ``BUNDLE_FAIL`` line names
each catalogue member whose bytes do not match their digest. Per-operation
``TOTAL`` lines follow. The exit status is 0 only when the bundle verifies and
every selected case passes; NOT_IMPLEMENTED counts as a failure.

--self-test runs the registered self-test vectors, one ``PASS <name>`` or
``FAIL <name> -- <error>`` line each, and fails when one fails or none is
registered.

Usage errors exit 2. The oracle uses the Python standard library and the
api42_oracle package beside this file only.
"""

import argparse
import os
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
    if args.self_test:
        if args.catalogue or args.operation or args.case:
            parser.error("--self-test runs alone, without --catalogue, --operation or --case")
        return _self_test()
    if not args.catalogue:
        parser.error("--catalogue is required")
    return _run(parser, args)


if __name__ == "__main__":
    sys.exit(main())
