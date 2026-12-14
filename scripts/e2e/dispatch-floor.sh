#!/usr/bin/env bash
# Run the daemon against .github/dispatch-floor.yaml; --negative-control runs the same proof on the pre-fix daemon.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
export GOMAXPROCS=2
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-p=1"
control=false
if [ "$#" -ne 0 ]; then
  if [ "$#" -ne 1 ] || [ "$1" != --negative-control ]; then
    echo 'usage: dispatch-floor.sh [--negative-control]' >&2
    exit 2
  fi
  control=true
fi
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_test_pg_dsn go git tar bun yq awk python3

floor_tag=$(yq -r .tag "$root/.github/dispatch-floor.yaml")
floor_commit=$(yq -r .commit "$root/.github/dispatch-floor.yaml")
control_commit=47a8e01774cf45e16632cd7156c2213f4b5af4bb
# The historical builder reads release ancestry and tags. Fetch only this history, never every branch.
if [ "$(git -C "$root" rev-parse --is-shallow-repository)" = true ] ||
  ! git -C "$root" rev-parse --verify --quiet "$floor_tag^{commit}" >/dev/null ||
  { [ "$control" = true ] && ! git -C "$root" cat-file -e "$control_commit^{commit}"; }; then
  args=(--no-tags --filter=blob:none)
  [ "$(git -C "$root" rev-parse --is-shallow-repository)" != true ] || args+=(--unshallow)
  git -C "$root" fetch "${args[@]}" origin "$(git -C "$root" rev-parse HEAD)" \
    '+refs/tags/legion-envoy-v*:refs/tags/legion-envoy-v*'
fi
resolved=$(bash "$root/packages/envoy/scripts/build-dispatch-build.sh" --commit "$floor_tag" --resolve)
if [ "$resolved" != "$floor_commit" ]; then
  echo "Dispatch floor tag $floor_tag names $resolved, not pinned commit $floor_commit" >&2
  exit 1
fi
export DELIVERY_RANK_BASE_COMMIT="$floor_commit"
printf 'Dispatch floor %s (%s)\n' "$floor_tag" "$floor_commit"

floor_work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-dispatch-floor.XXXXXXXX")
trap 'rm -rf "$floor_work"' EXIT
export DELIVERY_RANK_BASE_DISPATCH_BUILD="${DELIVERY_RANK_BASE_DISPATCH_BUILD:-$floor_work/dispatch}"
bash "$root/packages/envoy/scripts/build-dispatch-build.sh" --commit "$floor_commit" --out "$DELIVERY_RANK_BASE_DISPATCH_BUILD"
# live_daemon_proof owns its own EXIT trap; keep the entry's archive/cache cleanup in this shell.
floor_evidence=${DISPATCH_FLOOR_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-dispatch-floor-evidence.XXXXXXXX")}
mkdir -p "$floor_evidence"
# The floor proof's own files. Both legs compile them, and the control lays them, and no other
# file, over the control commit, so another proof's helpers cannot reach the control.
floor_dir=packages/daemon/internal/daemon
floor_files=(dispatch_floor_live_test.go dispatch_floor_driver_live_test.go)
if [ "$control" = false ]; then
  (cd "$root/$floor_dir" && sha256sum -- "${floor_files[@]}")
  (
    live_daemon_proof 'dispatch floor' dispatch-floor TestDispatchFloorLive "$floor_evidence"
  )
  exit 0
fi

base_root=$floor_work/daemon
mkdir -p "$base_root"
git -C "$root" archive "$control_commit" | tar -xf - -C "$base_root"
for proof in "${floor_files[@]}"; do
  cp "$root/$floor_dir/$proof" "$base_root/$floor_dir/$proof"
done
(cd "$base_root/$floor_dir" && sha256sum -- "${floor_files[@]}")
base_evidence=$(mktemp -d "$floor_evidence/control.XXXXXXXX")
set +e
(
  set -e
  root=$base_root
  live_daemon_proof 'dispatch floor control' dispatch-floor-control TestDispatchFloorLive "$base_evidence"
)
status=$?
set -e
if [ "$status" -eq 2 ]; then
  exit 2
fi
if [ "$status" -eq 0 ] ||
  ! grep -q '^FAIL dispatch-floor at root-start$' "$base_evidence/proof.log" ||
  ! grep -q 'waited for slot for ' "$base_evidence/proof.log" ||
  ! grep -q -- '--- FAIL: TestDispatchFloorLive/root-start ' "$base_evidence/proof.log"; then
  echo "dispatch floor negative control: FAIL: expected the root-start assertion on $control_commit, not a build/setup failure (evidence: $base_evidence)" >&2
  exit 1
fi
printf 'dispatch floor negative control: PASS: %s failed root-start (evidence: %s)\n' "$control_commit" "$base_evidence"
