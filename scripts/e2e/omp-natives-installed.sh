#!/usr/bin/env bash
# omp-natives-installed.sh: the installed-image rows of packages/pi-shared/test/omp-natives.test.ts, in
# an installed-image build Job's script step. scripts/e2e/docs/omp-natives-installed.md says what it
# checks, what it needs and how it reports.
#
# Usage: scripts/e2e/omp-natives-installed.sh
#        scripts/e2e/omp-natives-installed.sh --check-junit <junit.xml>
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)

# The Bun rows the step runs: the name test/name-pattern selects, the source file each must come
# from, and the case ID the step reports for it.
pattern='^installed natives: '
cases=(
  $'installed natives: ordinary fill\ttest/omp-natives.test.ts\tordinary-fill'
  $'installed natives: private-build fill\ttest/omp-natives.test.ts\tprivate-build-fill'
  $'installed natives: writeBuiltSize\ttest/omp-natives.test.ts\tbuilt-size'
  $'installed natives: writeOrdinaryCacheSize\ttest/omp-natives.test.ts\tordinary-size'
)

refuse() {
  printf 'omp-natives-installed: %s\n' "$*" >&2
  exit 1
}

# check_junit XML prints the case ID of each row, one per line, when XML holds exactly one passing
# node of each row from its source file and no other node of the selection; otherwise it prints
# each fault and exits 1. A node outside the selection is one Bun lists as skipped by the pattern.
check_junit() {
  python3 -I - "$1" "${pattern#^}" "${cases[@]}" <<'PY'
import sys
import xml.etree.ElementTree as ET

path, prefix, *rows = sys.argv[1:]
expected = {}
for row in rows:
    name, source, case = row.split("\t")
    expected[name] = (source, case)
try:
    nodes = list(ET.parse(path).iter("testcase"))
except (OSError, ET.ParseError) as error:
    sys.exit(f"the JUnit file {path} cannot be read: {error}")
faults = []
seen = {}
for node in nodes:
    name = node.get("name", "")
    outcomes = [child.tag for child in node if child.tag in ("failure", "error", "skipped")]
    if name.startswith(prefix):
        seen.setdefault(name, []).append((node.get("file"), outcomes))
    elif "failure" in outcomes or "error" in outcomes:
        faults.append(f"{name!r}, outside the selection, has {' and '.join(outcomes)}")
for name, (source, _) in expected.items():
    found = seen.get(name, [])
    if not found:
        faults.append(f"no node of {name!r}: it was deleted or did not run")
        continue
    if len(found) > 1:
        faults.append(f"{len(found)} nodes of {name!r}: a duplicate")
    for file, outcomes in found:
        if file != source:
            faults.append(f"a node of {name!r} comes from {file!r}, not {source!r}")
        if outcomes:
            faults.append(f"a node of {name!r} is {' and '.join(outcomes)}, not passed")
for name in seen:
    if name not in expected:
        faults.append(f"{name!r} is no expected row")
if faults:
    print(f"the JUnit file {path} ({len(nodes)} nodes) fails:", *faults, sep="\n  ", file=sys.stderr)
    sys.exit(1)
for source, case in expected.values():
    print(case)
PY
}

if [ "${1:-}" = --check-junit ]; then
  [ $# -eq 2 ] || refuse "usage: $0 --check-junit <junit.xml>"
  check_junit "$2"
  exit
fi
[ $# -eq 0 ] || refuse "usage: $0, or $0 --check-junit <junit.xml>"

# The inherited Job environment, before anything runs.
[ -n "${KUBERNETES_SERVICE_HOST:-}" ] ||
  refuse "KUBERNETES_SERVICE_HOST is unset, so this is no build Job's pod: it runs an installed executable only there"
[ -z "${OMP_SESSION_ID+set}" ] ||
  refuse "OMP_SESSION_ID is set, so this runs in an agent's session: it runs an installed executable only in a build Job's pod"
[ -n "${LEGION_TEST_INSTALLED_ENTRY:-}" ] ||
  refuse "LEGION_TEST_INSTALLED_ENTRY is unset: the Job names the image's installed Oh My Pi entry with --env"
[ -n "${LEGION_E2E_CASE_RECEIPTS:-}" ] ||
  refuse "LEGION_E2E_CASE_RECEIPTS is unset: the Job's runner names the file of the cases a step reports"
[ -n "${TMPDIR:-}" ] && [ -d "$TMPDIR" ] || refuse "TMPDIR names no directory: the Job gives each step its own"
for tool in bun python3 mktemp; do
  command -v "$tool" >/dev/null || refuse "no $tool on PATH"
done
step_tmp=$(cd "$TMPDIR" && pwd -P)
receipts_dir=$(cd "$(dirname "$LEGION_E2E_CASE_RECEIPTS")" && pwd -P) ||
  refuse "the directory of LEGION_E2E_CASE_RECEIPTS $LEGION_E2E_CASE_RECEIPTS does not exist"
case $receipts_dir/ in
"$step_tmp"/*) refuse "LEGION_E2E_CASE_RECEIPTS $LEGION_E2E_CASE_RECEIPTS is inside the step's TMPDIR, which the step owns" ;;
esac

# The evidence stays under the step's own TMPDIR, which the Job archives: the JUnit XML, Bun's log,
# each row's comparison (under the rows' TMPDIR) and the case IDs the step reports.
evidence=$(mktemp -d "$step_tmp/omp-natives-installed.XXXXXX")
mkdir "$evidence/home" "$evidence/tmp"
receipt_xml=$evidence/junit.xml
echo "omp-natives-installed: evidence in $evidence"
set +e
(
  cd "$root/packages/pi-shared" &&
    env -i PATH="$PATH" HOME="$evidence/home" TMPDIR="$evidence/tmp" \
      LEGION_TEST_INSTALLED_ENTRY="$LEGION_TEST_INSTALLED_ENTRY" KUBERNETES_SERVICE_HOST="$KUBERNETES_SERVICE_HOST" \
      bun test --timeout 60000 --preload @legion/test-fixtures/row-deadline --test-name-pattern "$pattern" \
      --reporter=junit --reporter-outfile="$receipt_xml" test/omp-natives.test.ts
) 2>&1 | tee "$evidence/bun-test.log"
statuses=("${PIPESTATUS[@]}")
set -e
[ "${statuses[1]}" -eq 0 ] || refuse "could not write Bun's log $evidence/bun-test.log"
ids=$(check_junit "$receipt_xml") ||
  refuse "the JUnit receipt $receipt_xml does not hold one passing row of each case, so the step reports no case"
[ "${statuses[0]}" -eq 0 ] || refuse "bun test exited ${statuses[0]}, so the step reports no case"
printf '%s\n' "$ids" >"$evidence/case-ids.txt"
printf '%s\n' "$ids" >>"$LEGION_E2E_CASE_RECEIPTS"
echo "omp-natives-installed: PASS, reported ${ids//$'\n'/ }"
