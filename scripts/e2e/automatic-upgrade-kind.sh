#!/usr/bin/env bash
# The automatic upgrade proof on kind, in the c-sandbox arm set of INFRA-9487 Task E (verification v27):
# controls K-C1..K-C5 first, then the subjects K-S1..K-S3 (one dirty run) and K-S4 (stale).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)

pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11
nats_version=v2.15.4
test_name=TestAnAutomaticUpgradeKeepsAndResumesTheTaskLive
default_base_image=ghcr.io/cybermonklabs/legion-worker@sha256:b201109fddf91b5e260ebbcd92ad7edb18408c139a7358a9815b5d640f85adb7
# The first FAIL line each control must print.
declare -A control_failure=(
  [replacement-dirty-old-hold]='replace-the-dirty-pod: the old checkout-dependent hold kept'
  [fixture-reachable-parent]='prepare-the-first-pod: the checkout parent'
  [close-guard]='close-the-child-pod: the closed child pod'
  [release-read]='release-the-project: daemon pod exec'
  [replacement-stale-uid]='replace-the-stale-pod: the stale replacement deleted the newer pod'
)
# The message the patched production code must log in boot-2/daemon.log.
declare -A control_marker=(
  [replacement-dirty-old-hold]='control replacement-dirty-old-hold reached its guard'
  [close-guard]='control close-guard is waiting for a confirmation'
  [release-read]='control release-read completed git status'
)
declare -A control_fixture=(
  [replacement-dirty-old-hold]=dirty [fixture-reachable-parent]=dirty-reachable [close-guard]=dirty
  [release-read]=dirty [replacement-stale-uid]=stale
)
declare -A arm_label=(
  [replacement-dirty-old-hold]=K-C1 [fixture-reachable-parent]=K-C2 [close-guard]=K-C3 [release-read]=K-C4
  [replacement-stale-uid]=K-C5 [dirty]=K-S1..K-S3 [stale]=K-S4
)
controls=(replacement-dirty-old-hold fixture-reachable-parent close-guard release-read replacement-stale-uid)
# Controls that patch production code (controls/<name>.patch); fixture-reachable-parent is a driver fixture fault.
patched=(replacement-dirty-old-hold close-guard release-read replacement-stale-uid)
positive=(dirty stale)
usage() {
  printf 'usage: %s [--positive | --case {%s} | --control {%s} | --build <new dir>]\n' "$0" "${positive[*]}" "${controls[*]}" >&2
  printf 'AUTOMATIC_UPGRADE_KIND_PREBUILT=<dir from --build> runs without Go builds; LEGION_E2E_IMAGE names the base worker image by digest.\n' >&2
}
runs=("${controls[@]}" "${positive[@]}")
build_only=
case $# in
  0) ;;
  1) [[ $1 == --positive ]] || { usage; exit 2; }; runs=("${positive[@]}") ;;
  2)
    if [[ $1 == --control && -n ${control_failure[$2]:-} ]]; then
      runs=("$2")
    elif [[ $1 == --case ]] && [[ " ${positive[*]} " == *" $2 "* ]]; then
      runs=("$2")
    elif [[ $1 == --build ]]; then
      build_only=$2
    else
      usage
      exit 2
    fi
    ;;
  *) usage; exit 2 ;;
esac

check=setup
started=$SECONDS
check_started=$SECONDS
begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

head=$(git -C "$root" rev-parse HEAD) || { echo "git rev-parse HEAD failed in $root" >&2; exit 1; }

