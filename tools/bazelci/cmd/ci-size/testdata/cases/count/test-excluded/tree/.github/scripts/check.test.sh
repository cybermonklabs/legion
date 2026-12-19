#!/bin/bash
# The harness of check.sh, which bazel test selects.
out=$(bash "$(dirname "$0")/check.sh")
[ "$out" = check ]
