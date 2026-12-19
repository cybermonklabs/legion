#!/usr/bin/env bash
# Never merged: a with_tools_test of the browser class, run by with-tools.sh in the browser
# container: the jq PATH answers with is the declared runfile.
set -euo pipefail
jq_path=$(command -v jq)
echo "browser-tools: jq is $jq_path, $(jq --version)"
case $jq_path in
  "${TEST_SRCDIR:?}"/*) ;;
  *)
    echo "browser-tools: jq is not the declared runfile" >&2
    exit 1
    ;;
esac
