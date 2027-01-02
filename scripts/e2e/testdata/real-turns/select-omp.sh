#!/usr/bin/env bash
set -euo pipefail
if [[ ${OMP_PROFILE:-} == older-plugin ]]; then
  exec /work/tmp/wake-omp-legacy/bin/omp "$@"
fi
exec /work/omp/bin/omp "$@"
