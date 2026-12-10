#!/usr/bin/env bash
# Prove that a restarted daemon refreshes the boot Secrets after a repository cache is remade.
# The base and head run in separate throwaway kind clusters, one after the other. Both use the
# head's worker image, by digest (LEGION_E2E_IMAGE overrides it). The base driver builds from the
# checkout with go test -overlay, using merge-base versions of changed non-test Sandbox runtime files.
#
# Run on amd64 Linux from a checkout whose HEAD is pushed to cybermonklabs/legion. The runner
# needs docker, go, git, kubectl, curl, jq, zstd and tar with --zstd. This script installs kind
# unless LEGION_E2E_KIND names a binary. GitHub's anonymous compare provides the merge base.
# The script fetches the merge base from origin only when it is missing from the checkout.
# A 403 or 429 from that call voids the run (exit 2).
#
# Both arms launch two issue pods, remake their common cache and observe the stale-token 401
# before restarting the runtime. The head must recover without a launch; the base must still get
# a 401. Each arm's driver has a 45-minute budget. CACHE_REMAKE_EVIDENCE_DIR (default a fresh /tmp
# directory) keeps the transcript, each arm's legion.yaml and driver log, and the cluster dump
# on failure. The script deletes its clusters and scratch files on exit.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${CACHE_REMAKE_EVIDENCE_DIR:-$(mktemp -d /tmp/legion-e2e-cache-remake-evidence.XXXXXXXX)}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-cache-remake.XXXXXXXX")
check=setup
started=$SECONDS
check_started=$SECONDS
arm_evidence=$evidence
void_reason=

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }
# fail_quoting is fail for a message that quotes GitHub's answer: its FAIL line goes out inside a
# ci_log_guard block (lib/kind-sandbox.sh sources .github/scripts/ci-log-guard.sh), which closes
# before the run exits.
fail_quoting() { ci_log_guard echo "FAIL $check: $*"; exit 1; }
void() { void_reason=$*; echo "VOID $check: $*" >&2; exit 2; }

cleanup() {
  local status=$? failed
  if [ -n "$kind_cluster" ]; then
    docker rm -f "$kind_cluster-driver" >/dev/null 2>&1 || true
    kind_sandbox_teardown "$(run_status "$status")" "$arm_evidence"
  fi
  rm -rf -- "$work" || echo "could not remove $work" >&2
  failed="cache remake kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
  if [ -n "$void_reason" ]; then
    failed="cache remake kind e2e: VOID at $check after $((SECONDS - started))s: $void_reason (evidence: $evidence)"
  fi
  run_verdict "$status" "cache remake kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" "$failed"
}
trap cleanup EXIT

run_arm() {
  local arm=$1 binary=$2 arm_work=$work/$1 cluster=legion-cache-remake-$$-$1 status=0 clusters config
  arm_evidence=$evidence/$arm
  mkdir -p "$arm_work" "$arm_evidence"

  begin "$arm-cluster"
  kind_sandbox_create "$cluster" "$arm_work"
  kind_sandbox_install_agent_sandbox "$arm_work"
  kind_sandbox_install_gvisor "$arm_work"
  kind_sandbox_load_image "$image"
  kind_sandbox_internal_kubeconfig "$arm_work/kubeconfig-internal"
  pass

  begin "$arm-driver"
  # shellcheck disable=SC2016 # expanded inside the driver container
  kind_sandbox_on_kind driver "$work" \
    -e LEGION_E2E_KUBECONFIG="$arm_work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_WORK="$arm_work" -e LEGION_E2E_EXPECT="$arm" -- \
    sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=46m -test.v -test.run "^TestAnIssuePodStartsAfterItsCacheIsMadeAgainLive\$"' "$binary" \
    2>&1 | tee "$arm_evidence/driver.log" || status=$?
  config=$arm_work/cache-remake/legion.yaml
  if [ -f "$config" ]; then
    cp "$config" "$arm_evidence/legion.yaml"
  fi
  [ "$status" -eq 0 ] || fail "driver or log writer exited $status; see $arm_evidence/driver.log for the failing row"
  [ -f "$arm_evidence/legion.yaml" ] || fail "the driver wrote no legion.yaml"
  grep -Fxq "cache-remake driver verdict: $arm" "$arm_evidence/driver.log" || fail "driver did not finish its $arm checks"
  pass

  begin "$arm-teardown"
  kind_sandbox_teardown 0 "$arm_evidence"
  clusters=$("$kind_bin" get clusters) || fail "could not verify deletion of cluster $cluster"
  if grep -Fxq "$cluster" <<<"$clusters"; then
    fail "kind still lists cluster $cluster"
  fi
  kind_cluster=
  pass
}

