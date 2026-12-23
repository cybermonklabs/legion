#!/usr/bin/env bash
# tests/collect-test.sh [tools dir]: collect-inputs.sh's source-of-record guard, run on a copy of
# <tools dir>'s collect-inputs.sh and inputs/ (default: this script's parent):
#   right   a source tree whose c-page analyzer is its record, c11e6d41's: exit 0, the copy is it;
#   old     a source tree whose analyzer is the old one (OLD_ANALYZER, PageM9b's M9 copy, sha256
#           d4f4eaa7...): exit 1 with a line naming the record, and nothing copied, not even the other
#           path of the same run (copy/b1.inputs, which has no record), nor SOURCES changed;
#   check   --check over an inputs/ whose analyzer copy is the old one: exit 1.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
old=${OLD_ANALYZER:-/legion/scratch/tmp/i7290/step2-m9/page/analyze_v29.d4f4eaa7.py}
repo=${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}
T=$(mktemp -d)
fails=()
f() { fails+=("$*"); }
p=step2-m9/page/analyze_v29.py
[ "$(sha256sum < "$old" | cut -c1-8)" = d4f4eaa7 ] || { echo "FAIL $old is not the old analyzer"; exit 1; }
mkdir -p "$T/tools"
cp -p "$tools/collect-inputs.sh" "$T/tools/"
cp -rp "$tools/inputs" "$T/tools/"
sum() { sha256sum < "$1" | cut -c1-64; }

# ---- right
mkdir -p "$T/right/$(dirname "$p")"
/usr/bin/git --git-dir="$repo" cat-file blob c11e6d41d419559ac4d89a9fe7386765567ae8cc:measure/c-page/analyze_v29.py > "$T/right/$p"
INPUTS_SOURCE=$T/right bash "$T/tools/collect-inputs.sh" "$p" > "$T/right.out" 2>&1 || f "right: exit $? ($(tail -1 "$T/right.out"))"
cmp -s "$T/tools/inputs/$p" "$T/right/$p" || f "right: the copy is not c11e6d41's analyzer"

# ---- old
mkdir -p "$T/old/$(dirname "$p")" "$T/old/copy"
cp "$old" "$T/old/$p"
echo changed > "$T/old/copy/b1.inputs"
before_sources=$(sum "$T/tools/inputs/SOURCES") before_copy=$(sum "$T/tools/inputs/$p") before_other=$(sum "$T/tools/inputs/copy/b1.inputs")
INPUTS_SOURCE=$T/old bash "$T/tools/collect-inputs.sh" copy/b1.inputs "$p" > "$T/old.out" 2>&1
rc=$?
[ "$rc" = 1 ] && grep -q "is not $p's source of record c11e6d41d419559ac4d89a9fe7386765567ae8cc:measure/c-page/analyze_v29.py " "$T/old.out" ||
  f "old: exit $rc, $(tail -1 "$T/old.out" | cut -c1-200), want exit 1 and the record named"
[ "$(sum "$T/tools/inputs/$p")" = "$before_copy" ] && [ "$(sum "$T/tools/inputs/copy/b1.inputs")" = "$before_other" ] &&
  [ "$(sum "$T/tools/inputs/SOURCES")" = "$before_sources" ] || f "old: a copy or SOURCES changed"

# ---- check
cp "$old" "$T/tools/inputs/$p"
bash "$T/tools/collect-inputs.sh" --check > "$T/check.out" 2>&1
rc=$?
[ "$rc" = 1 ] && grep -q "is not $p's source of record" "$T/check.out" || f "check: exit $rc, $(tail -1 "$T/check.out" | cut -c1-200), want exit 1"

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS collect-test: right, old (the d4f4eaa7 analyzer refused, nothing copied), check"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
