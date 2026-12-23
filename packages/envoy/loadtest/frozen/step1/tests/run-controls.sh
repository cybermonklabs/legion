#!/usr/bin/env bash
# tests/run-controls.sh [checkout]: each control patch applied to a copy of gate-record.py and
# shard-of.py (the tools in place are never changed), gate-record-test.sh run against that copy,
# which must FAIL on each case the control names. Prints one CONTROL line each.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(dirname "$here")
checkout=${1:-$(git -C "$here" rev-parse --show-toplevel)}
status=0
# ctl-g1: the record reads every attribute of the rules it reads, so a symbol loaded for an env
# (IMAGE_TAGS at d820deb3, MYSTERY in the constructed file) stops it.
for c in "ctl-g1-every-attribute-read.patch d820deb3-build unknown-symbols"; do
	read -r patch cases <<<"$c"
	copy=$(mktemp -d)
	cp "$tools/gate-record.py" "$tools/shard-of.py" "$copy"/
	if ! patch -s -p1 -d "$copy" <"$here/controls/$patch"; then
		echo "CONTROL $patch does not apply"
		status=1
		rm -rf "$copy"
		continue
	fi
	out=$(bash "$here/gate-record-test.sh" "$copy" "$checkout" 2>&1)
	rc=$?
	missing=""
	for case in $cases; do
		grep -q "^FAIL $case: " <<<"$out" || missing+=" $case"
	done
	if [ "$rc" != 0 ] && [ -z "$missing" ]; then
		echo "CONTROL $patch FAIL as it must: $(grep '^FAIL ' <<<"$out" | cut -c1-260 | paste -sd'|')"
	else
		echo "CONTROL $patch DID NOT FAIL on${missing:- every case} (exit $rc): $(cut -c1-200 <<<"$out" | paste -sd'|')"
		status=1
	fi
	rm -rf "$copy"
done
exit $status