begin prerequisites
[ "$(uname -s)-$(uname -m)" = Linux-x86_64 ] || fail "the proof needs amd64 Linux for kind, gVisor and the driver binaries"
for tool in docker go git kubectl curl jq zstd tar sha256sum sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names $kind_bin, which is not on PATH"
else
  kind_sandbox_install_kind "$work"
fi
pass

begin arms
head=$(git -C "$root" rev-parse HEAD)
compare=$(ci_log_guard_stderr curl -sS --max-time 60 -w '\n%{http_code}' -H 'Accept: application/vnd.github+json' \
  "https://api.github.com/repos/cybermonklabs/legion/compare/main...$head") || fail "could not read GitHub's compare of main...$head"
code=${compare##*$'\n'} answer=${compare%$'\n'*}
case $code in
  200) ;;
  403 | 429)
    # GitHub's message goes out inside a block, and the void's reason, which the run's last line
    # repeats, leaves it out.
    ci_log_guard printf "GitHub's message: %s\n" "$(jq -r '.message // empty' <<<"$answer" 2>/dev/null || true)"
    void "GitHub's anonymous compare of main...$head answered $code (rate limit); its message is above"
    ;;
  *) fail_quoting "GitHub's compare of main...$head answered $code: $(head -c 500 <<<"$answer")" ;;
esac
base=$(jq -r '.merge_base_commit.sha // empty' <<<"$answer") || fail "GitHub's compare of main...$head did not return JSON"
[[ $base =~ ^[0-9a-f]{40}$ ]] || fail "GitHub's compare of main...$head did not name a merge base SHA"
[ "$base" != "$head" ] || fail "$head is its own merge base with main; there is no negative control"
git -C "$root" cat-file -e "$base^{commit}" 2>/dev/null || {
  if [ "$(git -C "$root" rev-parse --is-shallow-repository)" = true ]; then
    ci_log_guard git -C "$root" fetch --depth=1 origin "$base"
  else
    ci_log_guard git -C "$root" fetch origin "$base"
  fi
} || fail "could not fetch merge base $base from origin"
image=${LEGION_E2E_IMAGE:-}
if [ -z "$image" ]; then
  image=$(kind_sandbox_worker_image "$head") ||
    fail "no worker image tagged sha-${head:0:12}; set LEGION_E2E_IMAGE to the worker image of $head by digest"
fi
[[ $image =~ @sha256:[0-9a-f]{64}$ ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>)"
note "base $base, head $head; both use worker image $image"
pass

begin binaries
changes=$work/runtime-changes
# Disable rename detection so both paths of a move are restored. Use NUL separators for paths.
git -C "$root" diff --name-only --no-renames -z "$base" "$head" -- packages/daemon/internal/runtime/sandbox/ ':!*_test.go' >"$changes"
[ -s "$changes" ] || fail "no non-test files in packages/daemon/internal/runtime/sandbox differ between $base and $head; there is no negative control"
overlay_entries=$work/base-overlay-entries.jsonl
overlay=$work/base-overlay.json
while IFS= read -r -d '' path; do
  if git -C "$root" cat-file -e "$base:$path" 2>/dev/null; then
    replacement=$work/base-overlay/$path
    mkdir -p -- "$(dirname "$replacement")"
    git -C "$root" show "$base:$path" >"$replacement" || fail "could not restore $path from $base"
    note "reverted $path to $base"
  else
    replacement=
    note "reverted $path by removing it (absent at $base)"
  fi
  jq -cn --arg path "$root/$path" --arg replacement "$replacement" '{($path): $replacement}' >>"$overlay_entries"
done <"$changes"
jq -s '{Replace: add}' "$overlay_entries" >"$overlay"
CGO_ENABLED=0 ci_log_guard go -C "$root/packages/daemon" test -c -tags e2e -o "$work/head.test" ./internal/daemon
CGO_ENABLED=0 ci_log_guard go -C "$root/packages/daemon" test -c -tags e2e -overlay "$overlay" -o "$work/base.test" ./internal/daemon
pass

run_arm base "$work/base.test"
run_arm head "$work/head.test"

begin verdict
base_log=$evidence/base/driver.log
for row in recover-a pod-b; do
  grep -q "^401 $row " "$base_log" || fail "base driver has no $row 401 evidence in $base_log"
done
printf 'ARM base commit=%s image=%s 401\n' "$base" "$image"
printf 'ARM head commit=%s image=%s pass\n' "$head" "$image"
grep -E '^401 (recover-a|pod-b) ' "$base_log"
pass
run_end
