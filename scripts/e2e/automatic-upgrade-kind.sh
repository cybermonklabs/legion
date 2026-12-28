#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${AUTOMATIC_UPGRADE_KIND_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-automatic-upgrade-evidence.XXXXXXXX")}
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
test_name=TestAnAutomaticUpgradeKeepsAndResumesTheTaskLive
declare -A control_failure=(
  [close-guard]='close-the-child-pod: the closed child pod'
  [release-read]='release-the-project: daemon pod exec'
  [dry-run-stops]='dry-run-the-project-release: dry run stopped a role'
  [replacement-read-logs-only]='replace-the-dirty-pod: daemon pod exec'
  [replacement-helper-read-logs-only]='replace-the-dirty-pod: daemon sent checkout-read frame workspace-work'
  [replacement-dirty-old-hold]='replace-the-dirty-pod: the old checkout-dependent hold kept'
  [replacement-stale-uid]='replace-the-stale-pod: the stale replacement deleted the newer pod'
  [replacement-ignore-active-turn]='replace-the-turn-pod: Kubernetes removed pod'
  [replacement-ignore-background-writer]='replace-the-background-pod: Kubernetes removed pod'
  [replacement-treat-nonbreaking-drift-as-due]='ordinary-image-drift-keeps-the-pod: ordinary image drift replaced healthy pod'
  [replacement-unpushed-old-hold]='replace-the-due-pod: the old unpushed-work hold kept'
  [replacement-waits-for-the-controller]='replace-the-due-pod: a replacement pod on the new image did not happen'
  [replacement-loses-the-task]="resume-the-task-in-the-new-pod: the implementer's first turn in the replacement pod with no prompt did not happen"
  [replacement-loses-the-session]="resume-the-task-in-the-new-pod: the implementer's"
  [replacement-loses-the-pushed-work]="resume-the-task-in-the-new-pod: the replacement pod's workspace does not hold the pushed commit"
)
positive=(published dirty unpushed ordinary stale turn background due)
controls=(replacement-read-logs-only replacement-helper-read-logs-only replacement-dirty-old-hold replacement-stale-uid
  replacement-ignore-active-turn replacement-ignore-background-writer replacement-treat-nonbreaking-drift-as-due
  close-guard release-read dry-run-stops
  replacement-unpushed-old-hold replacement-waits-for-the-controller replacement-loses-the-task replacement-loses-the-session
  replacement-loses-the-pushed-work)
driver_faults=(replacement-loses-the-pushed-work)
usage() { printf 'usage: %s [--positive | --case {%s} | --control {%s}]\n' "$0" "${positive[*]}" "${controls[*]}" >&2; }
runs=("${controls[@]}" "${positive[@]}")
case $# in
  0) ;;
  1) [[ $1 == --positive ]] || { usage; exit 2; }; runs=("${positive[@]}") ;;
  2)
    if [[ $1 == --control && -n ${control_failure[$2]:-} ]]; then
      runs=("$2")
    elif [[ $1 == --case ]] && [[ " ${positive[*]} " == *" $2 "* ]]; then
      runs=("$2")
    else
      usage
      exit 2
    fi
    ;;
  *) usage; exit 2 ;;
esac

cluster=legion-upgrade-$$
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-automatic-upgrade.$$.XXXXXXXX")
runtime_tmp=${LEGION_E2E_UPGRADE_TMPDIR:-$work/tmp}
pg=$cluster-pg
new_tag=legion-e2e-upgrade:$cluster
first_tag=legion-e2e-first:$cluster
first_ctr=$cluster-first
new_ctr=$cluster-upgrade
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
  rm -rf "$work"
  run_verdict "$status" \
    "automatic upgrade kind e2e (${runs[*]}): PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "automatic upgrade kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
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
note "checkout $head; the run starts from $base_image with this checkout's legion, pi-envoy, pi-legion, claude-envoy and codex-envoy in it; runs: ${runs[*]}"
[[ -z $(git -C "$root" status --porcelain --untracked-files=no) ]] ||
  fail "the tracked source differs from the recorded head $head"
pass

