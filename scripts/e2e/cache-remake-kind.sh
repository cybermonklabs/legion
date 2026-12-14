#!/usr/bin/env bash
# The source overlays and live recovery oracles are described in scripts/e2e/docs/cache-remake-kind.md.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
preflight=0
while [ "$#" -gt 0 ]; do
  case $1 in
    --preflight) preflight=1; shift ;;
    -h | --help)
      echo "Usage: bash scripts/e2e/cache-remake-kind.sh [--preflight]"
      echo "--preflight runs the named fake-client remake case without Docker, kind or a live recovery verdict."
      exit 0
      ;;
    *) echo "FAIL arguments: unknown argument '$1' (--help lists the arguments)" >&2; exit 2 ;;
  esac
done
label='cache remake kind e2e'
if [ "$preflight" -eq 1 ]; then label='cache remake kind preflight'; fi
evidence=${CACHE_REMAKE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-cache-remake-evidence.XXXXXXXX")}
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd)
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
void() { void_reason=$*; echo "VOID $check: $*" >&2; exit 2; }

cleanup() {
  local status=$? failed
  if [ -n "$kind_cluster" ]; then
    docker rm -f "$kind_cluster-driver" >/dev/null 2>&1 || true
    kind_sandbox_teardown "$(run_status "$status")" "$arm_evidence"
  fi
  rm -rf -- "$work" || echo "could not remove $work" >&2
  failed="$label: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
  if [ -n "$void_reason" ]; then
    failed="$label: VOID at $check after $((SECONDS - started))s: $void_reason (evidence: $evidence)"
  fi
  run_verdict "$status" "$label: PASS in $((SECONDS - started))s (evidence: $evidence)" "$failed"
}
trap cleanup EXIT

