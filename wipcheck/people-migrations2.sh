#!/usr/bin/env bash
# people-migrations2.sh BASE: people-migrations.sh with the login levels against the base too
set -uo pipefail
base=$1; snap=$(mktemp -d)/base
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --no-tags origin "$base"
printf 'MIGRATIONS_HEAD %s BASE %s\n' "$(git rev-parse HEAD)" "$(git rev-parse "$base")"
python3 -I - "$PWD/bazel/stage-change-base.py" "$base" "$snap" <<'PY' || { echo "MIGRATIONS_STAGE_EXIT 1"; exit 1; }
from pathlib import Path
import runpy, sys
runpy.run_path(sys.argv[1])["stage"](Path.cwd(), sys.argv[2], Path(sys.argv[3]), True, None)
PY
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"
fi
export LEGION_BASE_SHA="$base" LEGION_BASE_SNAPSHOTS="$snap"
bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m test --keep_going --spawn_strategy=local --test_output=errors --test_summary=terse --repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_SNAPSHOTS="$snap" //packages/envoy:edited_migrations //packages/envoy:squawk_migrations //packages/envoy/natslevel:records_base_test >/tmp/mig.log 2>&1; rc=$?
grep -aE '^//|FAIL|^ERROR|^Executed|error|warning' /tmp/mig.log | cut -c1-500 | tail -80; printf 'MIGRATIONS_EXIT %d\n' "$rc"; exit "$rc"