begin build
mkdir -p "$work/bin" "$work/tmp"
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
kind_sandbox_create "$cluster" "$work"
kind_sandbox_route_pods
pod_range=$(kind_k get node "$kind_node" -o jsonpath='{.spec.podCIDR}')
[ -n "$pod_range" ] || fail "the node $kind_node names no range of pod addresses"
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
for package in pi-envoy pi-legion; do
  mkdir -p "$plugins/$package"
  tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" "$package" "$plugins/pack/$package") || fail "$package did not pack"
  tar xzf "$tarball" -C "$plugins/$package" --strip-components=1 || fail "could not unpack $tarball"
done
(cd "$root/packages/claude-envoy" && "$pinned_bun" scripts/build.ts --out "$plugins/claude-envoy") >"$plugins/claude-envoy-build.log" 2>&1 ||
  fail "the Claude Envoy plugin did not build; see $plugins/claude-envoy-build.log"
(cd "$root/packages/claude-envoy" && "$pinned_bun" scripts/build.ts --codex-out "$plugins/codex-envoy" --dist "$plugins/claude-envoy/dist") >"$plugins/codex-envoy-build.log" 2>&1 ||
  fail "the Codex Envoy plugin did not build; see $plugins/codex-envoy-build.log"
chmod -R go-w,a+rX "$plugins/pi-envoy" "$plugins/pi-legion" "$plugins/claude-envoy" "$plugins/codex-envoy"
mkdir -p "$plugins/bin"
CGO_ENABLED=0 go -C "$root/packages/daemon" build -o "$plugins/bin/legion" ./cmd/legion || fail "the first image's legion did not build from $root"
chmod 0755 "$plugins/bin/legion"
docker create --name "$first_ctr" --user 0 --entrypoint rm "$base_image" -rf /opt/legion/pi-envoy /opt/legion/pi-legion /opt/legion/claude-envoy /opt/legion/codex-envoy >/dev/null ||
  fail "could not create $first_ctr from $base_image"
docker start -a "$first_ctr" >/dev/null || fail "could not clear the plugins of $base_image"
tar -C "$plugins" --owner=0 --group=0 -c pi-envoy pi-legion claude-envoy codex-envoy bin/legion | docker cp -a - "$first_ctr:/opt/legion/" >/dev/null ||
  fail "could not copy this checkout's plugins into $first_ctr"
docker commit \
  --change "USER $(docker image inspect -f '{{.Config.User}}' "$base_image")" \
  --change "ENTRYPOINT $(docker image inspect -f '{{json .Config.Entrypoint}}' "$base_image")" \
  --change "CMD []" "$first_ctr" "$first_tag" >/dev/null || fail "could not commit $first_tag"
kind_load_local "$first_tag" legion-e2e-first
image=$loaded
note "the image the run starts from is $image: $base_image with this checkout's legion ($("$plugins/bin/legion" version 2>/dev/null || echo 'version unread')), pi-envoy $(jq -r .version "$plugins/pi-envoy/package.json"), pi-legion $(jq -r .version "$plugins/pi-legion/package.json") of contract $(jq -r .legion.daemonApiVersion "$plugins/pi-legion/package.json"), claude-envoy of contract $(jq -r .legion.daemonApiVersion "$plugins/claude-envoy/package.json") and codex-envoy"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

begin broker
kind_broker_start "$root" "$work" "$image"
pass

begin upgrade-image
docker create --name "$new_ctr" "$first_tag" >/dev/null || fail "could not create $new_ctr from $first_tag"
docker commit --change "LABEL dev.legion.e2e.automatic-upgrade=$cluster" "$new_ctr" "$new_tag" >/dev/null ||
  fail "docker could not commit $new_tag from $first_tag"
kind_load_local "$new_tag" legion-e2e-upgrade
new_image=$loaded
[ "${new_image##*@}" != "${image##*@}" ] || fail "the image the run upgrades to has the digest of the one it starts from, ${image##*@}"
note "the image the run upgrades to is $new_image"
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

