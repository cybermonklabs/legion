#!/usr/bin/env bash
# Needs: a real model gateway and its key file or key command, the pinned Oh My Pi
# (LEGION_OMP_PATH), an isolated loopback PostgreSQL (LEGION_TEST_PG_DSN), go, git,
# jj 0.38 or later, awk, tar, python3 and bun with this repository's node_modules,
# and the base revision in the local git object store for --base-commit controls.
# A hosted stand-in is not this proof. See docs/session-reconnect.md.
set -euo pipefail
# The subreaper keeps the library's teardown responsible for every descendant.
. "$(dirname "$0")/lib/subreaper.sh"

root=$(cd "$(dirname "$0")/../.." && pwd)
usage="usage: $0 --end <end> --state <idle|wait> [--base-commit <rev>] | --rig-check"
end='' state='' base_commit='' rig_check=false
while [ $# -gt 0 ]; do
  case $1 in
    --end | --state | --base-commit)
      [ $# -ge 2 ] && [ -n "$2" ] && [[ $2 != --* ]] || { echo "$usage" >&2; exit 2; }
      case $1 in
        --end) [ -z "$end" ] || { echo "$usage" >&2; exit 2; }; end=$2 ;;
        --state) [ -z "$state" ] || { echo "$usage" >&2; exit 2; }; state=$2 ;;
        --base-commit) [ -z "$base_commit" ] || { echo "$usage" >&2; exit 2; }; base_commit=$2 ;;
      esac
      shift 2 ;;
    --rig-check) [ "$rig_check" = false ] || { echo "$usage" >&2; exit 2; }; rig_check=true; shift ;;
    --help) echo "$usage"; exit 0 ;;
    *) echo "$usage" >&2; exit 2 ;;
  esac
done
if [ "$rig_check" = true ]; then
  [ -z "$end$state$base_commit" ] || { echo "$usage" >&2; exit 2; }
  pattern='^TestTheRigsNATSOutageHoldsItsClientPortAndStartsAgainLive$'
else
  [ -n "$end" ] && [ -n "$state" ] || { echo "$usage" >&2; exit 2; }
  export LEGION_E2E_W4_RUN="$end-$state"
  pattern='^TestASessionComesBackAfterEachEndLive$'
fi
[ -n "${SESSION_RECONNECT_EVIDENCE_DIR:-}" ] || { echo 'SESSION_RECONNECT_EVIDENCE_DIR must name the evidence directory' >&2; exit 2; }
mkdir -p "$SESSION_RECONNECT_EVIDENCE_DIR"
SESSION_RECONNECT_EVIDENCE_DIR=$(cd "$SESSION_RECONNECT_EVIDENCE_DIR" && pwd)
export SESSION_RECONNECT_EVIDENCE_DIR LEGION_E2E_CHECKOUT_ROOT="$root" MODEL=gateway
export GOGC=${GOGC:-20} GOMAXPROCS=${GOMAXPROCS:-2}
unset LEGION_E2E_PLUGIN_ROOT LEGION_E2E_W4_BASE_LEGION LEGION_E2E_W4_BASE_COMMIT
. "$root/scripts/e2e/lib/live-rig.sh"

