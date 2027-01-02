#!/usr/bin/env bash
set -euo pipefail
loads=${1:?usage: inputs-loads.test.sh <the .bzl files that the query inputs_loads found>}
want=//tools/moves/registry:inputs.bzl

if [[ $(<"$loads") != "$want" ]]; then
  echo "inputs.bzl, or a .bzl file it loads, loads a file of @legion_workspace_packages: ci would select every target that uses @bun whenever a package is added or removed (the docstring of inputs.bzl)" >&2
  diff <(echo "$want") "$loads" >&2 || :
  exit 1
fi