driver_reaches_pods() {
  local dns_ip reached=
  kind_k -n kube-system wait --for=condition=Ready pod -l k8s-app=kube-dns --timeout=120s >/dev/null ||
    fail "the cluster's CoreDNS pods are not ready within 120s"
  dns_ip=$(kind_k -n kube-system get pods -l k8s-app=kube-dns -o jsonpath='{.items[*].status.podIP}') ||
    fail "could not list the cluster's CoreDNS pods"
  dns_ip=${dns_ip%% *}
  [ -n "$dns_ip" ] || fail "the cluster names no address of a CoreDNS pod"
  for _ in 1 2 3; do
    if docker exec "$driver" curl -fsS --noproxy '*' -m 5 -o /dev/null "http://$dns_ip:8181/ready"; then
      reached=1
      break
    fi
    sleep 2
  done
  [ -n "$reached" ] ||
    fail "$driver does not reach CoreDNS's /ready at its pod address $dns_ip:8181, so the daemon in it cannot read a repository cache's /healthz at its pod's address"
  note "$driver reaches CoreDNS's /ready at its pod address $dns_ip:8181"
}

build_driver() {
  local name=$1 arm=$2 source=$root patch
  if [[ -n ${control_failure[$name]:-} && " ${driver_faults[*]} " != *" $name "* ]]; then
    source=$work/source-$arm
    patch=$root/scripts/e2e/automatic-upgrade-kind/controls/$name.patch
    mkdir "$source"
    git -C "$root" archive "$head" go.work go.work.sum packages tools |
      tar -xf - -C "$source" || fail "could not extract the exact source for $name"
    { git -C "$source" apply --check "$patch" && git -C "$source" apply "$patch"; } ||
      fail "the production patch $patch did not apply"
  fi
  CGO_ENABLED=0 go -C "$source/packages/daemon" test -c -tags e2e -o "$work/automatic-upgrade.test" ./internal/daemon ||
    fail "the driver did not build from $source"
  CGO_ENABLED=0 go -C "$source/packages/daemon" build -o "$work/bin/legion" ./cmd/legion ||
    fail "the release CLI did not build from $source"
}

