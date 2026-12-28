#!/usr/bin/env bash
set -uo pipefail
[[ $# == 4 ]] || { printf 'usage: run-case.sh <output> <store|pgmigrate> <test pattern> <targets file>\n' >&2; exit 64; }
source "$(dirname "${BASH_SOURCE[0]}")/common.sh" || exit 2
tree=${RT_SECOND_ROOT:?the runner names the head checkout}
bazel_case "$@"
