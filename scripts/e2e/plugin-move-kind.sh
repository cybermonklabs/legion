#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${PLUGIN_MOVE_KIND_EVIDENCE_DIR:-$(mktemp -d /tmp/legion-e2e-plugin-move-kind-evidence.XXXXXXXX)}
mkdir -p "$evidence"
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
test_name=TestAPluginMoveKeepsEveryRoleLive
pod_image=ghcr.io/cybermonklabs/legion-worker@sha256:fd062c351f3c21ff68c2343643a739089efe5e5e79e7049dc11d3055c25e633e
old_image=ghcr.io/cybermonklabs/legion-worker@sha256:e5f0bdc4fde886ccd209e92d9241b291690a175de47dd61bb486579dbfdaffa9
listener_commit=c8b54faa8f3395bf3909ef7961bb483f5ee7b6e3
legion_sum=3e0de0bc91fdd535a7258dfe1599260fa1963ad742107b72d26ee9606b8b7175
unchanged_sum=12c64a7a52b16706fa268f2fa23c5eeba12de70ede7e43f43d8523486a9509e4
envoy_sum=ec99b6bb4efa319be217b5fb80cd626852f991f669c5caf47a2d45e8dc013960

runs=(positive)

cluster=legion-move-$$
work=$(mktemp -d "/tmp/legion-e2e-automatic-upgrade.$$.XXXXXXXX")
pg=$cluster-pg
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
  docker rm -f -v "$pg" ${driver:+"$driver"} >/dev/null 2>&1 || true
  kind_broker_logs "$evidence/fake-broker.log"
  kind_sandbox_teardown "$(run_status "$status")" "$evidence"
  rm -rf "$work"
  run_verdict "$status" \
    "plugin move kind e2e (${runs[*]}): PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "plugin move kind e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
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
image=$(kind_sandbox_worker_image 36a6f185ae2401f37c5f786e51b1c72ae6b0e4c1) || fail "the image of the tested program is gone"
if [ -z "$image" ]; then
  image=$(kind_sandbox_worker_image "$head") ||
    fail "ghcr.io/cybermonklabs/legion-worker has no sha-${head:0:12}, the worker image of $head; run worker-image.yaml at that commit first (gh workflow run worker-image.yaml --repo cybermonklabs/legion --ref <branch>), or name an image in LEGION_E2E_IMAGE"
fi
[[ $image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>), got $image"
note "checkout $head; the pods start on $pod_image, the old program comes from $old_image, the new one from $image"
pass

begin build
mkdir -p "$work/bin" "$work/tmp"
CGO_ENABLED=0 go -C "$root/packages/daemon" test -c -tags e2e -o "$work/automatic-upgrade.test" ./internal/daemon ||
  fail "the driver did not build"
git -C "$root" fetch --quiet --depth 1 origin "$listener_commit" || fail "could not fetch the listener's commit $listener_commit"
git -C "$root" worktree add --quiet --detach "$work/listener" "$listener_commit" || fail "could not check out $listener_commit"
CGO_ENABLED=0 go -C "$work/listener/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener ||
  fail "the Envoy listener did not build"
CGO_ENABLED=0 go -C "$work/listener/packages/envoy" build -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "fixturebuckets did not build"
CGO_ENABLED=0 build_nats_server "$root/packages/envoy" "$nats_version" "$work/bin/nats-server" ||
  fail "could not build nats-server $nats_version"
note "static driver, listener, fixturebuckets and nats-server $nats_version in $work"
pass

begin cluster
kind_sandbox_create "$cluster" "$work"
pass

begin agent-sandbox
kind_sandbox_install_agent_sandbox "$work"
pass

begin gvisor
kind_sandbox_install_gvisor "$work"
pass

begin image
kind_sandbox_load_image "$pod_image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

begin broker
kind_broker_start "$root" "$work" "$pod_image"
pass

begin programs
docker pull --quiet "$image" >/dev/null || fail "docker could not pull $image"
docker pull --quiet "$old_image" >/dev/null || fail "docker could not pull $old_image"
for which in old new; do
  from=$image
  [ "$which" = new ] || from=$old_image
  path=$(docker run --rm --entrypoint sh "$from" -c 'readlink -f "$(command -v legion)"') || fail "$from holds no legion"
  copy=$(docker create "$from")
  docker cp "$copy:$path" "$work/bin/legion-$which" >/dev/null || fail "could not copy $path from $from"
  docker rm "$copy" >/dev/null
  chmod 0755 "$work/bin/legion-$which"
  note "the $which program is $path of $from: $(sha256sum "$work/bin/legion-$which" | cut -c1-16), $("$work/bin/legion-$which" --version 2>&1 | head -n 1), $(docker inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$from")"
done
docker rmi "$old_image" >/dev/null 2>&1 || true
df -h / | tail -n 1
pass

