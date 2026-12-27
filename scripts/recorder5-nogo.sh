#!/usr/bin/env bash
# Scratch probe, never merged: the choice of nogo by //bazel/go:recording leaves every action of the
# ordinary build as it was. One checkout is read twice, as it is and with //bazel/go:nogo written
# back to the select by race alone, so nothing else differs, and each action is compared whole, its
# key included: every Go compile and nogo action below cistore_test and below api_test, whose
# binary is a race one. Two controls: under the setting the nogo actions must be gone, and a nogo
# with one analyser fewer must move the ordinary reading.
set -uo pipefail
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$RUNNER_TEMP/bazel"
chmod +x "$RUNNER_TEMP/bazel"
bazel() { "$RUNNER_TEMP/bazel" "$@"; }
work=$RUNNER_TEMP/nogo
mkdir -p "$work"
targets="//packages/envoy/internal/cistore:cistore_test //packages/envoy/internal/dispatch/api:api_test"
status=0

actions() { # <arm> <setting>
  : > "$work/$1"
  for target in $targets; do
    bazel aquery --config=ci "--//bazel/go:record=$2" --output=text "mnemonic('GoCompilePkg|.*Nogo.*', deps($target))" 2> "$work/$1.err" | python3 -c '
import collections, hashlib, re, sys
target, block = sys.argv[1], []
def flush():
    if not block:
        return
    text = "".join(block)
    kind = re.search(r"^  Mnemonic: (\S+)", text, re.M)
    owner = re.search(r"^  Target: (\S+)", text, re.M)
    if kind:
        print(target, kind.group(1), owner.group(1) if owner else "-", hashlib.sha256(text.encode()).hexdigest())
for line in sys.stdin:
    if line.startswith("action "):
        flush()
        block = []
    block.append(line)
flush()' "$target" >> "$work/$1"
    code=${PIPESTATUS[0]}
    [ "$code" = 0 ] || { echo "PROBE UNKNOWN: aquery exit $code for $target in arm $1"; grep -m3 '^ERROR' "$work/$1.err" | cut -c1-400; status=1; }
  done
  sort -o "$work/$1" "$work/$1"
  echo "PROBE $1: $(wc -l < "$work/$1") actions: $(cut -d' ' -f2 "$work/$1" | sort | uniq -c | tr -s ' \n' ' ')"
}
edit() { # <old> <new>
  python3 - "$1" "$2" <<'EOF' || { echo "PROBE UNKNOWN: an edit of bazel/go/BUILD.bazel does not apply"; exit 1; }
import pathlib, sys
path = pathlib.Path("bazel/go/BUILD.bazel")
text = path.read_text()
assert text.count(sys.argv[1]) == 1, sys.argv[1]
path.write_text(text.replace(sys.argv[1], sys.argv[2]))
EOF
}
moved() { diff "$work/$1" "$work/$2" | grep -c '^[<>]'; }

actions head false
actions recorded true
edit '        ":recording": "@rules_go//:default_nogo",
        "//conditions:default": ":nogo_by_race",' '        ":race": ":nogo_race",
        "//conditions:default": ":nogo_full",'
actions before false
git checkout -- bazel/go/BUILD.bazel
edit '    "//packages/envoy/testwait/analyzer",
' ''
actions one-analyser-fewer false
git checkout -- bazel/go/BUILD.bazel

echo "PROBE the ordinary build, before against head: $(moved before head) actions differ"
echo "PROBE control: with one analyser fewer $(moved head one-analyser-fewer) actions differ"
echo "PROBE control: nogo actions with the setting off $(grep -c 'Nogo' "$work/head"), on $(grep -c 'Nogo' "$work/recorded")"
[ -s "$work/head" ] && [ "$(moved before head)" = 0 ] || status=1
[ "$(moved head one-analyser-fewer)" != 0 ] || { echo "PROBE UNKNOWN: the control did not fire"; status=1; }
[ "$(grep -c 'Nogo' "$work/head")" != 0 ] || { echo "PROBE UNKNOWN: the ordinary reading holds no nogo action"; status=1; }
echo "PROBE verdict $status"
exit "$status"
