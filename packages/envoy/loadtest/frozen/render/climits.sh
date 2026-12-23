#!/usr/bin/env bash
# render/climits.sh: c-limits, c-boot-read and c-v1-same in today's one Job (jobs-v54, every phase
# in sequence, about 21 h with no copy) at the measuring commit LIMITS_MEASURE (HEAD with the limits
# harness) against BASE, as step2-m9/limits/make-job-m9.command makes it, written to $OUT. The four
# Jobs of the copy's split (L-V, L-B, L-H, L-C) are the limits harness's, and replace this line once
# their maker exists.
set -euo pipefail
: "${OUT:?OUT names the Job file}" "${HEAD:?}" "${BASE:?}" "${LIMITS_MEASURE:?LIMITS_MEASURE names the measuring commit}"
L=/legion/scratch/tmp/i7290/step2-m9/limits
cd "$L"
python3 jobs-v54/infra-7290-job/make-job.py frozen-limits jobs-v54/infra-7290-job/run.sh "$BASE" "$HEAD" "$LIMITS_MEASURE" \
  --env RUN_ID=frozen-limits --env DEPLOYED_RELEASE="${DEPLOYED_RELEASE:-27e1d7d46385609815ad105be1fdf5466c481393}" --env SKIP_COVERAGE=1 \
  --env FORMS_PARALLEL=4 --env V1SAME_PARALLEL=128 --env "INPUTS=$(cat /legion/scratch/tmp/i7290/step2-h9/limits/limits-h9.inputs)" \
  --timed-label infra-7290-freeze=timed --deadline 86400 --cpu 16 --memory 64 --storage 200 \
  --session "${DISPATCH_SESSION_ID:-01a28e10-4f26-7726-ba42-995ba6615cc5}" > "$OUT"