run_driver() {
  local name=$1 arm=${2:-$1} fixture=$1 outcome=${4:-} out host want
  local -a statuses
  case "$name" in
    replacement-stale-uid) fixture=stale ;;
    replacement-ignore-active-turn) fixture=turn ;;
    replacement-ignore-background-writer) fixture=background ;;
    replacement-treat-nonbreaking-drift-as-due) fixture=ordinary ;;
    replacement-read-logs-only|replacement-helper-read-logs-only|replacement-dirty-old-hold|close-guard|release-read|dry-run-stops)
      fixture=dirty ;;
    replacement-unpushed-old-hold|replacement-waits-for-the-controller|replacement-loses-the-task|replacement-loses-the-session|replacement-loses-the-pushed-work)
      fixture=due ;;
  esac
  fixture=${3:-$fixture}
  out=$evidence/$arm
  mkdir "$out" || fail "use a new evidence directory: $out already exists or cannot be created"
  build_driver "$name" "$arm"
  kind_k delete sandboxes --all -n legion --wait=true --timeout=300s >/dev/null 2>&1 || true
  kind_k delete pods,pvc --all -n legion --wait=true --timeout=300s >/dev/null 2>&1 || true
  driver=$cluster-$arm
  local mount_tmp=()
  if [[ $runtime_tmp != "$work/tmp" ]]; then
    mount_tmp=(-v "$runtime_tmp:$runtime_tmp")
  fi
  docker run -d --name "$driver" --cpus 4 --memory 6g --network kind --user "$(id -u):$(id -g)" \
    -v "$work:$work" -v "$evidence:$evidence" "${mount_tmp[@]}" -w "$work" -e HOME="$runtime_tmp" -e TMPDIR="$runtime_tmp" \
    --entrypoint sleep "$first_tag" infinity >/dev/null || fail "could not start the driver's container"
  host=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$driver")
  [ -n "$host" ] || fail "docker names no address of $driver on the kind network"
  docker run --rm --cpus 0.1 --memory 64m --user 0:0 --network "container:$driver" --cap-add NET_ADMIN "$kind_busybox" \
    ip route add "$pod_range" via "$kind_broker_node_ip" ||
    fail "could not give $driver a route to the pods' addresses, $pod_range, through $kind_node"
  driver_reaches_pods
  (umask 077 && printf 'LEGION_E2E_SESSION_DSN=postgres://postgres:p@%s:5432/sessions?sslmode=disable\nLEGION_TEST_PG_DSN=postgres://postgres:p@%s:5432/postgres?sslmode=disable\n' "$pg_ip" "$pg" >"$work/driver.env")
  set +e
  docker exec -e LEGION_E2E_HOST="$host" \
    -e LEGION_E2E_DAEMON_LOG="$out/daemon.log" -e LEGION_E2E_UPGRADE_CLI="$work/bin/legion" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_UPGRADE_CASE="$fixture" -e LEGION_E2E_UPGRADE_FAULT="$name" \
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_IMAGE_NEW="$new_image" \
    --env-file "$work/driver.env" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    -e LEGION_E2E_NATS_BIN="$work/bin/nats-server" -e LEGION_E2E_LISTENER_BIN="$work/bin/envoy-listener" \
    -e LEGION_E2E_PREBUILT_ENVOY="$work/bin" \
    "$driver" "$work/automatic-upgrade.test" -test.count=1 -test.timeout=45m -test.v -test.run "^$test_name\$" 2>&1 |
    tee "$out/proof.log"
  statuses=("${PIPESTATUS[@]}")
  set -e
  docker rm -f -v "$driver" >/dev/null 2>&1 || true
  driver=
  [[ ${statuses[1]} -eq 0 ]] || fail "could not retain the proof log at $out/proof.log"
  if [[ -z ${control_failure[$name]:-} || $outcome == pass ]]; then
    [[ ${statuses[0]} -eq 0 ]] || fail "the driver failed (exit ${statuses[0]}); see $out/proof.log and $out/report.json"
    missing=$(go_tests_passed "$out/proof.log" "$test_name") ||
      fail "the driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test; its output is in $out/proof.log"
    note "the proof passed: $out/report.json"
    return
  fi
  want=${control_failure[$name]}
  [[ ${statuses[0]} -ne 0 ]] || fail "the control $name passed, but must fail at $want"
  local first
  first=$(grep -m 1 '^FAIL ' "$out/proof.log" || true)
  [[ $first == "FAIL $want"* ]] ||
    fail "the control $name failed first at \"${first:-no step}\", where it must fail at $want; see $out/proof.log"
  local marker
  case "$name" in
    replacement-read-logs-only|replacement-helper-read-logs-only|replacement-dirty-old-hold|replacement-unpushed-old-hold) marker="control $name reached its guard" ;;
    close-guard) marker='control close-guard is waiting for a confirmation' ;;
    release-read) marker='control release-read completed git status' ;;
    dry-run-stops) marker='control dry-run-stops stopped a live claim' ;;
    replacement-waits-for-the-controller) marker="control $name holds the replacement until the project controller schedules it" ;;
    replacement-loses-the-task) marker="control $name dropped the task the round cut off" ;;
    replacement-loses-the-session) marker="control $name drops the session the round's replacement cut off" ;;
    *) marker= ;;
  esac
  if [[ -n $marker ]]; then
    grep -qF "\"msg\":\"$marker\"" "$out/boot-2/daemon.log" ||
      fail "the patched production code did not report: $marker"
  fi
  if [[ " ${driver_faults[*]} " == *" $name "* ]]; then
    awk -v mark="   control $name: " 'index($0, mark) == 1 { found = 1; exit } /^FAIL / { exit } END { exit !found }' "$out/proof.log" ||
      fail "the control $name failed at $want before the driver printed its fault (a \"control $name:\" line); see $out/proof.log"
  fi
  note "the control $name failed at $want"
}

for name in "${runs[@]}"; do
  begin "run-$name"
  if [[ $name == replacement-dirty-old-hold ]]; then
    run_driver "$name" "$name-published" published pass
  fi
  if [[ $name == replacement-unpushed-old-hold ]]; then
    run_driver "$name" "$name-all-pushed" due-pushed pass
  fi
  run_driver "$name"
  pass
done

begin broker-registrations
registrations=$(kind_broker_registrations)
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass
run_end
