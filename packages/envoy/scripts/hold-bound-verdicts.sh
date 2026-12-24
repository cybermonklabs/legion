#!/usr/bin/env bash
set -euo pipefail

# Check the five wall-clock cases selected by dispatch_hold_bounds_test, not the broader c-bound run.
awk '
BEGIN {
    want["TestAHoldIsAppliedWithinTheBound/slow"] = 1
    want["TestAHoldIsAppliedWithinTheBound/fast"] = 1
    want["TestAHoldIsAppliedWithinTheBound/first_request_after_lapse"] = 1
    want["TestAHoldIsAppliedWithinTheBoundByThePass/worst_schedule"] = 1
    want["TestAHoldIsAppliedWithinTheBoundByThePass/compiled_default_sweep"] = 1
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