base_work=''
cleanup_base() {
  local status=$?
  [ -z "$base_work" ] || rm -rf -- "$base_work"
  return "$status"
}
trap cleanup_base EXIT
if [ -n "$base_commit" ]; then
  base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}") || exit 2
  base_work=$(mktemp -d "${TMPDIR:?TMPDIR must name scratch storage}/session-reconnect-base.XXXXXXXX")
  base_tree=$base_work/tree
  mkdir "$base_tree"
  git -C "$root" archive "$base_sha" | tar -x -C "$base_tree"
  seam=$root/scripts/e2e/session-reconnect-base-seam.patch
  [ -s "$seam" ] || { echo "missing base fault seam: $seam" >&2; exit 2; }
  if ! git -C "$base_tree" apply --check "$seam"; then
    echo "the stopped-heartbeat fault seam does not apply to $base_sha" >&2
    exit 2
  fi
  git -C "$base_tree" apply "$seam"
  (cd "$base_tree" && bun install --frozen-lockfile) >"$SESSION_RECONNECT_EVIDENCE_DIR/base-install.log" 2>&1
  export LEGION_E2E_PLUGIN_ROOT="$base_tree" LEGION_E2E_W4_BASE_COMMIT="$base_sha"
  git -C "$root" diff --name-only "$base_sha" HEAD -- go.work go.work.sum packages/daemon packages/envoy >"$SESSION_RECONNECT_EVIDENCE_DIR/base-changed-paths.txt"
  python3 - "$SESSION_RECONNECT_EVIDENCE_DIR/base-changed-paths.txt" >"$SESSION_RECONNECT_EVIDENCE_DIR/base-production-diff.txt" <<'PY'
import pathlib, sys
metadata = {"BUILD.bazel", "BUILD", "package.json", "tsconfig.json", "Dockerfile", ".gitignore", ".dockerignore"}
for name in pathlib.Path(sys.argv[1]).read_text().splitlines():
    path = pathlib.PurePosixPath(name)
    if (path.name.endswith("_test.go") or "testdata" in path.parts or ".changes" in path.parts or "internal/testenvoy/" in name
        or path.suffix in {".md", ".bzl", ".bazel"} or path.name in metadata):
        continue
    print(name)
PY
  shim_choice=head
  if [ -s "$SESSION_RECONNECT_EVIDENCE_DIR/base-production-diff.txt" ]; then
    shim_choice=base
    export LEGION_E2E_W4_BASE_LEGION="$SESSION_RECONNECT_EVIDENCE_DIR/base-legion"
    (cd "$base_tree/packages/daemon" && env -u GOWORK go build -o "$LEGION_E2E_W4_BASE_LEGION" ./cmd/legion) >"$SESSION_RECONNECT_EVIDENCE_DIR/base-legion-build.log" 2>&1
  fi
  {
    printf 'base: %s\n' "$base_sha"
    printf 'seam-sha256: %s\n' "$(sha256sum "$seam")"
    printf 'plugins: %s\n' "$LEGION_E2E_PLUGIN_ROOT"
    printf 'shim-choice: %s\nshim-binary: %s\n' "$shim_choice" "${LEGION_E2E_W4_BASE_LEGION:-head rig binary}"
    printf 'head-driver-listener-grants: %s\n' "${LIVE_RIG_PREBUILT:-built by lib/live-rig.sh from head}"
  } >"$SESSION_RECONNECT_EVIDENCE_DIR/base.txt"
fi

status=0
# The library owns its EXIT trap and verdict in this subshell; the outer trap owns only the base tree.
(live_rig_proof 'session reconnect' session-reconnect "$pattern" "$SESSION_RECONNECT_EVIDENCE_DIR" pass gateway) | cat || status=${PIPESTATUS[0]}
python3 - "$SESSION_RECONNECT_EVIDENCE_DIR" "$status" <<'PY'
import pathlib, re, sys
root = pathlib.Path(sys.argv[1])
log = root / "transcript.log"
text = log.read_text() if log.exists() else ""
statuses = re.findall(r"the driver exited ([0-9]+)", text)
raw_status = int(statuses[-1]) if statuses else None
(root / "driver-exit-status.txt").write_text("not-started\n" if raw_status is None else f"{raw_status}\n")
proof = root / "proof.log"
if proof.exists():
    outcomes = [line for line in proof.read_text().splitlines() if re.match(r"^(?:ok |FAIL |.*violation )", line)]
    (root / "outcome.txt").write_text("\n".join(outcomes) + "\n")
sys.exit(raw_status if raw_status else int(sys.argv[2]))
PY
