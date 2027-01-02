#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
evidence=${AUTOMATIC_UPGRADE_KIND_EVIDENCE_DIR:-$(mktemp -d /tmp/legion-e2e-automatic-upgrade-kind-evidence.XXXXXXXX)}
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
upgrade_test=TestAnAutomaticUpgradeKeepsAndResumesTheTaskLive
test_name=$upgrade_test

declare -A control_step=(
  [controller-minute]=part1-the-controller-agrees-the-upgrade-minute
  [replace-unsafe]=the-task-stays-in-its-pod-on-the-first-image
  [discard-task]=the-task-resumes-in-its-session-with-its-unpushed-work
  [discard-work]=the-task-resumes-in-its-session-with-its-unpushed-work
  [discard-pushed]=the-successors-first-turn-keeps-the-task-and-pushed-work
  [old-workspace-hold]=the-due-upgrade-evicts-the-original-pod
)
declare -A control_reason=(
  [controller-minute]="a turn of the project's controller agreeing the upgrade's minute did not happen"
  [replace-unsafe]="the original issue pod is absent or changed:"
  [discard-task]="the daemon lists a different session after the upgrade:"
  [discard-work]="the resumed task's workspace does not hold unpushed work "
  [discard-pushed]="the successor's workspace does not hold pushed work "
  [old-workspace-hold]="the restored workspace hold kept the original pod "
)
usage() { echo "usage: $0 [--positive | --all-published | --test <GoTestName> [<subtest> ...] | --control <$(printf '%s|' "${!control_step[@]}" | sed 's/|$//')>]" >&2; }
runs=(positive all-published controller-minute replace-unsafe discard-task discard-work discard-pushed old-workspace-hold)
subtests=()
case "${1:-}" in
  "") ;;
  --positive) runs=(positive) ;;
  --all-published) runs=(all-published) ;;
  --test)
    if [ "$#" -lt 2 ] || [[ ! $2 =~ ^Test[[:upper:]_][[:alnum:]_]*$ ]] || [ "$2" = "$upgrade_test" ]; then
      usage
      exit 2
    fi
    test_name=$2
    subtests=("${@:3}")
    for subtest in "${subtests[@]}"; do
      if [[ ! $subtest =~ ^[[:alnum:]_-]+$ ]]; then
        usage
        exit 2
      fi
    done
    runs=("$test_name")
    if [[ $test_name == TestImageDriftRefusalKind ]]; then
      runs+=(accept-forbidden-eviction)
    fi
    ;;
  --control)
    if [ -z "${2:-}" ] || [ -z "${control_step[${2:-}]:-}" ]; then
      usage
      exit 2
    fi
    runs=("$2")
    ;;
  *)
    usage
    exit 2
    ;;
