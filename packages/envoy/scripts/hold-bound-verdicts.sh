#!/usr/bin/env bash
set -euo pipefail

case ${GO_TEST_HOLD_BOUND_CASE:-} in
    TestAHoldIsAppliedWithinTheBound|TestAHoldIsAppliedWithinTheBoundByThePass) ;;
    *)
        printf 'unknown hold-bound case: %s\n' "${GO_TEST_HOLD_BOUND_CASE:-unset}" >&2
        exit 2
        ;;
esac

awk -v test="$GO_TEST_HOLD_BOUND_CASE" '
function want_row(row) {
    if (index(row, test "/") == 1) {
        want[row] = 1
    }
}
BEGIN {
    want_row("TestAHoldIsAppliedWithinTheBound/slow")
    want_row("TestAHoldIsAppliedWithinTheBound/fast")
    want_row("TestAHoldIsAppliedWithinTheBound/first_request_after_lapse")
    want_row("TestAHoldIsAppliedWithinTheBoundByThePass/worst_schedule")
    want_row("TestAHoldIsAppliedWithinTheBoundByThePass/compiled_default_sweep")
}
/^BOUND ROW VERDICT: / {
    seen[$5]++
    if (!($5 in want) || $4 != "PASS" || seen[$5] != 1) {
        print "unexpected hold-bound verdict: " $0
        bad = 1
    }
}
/^[[:space:]]*--- SKIP:/ {
    print "skipped hold-bound case: " $0
    bad = 1
}
END {
    for (row in want) {
        if (!(row in seen)) {
            print "missing hold-bound verdict: " row
            bad = 1
        }
    }
    exit bad
}
' "$1"
