#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${POD_LIFECYCLE_KIND_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-pod-lifecycle-evidence.XXXXXXXX")}
mkdir -p "$evidence"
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

pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11
nats_version=v2.15.4
test_name=TestThePodLifecycleKeepsReleasesAndRecoversLive
declare -A control_failure=(
  [restore-restamps-turn]="restart-keeps-the-pod-and-turn: the restarted daemon's hold"
  [restore-read]='restart-keeps-the-pod-and-turn: the API server audited'
  [restore-helper-read]='restart-keeps-the-pod-and-turn: daemon sent checkout-read frame workspace-work'
  [treat-nonbreaking-drift-as-due]='image-change-keeps-the-pod: ordinary image drift replaced healthy pod'
  [close-guard]='close-the-dirty-child: the closed child pod to disappear'
  [close-read]='close-the-dirty-child: the API server audited'
  [close-helper-read]='close-the-dirty-child: daemon sent checkout-read frame workspace-work'
  [release-without-operator]='an-unauthorized-caller-cannot-release: an unauthorized caller started a release'
  [dry-run-stops]='dry-run-the-project-release: dry run stopped a role'
  [dry-run-read]='dry-run-the-project-release: the API server audited'
  [dry-run-helper-read]='dry-run-the-project-release: daemon sent checkout-read frame workspace-work'
  [release-read]='release-holds-for-the-running-turn: the API server audited'
  [release-helper-read]='release-holds-for-the-running-turn: daemon sent checkout-read frame workspace-work'
  [release-ignores-active-turn]='release-holds-for-the-running-turn: the release acted while the running turn ran'
  [release-ignores-its-bound]='the-release-acts-at-its-bound: the release to stop the role at its bound'
  [release-skips-delete]='the-release-acts-at-its-bound: the released pod'
  [release-ignores-background-writer]='release-holds-for-the-background-writer: the release acted while the background writer ran'
  [release-stale-uid]="the-release-settles-acts-by-exact-pod-uid: the release's settle took the stale pod UID"
  [release-not-resumed]='boot-continues-the-release-once: the release to finish after the restart'
  [release-resumed-twice]='boot-continues-the-release-once: the release finished more than once'
  [recovery-read]='boot-continues-the-release-once: the API server audited'
  [recovery-helper-read]='boot-continues-the-release-once: daemon sent checkout-read frame workspace-work'
  [release-settles-uncertain]='release-leaves-a-pod-whose-act-it-cannot-settle: the release deleted the pod over an act it could not settle'
  [pod-round-no-precondition]="a-round-eviction-ends-only-the-pod-it-judged: the start's replacement took the newer pod"
  [controller-death-releases]="a-controller-start-replaces-only-the-controller-pod-it-judged: UNKNOWN: the death of the controller's process took its pod"
)
declare -A control_marker=(
  [controller-death-releases]="e2e control: the death of the controller's process releases its claim"
  [restore-restamps-turn]='control restore-restamps-turn restamped the restored turn'
  [close-guard]='control close-guard is waiting for a confirmation'
  [release-read]='control release-read completed git status'
  [dry-run-stops]='control dry-run-stops stopped a live claim'
  [release-ignores-active-turn]='control release-ignores-active-turn found the pod quiet without reading its turns'
  [release-ignores-background-writer]='control release-ignores-background-writer found the pod quiet without reading its background work'
  [release-skips-delete]='control release-skips-delete recorded the pod deleted without deleting it'
  [release-not-resumed]='control release-not-resumed left the active release unresumed'
  [release-resumed-twice]='control release-resumed-twice continued the active release a second time'
  [release-settles-uncertain]='control release-settles-uncertain settled an act it cannot read'
)
for name in restore-read restore-helper-read close-read close-helper-read dry-run-read dry-run-helper-read release-helper-read recovery-read recovery-helper-read; do
  control_marker[$name]="control $name read the workspace"
done
declare -A control_patch=(
  [close-guard]=automatic-upgrade-kind/controls/close-guard.patch
  [release-read]=automatic-upgrade-kind/controls/release-read.patch
  [dry-run-stops]=automatic-upgrade-kind/controls/dry-run-stops.patch
  [treat-nonbreaking-drift-as-due]=automatic-upgrade-kind/controls/replacement-treat-nonbreaking-drift-as-due.patch
)
arms=(lifecycle background writer-ends recovery unknown-outcome act-completion act-boot act-forced act-stopped act-forced-own act-listed-held)
starts=(start-turn start-writer start-stale start-lost-answer start-lost-answer-no-sweep start-unbound-launcher
  start-unbound-launcher-idle start-stale-unbound start-stale-unbound-idle start-lost-answer-unbound start-lost-answer-unbound-idle
  start-lost-answer-no-sweep-unbound start-lost-answer-no-sweep-unbound-idle start-stale-unbound-controller
  start-stale-unbound-controller-idle pod-round pod-round-idle)
