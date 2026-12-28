#!/usr/bin/env bash
set -euo pipefail

root="${LEGION_VIEWER_WORKDIR:?}"
launcher="${LEGION_REMOTE_TEST:?}"
case ${1-} in
    --dry-run) out=$root/webkit-e9ae1e2a-shell.admission.log ;;
    '') out=$root/webkit-e9ae1e2a-shell.log ;;
    *) exit 64 ;;
esac

env -u GIT_INDEX_FILE -u VIRTUAL_ENV -u UV_PROJECT_ENVIRONMENT -u PYTHONPATH -u DOCKER_CONFIG \
    TMPDIR="${LEGION_VIEWER_KUBE_DIR:?}" OMP_SESSION_ID="${PI_SESSION_ID:?}" \
    bash "$launcher" \
    --ref 7c29a8211264f074d26696e7b12e3a79ab7ef2c5 \
    --owner "${LEGION_BUILD_OWNER:?}" --project "${LEGION_BUILD_PROJECT:?}" --namespace "${LEGION_BUILD_NAMESPACE:?}" --title 'INFRA-3895 preserved WebKit runtime' \
    --class "${LEGION_BUILD_CLASS:?}" --cpus 7 --mem 16Gi --mem-request 14Gi --work-disk 32Gi \
    --deadline 1800 --expect-secs 600 --artifacts /work/out --keep-job \
    --input "webkit.patch=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/65431a62cbf0-webkit-review-current-main.patch#1798483745084490@65431a62cbf0d9c04531bbee8577cccf69090ba22e8085fbcbdb27cf7d6dfd0f" \
    --input "webkit-check.sh=${LEGION_VIEWER_INPUT_PREFIX:?}/verification/d2942b4f6ede-webkit-check.sh#1798483793968629@d2942b4f6edeb5c9c426198e1465d8922e1654b1a7f58765f11e5242f3950436" \
    --out "$out" "$@" --sh 'env -u GIT_INDEX_FILE bash "$RT_INPUTS/webkit-check.sh"'
