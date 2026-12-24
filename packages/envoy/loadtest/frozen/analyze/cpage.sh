#!/usr/bin/env bash
# analyze/cpage.sh <log>...: c-page's record over the logs of its timed Jobs (cpagefz.sh's). A Job's
# readings count only where the awaited-save inventory passed at its root before it built anything,
# which its CPF-AWAITED-SAVE-INVENTORY line names with the test count, the frozen head and the
# measuring commit. For each log it prints that line as "INVENTORY <log> | <line>", or, for a log
# with no PASS line, one "INVENTORY-REFUSED <log>: ..." line: the analyzer never reads that log, so
# no c-page result of that Job passes. Then CPAGE_ANALYZER (default inputs/step2-m9/page/analyze_v29.py)
# reads the logs with a PASS line, its report on stdout and its verdicts (JSON) on stderr. Exits 1
# when a log is refused or the analyzer fails, 2 when a log is missing or none is given.
set -uo pipefail
[ $# -gt 0 ] || { echo "usage: analyze/cpage.sh <log>..." >&2; exit 2; }
frozen=$(cd "$(dirname "$0")/.." && pwd)
analyzer=${CPAGE_ANALYZER:-$frozen/inputs/step2-m9/page/analyze_v29.py}
read_logs=() refused=0
echo "# c-page awaited-save inventory"
for log in "$@"; do
  [ -f "$log" ] || { echo "cpage.sh: no log $log" >&2; exit 2; }
  line=$(grep -a -o -m1 'CPF-AWAITED-SAVE-INVENTORY .*' "$log")
  if [[ $line == "CPF-AWAITED-SAVE-INVENTORY PASS "* ]]; then
    echo "INVENTORY $log | $line"
    read_logs+=("$log")
  else
    echo "INVENTORY-REFUSED $log: ${line:-no CPF-AWAITED-SAVE-INVENTORY line}; with no PASS line, no c-page result of this Job is read or passes"
    refused=1
  fi
done
if [ "${#read_logs[@]}" = 0 ]; then
  echo "# no log holds an awaited-save inventory PASS line: no c-page result"
  exit 1
fi
python3 "$analyzer" "${read_logs[@]}" || exit 1
exit "$refused"
