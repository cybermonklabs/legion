#!/usr/bin/env bash
# people-f4cuts-why.sh FAULT...: why.sh, with the last lines of each failed live case instead of its first three, which only tell of cuts that came
set -uo pipefail
export GOMAXPROCS=8
sed -e 's/| head -n 3 | tr -s/| grep -vE "was cut [0-9.]+m?s after|each client is" | tail -n 4 | tr -s/' -e 's/cut -c1-520/cut -c1-900/' wipcheck/why.sh >wipcheck/people-f4cuts-why-last.sh
grep -c 'tail -n 4' wipcheck/people-f4cuts-why-last.sh
bash wipcheck/people-f4cuts-why-last.sh "$@"
rc=$?; printf 'CUTS_WHY_EXIT %d\n' "$rc"; exit "$rc"