run_arm() {
  local arm=$1 binary=$2 expectation=$3 arm_work=$work/$1 cluster=legion-cache-remake-$$-$1 status=0 clusters config row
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
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_WORK="$arm_work" -e LEGION_E2E_EXPECT="$expectation" -- \
    sh -c 'LEGION_E2E_STREAM_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=46m -test.v -test.run "^TestAnIssuePodStartsAfterItsCacheIsMadeAgainLive\$"' "$binary" \
    2>&1 | tee "$arm_evidence/driver.log" || status=$?
  config=$arm_work/cache-remake/legion.yaml
  if [ -f "$config" ]; then
    cp "$config" "$arm_evidence/legion.yaml"
  fi
  [ "$status" -eq 0 ] || fail "driver or log writer exited $status; see $arm_evidence/driver.log for the failing row"
  [ -f "$arm_evidence/legion.yaml" ] || fail "the driver wrote no legion.yaml"
  grep -Fxq "cache-remake driver verdict: $expectation" "$arm_evidence/driver.log" || fail "driver did not finish $arm's $expectation checks"
  if [ "$expectation" = base ]; then
    for row in recover-a pod-b; do
      grep -q "^401 $row " "$arm_evidence/driver.log" || fail "$arm driver has no $row 401 evidence"
    done
  fi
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

run_preflight() {
  local arm=$1 expectation=$2 status=0
  begin "$arm-preflight"
  CGO_ENABLED=0 go -C "$root/packages/daemon" test \
    -overlay "$work/$arm-preflight-overlay.json" -count=1 -parallel=1 -timeout=2m -json \
    -run '^TestEveryWayACachesTokenChangesReachesEveryLivePod$/^the_cache_is_made_again$' \
    ./internal/runtime/sandbox 2>"$evidence/$arm-preflight.stderr.log" | tee "$evidence/$arm-preflight.jsonl" || status=$?
  cat "$evidence/$arm-preflight.stderr.log" >&2
  python3 - "$evidence/$arm-preflight.jsonl" "$status" "$expectation" "$evidence/$arm-preflight-mode" <<'PY' ||
import collections
import json
import pathlib
import re
import sys

log, status, expectation, result = sys.argv[1:]
parent = "TestEveryWayACachesTokenChangesReachesEveryLivePod"
case = parent + "/the_cache_is_made_again"
events = [json.loads(line) for line in pathlib.Path(log).read_text().splitlines()]
tests = {event["Test"] for event in events if "Test" in event}
if tests != {parent, case}:
    sys.exit("preflight did not execute only the named remake case and its parent")
for test in tests:
    actions = [event["Action"] for event in events if event.get("Test") == test]
    if actions.count("run") != 1 or "skip" in actions:
        sys.exit("preflight did not run the named remake case to completion")
output = "".join(event.get("Output", "") for event in events if event.get("Test") == case)
readings = re.findall(
    r"CACHE_REMAKE_PREFLIGHT pod=(\S+) old=(true|false) new=(true|false) lease=(true|false) keys=(\d+) refreshes=(\d+)",
    output,
)
if len(readings) != 5 or len({row[0] for row in readings}) != 5:
    sys.exit("preflight did not observe all five boot Secrets after the refresh tick")
diagnostics = [message for message in re.findall(r"^\s+\S+\.go:\d+: (.*)$", output, re.MULTILINE)
               if not message.startswith("CACHE_REMAKE_PREFLIGHT ")]
positive = all(row[1:] == ("false", "true", "true", "2", "5") for row in readings)
negative = all(row[1:] == ("true", "false", "true", "2", "0") for row in readings)
mode = "positive" if positive else "negative" if negative else ""
if not mode or (expectation != "classify" and expectation != mode):
    sys.exit("preflight boot-token, lease, key or refresh observations do not match " + expectation)
action = "pass" if positive else "fail"
if int(status) != (0 if positive else 1):
    sys.exit("preflight command did not exit as the observed test result requires")
for test in tests:
    endings = [event["Action"] for event in events
               if event.get("Test") == test and event["Action"] in ("pass", "fail")]
    if endings != [action]:
        sys.exit("preflight test result does not match its boot-Secret observations")
package_endings = [event["Action"] for event in events
                   if "Test" not in event and event["Action"] in ("pass", "fail")]
if package_endings != [action]:
    sys.exit("preflight package did not finish with the observed test result")
expected = []
if negative:
    for pod, *_ in readings:
        expected.extend((
            pod + "'s boot Secret holds a different cache token, want the cache's new token",
            "the runtime logged 0 repository cache token refreshed lines for " + pod + ", want one",
        ))
    expected.append("the runtime logged 0 repository cache token refreshed lines, want 5")
if collections.Counter(diagnostics) != collections.Counter(expected):
    sys.exit("preflight failed outside the retained-old-token and absent-refresh assertions")
pathlib.Path(result).write_text(mode + "\n")
print("preflight " + mode + ": all five boot Secrets "
      + ("hold the new token with five refresh records" if positive
         else "retain the old token with no refresh records")
      + "; provisioning leases and data keys are unchanged")
PY
    fail "$arm's named remake case supplied no valid $expectation result"
  pass
}

begin prerequisites
[ "$(uname -s)-$(uname -m)" = Linux-x86_64 ] || fail "the proof needs amd64 Linux for kind, gVisor and the driver binaries"
for tool in go git curl jq python3 sha256sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
pass

begin arms
head=$(git -C "$root" rev-parse HEAD)
compare=$(curl -sS --max-time 60 -w '\n%{http_code}' -H 'Accept: application/vnd.github+json' \
  "https://api.github.com/repos/cybermonklabs/legion/compare/main...$head") || fail "could not read GitHub's compare of main...$head"
code=${compare##*$'\n'} answer=${compare%$'\n'*}
case $code in
  200) ;;
  403 | 429) void "GitHub's anonymous compare of main...$head answered $code (rate limit): $(jq -r '.message // empty' <<<"$answer" 2>/dev/null || true)" ;;
  *) fail "GitHub's compare of main...$head answered $code: $(head -c 500 <<<"$answer")" ;;
esac
base=$(jq -r '.merge_base_commit.sha // empty' <<<"$answer") || fail "GitHub's compare of main...$head did not return JSON"
[[ $base =~ ^[0-9a-f]{40}$ ]] || fail "GitHub's compare of main...$head did not name a merge base SHA"
[ "$base" != "$head" ] || fail "$head is its own merge base with main; there is no distinct base runtime overlay"
git -C "$root" cat-file -e "$base^{commit}" 2>/dev/null || {
  if [ "$(git -C "$root" rev-parse --is-shallow-repository)" = true ]; then
    git -C "$root" fetch --depth=1 origin "$base"
  else
    git -C "$root" fetch origin "$base"
  fi
} || fail "could not fetch merge base $base from origin"
note "actual merge base $base, checkout head $head; base qualification covers only the listed Sandbox runtime overlay, not the whole base source"
pass

