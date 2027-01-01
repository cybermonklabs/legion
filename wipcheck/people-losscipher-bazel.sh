#!/usr/bin/env bash
# people-losscipher-bazel.sh BASE LABEL...: people-inboxes-bazel.sh --gazelle with BASE as the base of the migrations
set -uo pipefail
base=$1; shift; snap=$(mktemp -d)/base
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --no-tags origin "$base"
printf 'MIGRATIONS_BASE %s\n' "$(git rev-parse "$base")"
python3 -I - "$PWD/bazel/stage-change-base.py" "$base" "$snap" <<'PY' || { echo "MIGRATIONS_STAGE_EXIT 1"; exit 1; }
from pathlib import Path
import runpy, sys
runpy.run_path(sys.argv[1])["stage"](Path.cwd(), sys.argv[2], Path(sys.argv[3]), True, None)
PY
export LEGION_BASE_SHA="$base" LEGION_BASE_SNAPSHOTS="$snap"
exec bash wipcheck/people-inboxes-bazel.sh --gazelle --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_SNAPSHOTS="$snap" "$@"
