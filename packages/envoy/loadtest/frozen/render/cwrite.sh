#!/usr/bin/env bash
# render/cwrite.sh <cwrite|cwrite-fn|cwrite-links|cwrite-sixth>: one of c-write's four timed Jobs at
# HEAD against BASE, from count-jobs v13 as make-cwrite-jobs-m9.sh makes them (cwrite-sixth is
# cwrite-links at 100 links with the sixth control), written to $OUT; creates nothing. BASE_NEWEST
# is BASE's newest migration; SEED_TREE, a full commit id, is the tree whose seeder writes the corpus.
set -euo pipefail
variant=${1:?usage: cwrite.sh <cwrite|cwrite-fn|cwrite-links|cwrite-sixth>}
: "${OUT:?OUT names the Job file}" "${HEAD:?}" "${BASE:?}" "${SEED_TREE:?SEED_TREE names the tree whose seeder writes the corpus}"
repo=${REPO_GIT:-/legion/repos/github.com/cybermonklabs/legion/.git}
J=${CWRITE_JOBS:-$(cd "$(dirname "$0")/.." && pwd)/inputs/step2-m9/write-lag/v13/count-jobs}
[[ $SEED_TREE =~ ^[0-9a-f]{40}$ ]] && git --git-dir="$repo" cat-file -e "$SEED_TREE^{commit}" 2> /dev/null ||
  { echo "cwrite.sh: SEED_TREE '$SEED_TREE' is no full commit id of $repo" >&2; exit 1; }
base_newest=$(git --git-dir="$repo" ls-tree --name-only "$BASE" packages/envoy/internal/dispatch/store/migrations/ | sed -n 's|.*/\([0-9]\{14\}\)_.*\.up\.sql$|\1|p' | sort | tail -1)
[ -n "$base_newest" ] || { echo "cwrite.sh: no migration at $BASE" >&2; exit 1; }
common=(--env P=CWRITE --env "BASE=$BASE" --env "BASE_NEWEST=$base_newest" --env "SEED_TREE=$SEED_TREE" --env "SHAPE_JSON=$(cat "$J/c-cause-infra-481.json")"
  --deadline 28800 --exclusive-label infra-7290-freeze=timed)
case $variant in
  cwrite | cwrite-fn | cwrite-links) extra=(); script=$J/run-$variant.sh ;;
  cwrite-sixth) extra=(--env LINKS=100 --env CONTROLS=sixth); script=$J/run-cwrite-links.sh ;;
  *) echo "cwrite.sh: no variant $variant" >&2; exit 1 ;;
esac
python3 "$J/make-job.py" "frozen-$variant" "$script" "$HEAD" "${common[@]}" "${extra[@]}" > "$OUT"