begin overlays
changes=$work/runtime-changes
# Without rename detection, both paths of a move are restored.
git -C "$root" diff --name-only --no-renames -z "$base" "$head" -- packages/daemon/internal/runtime/sandbox/ ':!*_test.go' >"$changes"
[ -s "$changes" ] || fail "no non-test files in packages/daemon/internal/runtime/sandbox differ between $base and $head; there is no distinct base runtime overlay"
overlay_entries=$work/base-overlay-entries.jsonl
overlay=$work/base-overlay.json
source_entries=$work/base-source-entries.jsonl
while IFS= read -r -d '' path; do
  if git -C "$root" cat-file -e "$base:$path" 2>/dev/null; then
    replacement=$work/base-overlay/$path
    mkdir -p -- "$(dirname "$replacement")"
    git -C "$root" show "$base:$path" >"$replacement" || fail "could not restore $path from $base"
    base_hash=$(sha256sum "$replacement")
    base_hash=${base_hash%% *}
  else
    replacement=
    base_hash=absent
  fi
  head_hash=absent
  if [ -f "$root/$path" ]; then
    head_hash=$(sha256sum "$root/$path")
    head_hash=${head_hash%% *}
  fi
  note "base overlay path=$path base_sha256=$base_hash checkout_sha256=$head_hash"
  jq -cn --arg path "$path" --arg base "$base_hash" --arg head "$head_hash" \
    '{path: $path, base_sha256: $base, checkout_sha256: $head}' >>"$source_entries"
  jq -cn --arg path "$root/$path" --arg replacement "$replacement" '{($path): $replacement}' >>"$overlay_entries"
done <"$changes"
jq -s '{Replace: add}' "$overlay_entries" >"$overlay"
jq -s --arg base "$base" --arg head "$head" \
  '{scope: "changed non-test Sandbox runtime files only; all other source remains from the checkout", base_commit: $base, checkout_commit: $head, files: .}' \
  "$source_entries" >"$evidence/base-overlay-sources.json"
cp "$overlay" "$evidence/base-overlay.json"
python3 - "$root" "$work" "$evidence" <<'PY' || fail "could not prepare the causal fault and preflight observer overlays"
import difflib
import hashlib
import json
import pathlib
import sys

root, work, evidence = map(pathlib.Path, sys.argv[1:])
runtime_path = "packages/daemon/internal/runtime/sandbox/ghcredential.go"
test_path = "packages/daemon/internal/runtime/sandbox/ghcredential_test.go"
runtime = (root / runtime_path).read_text()
before = '\t\tcacheChanged := cacheToken != "" && bootToken != cacheToken\n'
if runtime.count(before) != 1:
    sys.exit("the current cache-to-boot-Secret refresh decision is not unique")
fault = runtime.replace(before, "\t\tcacheChanged := false\n", 1)
test = (root / test_path).read_text()
anchor = "\t\t\trefreshed := linesHolding(logged, cacheTokenRefreshed)\n\t\t\tfor _, pod := range pods {\n"
if test.count(anchor) != 1:
    sys.exit("the named remake case's post-refresh observation point is not unique")
observer = test.replace(anchor, anchor + '''\t\t\t\tsecret := g.secret(secretName(pod))
\t\t\t\tif secret == nil {
\t\t\t\t\tt.Fatal("preflight: a post-refresh boot Secret is absent")
\t\t\t\t}
\t\t\t\tt.Logf("CACHE_REMAKE_PREFLIGHT pod=%s old=%t new=%t lease=%t keys=%d refreshes=%d",
\t\t\t\t\tpod, string(secret.Data[cacheTokenKey]) == old, string(secret.Data[cacheTokenKey]) == newToken,
\t\t\t\t\tstring(secret.Data[provisionTokenKey]) == lease, len(secret.Data), len(refreshed))
''', 1)
sources = {}
for name, path, original, changed in (
    ("cache-refresh-disabled", runtime_path, runtime, fault),
    ("preflight-observer", test_path, test, observer),
):
    target = work / (name + ".go")
    target.write_text(changed)
    delta = "".join(difflib.unified_diff(original.splitlines(True), changed.splitlines(True),
                                       fromfile="checkout/" + path, tofile=name + "/" + path))
    (evidence / (name + ".patch")).write_text(delta)
    sources[name] = {"path": path, "checkout_sha256": hashlib.sha256(original.encode()).hexdigest(),
                     "overlay_sha256": hashlib.sha256(changed.encode()).hexdigest()}
    print("CACHE_REMAKE_SOURCE", name, path, json.dumps(sources[name], sort_keys=True))