esac
fault_patch=${LEGION_E2E_FAULT_PATCH:-}
if [[ -n $fault_patch ]]; then
  if [[ $test_name == "$upgrade_test" || ! -f $fault_patch ]] || (( ${#subtests[@]} == 0 )); then
    echo "LEGION_E2E_FAULT_PATCH needs a patch file, --test <GoTestName> and the subtests it must fail; got $fault_patch" >&2
    exit 2
  fi
  fault_patch=$(realpath "$fault_patch")
  runs=(fault)
fi

cluster=legion-upgrade-$$
work=$(mktemp -d "/tmp/legion-e2e-automatic-upgrade.$$.XXXXXXXX")
pg=$cluster-pg
new_tag=legion-e2e-upgrade:$cluster
driver=
check=setup
started=$SECONDS
check_started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

cleanup() {
  local status=$? ended name
  trap '' INT TERM
  ended=$(run_status "$status")
  for name in "$pg" ${driver:+"$driver"}; do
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
  kind_sandbox_deadline 120 docker rmi "$new_tag" >/dev/null 2>&1 || true
  if ! kind_sandbox_capture 60 docker image ls -q "$new_tag" || [ -n "$kind_sandbox_captured" ]; then
    echo "image $new_tag may remain; remove it with: docker rmi $new_tag" >&2
    if run_passed "$status"; then
      check="the removal of image $new_tag"
      status=1
    fi
  fi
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
for tool in docker go git openssl jq kubectl curl zstd tar awk sha256sum sha512sum python3; do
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
image=${LEGION_E2E_IMAGE:-}
if [ -z "$image" ]; then
  kind_sandbox_worker_image "$head" >/dev/null ||
    fail "No worker image for $head. Run gh workflow run release.yaml --ref main -f source_commit=$head and wait for its test image publisher, or set LEGION_E2E_IMAGE to its image by digest."
  image=$kind_sandbox_image
fi
[[ $image == *@sha256:* ]] || fail "LEGION_E2E_IMAGE must name the worker image by digest (<image>@sha256:<64 hex>), got $image"
note "checkout $head; the image the run starts from is $image; runs: ${runs[*]}"
pass

begin build
mkdir -p "$work/bin" "$work/tmp"
nats_stamp=$("$root/packages/envoy/scripts/nats-server-stamp.sh") || fail "could not read the NATS build stamp"
mapfile -t nats_flags <<< "$nats_stamp"
# The driver needs cgo: the test binary's sqlcheck classes SQL with PostgreSQL's parser through pg_query_go.
# It runs in the worker image, whose C library must be as new as this host's.
CGO_ENABLED=1 go -C "$root/packages/daemon" test -c "${nats_flags[@]}" -tags e2e -o "$work/automatic-upgrade.test" ./internal/daemon ||
  fail "the driver did not build"
case "$test_name" in
  TestImageDriftKind|TestImageDriftNativeKind|TestImageDriftConvertedKind)
    CGO_ENABLED=0 go -C "$root/packages/envoy" build -tags testhooks -o "$work/bin/dispatch" ./cmd/dispatch ||
      fail "scratch Dispatch did not build"
    if [[ $test_name == TestImageDriftConvertedKind ]]; then
      CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/bin/cipherd" ./cmd/cipherd ||
        fail "the broker did not build"
    fi
    ;;
  TestImageDriftRefusalKind)
    control="$work/accept-forbidden-eviction"
    source_file=packages/daemon/internal/runtime/sandbox/evict.go
    control_pin=${CHECK_PROOFS_MAP_HEAD:-77c6d4c33d74cad8beeb06b8140e4faab5ee26db}
    [[ $control_pin =~ ^[a-f0-9]{40}$ ]] || fail "invalid fault commit $control_pin"
    git -C "$root" cat-file -e "$control_pin^{commit}" 2>/dev/null ||
      git -C "$root" fetch --no-tags origin "$control_pin"
    mkdir -p "$control/$(dirname "$source_file")" "$evidence/accept-forbidden-eviction"
    cp "$root/$source_file" "$control/$source_file"
    fault_patch="$evidence/accept-forbidden-eviction/fault.patch"
    git -C "$root" show "$control_pin:tests/census/infra-3570/faults/v-image-drift/9.patch" > "$fault_patch"
    git -C "$control" apply "$fault_patch" ||
      fail "the forbidden eviction fault did not apply"
    jq -n --arg source "$root/$source_file" --arg patched "$control/$source_file" \
      '{Replace: {($source): $patched}}' > "$work/accept-forbidden-eviction.json"
    CGO_ENABLED=1 go -C "$root/packages/daemon" test -c "${nats_flags[@]}" -tags e2e \
      -overlay "$work/accept-forbidden-eviction.json" -o "$work/accept-forbidden-eviction.test" ./internal/daemon ||
      fail "the forbidden eviction control did not build"
    ;;
esac
case " ${runs[*]} " in
  *" old-workspace-hold "*)
    python3 "$root/scripts/e2e/lib/automatic-upgrade-old-hold.py" "$root/packages/daemon/internal/daemon/podupdate.go" "$work" ||
      fail "could not apply the old workspace hold control"
    CGO_ENABLED=1 go -C "$root/packages/daemon" test -c "${nats_flags[@]}" -tags e2e \
      -overlay "$work/old-workspace-hold.json" -o "$work/old-workspace-hold.test" ./internal/daemon ||
      fail "the old workspace hold control did not build"
    ;;
esac
fault_binary="$work/automatic-upgrade.test"
fault_guide=
if [[ -n $fault_patch ]]; then
  fault_dir="$work/fault"
  mkdir -p "$fault_dir" "$evidence/fault"
  cp "$fault_patch" "$evidence/fault/fault.patch"
  fault_expect=$(awk 'NR == 2 && sub(/^Expect: /, "") { print }' "$fault_patch")
  [ -n "$fault_expect" ] || fail "the fault patch $fault_patch has no Expect: line on its second line"
  mapfile -t fault_files < <(git -C "$root" apply --numstat "$fault_patch" | cut -f3)
  (( ${#fault_files[@]} )) || fail "the fault patch $fault_patch changes no file"
  fault_overlay='{"Replace": {}}'
  for file in "${fault_files[@]}"; do
    case "$file" in
      packages/daemon/*.go)
        fault_overlay=$(jq -c --arg source "$root/$file" --arg patched "$fault_dir/$file" '.Replace[$source] = $patched' <<< "$fault_overlay")
        ;;
      docs/site/src/content/docs/legion/running-legion.md) fault_guide="$fault_dir/$file" ;;
      *) fail "the fault patch $fault_patch changes $file, which is neither daemon Go code nor the running Legion guide" ;;
    esac
    mkdir -p "$fault_dir/$(dirname "$file")"
    cp "$root/$file" "$fault_dir/$file"
  done
  git -C "$fault_dir" apply "$fault_patch" || fail "the fault patch $fault_patch did not apply"
  if jq -e '.Replace | length > 0' <<< "$fault_overlay" >/dev/null; then
    printf '%s\n' "$fault_overlay" > "$work/fault.json"
    fault_binary="$work/fault.test"
    CGO_ENABLED=1 go -C "$root/packages/daemon" test -c "${nats_flags[@]}" -tags e2e \
      -overlay "$work/fault.json" -o "$fault_binary" ./internal/daemon ||
      fail "the driver did not build with the fault $fault_patch"
  fi
  note "the fault $fault_patch changes ${fault_files[*]}; each of ${subtests[*]} must fail with /$fault_expect/"
fi
CGO_ENABLED=0 go -C "$root/packages/envoy" build -o "$work/bin/envoy-listener" ./cmd/listener ||
  fail "the Envoy listener did not build"
CGO_ENABLED=0 go -C "$root/packages/envoy" build "${nats_flags[@]}" -o "$work/bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets ||
  fail "fixturebuckets did not build"
CGO_ENABLED=0 build_nats_server "$root/packages/envoy" "$nats_version" "$work/bin/nats-server" ||
  fail "could not build nats-server $nats_version"
note "the driver, built with cgo, and the static listener, fixturebuckets and nats-server $nats_version in $work"
pass

begin cluster
kind_sandbox_create "$cluster" "$work"
pod_range=$(kind_k get node "$kind_node" -o jsonpath='{.spec.podCIDR}')
if [[ $test_name == TestImageDriftNativeKind ]]; then
  kind_k_within 30 label node "$kind_node" cloud.google.com/compute-class=test-microvm --overwrite ||
    fail "could not label the disposable node for the kept-volume sandbox"
fi
[ -n "$pod_range" ] || fail "the node $kind_node names no range of pod addresses"
pass

begin agent-sandbox
kind_sandbox_install_agent_sandbox "$work"
pass

if [[ $test_name == TestImageDrift*Kind || $test_name == TestInstalledEvictionAdmissionKind || $test_name == TestEngineAuthoritiesKind ]]; then
  begin eviction-admission
  extract_eviction_policy() {
    awk '
      /^[[:space:]]*```yaml$/ { block = ""; reading = 1; next }
      /^[[:space:]]*```$/ && reading {
        if (block ~ /name: legion-daemon-<PROJECT>-eviction/) {
          printf "%s", block
          found++
        }
        reading = 0
      }
      reading { sub(/^  /, ""); block = block $0 "\n" }
      END { if (found != 1) exit 1 }
    ' "$1"
  }
  guide=docs/site/src/content/docs/legion/running-legion.md
  fault_pin=529aff1306bfcd1102f4444eed3e4cea1176dece
  fault_root=tests/census/infra-3570/faults/v-engine-authorities/stays-green
  extract_eviction_policy "$root/$guide" > "$work/eviction-policy.yaml" ||
    fail "the running Legion guide did not supply exactly one eviction policy and binding"
  if [ -n "$fault_guide" ]; then
    extract_eviction_policy "$fault_guide" > "$work/eviction-policy-fault.yaml" ||
      fail "the fault $fault_patch did not leave one policy block in the guide"
    if cmp -s "$work/eviction-policy.yaml" "$work/eviction-policy-fault.yaml"; then
      fail "the fault $fault_patch did not change the extracted policy"
    fi
    mv "$work/eviction-policy-fault.yaml" "$work/eviction-policy.yaml"
    cp "$work/eviction-policy.yaml" "$evidence/fault/eviction-policy.yaml"
    note "the run installs the policy of the faulted guide"
  fi
  if [[ $test_name != TestEngineAuthoritiesKind ]]; then
    git -C "$root" cat-file -e "$fault_pin^{commit}" 2>/dev/null ||
      git -C "$root" fetch --no-tags origin "$fault_pin"
    for fault in 6.1 6.2 6.3 6.4 7; do
      fault_work="$work/policy-$fault"
      mkdir -p "$fault_work/$(dirname "$guide")"
      cp "$root/$guide" "$fault_work/$guide"
      git -C "$root" show "$fault_pin:$fault_root/$fault.diff" |
        git -C "$fault_work" apply --include="$guide" ||
        fail "the installed eviction policy fault $fault did not apply"
      extract_eviction_policy "$fault_work/$guide" > "$work/eviction-policy-$fault.yaml" ||
        fail "the installed eviction policy fault $fault did not leave one policy and binding"
      if cmp -s "$work/eviction-policy.yaml" "$work/eviction-policy-$fault.yaml"; then
        fail "the installed eviction policy fault $fault did not change the extracted policy"
      fi
      note "extracted installed eviction policy fault $fault from $fault_pin"
    done
  fi
  kind_k_within 30 apply -f - <<'EOF'
apiVersion: v1
kind: ServiceAccount
metadata: {name: image-drift-daemon, namespace: legion}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: image-drift-daemon}
rules:
- {apiGroups: [""], resources: [pods, pods/log, services], verbs: [get, list, watch]}
- {apiGroups: [""], resources: [pods/eviction], verbs: [create]}
- {apiGroups: [""], resources: [secrets], verbs: [get, create, update, patch, delete]}
- {apiGroups: [""], resources: [events], verbs: [get, list, watch, create]}
- {apiGroups: [apps], resources: [deployments], verbs: [get]}
- {apiGroups: [apiextensions.k8s.io], resources: [customresourcedefinitions], verbs: [get]}
- {apiGroups: [agents.x-k8s.io], resources: [sandboxes], verbs: [get, list, watch, create, patch, delete, deletecollection]}
- {apiGroups: [agents.x-k8s.io], resources: [sandboxes/status], verbs: [get]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata: {name: image-drift-daemon}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: image-drift-daemon}
subjects: [{kind: ServiceAccount, name: image-drift-daemon, namespace: legion}]
EOF
  (umask 077 && kind_k_within 30 -n legion create token image-drift-daemon --duration=1h > "$work/image-drift-daemon-token")
  pass
fi

begin gvisor
kind_sandbox_install_gvisor "$work"
pass

begin image
kind_sandbox_load_image "$image"
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
pass

begin upgrade-image
docker pull --quiet "$image" >/dev/null || fail "docker could not pull $image"
printf 'FROM %s\nLABEL dev.legion.e2e.automatic-upgrade=%s\n' "$image" "$cluster" |
  docker build --quiet --tag "$new_tag" - >/dev/null || fail "docker could not build $new_tag from $image"
"$kind_bin" load docker-image "$new_tag" --name "$kind_cluster" >/dev/null || fail "kind could not load $new_tag into $kind_node"
digest=$(docker exec "$kind_node" ctr -n k8s.io images ls | awk -v ref="docker.io/library/$new_tag" '$1 == ref { print $3 }') ||
  fail "could not list the images of $kind_node's containerd"
[[ $digest =~ ^sha256:[0-9a-f]{64}$ ]] || fail "the node's containerd names docker.io/library/$new_tag by \"$digest\", where one sha256 digest is wanted"
[ "$digest" != "${image##*@}" ] || fail "the image the run upgrades to has the digest of the one it starts from, $digest"
new_image=docker.io/library/legion-e2e-upgrade@$digest
docker exec "$kind_node" ctr -n k8s.io images tag "docker.io/library/$new_tag" "$new_image" >/dev/null ||
  fail "could not tag $new_image in $kind_node's containerd"
kind_sandbox_await_image "$kind_node" "$new_image" ||
  fail "the node's CRI does not resolve $new_image after 30 tries, so a pod pinned to it would pull it from a registry"
size=$(docker exec "$kind_node" crictl inspecti -o go-template --template '{{.status.size}}' "$new_image") ||
  fail "could not read the size of $new_image on $kind_node"
note "the image the run upgrades to is $new_image: the node's containerd holds it, $size bytes"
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

begin broker
if [[ $test_name == TestImageDriftConvertedKind ]]; then
  docker exec "$pg" psql -q -v ON_ERROR_STOP=1 -U postgres -c 'create database broker' ||
    fail "could not create the broker's database"
  (
    umask 077
    person=kind-proof-operator@example.com
    {
      printf 'BROKER_DATABASE_URL=postgres://postgres:p@%s:5432/broker?sslmode=disable\n' "$pg_ip"
      printf 'BROKER_EXCHANGE_ACCOUNTS=%s=KIND=%s=legion-daemon:KIND system:serviceaccount:legion:legion-worker=KIND=%s\n' \
        "$kind_broker_registrar" "$person" "$person"
    } > "$work/broker-settings.env"
  )
  kind_broker_start_cipherd "$root" "$work" "$image" "$work/bin/cipherd" "$work/broker-settings.env"
else
  kind_broker_start "$root" "$work" "$image"
fi
pass

run_driver() {
  local name=$1 control='' published=0 out status host missing binary="$work/automatic-upgrade.test"
  local selector="^$test_name\$"
  local -a proof_status
  case "$name" in
    positive) ;;
    "$test_name"|fault)
      if (( ${#subtests[@]} )); then
        local subtest_selector
        subtest_selector=$(IFS='|'; printf '%s' "${subtests[*]}")
        selector="$selector/^($subtest_selector)\$"
      fi
      if [[ $name == fault ]]; then
        control=fault
        binary=$fault_binary
      fi
      ;;
    all-published) published=1 ;;
    accept-forbidden-eviction)
      [[ $test_name == TestImageDriftRefusalKind ]] || fail "the forbidden eviction control needs its installed test"
      control=$name
      binary="$work/accept-forbidden-eviction.test"
      selector="$selector/^(same-uid|failed-read)\$"
      ;;
    old-workspace-hold) control=$name; binary="$work/old-workspace-hold.test" ;;
    *) control=$name ;;
  esac
  out=$evidence/$name
  mkdir -p "$out"
  kind_k delete sandboxes --all -n legion --wait=true --timeout=300s >/dev/null 2>&1 || true
  if [[ -n $kind_broker_exchange_token_file ]]; then
    kind_k delete pods -n legion --field-selector="metadata.name!=$kind_broker_daemon_pod" --wait=true --timeout=300s >/dev/null
    kind_k delete pvc --all -n legion --wait=true --timeout=300s >/dev/null
  else
    kind_k delete pods,pvc --all -n legion --wait=true --timeout=300s >/dev/null 2>&1 || true
  fi
  driver=$cluster-$name
  docker run -d --name "$driver" --cpus 4 --memory 6g --network kind --user "$(id -u):$(id -g)" \
    -v "$work:$work" -v "$evidence:$evidence" -w "$work" -e HOME=/tmp -e TMPDIR="$work/tmp" \
    -v "$root:$root:ro" \
    --entrypoint sleep "$image" infinity >/dev/null || fail "could not start the driver's container"
  host=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$driver")
  [ -n "$host" ] || fail "docker names no address of $driver on the kind network"
  python3 "$root/scripts/e2e/lib/docker-call.py" 30 - "setting $driver's pod route did not finish within 30 s" \
    docker run --rm --cpus 0.1 --memory 64m --user 0:0 --network "container:$driver" --cap-add NET_ADMIN "$kind_busybox" \
    ip route add "$pod_range" via "$kind_broker_node_ip" ||
    fail "could not give $driver a route to the pods' addresses, $pod_range, through $kind_node"
  (umask 077 && printf 'LEGION_E2E_SESSION_DSN=postgres://postgres:p@%s:5432/sessions?sslmode=disable\nLEGION_TEST_PG_DSN=postgres://postgres:p@%s:5432/postgres?sslmode=disable\n' "$pg_ip" "$pg" >"$work/driver.env")
  local upgrade_control=$control
  if [[ $control == accept-forbidden-eviction || $control == fault ]]; then
    upgrade_control=
  fi
  set +e
  docker exec -e LEGION_E2E_HOST="$host" -e LEGION_E2E_UPGRADE_CONTROL="$upgrade_control" \
    -e LEGION_E2E_UPGRADE_ALL_PUBLISHED="$published" \
    -e LEGION_E2E_DAEMON_LOG="$out/daemon.log" \
    -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
    -e LEGION_E2E_EVICTION_POLICY="$work/eviction-policy.yaml" -e LEGION_E2E_EVICTION_TOKEN="$work/image-drift-daemon-token" \
    -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_IMAGE_NEW="$new_image" \
    --env-file "$work/driver.env" \
    -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
    -e LEGION_E2E_NATS_BIN="$work/bin/nats-server" -e LEGION_E2E_LISTENER_BIN="$work/bin/envoy-listener" \
    -e LEGION_E2E_PREBUILT_ENVOY="$work/bin" \
    -e LEGION_E2E_REPO_ROOT="$root" \
    -e LEGION_E2E_DISPATCH_BIN="$work/bin/dispatch" \
    -e LEGION_E2E_BROKER_DISPATCH_TOKEN_FILE="$kind_broker_dispatch_token_file" \
    -e LEGION_E2E_BROKER_EXCHANGE_TOKEN_FILE="$kind_broker_exchange_token_file" \
    "$driver" "$binary" -test.count=1 -test.timeout=150m -test.v -test.run "$selector" 2>&1 |
    tee "$out/proof.log"
  proof_status=("${PIPESTATUS[@]}")
  set -e
  docker rm -f -v "$driver" >/dev/null 2>&1 || true
  driver=
  [ "${proof_status[1]}" -eq 0 ] || fail "could not write this run's driver output to $out/proof.log"
  status=${proof_status[0]}
  if [ -z "$control" ]; then
    [ "$status" -eq 0 ] || fail "the driver failed (exit $status); see $out/proof.log"
    missing=$(go_tests_passed "$out/proof.log" "$test_name") ||
      fail "the driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test; its output is in $out/proof.log"
    if [ "$test_name" != "$upgrade_test" ]; then
      note "the named test $test_name passed: $out/proof.log"
      return
    fi
    jq -e --argjson published "$published" '
      [.steps[] | select(.ok) | .name] as $steps |
      $steps == [
        "boot-on-the-image-the-run-starts-from",
        "the-task-holds-work-and-an-open-person-request",
        "the-daemon-and-worker-image-upgrade-drains-the-pod",
        "the-task-resumes-in-its-session-with-its-unpushed-work",
        "the-task-stays-in-its-pod-on-the-first-image",
        "a-start-in-a-missing-slot-makes-the-upgrade-due",
        "the-worker-exits-while-its-pod-and-task-stay",
        "the-due-upgrade-evicts-the-original-pod",
        "the-successors-first-turn-keeps-the-task-and-pushed-work",
        "no-controller-took-a-turn"
      ] and
      .allPublished == ($published == 1) and
      .originalProcess.pid > 0 and
      (.originalExited | type == "string") and
      (.evictedUID | length > 0) and
      (.successor.uid | length > 0) and
      .successor.uid != .evictedUID and
      .successorTurn > 0
    ' "$out/report.json" >/dev/null || fail "the driver's report lacks a required upgrade observation: $out/report.json"
    note "the proof passed: $out/report.json"
    return
  fi
  if [[ $control == fault ]]; then
    [[ $status == 1 ]] || fail "the fault $fault_patch exited $status, where its assertions must fail the driver with exit 1; see $out/proof.log"
    local subtest failures count
    for subtest in "${subtests[@]}"; do
      awk -v want="--- FAIL: $test_name/$subtest (" '
        { gsub(/\026/, ""); sub(/^[[:space:]]+/, "") }
        index($0, want) == 1 { found++ }
        END { exit found != 1 }
      ' "$out/proof.log" || fail "the fault $fault_patch did not fail $test_name/$subtest; see $out/proof.log"
    done
    failures=$(awk '{ gsub(/\026/, "") } /^FAIL [^[:space:]]+: / { print }' "$out/proof.log")
    count=$(printf '%s' "$failures" | awk 'END { print NR }')
    [ "$count" -eq "${#subtests[@]}" ] ||
      fail "the fault $fault_patch printed $count failed assertions for ${#subtests[@]} subtests; see $out/proof.log"
    while IFS= read -r got; do
      printf '%s\n' "$got" | grep -Eq -- "$fault_expect" ||
        fail "the fault $fault_patch failed with \"$got\", where it must fail with /$fault_expect/; see $out/proof.log"
      note "the fault failed at its named assertion: $got"
    done <<< "$failures"
    return
  fi
  if [[ $control == accept-forbidden-eviction ]]; then
    [[ $status == 1 ]] || fail "the forbidden eviction control exited $status, expected failing assertions"
    awk '
      { gsub(/\026/, ""); sub(/^[[:space:]]+/, "") }
      /^--- FAIL: TestImageDriftRefusalKind\/same-uid \(/ { same++ }
      /^--- FAIL: TestImageDriftRefusalKind\/failed-read \(/ { unread++ }
      /accepted a refused eviction without proof:/ { assertions++ }
      /^FAIL$/ { terminal++ }
      END { exit !(same == 1 && unread == 1 && assertions == 2 && terminal == 1) }
    ' "$out/proof.log" || fail "the forbidden eviction control did not fail both intended assertions; see $out/proof.log"
    note "both installed cases caught the forbidden eviction fault: $out/proof.log"
    return
  fi
  local want=${control_step[$control]} reason=${control_reason[$control]} got
  got=$(awk '/^FAIL / { print; exit }' "$out/proof.log")
  [ "$status" -ne 0 ] || fail "the control $control ran to a pass, where it must fail at $want"
  [[ "$got" == "FAIL $want: $reason"* ]] ||
    fail "the control $control failed with ${got:-no driver failure line}, where it must fail at $want with \"$reason\"; see $out/proof.log"
  case "$control" in
    replace-unsafe)
      grep -q '^   the control deleted the draining pod ' "$out/proof.log" ||
        fail "the replace-unsafe control did not delete the original pod; see $out/proof.log"
      ;;
    discard-task)
      grep -q '^   the operator asked for a fresh session, leaving session ' "$out/proof.log" ||
        fail "the discard-task control did not observe a fresh session; see $out/proof.log"
      ;;
    discard-work)
      grep -q '^   the control abandoned the local commit ' "$out/proof.log" ||
        fail "the discard-work control did not abandon the commit; see $out/proof.log"
      ;;
    discard-pushed)
      grep -q '^   the control abandoned pushed commit .* in the successor$' "$out/proof.log" ||
        fail "the discard-pushed control did not abandon the pushed commit in the successor; see $out/proof.log"
      ;;
    old-workspace-hold)
      grep -q '^   the old workspace reader found unpublished commit .* after the original process exited$' "$out/proof.log" ||
        fail "the old workspace hold control did not read unpublished work after process exit; see $out/proof.log"
      ;;
  esac
  note "the control $control failed as expected: $got"
}

for name in "${runs[@]}"; do
  begin "run-$name"
  run_driver "$name"
  pass
done

begin broker-registrations
if [[ $test_name == TestEngineAuthoritiesKind ]] && (( ${#subtests[@]} )) &&
  ! printf '%s\n' "${subtests[@]}" | grep -qvxE 'cold-cache|absent-target'; then
  note "the runs of ${subtests[*]} start no worker pod, so the broker records no pod session"
else
  kind_broker_registrations ||
    fail "the broker's log could not be read, so its registrations are not counted; its log is $evidence/fake-broker.log"
  registrations=$kind_broker_registration_count
  [ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/fake-broker.log"
  note "the broker wrote $registrations registrations of pods' sessions"
fi
pass
run_end
