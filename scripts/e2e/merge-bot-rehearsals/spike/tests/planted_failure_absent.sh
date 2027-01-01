#!/usr/bin/env bash
# Fails, naming each file, when a file named FAIL exists under tests/planted/ in the tested tree.
set -euo pipefail
planted=$(find -L tests/planted -type f -name FAIL 2>/dev/null | sort || true)
if [ -n "$planted" ]; then
	echo "planted failure in the tested tree:"
	echo "$planted"
	exit 1
fi
echo "no planted failure"
