#!/usr/bin/env bash
set -uo pipefail

usage() {
	cat <<'EOF'
usage: airlock-lean-axioms.sh <lean project directory> [--axioms-file <path>]

Runs `lake env lean Axioms.lean` in that directory, prints what it printed, and exits non-zero
naming any axiom outside propext, Classical.choice and Quot.sound, any sorryAx, and a count of
printed theorems other than the number of `#print axioms` lines in Axioms.lean.

  <lean project directory>  where lakefile.toml and Axioms.lean are
  --axioms-file <path>      keep a copy of the axiom text here as well
  --help                    print this

It exits 0 when every theorem rests on those three alone, 1 when one does not, and 2 on a usage
error.
EOF
}

LEAN_DIR=""
AXIOMS_FILE=""
while [ $# -gt 0 ]; do
	case "$1" in
	--axioms-file)
		if [ $# -lt 2 ]; then
			echo "airlock-lean-axioms: --axioms-file wants a path" >&2
			usage >&2
			exit 2
		fi
		AXIOMS_FILE="$2"
		shift
		;;
	--help | -h)
		usage
		exit 0
		;;
	-*)
		echo "airlock-lean-axioms: unexpected option $1" >&2
		usage >&2
		exit 2
		;;
	*)
		if [ -n "$LEAN_DIR" ]; then
			echo "airlock-lean-axioms: one directory at a time, not $LEAN_DIR and $1" >&2
			usage >&2
			exit 2
		fi
		LEAN_DIR="$1"
		;;
	esac
	shift
done

if [ -z "$LEAN_DIR" ]; then
	echo "airlock-lean-axioms: name the Lean project directory" >&2
	usage >&2
	exit 2
fi
if [ ! -f "$LEAN_DIR/Axioms.lean" ]; then
	echo "airlock-lean-axioms: $LEAN_DIR holds no Axioms.lean" >&2
	exit 2
fi

EXPECTED_THEOREMS="$(grep -c '^#print axioms ' "$LEAN_DIR/Axioms.lean")"
if [ "$EXPECTED_THEOREMS" = 0 ]; then
	echo "airlock-lean-axioms: $LEAN_DIR/Axioms.lean names no theorem to print the axioms of" >&2
	exit 2
fi

AXIOMS="$(mktemp "${TMPDIR:-/tmp}/airlock-axioms.XXXXXX")"
trap 'rm -f "$AXIOMS"' EXIT

(cd "$LEAN_DIR" && lake env lean Axioms.lean) >"$AXIOMS" 2>&1
LAKE_STATUS=$?
cat "$AXIOMS"
if [ -n "$AXIOMS_FILE" ]; then
	cat "$AXIOMS" >"$AXIOMS_FILE"
fi

BAD=0
if [ "$LAKE_STATUS" -ne 0 ]; then
	echo "lake env lean Axioms.lean exited $LAKE_STATUS" >&2
	BAD=1
fi
if ! awk -F'[][]' -v expected="$EXPECTED_THEOREMS" '
	/^.[^ ]+ (depends on axioms|does not depend on any axioms)/ {
		printed++
		split($2, names, ", ")
		for (i in names) {
			if (names[i] != "propext" && names[i] != "Classical.choice" && names[i] != "Quot.sound") {
				print "axiom outside the three: " names[i]
				bad = 1
			}
		}
	}
	END {
		if (printed != expected) {
			print "theorems printed: " printed + 0 ", expected " expected
			bad = 1
		}
		exit bad
	}' "$AXIOMS" >&2; then
	BAD=1
fi
if grep -q sorryAx "$AXIOMS"; then
	echo "a theorem rests on sorryAx, so a sorry is still in its proof" >&2
	BAD=1
fi

exit "$BAD"
