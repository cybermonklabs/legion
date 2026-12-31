#!/usr/bin/env bash
set -euo pipefail

if [ "${1:-}" != --bounded-proof ]; then
  [ "$#" -eq 0 ] || { echo "usage: $0" >&2; exit 2; }
  exec timeout --foreground --kill-after=5m 135m bash "$0" --bounded-proof
fi
[ "$#" -eq 1 ] || exit 2

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${CLAUDE_PLUGIN_LAYOUT_KIND_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-claude-plugin-layout-evidence.XXXXXXXX")}
mkdir -p "$evidence/images/older" "$evidence/images/head"
evidence=$(cd "$evidence" && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"

old_image=ghcr.io/cybermonklabs/legion-worker@sha256:fda4e706d26a5b15a9a5b5dd8bf4f644e3c09fd6605c28ee2607d3fc8d632632
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11
nats_version=v2.15.4
test_name=TestClaudePluginLayoutOnAnOlderWorkerLive
cluster=legion-claude-layout-$$
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-claude-plugin-layout.XXXXXXXX")
pg=$cluster-pg
driver=$cluster-driver
check=setup
started=$SECONDS
check_started=$SECONDS
begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

cleanup() {
  local status=$? name
  trap '' INT TERM
  if ! run_passed "$status" && [ -n "$kind_cluster" ]; then
    {
      kind_k_capture 120 -n legion get pods -o json &&
        jq '[.items[] | {metadata: {name: .metadata.name, uid: .metadata.uid, creationTimestamp: .metadata.creationTimestamp}, status}]' <<<"$kind_sandbox_captured" \
          >"$evidence/pods-at-failure.json"
    } 2>"$evidence/pods-at-failure.error.txt" || echo "could not record the pods at the failure; see $evidence/pods-at-failure.error.txt" >&2
    {
      kind_k_capture 120 -n legion get sandboxes -o json &&
        jq '[.items[] | {metadata: {name: .metadata.name, uid: .metadata.uid}, status}]' <<<"$kind_sandbox_captured" \
          >"$evidence/sandboxes-at-failure.json"
    } 2>"$evidence/sandboxes-at-failure.error.txt" || echo "could not record the Sandboxes at the failure; see $evidence/sandboxes-at-failure.error.txt" >&2
    kind_k_within 120 -n legion get events -o json >"$evidence/events-at-failure.json" 2>"$evidence/events-at-failure.error.txt" ||
      echo "could not record the events at the failure; see $evidence/events-at-failure.error.txt" >&2
  fi
  for name in "$driver" "$pg"; do
    if ! kind_sandbox_remove_container "$name" && run_passed "$status"; then
      check="the removal of container $name"
      status=1
    fi
  done
  kind_broker_logs "$evidence/fake-broker.log"
  if ! kind_sandbox_teardown 0 "$evidence" && run_passed "$status"; then
    check="the teardown of kind cluster $kind_cluster"
    status=1
  fi
  if ! rm -rf -- "$work" && run_passed "$status"; then
    check="the removal of the work directory $work"
    status=1
  fi
  run_verdict "$status" \
    "claude plugin layout kind e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "claude plugin layout kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "this proof needs amd64"
for tool in docker go git bun openssl jq kubectl curl zstd tar sha256sum sha512sum timeout; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar needs --zstd"
kind_sandbox_install_kind "$work"
head=$(git -C "$root" rev-parse HEAD)
image_commit=$head
if [ -n "${CLAUDE_PLUGIN_LAYOUT_KIND_IMAGE_COMMIT:-}" ]; then
  image_commit=$(git -C "$root" rev-parse --verify --quiet "$CLAUDE_PLUGIN_LAYOUT_KIND_IMAGE_COMMIT^{commit}") ||
    fail "CLAUDE_PLUGIN_LAYOUT_KIND_IMAGE_COMMIT=$CLAUDE_PLUGIN_LAYOUT_KIND_IMAGE_COMMIT names no commit"
  git -C "$root" merge-base --is-ancestor "$image_commit" "$head" || fail "image commit $image_commit is not an ancestor of $head"
fi
changed=$(git -C "$root" diff --no-renames --name-only "$image_commit" "$head") || fail "compare $head with $image_commit"
outside=$(printf '%s\n' "$changed" | grep -Ev '^$|^packages/daemon/internal/daemon/[^/]+_test\.go$|^scripts/e2e/') ||
  [ $? -eq 1 ] || fail "filter the files $head changes from $image_commit"
[ -z "$outside" ] || fail "commit $head differs from image commit $image_commit outside the driver package's Go tests and scripts/e2e: $outside"
uncommitted=$(git -C "$root" -c core.fsmonitor=false diff --no-renames --name-only HEAD) || fail "compare the checkout with $head"
[ -z "$uncommitted" ] || fail "the checkout changes $head without a commit, so a receipt naming $head would not name the code that ran: $uncommitted"
index=$(git -C "$root" ls-files -v) || fail "read the checkout's index"
hidden=$(printf '%s\n' "$index" | grep -Ev '^$|^H ') || [ $? -eq 1 ] || fail "filter the checkout's index"
[ -z "$hidden" ] || fail "the checkout's index marks files assume-unchanged, skip-worktree or unmerged, so a comparison with $head would not see their edits: $hidden"
others=$(git -C "$root" ls-files --others --directory --no-empty-directory) || fail "list the checkout's untracked and ignored files"
stray=$(printf '%s\n' "$others" | grep -Ev '^$|(^|/)node_modules/') || [ $? -eq 1 ] || fail "filter the checkout's untracked and ignored files"
[ -z "$stray" ] || fail "the checkout holds untracked or ignored files outside node_modules/, which the proof could build from: $stray"
embeds=$(git -C "$root" grep -hE '^[[:space:]]*//go:embed([[:space:]]|$)' "$head" -- ':(glob)packages/daemon/internal/daemon/*.go' ':(exclude,glob)packages/daemon/internal/daemon/*_test.go') ||
  [ $? -eq 1 ] || fail "read the driver package's embed directives"
while read -r -a embed; do
  for pattern in "${embed[@]:1}"; do
    [[ $pattern =~ ^[A-Za-z0-9._-]+$ && $pattern != *_test.go ]] || fail "the driver's package embeds $pattern, which could take in a test file"
  done
done <<<"$embeds"
kind_sandbox_worker_image "$image_commit" >/dev/null || fail "No worker image for $image_commit. For a change to the driver package's tests alone, set CLAUDE_PLUGIN_LAYOUT_KIND_IMAGE_COMMIT to an ancestor that has one; otherwise publish one with gh workflow run release.yaml --ref main -f source_commit=$image_commit and wait for its test image publisher."
image=$kind_sandbox_image
[[ $image =~ @sha256:[0-9a-f]{64}$ ]] || fail "the head image is not pinned by digest: $image"
[ "$image" != "$old_image" ] || fail "the head and older images must differ"
printf '%s\n' "$head" >"$evidence/head.txt"
jq -n --arg head "$head" --arg commit "$image_commit" --arg older "$old_image" --arg current "$image" \
  --arg run "${GITHUB_RUN_ID:-}" --arg attempt "${GITHUB_RUN_ATTEMPT:-}" \
  '{mode:"proof",head:$head,imageCommit:$commit,olderImage:$older,headImage:$current,runID:$run,runAttempt:$attempt,driverMinutes:90,scriptMinutes:140,hostedJobMinutes:150}' >"$evidence/run.json"
note "proof checkout $head; older image $old_image; head image $image of commit $image_commit"
pass

begin inspect-images
for arm in older head; do
  ref=$image
  [ "$arm" != older ] || ref=$old_image
  dir=$evidence/images/$arm
  docker pull --quiet "$ref" >/dev/null || fail "pull $ref"
  docker image inspect --format '{{json .Config.Labels}}' "$ref" >"$dir/labels.json" || fail "read labels of $ref"
  docker run --rm --cpus 1 --memory 512m --entrypoint /opt/legion/bin/legion "$ref" version >"$dir/version.txt" || fail "read version of $ref"
  docker run --rm --cpus 1 --memory 512m --entrypoint /opt/legion/bin/legion "$ref" version --contracts >"$dir/contracts.txt" || fail "read contracts of $ref"
  for file in pi-legion/package.json claude-code/package.json claude-code/package-lock.json; do
    name=${file//\//-}
    docker run --rm --cpus 1 --memory 512m --entrypoint /bin/cat "$ref" "/opt/legion/$file" >"$dir/$name" || fail "read $ref:/opt/legion/$file"
  done
  awk '$1 == "contract" && $2 ~ /^[0-9]+$/ { print $2; found = 1; exit } END { exit !found }' "$dir/contracts.txt" >"$dir/contract.txt" ||
    fail "the contracts of $ref name no contract"
  jq -er '.dependencies["@anthropic-ai/claude-code"] | select(type == "string" and length > 0)' "$dir/claude-code-package.json" >"$dir/claude-code-pin.txt" || fail "read the Claude Code pin of $ref"
  docker run --rm --cpus 1 --memory 512m --entrypoint /usr/bin/find "$ref" /opt/legion/claude-envoy -maxdepth 6 -printf '%y %p\n' >"$dir/plugin-layout.txt" || fail "list claude-envoy of $ref"
done
[ "$(cat "$evidence/images/older/contract.txt")" = 330 ] || fail "the pinned older image is not contract 330"
[[ $(cat "$evidence/images/older/version.txt") == *eb2d7c2cf4601f23c71a7e7f0d0b0f3471874406* ]] || fail "the pinned image does not name its approved older commit"
docker run --rm --cpus 1 --memory 512m --entrypoint /bin/sh "$old_image" -ceu '
  p=/opt/legion/claude-envoy/legion
  test -f "$p/.claude-plugin/plugin.json" && test -r "$p/.claude-plugin/plugin.json"
  test -f "$p/hooks/hooks.json" && test -r "$p/hooks/hooks.json"
  test ! -e "$p/roles" && test ! -L "$p/roles"
' || fail "the pinned older image must hold the legacy manifest and hooks and no legion/roles"
docker run --rm --cpus 1 --memory 512m --entrypoint /bin/cat "$old_image" /opt/legion/claude-envoy/legion/.claude-plugin/plugin.json >"$evidence/images/older/legion-plugin.json" || fail "read the legacy manifest"
docker run --rm --cpus 1 --memory 512m --entrypoint /bin/cat "$old_image" /opt/legion/claude-envoy/legion/hooks/hooks.json >"$evidence/images/older/hooks.json" || fail "read the legacy hooks"
[[ $(cat "$evidence/images/head/version.txt") == *"$image_commit"* ]] || fail "the resolved head image does not name commit $image_commit"
[ "$(jq -r '."org.opencontainers.image.revision" // empty' "$evidence/images/head/labels.json")" = "$image_commit" ] || fail "the head image's revision label is not $image_commit"
note "saved labels, contracts, pins, layouts and the older image's actual manifest and hooks before boot"
pass

begin build
mkdir -p "$work/bin" "$work/tmp"
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c $("$root/packages/envoy/scripts/nats-server-stamp.sh") -tags e2e -o "$work/claude-plugin-layout.test" ./internal/daemon || fail "build the static driver"
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener || fail "build the static Envoy listener"
CGO_ENABLED=0 go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets || fail "build the static fixturebuckets"
CGO_ENABLED=0 build_nats_server "$root/packages/envoy" "$nats_version" "$work/bin/nats-server" || fail "build nats-server $nats_version"
cp -- "$(command -v kubectl)" "$work/bin/kubectl"
docker run --rm --cpus 1 --memory 512m -v "$work:$work" --user "$(id -u):$(id -g)" "$kind_busybox" "$work/bin/kubectl" version --client=true >/dev/null ||
  fail "the host kubectl does not run in the static driver container"
pass

begin cluster
kind_sandbox_create "$cluster" "$work"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_load_image "$old_image"
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
for arm in older head; do
  ref=$image
  [ "$arm" != older ] || ref=$old_image
  docker exec "$kind_node" crictl inspecti -o json "$ref" | jq '.status | {id, repoDigests}' >"$evidence/images/$arm/cri-identity.json" || fail "read node image identity of $ref"
done
pass

begin broker
kind_broker_start "$root" "$work" "$image"
pass

begin store
docker run -d --name "$pg" --cpus 2 --memory 2g --shm-size 1g --network kind --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$pg_image" >/dev/null
for _ in $(seq 1 60); do
  docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1 && break
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null || fail "Postgres did not become ready in 60s"
docker exec "$pg" psql -q -U postgres -c 'create database sessions' || fail "create the pods' session database"
pg_ip=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$pg")
[ -n "$pg_ip" ] || fail "Postgres has no kind-network address"
(umask 077 && printf 'LEGION_E2E_SESSION_DSN=postgres://postgres:p@%s:5432/sessions?sslmode=disable\nLEGION_TEST_PG_DSN=postgres://postgres:p@%s:5432/postgres?sslmode=disable\n' "$pg_ip" "$pg" >"$work/driver.env")
pass

begin proof
docker run --rm --name "$driver" --cpus 4 --memory 6g --network kind --user "$(id -u):$(id -g)" \
  -v "$work:$work" -v "$evidence:$evidence" -w "$work" -e HOME=/tmp -e TMPDIR="$work/tmp" \
  -e LEGION_E2E_CAPTURE_DIR="$evidence" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
  -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_OLD_IMAGE="$old_image" --env-file "$work/driver.env" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_E2E_NATS_BIN="$work/bin/nats-server" -e LEGION_E2E_LISTENER_BIN="$work/bin/envoy-listener" -e LEGION_E2E_KUBECTL_BIN="$work/bin/kubectl" \
  -e LEGION_E2E_PREBUILT_ENVOY="$work/bin" \
  -e LEGION_STALL_RESUME_MS=7200000 -e LEGION_STALL_REMINDER_MS=7200000 \
  "$kind_busybox" sh -c 'LEGION_E2E_HOST=$(ip -4 -o addr show eth0 | awk "{print \$4}" | cut -d/ -f1) exec "$0" -test.count=1 -test.timeout=90m -test.v -test.run "^$1\$"' \
  "$work/claude-plugin-layout.test" "$test_name" 2>&1 | tee "$evidence/proof.log" || fail "proof driver failed; all reached launch verdicts remain in $evidence"
missing=$(go_tests_passed "$evidence/proof.log" "$test_name") || fail "no --- PASS line for $missing; the three-launch proof did not pass"
pass

begin broker-registrations
kind_broker_registrations ||
  fail "the broker's log could not be read, so its registrations are not counted; its log is $evidence/fake-broker.log"
registrations=$kind_broker_registration_count
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass
run_end
