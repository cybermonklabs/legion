#!/usr/bin/env bash
set -euo pipefail

checkout=$(git rev-parse --show-toplevel)
[[ $checkout == /work/src && $RT_SECOND_ROOT == /work/second && $TMPDIR == /work/tmp* ]]
cd "$checkout"
evidence=$TMPDIR/wake-evidence
settings=$TMPDIR/wake-settings
mkdir -p "$evidence" "$settings"
printf 'tested commit: %s\n' "$(git rev-parse HEAD)" | tee "$evidence/subject.txt"
git log -1 --format='tested tree: %T%nparents: %P' | tee -a "$evidence/subject.txt"
printf 'old plugin commit: %s\n' "$(git -C "$RT_SECOND_ROOT" rev-parse HEAD)" | tee -a "$evidence/subject.txt"
[[ $(git -C "$RT_SECOND_ROOT" rev-parse HEAD) == f7705423a455c87742034d80b5b62f0f02a56b96 ]]

archive=$RT_INPUTS/wake.tar.gz
settings_archive=$RT_INPUTS/settings.tar.gz
tar -xzf "$archive"
tar -xzf "$settings_archive" -C "$settings"
mapfile -t archived_paths < <(tar -tzf "$archive" | awk '!/\/$/')
sha256sum "${archived_paths[@]}" | tee "$evidence/archived-source-sha256.txt"
sha256sum "$settings"/* | tee "$evidence/settings-sha256.txt"
cp "$settings/SOURCE" "$evidence/settings-source.txt"

fixture=$(dirname "$(realpath "$0")")
overlay=${WAKE_OVERLAY:-$fixture/../wake-task-graph-overlay-v5.tar.gz}
runtime_patch=${WAKE_RUNTIME_PATCH:-$fixture/../localruntime-process-start.patch}
tar -xzf "$overlay"
git apply "$runtime_patch"
cp "$runtime_patch" "$evidence/runtime.patch"
sha256sum "$overlay" "$runtime_patch" | tee "$evidence/fixture-sha256.txt"
python3 - "$evidence" <<'PY'
from pathlib import Path
import sys

path = Path('scripts/e2e/lib/live-rig.sh')
source = path.read_text()
start = source.index('live_rig_fetch_source() {')
end = source.index('\nlive_rig_fetch()', start)
replacement = 'live_rig_fetch_source() {\n  echo "$live_rig_repository"\n}\n'
Path(sys.argv[1], 'listener-source-override.txt').write_text(source[start:end] + '\n' + replacement)
path.write_text(source[:start] + replacement + source[end:])
PY
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
(cd "$RT_SECOND_ROOT" && /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts)
legacy_omp=${WAKE_OLD_OMP_ARCHIVE:-$RT_INPUTS/omp-legacy.tar.gz}
mkdir -p /work/tmp/wake-omp-legacy
tar -xzf "$legacy_omp" -C /work/tmp/wake-omp-legacy --strip-components=1
{
  "$LEGION_TEST_OMP" --version
  /work/tmp/wake-omp-legacy/bin/omp --version
  sha256sum "$legacy_omp" "$fixture/select-omp.sh"
} | tee "$evidence/omp-versions.txt"
export LEGION_OMP_PATH=$fixture/select-omp.sh
export LEGION_E2E_WAKE_SETTINGS_DIR=$settings
export WAKE_PACING_PLUGIN_EVIDENCE_DIR=$evidence
export LIVE_RIG_TEST_TIMEOUT=${LIVE_RIG_TEST_TIMEOUT:-50m}
bash scripts/e2e/wake-pacing-plugin.sh
