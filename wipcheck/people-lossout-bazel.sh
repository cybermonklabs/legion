#!/usr/bin/env bash
# people-lossout-bazel.sh BASE LABEL...: people-losscipher-bazel.sh, then the time of each target and the cases that the new one ran
bash wipcheck/people-losscipher-bazel.sh "$@"; a=$?
grep -E '^//' /tmp/bt.log | cut -c1-200
find -L "$TMPDIR/bazel" -path '*testlogs*losshttp*' -name test.xml 2>/dev/null | while read -r x; do echo "XML $x"; grep -oE '<testcase [^>]*>|<skipped[^>]*>|<failure[^>]*>' "$x" | cut -c1-300; done
exit $a