moves=(move-stream-reachable move-stream-disconnected move-stream-idle move-daemon-reachable move-daemon-disconnected move-daemon-idle
  move-envoy-reachable move-envoy-disconnected move-envoy-idle move-nats-reachable move-nats-disconnected move-nats-idle)
controls=(restore-restamps-turn restore-read restore-helper-read treat-nonbreaking-drift-as-due close-guard close-read close-helper-read
  release-without-operator dry-run-stops dry-run-read dry-run-helper-read release-read release-helper-read release-ignores-active-turn
  release-ignores-its-bound release-skips-delete release-ignores-background-writer release-stale-uid release-not-resumed
  release-resumed-twice recovery-read recovery-helper-read release-settles-uncertain pod-round-no-precondition controller-death-releases)
usage() {
  printf 'usage: %s [--arms | --starts | --moves | --controls | --arm {%s} | --control {%s}]...\n' "$0" "${arms[*]} ${starts[*]} ${moves[*]}" "${controls[*]}" >&2
}
runs=()
if [ $# -eq 0 ]; then
  runs=("${arms[@]}" "${controls[@]}" "${starts[@]}" "${moves[@]}")
fi
while [ $# -gt 0 ]; do
  case $1 in
    --arms) runs+=("${arms[@]}"); shift ;;
    --starts) runs+=("${starts[@]}"); shift ;;
    --moves) runs+=("${moves[@]}"); shift ;;
    --controls) runs+=("${controls[@]}"); shift ;;
    --arm)
      [[ $# -ge 2 && " ${arms[*]} ${starts[*]} ${moves[*]} " == *" $2 "* ]] || { usage; exit 2; }
      runs+=("$2"); shift 2 ;;
    --control)
      [[ $# -ge 2 && -n ${control_failure[$2]:-} ]] || { usage; exit 2; }
      runs+=("$2"); shift 2 ;;
    *) usage; exit 2 ;;
  esac
done

cluster=legion-podlife-$$
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-pod-lifecycle.$$.XXXXXXXX")
runtime_tmp=${LEGION_E2E_PODLIFE_TMPDIR:-$work/tmp}
pg=$cluster-pg
new_tag=legion-e2e-podlife-second:$cluster
first_tag=legion-e2e-podlife-first:$cluster
first_ctr=$cluster-first
new_ctr=$cluster-second
driver=
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

cleanup() {
  local status=$?
  docker rm -f -v "$pg" "$first_ctr" "$new_ctr" ${driver:+"$driver"} >/dev/null 2>&1 || true
  kind_broker_logs "$evidence/fake-broker.log"
  kind_sandbox_teardown "$(run_status "$status")" "$evidence"
  docker rmi "$new_tag" "$first_tag" >/dev/null 2>&1 || true
  if [ -s "$work/audit/audit.log" ]; then
    zstd -q -T2 -o "$evidence/audit.log.zst" "$work/audit/audit.log" || echo "   could not keep the API server's audit log" >&2
  fi
  rm -rf "$work"
  run_verdict "$status" \
    "pod lifecycle kind e2e (${runs[*]}): PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "pod lifecycle kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the binaries it builds are amd64; this host is $(uname -m)"
for tool in docker go git bun openssl jq kubectl curl zstd tar awk sha256sum sha512sum; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names $kind_bin, which is not on PATH"
else
  kind_sandbox_install_kind "$work"
fi
note "kind $("$kind_bin" version)${kind_node_image:+, node image $kind_node_image}"
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
head=$(git -C "$root" rev-parse HEAD) || fail "git rev-parse HEAD failed in $root"
base_image=${LEGION_E2E_IMAGE:-ghcr.io/cybermonklabs/legion-worker@sha256:5a0c3c1f4b0cf218c23452217aa26adb45e48e039d1c6244c42688a34591ff6c}
[[ $base_image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>), got $base_image"
bun_pin=$(<"$root/.bun-version")
if [ "$(bun --version)" = "$bun_pin" ]; then
  pinned_bun=$(command -v bun)
else
  pinned_bun=$(mise where "bun@$bun_pin" 2>/dev/null)/bin/bun
  [ -x "$pinned_bun" ] || fail "bun on PATH is $(bun --version) and mise has no bun@$bun_pin, the pin of .bun-version that the Claude Envoy plugin's build requires"
fi
note "checkout $head; the run starts from $base_image with this checkout's pi-legion, pi-envoy and claude-envoy in it; runs: ${runs[*]}"
[[ -z $(git -C "$root" status --porcelain --untracked-files=no) ]] ||
  fail "the tracked source differs from the recorded head $head"
pass

begin build
mkdir -p "$work/bin" "$work/tmp" "$work/audit"
[[ $runtime_tmp == /* && -d $runtime_tmp ]] || fail "the rig's temporary directory must be an existing absolute path: $runtime_tmp"
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener ||
  fail "the Envoy listener did not build"
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "fixturebuckets did not build"
CGO_ENABLED=0 build_nats_server "$root/packages/envoy" "$nats_version" "$work/bin/nats-server" ||
  fail "could not build nats-server $nats_version"
note "static listener, fixturebuckets and nats-server $nats_version in $work"
pass

begin cluster
cat >"$work/audit/policy.yaml" <<'EOF'
apiVersion: audit.k8s.io/v1
kind: Policy
omitStages: [RequestReceived]
rules:
EOF
if [ "${POD_LIFECYCLE_KIND_AUDIT_SANDBOXES:-}" = 1 ]; then
  cat >>"$work/audit/policy.yaml" <<'EOF'
  - level: RequestResponse
    resources:
      - group: agents.x-k8s.io
        resources: [sandboxes, sandboxes/status]
EOF
fi
cat >>"$work/audit/policy.yaml" <<'EOF'
  - level: Metadata
    resources:
      - group: ""
        resources: [pods/exec, pods/attach, pods/portforward, pods/log]
  - level: Metadata
    userGroups: ["system:serviceaccounts:legion"]
  - level: Metadata
    verbs: [create, update, patch, delete, deletecollection]
    resources:
      - group: ""
        resources: [pods, persistentvolumeclaims]
      - group: agents.x-k8s.io
        resources: [sandboxes]
  - level: None
EOF
: >"$work/audit/audit.log"
chmod 0777 "$work/audit"
chmod 0644 "$work/audit/audit.log" "$work/audit/policy.yaml"
kind_sandbox_create "$cluster" "$work" "" "$work/audit"
kind_sandbox_route_pods
pass

begin agent-sandbox
kind_sandbox_install_agent_sandbox "$work"
pass

begin gvisor
kind_sandbox_install_gvisor "$work"
pass

kind_load_local() {
  local tag=$1 repository=$2 digest size ref
  "$kind_bin" load docker-image "$tag" --name "$kind_cluster" >/dev/null || fail "kind could not load $tag into $kind_node"
  digest=$(docker exec "$kind_node" ctr -n k8s.io images ls | awk -v ref="docker.io/library/$tag" '$1 == ref { print $3 }') ||
    fail "could not list the images of $kind_node's containerd"
  [[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || fail "the node's containerd names docker.io/library/$tag by \"$digest\", where one sha256 digest is wanted"
  ref=docker.io/library/$repository@$digest
  docker exec "$kind_node" ctr -n k8s.io images tag "docker.io/library/$tag" "$ref" >/dev/null ||
    fail "could not tag $ref in $kind_node's containerd"
  for _ in $(seq 1 30); do
    docker exec "$kind_node" crictl inspecti "$ref" >/dev/null 2>&1 && break
    sleep 1
  done
  size=$(docker exec "$kind_node" crictl inspecti -o go-template --template '{{.status.size}}' "$ref") ||
    fail "the node's CRI does not resolve $ref within 30s, so a pod pinned to it would pull it from a registry"
  note "the node's containerd holds $ref, $size bytes"
  loaded=$ref
}

begin image
docker pull --quiet "$base_image" >/dev/null || fail "docker could not pull $base_image"
(cd "$root" && bun install --frozen-lockfile --ignore-scripts) >"$work/first-image-bun-install.log" 2>&1 ||
  fail "bun install failed; see $work/first-image-bun-install.log"
plugins=$work/first-image
mkdir -p "$plugins/pi-legion" "$plugins/pi-envoy"
tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" pi-legion "$plugins/pack") || fail "pi-legion did not pack"
tar xzf "$tarball" -C "$plugins/pi-legion" --strip-components=1 || fail "could not unpack $tarball"
tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$plugins/pack-envoy") || fail "pi-envoy did not pack"
tar xzf "$tarball" -C "$plugins/pi-envoy" --strip-components=1 || fail "could not unpack $tarball"
(cd "$root/packages/claude-envoy" && "$pinned_bun" scripts/build.ts --out "$plugins/claude-envoy") >"$plugins/claude-envoy-build.log" 2>&1 ||
  fail "the Claude Envoy plugin did not build; see $plugins/claude-envoy-build.log"
mkdir -p "$plugins/bin"
for command in legion legiond legion-harness legion-toolwrap; do
  CGO_ENABLED=0 go -C "$root/packages/daemon" build -o "$plugins/bin/$command" "./cmd/$command" || fail "$command did not build"
done
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$plugins/bin/agent-secrets" ./cmd/cipher || fail "agent-secrets did not build"
CGO_ENABLED=0 go -C "$root/tools" build -o "$plugins/bin/legion-carry" ./moves/cmd/legion-carry || fail "legion-carry did not build"
chmod -R go-w "$plugins/pi-legion" "$plugins/pi-envoy" "$plugins/claude-envoy" "$plugins/bin"
docker create --name "$first_ctr" --user 0 --entrypoint rm "$base_image" -rf /opt/legion/pi-legion /opt/legion/pi-envoy /opt/legion/claude-envoy >/dev/null ||
  fail "could not create $first_ctr from $base_image"
docker start -a "$first_ctr" >/dev/null || fail "could not clear the plugins of $base_image"
tar -C "$plugins" --owner=0 --group=0 -c pi-legion pi-envoy claude-envoy bin | docker cp -a - "$first_ctr:/opt/legion/" >/dev/null ||
  fail "could not copy this checkout's plugins and commands into $first_ctr"
docker commit \
  --change "USER $(docker image inspect -f '{{.Config.User}}' "$base_image")" \
  --change "ENTRYPOINT $(docker image inspect -f '{{json .Config.Entrypoint}}' "$base_image")" \
  --change "CMD []" "$first_ctr" "$first_tag" >/dev/null || fail "could not commit $first_tag"
kind_load_local "$first_tag" legion-e2e-podlife-first
image=$loaded
note "the image the run starts from is $image: $base_image with pi-legion $(jq -r .version "$plugins/pi-legion/package.json") of contract $(jq -r .legion.daemonApiVersion "$plugins/pi-legion/package.json"), pi-envoy $(jq -r .version "$plugins/pi-envoy/package.json"), claude-envoy of contract $(jq -r .legion.daemonApiVersion "$plugins/claude-envoy/package.json") and the commands of /opt/legion/bin that the worker image builds from Go, all built from this checkout"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

begin broker
kind_broker_start "$root" "$work" "$image"
pass

begin second-image
docker create --name "$new_ctr" "$first_tag" >/dev/null || fail "could not create $new_ctr from $first_tag"
docker commit --change "LABEL dev.legion.e2e.pod-lifecycle=$cluster" "$new_ctr" "$new_tag" >/dev/null ||
  fail "docker could not commit $new_tag from $first_tag"
kind_load_local "$new_tag" legion-e2e-podlife-second
new_image=$loaded
[ "${new_image##*@}" != "${image##*@}" ] || fail "the image the restart is configured with has the digest of the one the run starts from, ${image##*@}"
note "the image the restart is configured with is $new_image"
pass

begin store
docker run -d --name "$pg" --cpus 2 --memory 2g --shm-size 1g --network kind --tmpfs /var/lib/postgresql -e POSTGRES_PASSWORD=p "$pg_image" >/dev/null
for _ in $(seq 1 60); do
  docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1 && break
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null || fail "Postgres $pg did not accept TCP connections within 60s"
docker exec "$pg" psql -q -U postgres -c 'create database sessions' || fail "could not create the pods' session database in $pg"
pg_ip=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$pg")
[ -n "$pg_ip" ] || fail "docker names no address of $pg on the kind network"
note "Postgres $pg at $pg_ip on the kind network: the daemon's store by its name, the pods' session database by its address"
pass

build_driver() {
  local name=$1 source=$work/source patch
  rm -rf "$source"
  mkdir "$source"
  git -C "$root" archive "$head" go.work go.work.sum packages tools |
    tar -xf - -C "$source" || fail "could not extract the exact source for $name"
  patch=
  if [[ -n ${control_failure[$name]:-} ]]; then
    patch=$root/scripts/e2e/${control_patch[$name]:-pod-lifecycle-kind/controls/$name.patch}
  else
    local case=${name%-idle}
    case=${case%-unbound}
    if [[ -f $root/scripts/e2e/pod-lifecycle-kind/cases/$case.patch ]]; then
      patch=$root/scripts/e2e/pod-lifecycle-kind/cases/$case.patch
    fi
  fi
  if [[ -n $patch ]] && { ! git -C "$source" apply --check "$patch" || ! git -C "$source" apply "$patch"; }; then
    fail "the production patch $patch did not apply"
  fi
  CGO_ENABLED=0 go -C "$source/packages/daemon" test -c -tags e2e -o "$work/pod-lifecycle.test" ./internal/daemon ||
    fail "the driver did not build from $source"
  CGO_ENABLED=0 go -C "$source/packages/daemon" build -o "$work/bin/legion" ./cmd/legion ||
    fail "the release CLI did not build from $source"
}

run_driver() {
  local name=$1 arm=$1 fault='' out host want marker
  local -a statuses
  if [[ -n ${control_failure[$name]:-} ]]; then
    arm='' fault=$name
  fi
  out=$evidence/$name
  mkdir "$out" || fail "use a new evidence directory: $out already exists or cannot be created"
  build_driver "$name"
  kind_k delete sandboxes --all -n legion --wait=true --timeout=300s >/dev/null 2>&1 || true
  kind_k delete pods,pvc --all -n legion --wait=true --timeout=300s >/dev/null 2>&1 || true
  driver=$cluster-$name
  local mount_tmp=()
  if [[ $runtime_tmp != "$work/tmp" ]]; then
    mount_tmp=(-v "$runtime_tmp:$runtime_tmp")
  fi
  docker run -d --name "$driver" --cpus 4 --memory 6g --network kind --user "$(id -u):$(id -g)" \
    -v "$work:$work" -v "$evidence:$evidence" "${mount_tmp[@]}" -w "$work" -e HOME="$runtime_tmp" -e TMPDIR="$runtime_tmp" \
    --entrypoint sleep "$first_tag" infinity >/dev/null || fail "could not start the driver's container"
  host=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$driver")
  [ -n "$host" ] || fail "docker names no address of $driver on the kind network"
  (umask 077 && printf 'LEGION_E2E_SESSION_DSN=postgres://postgres:p@%s:5432/sessions?sslmode=disable\nLEGION_TEST_PG_DSN=postgres://postgres:p@%s:5432/postgres?sslmode=disable\n' "$pg_ip" "$pg" >"$work/driver.env")
  set +e
  docker exec -e LEGION_E2E_HOST="$host" \
    -e LEGION_E2E_DAEMON_LOG="$out/daemon.log" -e LEGION_E2E_UPGRADE_CLI="$work/bin/legion" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_PODLIFE_ARM="$arm" -e LEGION_E2E_UPGRADE_FAULT="$fault" \
    -e LEGION_E2E_PODLIFE_AUDIT_LOG="$work/audit/audit.log" \
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_IMAGE_NEW="$new_image" \
    --env-file "$work/driver.env" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    -e LEGION_E2E_NATS_BIN="$work/bin/nats-server" -e LEGION_E2E_LISTENER_BIN="$work/bin/envoy-listener" \
    -e LEGION_E2E_PREBUILT_ENVOY="$work/bin" \
    "$driver" "$work/pod-lifecycle.test" -test.count=1 -test.timeout=75m -test.v -test.run "^$test_name\$" 2>&1 |
    tee "$out/proof.log"
  statuses=("${PIPESTATUS[@]}")
  set -e
  docker rm -f -v "$driver" >/dev/null 2>&1 || true
  driver=
  [[ ${statuses[1]} -eq 0 ]] || fail "could not retain the proof log at $out/proof.log"
  if [[ -n $arm ]]; then
    [[ ${statuses[0]} -eq 0 ]] || fail "the driver failed (exit ${statuses[0]}); see $out/proof.log and $out/report.json"
    missing=$(go_tests_passed "$out/proof.log" "$test_name") ||
      fail "the driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test; its output is in $out/proof.log"
    note "the $arm arm passed: $out/report.json, $out/pod-lifecycle.json"
    return
  fi
  want=${control_failure[$name]}
  [[ ${statuses[0]} -ne 0 ]] || fail "the control $name passed, but must fail at $want"
  grep -qF "FAIL $want" "$out/proof.log" ||
    fail "the control $name did not fail at $want; see $out/proof.log"
  marker=${control_marker[$name]:-}
  if [[ -n $marker ]]; then
    grep -qF "\"msg\":\"$marker\"" "$out"/boot-*/daemon.log ||
      fail "the patched production code did not report: $marker"
  fi
  note "the control $name failed at $want"
}

for name in "${runs[@]}"; do
  begin "run-$name"
  run_driver "$name"
  pass
done

begin broker-registrations
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass
run_end