# build_all OUT: every Go binary and plugin the run needs, built from this checkout at HEAD, into OUT:
# bin/ (listener, fixturebuckets, nats-server), first-image/ (plugins and legion for the first image),
# arms/<base|patched control>/ (the driver test binary and the release CLI).
build_all() {
  local out=$1 arm source patch nats_stamp bun_pin pinned_bun package tarball
  local -a nats_flags
  [[ -z $(git -C "$root" status --porcelain --untracked-files=no) ]] ||
    fail "the tracked source differs from the recorded head $head"
  mkdir -p "$out/bin" "$out/arms" "$out/first-image/bin"
  nats_stamp=$("$root/packages/envoy/scripts/nats-server-stamp.sh") || fail "could not read the NATS build stamp"
  mapfile -t nats_flags <<< "$nats_stamp"
  CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$out/bin/envoy-listener" ./cmd/listener ||
    fail "the Envoy listener did not build"
  CGO_ENABLED=0 go -C "$root/packages/envoy" build "${nats_flags[@]}" -o "$out/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
    fail "fixturebuckets did not build"
  CGO_ENABLED=0 build_nats_server "$root/packages/envoy" "$nats_version" "$out/bin/nats-server" ||
    fail "could not build nats-server $nats_version"
  bun_pin=$(<"$root/.bun-version")
  if [ "$(bun --version)" = "$bun_pin" ]; then
    pinned_bun=$(command -v bun)
  else
    pinned_bun=$(mise where "bun@$bun_pin" 2>/dev/null)/bin/bun
    [ -x "$pinned_bun" ] || fail "bun on PATH is $(bun --version) and mise has no bun@$bun_pin, the pin of .bun-version that the Claude Envoy plugin's build requires"
  fi
  (cd "$root" && bun install --frozen-lockfile --ignore-scripts) >"$out/first-image-bun-install.log" 2>&1 ||
    fail "bun install failed; see $out/first-image-bun-install.log"
  for package in pi-envoy pi-legion; do
    mkdir -p "$out/first-image/$package"
    tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" "$package" "$out/pack/$package") || fail "$package did not pack"
    tar xzf "$tarball" -C "$out/first-image/$package" --strip-components=1 || fail "could not unpack $tarball"
  done
  rm -rf "$out/pack"
  (cd "$root/packages/claude-envoy" && "$pinned_bun" scripts/build.ts --out "$out/first-image/claude-envoy") >"$out/claude-envoy-build.log" 2>&1 ||
    fail "the Claude Envoy plugin did not build; see $out/claude-envoy-build.log"
  (cd "$root/packages/claude-envoy" && "$pinned_bun" scripts/build.ts --codex-out "$out/first-image/codex-envoy" --dist "$out/first-image/claude-envoy/dist") >"$out/codex-envoy-build.log" 2>&1 ||
    fail "the Codex Envoy plugin did not build; see $out/codex-envoy-build.log"
  chmod -R go-w,a+rX "$out/first-image"
  CGO_ENABLED=0 go -C "$root/packages/daemon" build -o "$out/first-image/bin/legion" ./cmd/legion ||
    fail "the first image's legion did not build from $root"
  chmod 0755 "$out/first-image/bin/legion"
  for arm in base "${patched[@]}"; do
    source=$root
    if [ "$arm" != base ]; then
      source=$out/source-$arm
      patch=$root/scripts/e2e/automatic-upgrade-kind/controls/$arm.patch
      mkdir "$source"
      git -C "$root" archive "$head" go.work go.work.sum packages tools | tar -xf - -C "$source" ||
        fail "could not extract the exact source for $arm"
      { git -C "$source" apply --check "$patch" && git -C "$source" apply "$patch"; } ||
        fail "the production patch $patch did not apply"
    fi
    mkdir -p "$out/arms/$arm"
    # The driver needs cgo: the test binary's sqlcheck classes SQL with PostgreSQL's parser through pg_query_go.
    # It runs in the worker image, whose C library must be as new as this host's.
    CGO_ENABLED=1 go -C "$source/packages/daemon" test -c "${nats_flags[@]}" -tags e2e -o "$out/arms/$arm/automatic-upgrade.test" ./internal/daemon ||
      fail "the driver did not build from $source"
    CGO_ENABLED=0 go -C "$source/packages/daemon" build -o "$out/arms/$arm/legion" ./cmd/legion ||
      fail "the release CLI did not build from $source"
    [ "$arm" = base ] || rm -rf "$source"
  done
  printf '%s\n' "$head" >"$out/HEAD"
}

