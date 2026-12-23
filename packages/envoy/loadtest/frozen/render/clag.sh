#!/usr/bin/env bash
# render/clag.sh: c-lag's timed Job at HEAD against BASE with the controls of CLAG_CONTROLS ("<name>
# <commit>" lines, each a child of HEAD), by inputs/step2-m9/write-lag/clag/make-clag.sh (which
# renders it with legion-remote-test.sh --dry-run and has the manager dry-run it), written to $OUT.
set -euo pipefail
: "${OUT:?OUT names the Job file}" "${HEAD:?}" "${BASE:?}" "${CLAG_CONTROLS:?CLAG_CONTROLS names the control commits}"
frozen=$(cd "$(dirname "$0")/.." && pwd)
bash "$frozen/inputs/step2-m9/write-lag/clag/make-clag.sh" "$HEAD" "$BASE" "$CLAG_CONTROLS" "${OUT%.json}.clag"
cp "${OUT%.json}.clag.timed.json" "$OUT"
