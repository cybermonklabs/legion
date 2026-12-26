#!/usr/bin/env bash
# render/clag.sh: c-lag's timed Job at HEAD against BASE, its corpus seeded by SEED_TREE's seeder, with
# the controls of CLAG_CONTROLS ("<name> <commit>" lines, each a child of HEAD), by
# inputs/step2-m9/write-lag/clag/make-clag.sh (which renders it with legion-remote-test.sh --dry-run
# and has the manager dry-run it), written to $OUT.
set -euo pipefail
: "${OUT:?OUT names the Job file}" "${HEAD:?}" "${BASE:?}" "${SEED_TREE:?SEED_TREE names the tree whose seeder writes the corpus}" "${CLAG_CONTROLS:?CLAG_CONTROLS names the control commits}"
frozen=$(cd "$(dirname "$0")/.." && pwd)
bash "$frozen/inputs/step2-m9/write-lag/clag/make-clag.sh" "$HEAD" "$BASE" "$SEED_TREE" "$CLAG_CONTROLS" "${OUT%.json}.clag"
cp "${OUT%.json}.clag.timed.json" "$OUT"
