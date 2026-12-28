#!/usr/bin/env bash
set -euo pipefail

case ${1-} in
  --list)
    printf '%s\n' judge copy measure
    exit 0
    ;;
  judge)
    modules=(quality_judge_test)
    ;;
  copy)
    modules=(copy_frames_test copy_run_test copy_run_job_test copy_rates_test
             copy_token_test copy_cache_test copy_coverage_test)
    ;;
  measure)
    modules=(pg_test stream_test measure_test quality_run_test quality_score_test
             quality_rerank_test quality_outcome_test quality_gate_test
             quality_leave_out_test quality_candidates_test dispatch_read_test)
    ;;
  *)
    echo 'usage: unittest.test.sh --list | judge | copy | measure' >&2
    exit 2
    ;;
esac

cd scripts/search-measure
if [[ $1 != judge ]]; then
  exec python3 -B -m unittest -v "${modules[@]}"
fi

# Each case starts one Python program after another, so two processes share the cases.
cases=$(python3 -B - "${modules[@]}" <<'PY'
import sys
import unittest


def names(suite):
    for test in suite:
        if isinstance(test, unittest.TestSuite):
            yield from names(test)
        else:
            yield test.id()


loader = unittest.TestLoader()
suite = loader.loadTestsFromNames(sys.argv[1:])
if loader.errors:
    sys.exit("\n".join(loader.errors))
print(*names(suite), sep="\n")
PY
)
mapfile -t odd < <(awk 'NR % 2 == 1' <<< "$cases")
mapfile -t even < <(awk 'NR % 2 == 0' <<< "$cases")
status=0
{ python3 -B -m unittest -v "${odd[@]}" 2>&1 | sed -u 's/^/[1] /'; } &
python3 -B -m unittest -v "${even[@]}" 2>&1 | sed -u 's/^/[2] /' || status=$?
wait "$!" || status=$?
exit "$status"
