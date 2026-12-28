#!/usr/bin/env bash
set -eu
exec /usr/bin/python3 "${TEST_SRCDIR:?}/${TEST_WORKSPACE:?}/tools/task50_fixture/action.py" "$@"