if [ -n "$build_only" ]; then
  # shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
  . "$root/scripts/e2e/lib/nats-server.sh"
  [ ! -e "$build_only" ] || { echo "use a new build directory: $build_only exists" >&2; exit 2; }
  begin build
  for tool in go git bun tar; do command -v "$tool" >/dev/null || fail "$tool is not on PATH"; done
  build_all "$build_only"
  note "binaries of $head in $build_only"
  pass
  exit 0
fi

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

cluster=legion-upgrade-$$
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-automatic-upgrade.$$.XXXXXXXX")
pg=$cluster-pg
new_tag=legion-e2e-upgrade:$cluster
first_tag=legion-e2e-first:$cluster
first_ctr=$cluster-first
new_ctr=$cluster-upgrade
driver=
failed_arms=()
prebuilt=${AUTOMATIC_UPGRADE_KIND_PREBUILT:-}

cleanup() {
  local status=$? ended name tag
  trap '' INT TERM
  ended=$(run_status "$status")
  for name in "$pg" "$first_ctr" "$new_ctr" ${driver:+"$driver"}; do
    if ! kind_sandbox_remove_container "$name" && run_passed "$status"; then
      check="the removal of container $name"
      status=1
    fi
  done
  kind_broker_logs "$evidence/fake-broker.log"
  if ! kind_sandbox_teardown "$ended" "$evidence" && run_passed "$status"; then
    check="the teardown of kind cluster $kind_cluster"
    status=1
  fi
  for tag in "$new_tag" "$first_tag"; do
    kind_sandbox_deadline 120 docker rmi "$tag" >/dev/null 2>&1 || true
    if ! kind_sandbox_capture 60 docker image ls -q "$tag" || [ -n "$kind_sandbox_captured" ]; then
      echo "image $tag may remain; remove it with: docker rmi $tag" >&2
      if run_passed "$status"; then
        check="the removal of image $tag"
        status=1
      fi
    fi
  done
  if ! rm -rf -- "$work" && run_passed "$status"; then
    check="the removal of the work directory $work"
    status=1
  fi
  run_verdict "$status" \
    "automatic upgrade kind e2e (${runs[*]}): PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "automatic upgrade kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

begin prerequisites
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the binaries it builds are amd64; this host is $(uname -m)"
for tool in docker git openssl jq kubectl curl zstd tar awk sha256sum sha512sum python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
if [ -n "${LEGION_E2E_KIND:-}" ]; then
  command -v "$kind_bin" >/dev/null || fail "LEGION_E2E_KIND names $kind_bin, which is not on PATH"
else
  kind_sandbox_install_kind "$work"
fi
note "kind $("$kind_bin" version)${kind_node_image:+, node image $kind_node_image}"
[[ $(tar --help 2>/dev/null) == *--zstd* ]] || fail "this tar has no --zstd; install GNU tar 1.31 or later"
base_image=${LEGION_E2E_IMAGE:-$default_base_image}
[[ $base_image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>), got $base_image"
[[ -z $(git -C "$root" status --porcelain --untracked-files=no) ]] ||
  fail "the tracked source differs from the recorded head $head"
note "checkout $head; the run starts from $base_image with this checkout's legion, pi-envoy, pi-legion, claude-envoy and codex-envoy in it; runs: ${runs[*]}"
pass

begin build
mkdir -p "$work/tmp"
if [ -n "$prebuilt" ]; then
  [ "$(cat "$prebuilt/HEAD" 2>/dev/null)" = "$head" ] ||
    fail "the prebuilt binaries in $prebuilt are of $(cat "$prebuilt/HEAD" 2>/dev/null || echo 'no recorded commit'), not of $head"
  cp -a "$prebuilt/bin" "$prebuilt/arms" "$prebuilt/first-image" "$work/" || fail "could not copy the prebuilt binaries from $prebuilt"
  note "the binaries of $head from $prebuilt"
else
  command -v go >/dev/null && command -v bun >/dev/null || fail "go and bun must be on PATH to build"
  build_all "$work"
  note "the driver and release CLI of each arm (base ${patched[*]}), built with cgo, and the static listener, fixturebuckets and nats-server $nats_version in $work"
fi
for arm in base "${patched[@]}"; do
  [ -x "$work/arms/$arm/automatic-upgrade.test" ] && [ -x "$work/arms/$arm/legion" ] || fail "arm $arm has no driver or release CLI in $work/arms/$arm"
  note "arm $arm: driver sha256 $(sha256sum "$work/arms/$arm/automatic-upgrade.test" | cut -c1-16)"
done
pass

begin cluster
kind_sandbox_create "$cluster" "$work"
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
  kind_sandbox_await_image "$kind_node" "$ref" ||
    fail "the node's CRI does not resolve $ref after 30 tries, so a pod pinned to it would pull it from a registry"
  size=$(docker exec "$kind_node" crictl inspecti -o go-template --template '{{.status.size}}' "$ref") ||
    fail "could not read the size of $ref on $kind_node"
  note "the node's containerd holds $ref, $size bytes"
  loaded=$ref
}

begin image
docker image inspect "$base_image" >/dev/null 2>&1 || docker pull --quiet "$base_image" >/dev/null || fail "docker could not pull $base_image"
plugins=$work/first-image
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

# arm_end VERDICT MESSAGE: record one run in arms.tsv; a failed arm is kept and the next arm runs.
arm_end() {
  local verdict=$1 message=$2
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "${arm_label[$name]:-$name}" "$arm" "$fixture" "${control:--}" "$binaries" \
    "${statuses[0]:-}" "${statuses[1]:-}" "$((SECONDS - arm_started))" "$verdict: $message" >>"$evidence/arms.tsv"
  if [ "$verdict" = ok ]; then
    note "$message ($((SECONDS - arm_started))s)"
  else
    echo "ARM FAILED $arm: $message" >&2
    failed_arms+=("$arm")
  fi
}

# run_driver NAME [ARM [FIXTURE [pass]]]: one driver run in its own container against the shared cluster.
run_driver() {
  local name=$1 arm=${2:-$1} fixture=$1 outcome=${4:-} control='' binaries=base out host want first marker arm_started=$SECONDS
  local -a statuses=()
  [ "$name" != positive ] || fixture=dirty
  if [[ -n ${control_failure[$name]:-} ]]; then
    control=$name
    fixture=${control_fixture[$name]}
  fi
  fixture=${3:-$fixture}
  [[ " ${patched[*]:-} " != *" $name "* ]] || binaries=$name
  out=$evidence/$arm
  mkdir -p "$out"
  kind_k delete sandboxes --all -n legion --wait=true --timeout=300s >/dev/null 2>&1 || true
  kind_k delete pods,pvc --all -n legion --wait=true --timeout=300s >/dev/null 2>&1 || true
  driver=$cluster-$arm
  docker run -d --name "$driver" --cpus 4 --memory 6g --network kind --user "$(id -u):$(id -g)" \
    -v "$work:$work" -v "$evidence:$evidence" -w "$work" -e HOME="$work/tmp" -e TMPDIR="$work/tmp" \
    --entrypoint sleep "${first_tag:-$image}" infinity >/dev/null || fail "could not start the driver's container"
  host=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$driver")
  [ -n "$host" ] || fail "docker names no address of $driver on the kind network"
  python3 "$root/scripts/e2e/lib/docker-call.py" 30 - "setting $driver's pod route did not finish within 30 s" \
    docker run --rm --cpus 0.1 --memory 64m --user 0:0 --network "container:$driver" --cap-add NET_ADMIN "$kind_busybox" \
    ip route add "$pod_range" via "$kind_broker_node_ip" ||
    fail "could not give $driver a route to the pods' addresses, $pod_range, through $kind_node"
  (umask 077 && printf 'LEGION_E2E_SESSION_DSN=postgres://postgres:p@%s:5432/sessions?sslmode=disable\nLEGION_TEST_PG_DSN=postgres://postgres:p@%s:5432/postgres?sslmode=disable\n' "$pg_ip" "$pg" >"$work/driver.env")
  note "arm ${arm_label[$name]:-$name} ($arm): fixture $fixture, control ${control:-none}, binaries $binaries, source $head"
  set +e
  docker exec -e LEGION_E2E_HOST="$host" \
    -e LEGION_E2E_DAEMON_LOG="$out/daemon.log" -e LEGION_E2E_UPGRADE_CLI="$work/arms/$binaries/legion" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_UPGRADE_CASE="$fixture" -e LEGION_E2E_UPGRADE_FAULT="$control" \
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_IMAGE_NEW="$new_image" \
    --env-file "$work/driver.env" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    -e LEGION_E2E_NATS_BIN="$work/bin/nats-server" -e LEGION_E2E_LISTENER_BIN="$work/bin/envoy-listener" \
    -e LEGION_E2E_PREBUILT_ENVOY="$work/bin" \
    "$driver" "$work/arms/$binaries/automatic-upgrade.test" -test.count=1 -test.timeout=45m -test.v -test.run "^$test_name\$" 2>&1 |
    tee "$out/proof.log"
  statuses=("${PIPESTATUS[@]}")
  set -e
  docker rm -f -v "$driver" >/dev/null 2>&1 || true
  driver=
  [[ ${statuses[1]} -eq 0 ]] || fail "could not retain the proof log at $out/proof.log"
  if [[ -z $control || $outcome == pass ]]; then
    if [[ ${statuses[0]} -ne 0 ]]; then
      arm_end failed "the driver failed (exit ${statuses[0]}) at \"$(grep -m 1 '^FAIL ' "$out/proof.log" || echo 'no FAIL line')\"; see $out/proof.log"
      return 0
    fi
    if ! missing=$(go_tests_passed "$out/proof.log" "$test_name"); then
      arm_end failed "the driver printed no --- PASS line for $missing; see $out/proof.log"
      return 0
    fi
    if [[ -n $control ]]; then
      marker="control $control admitted a clean checkout whose work is all on a remote"
      if ! grep -qF "\"msg\":\"$marker\"" "$out/boot-2/daemon.log"; then
        arm_end failed "the patched guard never ran on the $fixture pod: no \"$marker\" in $out/boot-2/daemon.log"
        return 0
      fi
    fi
    arm_end ok "the proof passed: $out/report.json"
    return 0
  fi
  want=${control_failure[$name]}
  first=$(grep -m 1 '^FAIL ' "$out/proof.log" || true)
  if [[ ${statuses[0]} -eq 0 ]]; then
    arm_end failed "the control $name passed, but must fail at $want"
  elif [[ $first != "FAIL $want"* ]]; then
    arm_end failed "the control $name failed first at \"${first:-no step}\", where it must fail at $want"
  elif marker=${control_marker[$name]:-} && [[ -n $marker ]] && ! grep -qF "\"msg\":\"$marker\"" "$out/boot-2/daemon.log"; then
    arm_end failed "the patched production code did not report: $marker"
  else
    arm_end ok "the control $name failed as intended: $first"
  fi
}

printf 'arm\trun\tfixture\tcontrol\tbinaries\tdriver-exit\ttee-exit\tseconds\tverdict\n' >"$evidence/arms.tsv"
for name in "${runs[@]}"; do
  begin "run-$name"
  if [[ $name == replacement-dirty-old-hold ]]; then
    # The same patched guard on a clean, fully pushed pod must let the replacement through.
    run_driver "$name" "$name-published" published pass
  fi
  run_driver "$name"
  pass
done

begin arms
[ "${#failed_arms[@]}" -eq 0 ] || fail "arms failed: ${failed_arms[*]}; see $evidence/arms.tsv"
pass

begin broker-registrations
kind_broker_registrations ||
  fail "the broker's log could not be read, so its registrations are not counted; its log is $evidence/fake-broker.log"
registrations=$kind_broker_registration_count
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
pass
run_end