bad = {"Replace": {str(root / runtime_path): str(work / "cache-refresh-disabled.go")}}
(work / "cache-refresh-disabled-overlay.json").write_text(json.dumps(bad) + "\n")
(evidence / "cache-refresh-disabled-overlay.json").write_text(json.dumps(bad) + "\n")
base = json.loads((work / "base-overlay.json").read_text())
sources["base_refresh_source"] = {
    "path": runtime_path,
    "overlaid": str(root / runtime_path) in base["Replace"],
}
base_refresh = base["Replace"].get(str(root / runtime_path), str(root / runtime_path))
sources["base_refresh_source"]["sha256"] = (
    hashlib.sha256(pathlib.Path(base_refresh).read_bytes()).hexdigest() if base_refresh else "absent")
print("CACHE_REMAKE_SOURCE base-refresh", json.dumps(sources["base_refresh_source"], sort_keys=True))
for arm, overlay in (("head", {"Replace": {}}), ("base", base), ("cache-refresh-disabled", bad)):
    replacements = dict(overlay["Replace"])
    replacements[str(root / test_path)] = str(work / "preflight-observer.go")
    (work / (arm + "-preflight-overlay.json")).write_text(json.dumps({"Replace": replacements}) + "\n")
(evidence / "control-sources.json").write_text(json.dumps(sources, sort_keys=True, indent=2) + "\n")
PY
pass

run_preflight head positive
run_preflight base classify
base_mode=$(<"$evidence/base-preflight-mode")
base_expectation=base base_result=401
if [ "$base_mode" = positive ]; then
  base_expectation=head base_result=pass
  run_preflight cache-refresh-disabled negative
fi
note "base runtime overlay is $base_mode; this is not a whole-source base result"
if [ "$preflight" -eq 1 ]; then
  note "named fake-client remake case and source overlays only; no live recovery verdict"
  run_end
  exit 0
fi

begin live-prerequisites
for tool in docker kubectl zstd tar sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names $kind_bin, which is not on PATH"
else
  kind_sandbox_install_kind "$work"
fi
image=${LEGION_E2E_IMAGE:-}
if [ -z "$image" ]; then
  image=$(kind_sandbox_worker_image "$head") ||
    fail "no worker image tagged sha-${head:0:12}; set LEGION_E2E_IMAGE to the worker image of $head by digest"
fi
[[ $image =~ @sha256:[0-9a-f]{64}$ ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>)"
note "all live arms use worker image $image and the same checkout driver and two-pod inputs"
pass

begin binaries
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/head.test" ./internal/daemon
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -overlay "$overlay" -o "$work/base.test" ./internal/daemon
if [ "$base_mode" = positive ]; then
  CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -overlay "$work/cache-refresh-disabled-overlay.json" \
    -o "$work/cache-refresh-disabled.test" ./internal/daemon
fi
pass

run_arm base "$work/base.test" "$base_expectation"
run_arm head "$work/head.test" head
if [ "$base_mode" = positive ]; then
  run_arm cache-refresh-disabled "$work/cache-refresh-disabled.test" base
fi

begin verdict
printf 'ARM base base_commit=%s checkout_commit=%s scope=changed-sandbox-runtime-overlay expectation=%s image=%s %s\n' \
  "$base" "$head" "$base_expectation" "$image" "$base_result"
printf 'ARM head commit=%s scope=checkout expectation=head image=%s pass\n' "$head" "$image"
negative_arm=base
if [ "$base_mode" = positive ]; then
  negative_arm=cache-refresh-disabled
  printf 'ARM cache-refresh-disabled commit=%s scope=current-source-single-refresh-fault expectation=base image=%s 401\n' "$head" "$image"
fi
note "$negative_arm completed the full negative driver; real 401 observations follow"
grep -E '^401 (recover-a|pod-b) ' "$evidence/$negative_arm/driver.log"
pass
run_end
