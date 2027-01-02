#!/bin/bash
# judge.sh <row log> <closes>: fails if the row has fewer closes or events than planned, or misses the bar.
awk -v want="$2" '
function num(name,  a) { return match($0, name "=[0-9]+") ? substr($0, RSTART+length(name)+1, RLENGTH-length(name)-1)+0 : -1 }
/^(ALONE|BESIDE) .* closes n=/ { closes++; if (num("n") != want || num("p95") > 500 || num("p99") > 2000) { print "MISSED: " $0; bad=1 } }
/^(ALONE|BESIDE) .* lag n=/ { lags++; if (num("n") != want || num("never") != 0 || num("max") > 10000) { print "MISSED: " $0; bad=1 } }
/^(ALONE|BESIDE) .* publisher.s reads n=/ { reads++; if (num("n") < 1 || num("failed") != 0 || num("max") >= 5000) { print "MISSED: " $0; bad=1 } }
END { if (reads != 2) { print "MISSED: " reads+0 " lines of the publisher, want 2"; bad=1 } if (closes != 2 || lags != 2) { print "MISSED: " closes+0 " lines of closes and " lags+0 " of events, want 2 and 2"; bad=1 } exit bad }' "$1"