begin plugin-files
files=$work/files
mkdir -p "$files" "$work/pack"
contents() { (d=$(mktemp -d "$work/pack/XXXXXX") && tar -xzf "$1" -C "$d" && cd "$d" && find . -type f | LC_ALL=C sort | xargs sha256sum | sha256sum | cut -d' ' -f1); }
pack() {
  local name=$1 version=$2
  (
    cd "$root"
    VERSION=$version .github/scripts/release-$name-version.sh
    .github/scripts/release-$name-extensions.sh
    .github/scripts/release-$name-manifest-repository.sh
    cd "packages/$name"
    rm -f ./*.tgz
    bun pm pack
  ) >"$evidence/pack-$name.log" 2>&1 || fail "could not pack $name; see $evidence/pack-$name.log"
  cp "$root/packages/$name"/*.tgz "$files/$name.tgz"
}
strip() {
  local d
  d=$(mktemp -d "$work/pack/XXXXXX")
  tar -xzf "$1" -C "$d"
  jq 'del(.dependencies, .bundledDependencies)' "$d/package/package.json" >"$d/m.json" && mv "$d/m.json" "$d/package/package.json"
  tar --sort=name --owner=0 --group=0 --numeric-owner --mtime='1985-10-26 08:15:00Z' -C "$d" -cf - package | gzip -n -9 >"$2"
}
pack pi-envoy 29.1.1
pack pi-legion 31.1.1
mv "$files/pi-legion.tgz" "$files/unchanged-pi-legion.tgz"
strip "$files/unchanged-pi-legion.tgz" "$files/pi-legion.tgz"
curl -fsSL -o "$work/pack/npm.tgz" https://registry.npmjs.org/@sjawhar/pi-legion/-/pi-legion-31.1.0.tgz || fail "npm did not give pi-legion 31.1.0"
strip "$work/pack/npm.tgz" "$files/wrong-pi-legion.tgz"
[ "$(contents "$files/pi-legion.tgz")" = "$legion_sum" ] || fail "pi-legion's contents are $(contents "$files/pi-legion.tgz"), not INFRA-7177's $legion_sum"
[ "$(contents "$files/unchanged-pi-legion.tgz")" = "$unchanged_sum" ] || fail "the unchanged pi-legion's contents are $(contents "$files/unchanged-pi-legion.tgz"), not $unchanged_sum"
[ "$(contents "$files/pi-envoy.tgz")" = "$envoy_sum" ] || fail "pi-envoy's contents are $(contents "$files/pi-envoy.tgz"), not INFRA-7177's $envoy_sum"
note "the plugin files hold INFRA-7177's contents: pi-legion $legion_sum, pi-envoy $envoy_sum; $(sha256sum "$files/pi-legion.tgz" | cut -c1-64) is pi-legion's file here"
rm -rf "$work/pack"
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

run_driver() {
  local name=$1 out status host
  out=$evidence/$name
  mkdir -p "$out"
  driver=$cluster-$name
  docker run -d --name "$driver" --cpus 4 --memory 6g --network kind --user "$(id -u):$(id -g)" --add-host api.github.com:127.0.0.1 \
    -v "$work:$work" -v "$evidence:$evidence" -w "$work" -e HOME=/tmp -e TMPDIR="$work/tmp" \
    --entrypoint sleep "$image" infinity >/dev/null || fail "could not start the driver's container"
  host=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$driver")
  [ -n "$host" ] || fail "docker names no address of $driver on the kind network"
  (umask 077 && printf 'LEGION_E2E_SESSION_DSN=postgres://postgres:p@%s:5432/sessions?sslmode=disable\nLEGION_TEST_PG_DSN=postgres://postgres:p@%s:5432/postgres?sslmode=disable\n' "$pg_ip" "$pg" >"$work/driver.env")
  set +e
  docker exec -e LEGION_E2E_HOST="$host" \
    -e LEGION_E2E_DAEMON_LOG="$out/daemon.log" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_IMAGE="$pod_image" -e LEGION_E2E_IMAGE_NEW="$image" \
    -e LEGION_E2E_OLD_PROGRAM="$work/bin/legion-old" -e LEGION_E2E_NEW_PROGRAM="$work/bin/legion-new" -e LEGION_E2E_PLUGIN_FILES="$files" \
    --env-file "$work/driver.env" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    -e LEGION_E2E_NATS_BIN="$work/bin/nats-server" -e LEGION_E2E_LISTENER_BIN="$work/bin/envoy-listener" \
    -e LEGION_E2E_PREBUILT_ENVOY="$work/bin" \
    "$driver" "$work/automatic-upgrade.test" -test.count=1 -test.timeout=235m -test.v -test.run "^$test_name\$" 2>&1 |
    tee "$out/proof.log"
  status=${PIPESTATUS[0]}
  set -e
  kind_k -n legion get pods,sandboxes -o wide >"$out/pods-at-the-end.txt" 2>&1 || true
  docker rm -f -v "$driver" >/dev/null 2>&1 || true
  driver=
  [ "$status" -eq 0 ] || fail "the driver failed (exit $status); its FAIL lines are in $out/proof.log"
  missing=$(go_tests_passed "$out/proof.log" "$test_name") || fail "the driver printed no --- PASS line for $missing"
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
