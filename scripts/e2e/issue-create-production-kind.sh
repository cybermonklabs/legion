#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)

note() { printf '  %s\n' "$*"; }
fail() { printf '%s\n' "$*" >&2; exit 1; }
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"
scope=false
case "${1:-}" in
  '') ;;
  --scope) scope=true; shift ;;
  *) echo 'usage: issue-create-production-kind.sh [--scope]' >&2; exit 2 ;;
esac
[ "$#" -eq 0 ] || exit 2
[ "$(uname -m)" = x86_64 ] || fail "the proof runs on amd64 (x86_64) only, since the gVisor release it installs and the binaries it builds are amd64; this host is $(uname -m)"
for tool in docker go git kubectl curl jq bun openssl zstd tar; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[ -d "$root/node_modules" ] ||
  fail "$root/node_modules is missing; run \`bun install --frozen-lockfile\` at the checkout's root first: the proof's live rig packs the panes' plugins from this checkout, after the cluster and the image load"
kubectl_bin=$(readlink -f "$(command -v kubectl)") || fail "kubectl is not on PATH"
docker run --rm --network none --cpus 1 --memory 256m -v "$kubectl_bin:/kubectl:ro" "$kind_busybox" /kubectl version --client=true >/dev/null ||
  fail "the host's kubectl, $kubectl_bin, does not run in a container: the proof mounts it into its driver's container, so put a static kubectl binary first in PATH, not a version manager's shim"
head=$(git -C "$root" rev-parse HEAD) || fail "cannot read the proof checkout's commit"
image=${LEGION_E2E_IMAGE:-}
local_image=${LEGION_E2E_LOCAL_IMAGE:-}
if [ -n "$local_image" ]; then
  [ -z "$image" ] || fail 'set only one of LEGION_E2E_LOCAL_IMAGE and LEGION_E2E_IMAGE'
  [[ $local_image == *":$head" ]] || fail 'the local worker image tag must end with the full checkout commit'
  image=$local_image
  local_image_info=$(docker image inspect "$image") || fail 'cannot inspect the local worker image'
  image_id=$(jq -er 'if length == 1 then .[0].Id | select(test("^sha256:[0-9a-f]{64}$")) else empty end' <<<"$local_image_info") ||
    fail 'the local worker image has no single image ID'
  jq -e --arg head "$head" '.[0].Config.Labels["org.opencontainers.image.revision"] == $head' <<<"$local_image_info" >/dev/null ||
    fail "the local worker image's source revision does not match $head"
  version=$(docker run --rm --network none --entrypoint /opt/legion/bin/legion "$image_id" version) ||
    fail 'the local worker image could not report its Legion version'
  [[ ${version%%$'\n'*} =~ ^legion\ [^[:space:]]+\ commit\ $head$ ]] ||
    fail "the local worker image's Legion binary does not match $head"
else
  if [ -z "$image" ]; then
    kind_sandbox_worker_image "$head" >/dev/null ||
      fail "No worker image for $head. Set LEGION_E2E_IMAGE to an exact-source registry digest or LEGION_E2E_LOCAL_IMAGE to a locally built worker tagged with $head."
    image=$kind_sandbox_image
  fi
  [[ $image == *@sha256:* ]] || { echo 'the head worker image must be named by digest' >&2; exit 2; }
fi
driver_image=${image_id:-$image}
control_commit=54ed7d627a989ab343bead5a5b2dc527861b2267
project=ICPROBE
person=kind-proof-operator@example.com
control_namespace=legion-control
controller_pod=legion-$(tr '[:upper:]' '[:lower:]' <<<"$project" | tr -cd 'a-z0-9')-controller
kind_broker_pod_namespaces="legion $control_namespace"
if [ "$scope" = true ]; then kind_broker_pod_namespaces+=" legion-other"; fi
base=${RUNNER_TEMP:-${XDG_RUNTIME_DIR:-$HOME/.cache}}
mkdir -p "$base"
work=$(mktemp -d "$base/issue-create-production.XXXXXXXX")
evidence=${ISSUE_CREATE_PRODUCTION_EVIDENCE_DIR:-$(mktemp -d "$base/issue-create-production-evidence.XXXXXXXX")}
mkdir -p "$evidence" "$work/tmp" "$work/storage" "$work/bin"
pg="issue-create-production-pg-$$"
cleanup() {
  local status=$? kept=0
  trap '' INT TERM
  if [ "$status" -ne 0 ] && [ -n "$kind_cluster" ]; then
    for ns in $kind_broker_pod_namespaces; do
      kind_k_within 300 -n "$ns" logs --all-containers --prefix --tail=-1 -l legion.dev/project \
        >"$evidence/pod-logs-$ns.txt" 2>&1 || echo "could not read all pod logs of $ns" >&2
    done
  fi
  kind_broker_logs "$evidence/broker.log"
  kind_sandbox_teardown "$status" "$evidence" || kept=1
  if [ -n "$kind_cluster" ]; then kind_sandbox_remove_container "$kind_cluster-driver" || kept=1; fi
  kind_sandbox_remove_container "$pg" || kept=1
  if kind_sandbox_deadline 600 docker run --rm --name "$pg-cleanup" --network none --cpus 1 --memory 256m --user 0:0 -v "$work:$work" "$kind_busybox" \
      chown -R "$(id -u):$(id -g)" "$work" &&
      chmod -R u+rwX "$work" && rm -rf "$work"; then
    :
  else
    kind_sandbox_remove_container "$pg-cleanup" || true
    echo "could not remove the run's work directory $work" >&2
    kept=1
  fi
  [ "$kept" -eq 0 ] || [ "$status" -ne 0 ] || status=1
  exit "$status"
}
trap cleanup EXIT

CGO_ENABLED=0 go -C "$root/packages/envoy" build -buildvcs=false -trimpath -ldflags='-s -w' -o "$work/bin/cipherd" ./cmd/cipherd ||
  fail 'the broker did not build'
CGO_ENABLED=0 go -C "$root/packages/envoy" build -buildvcs=false -tags testhooks -o "$work/bin/dispatch-candidate" ./cmd/dispatch ||
  fail "this checkout's Dispatch did not build"
scope_control='' scope_bundle=''
test=TestIssueCreateProductionKind
if [ "$scope" = true ]; then
  test=TestIssueCreateScopeKind
  scope_bundle=$work/bin/scope.js
  bun build "$root/scripts/e2e/lib/issue-create-scope-pod.ts" --target=bun --minify --outfile="$scope_bundle"
  fixture="$root/scripts/e2e/controls/composed-workflows/apply-caller-create-scope.patch"
  if [ -f "$fixture" ]; then
    mkdir "$work/control"
    (set -o pipefail; git -C "$root" archive HEAD | tar -x -C "$work/control")
    patch --batch --forward --fuzz=0 -p1 -d "$work/control" <"$fixture" || fail 'view control patch did not apply'
    scope_control=$work/bin/dispatch-inline-control
    CGO_ENABLED=0 go -C "$work/control/packages/envoy" build -buildvcs=false -tags testhooks -o "$scope_control" ./cmd/dispatch ||
      fail 'view control did not build; no behavioral result'
  fi
else
  fetch_base_commit "$root" "$control_commit" || fail "cannot fetch the control's commit $control_commit"
  mkdir "$work/control"
  (set -o pipefail; git -C "$root" archive "$control_commit" | tar -x -C "$work/control") ||
    fail "cannot archive the control's commit $control_commit"
  control_patch="$root/scripts/e2e/controls/issue-create/pre-scope-issue-list-continuation.patch"
  patch --batch --forward --fuzz=0 -p1 -d "$work/control" <"$control_patch" ||
    fail "the control's patch $control_patch did not apply to $control_commit"
  CGO_ENABLED=0 go -C "$work/control/packages/envoy" build -buildvcs=false -tags testhooks -o "$work/bin/dispatch-control" ./cmd/dispatch ||
    fail "the control's Dispatch did not build"
  ! grep -rq DISPATCH_ISSUE_CREATE_SCOPE "$work/control/packages/envoy/cmd/dispatch" "$work/control/packages/envoy/internal/dispatch" ||
    fail "the control's tree at $control_commit already reads DISPATCH_ISSUE_CREATE_SCOPE"
  grep -q DISPATCH_ISSUE_CREATE_SCOPE "$root/packages/envoy/cmd/dispatch/boot_config_issues.go" ||
    fail "this checkout's Dispatch reads no DISPATCH_ISSUE_CREATE_SCOPE"
  note "built the broker and Dispatch from this checkout, and the control's Dispatch from $control_commit with $control_patch, which reads no DISPATCH_ISSUE_CREATE_SCOPE"
fi

kind_sandbox_install_kind "$work"
kind_sandbox_create "issue-create-production-$$" "$work" "$work/storage"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
if [ -n "$local_image" ]; then
  kind_sandbox_deadline 1800 "$kind_bin" load docker-image "$image" --name "$kind_cluster"
  node_image_info=$(kind_sandbox_deadline 120 docker exec "$kind_node" crictl inspecti "$image") ||
    fail 'cannot inspect the local worker image on the kind node'
  jq -e --arg id "$image_id" --argjson inspected "$local_image_info" '
    $inspected[0] as $docker | .info.imageSpec as $spec |
    ([.status.id] + [.status.repoDigests[]? | sub("^.*@"; "")] | any(. == $id)) or
    ($spec.rootfs.diff_ids == $docker.RootFS.Layers and $spec.created == $docker.Created and $spec.config == $docker.Config)
  ' <<<"$node_image_info" >/dev/null || fail 'kind loaded a different worker image'
  loaded_tag=$(jq -er --arg suffix ":$head" '
    [.status.repoTags[]? | select(endswith($suffix))] |
    if length == 1 then .[0] else empty end
  ' <<<"$node_image_info") || fail 'kind did not report one worker tag for the checkout commit'
  manifest_digest=$(kind_sandbox_deadline 120 docker exec "$kind_node" ctr -n k8s.io images ls |
    awk -v ref="$loaded_tag" '$1 == ref { print $3 }') || fail 'cannot read the worker manifest digest from kind'
  [[ $manifest_digest =~ ^sha256:[0-9a-f]{64}$ ]] || fail 'kind did not report one worker manifest digest'
  image="${loaded_tag%:*}@$manifest_digest"
  kind_sandbox_deadline 120 docker exec "$kind_node" ctr -n k8s.io images tag "$loaded_tag" "$image" >/dev/null ||
    fail 'cannot add the digest reference for the local worker image'
  kind_sandbox_await_image "$kind_node" "$image" || fail 'the kind node does not resolve the local worker digest'
else
  kind_sandbox_load_image "$image"
fi
kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"

(
  umask 077
  printf 'POSTGRES_PASSWORD=%s\n' "$(openssl rand -hex 24)" >"$work/pg.env"
)
pg_password=$(sed -n 's/^POSTGRES_PASSWORD=//p' "$work/pg.env")
docker run -d --init --name "$pg" --network kind --cpus 2 --memory 2g --shm-size 1g --tmpfs /var/lib/postgresql --env-file "$work/pg.env" \
  ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 \
  postgres -c max_connections=400 >/dev/null
for _ in {1..90}; do
  if docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1; then break; fi
  sleep 1
done
docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null || fail "Postgres $pg did not accept TCP connections within 90s"
docker exec "$pg" psql -XAtq -v ON_ERROR_STOP=1 -U postgres -d postgres -c 'create database broker' >/dev/null ||
  fail "could not create the broker's database"
host=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$pg")
[ -n "$host" ] || { echo 'the isolated PostgreSQL container has no kind-network address' >&2; exit 1; }

accounts='' pods=''
for ns in $kind_broker_pod_namespaces; do
  account_project=$project
  account_controller=$controller_pod
  if [ "$ns" = legion-other ]; then
    account_project=ICOTHER
    account_controller=legion-icother-controller
  fi
  accounts="$accounts system:serviceaccount:$ns:legion-worker=$account_project=$person"
  pods="${pods:+$pods }system:serviceaccount:$ns:legion-worker=$account_controller"
done
other_daemon_token=''
if [ "$scope" = true ]; then
  accounts+=" system:serviceaccount:legion-other:legion-daemon-other=ICOTHER=$person=legion-daemon:ICOTHER"
  other_daemon_token=$work/other-daemon-exchange
fi
(
  umask 077
  {
    printf 'BROKER_DATABASE_URL=postgres://postgres:%s@%s:5432/broker?sslmode=disable\n' "$pg_password" "$host"
    printf 'BROKER_EXCHANGE_ACCOUNTS=%s=%s=%s=legion-daemon:%s%s\n' "$kind_broker_registrar" "$project" "$person" "$project" "$accounts"
    printf 'BROKER_EXCHANGE_ISSUE_CREATE_PODS=%s\n' "$pods"
  } >"$work/broker-settings.env"
)
kind_broker_start_cipherd "$root" "$work" "$image" "$work/bin/cipherd" "$work/broker-settings.env"
if [ "$scope" = true ]; then
  kind_k -n legion-other create serviceaccount legion-daemon-other
  kind_k -n legion-other run daemon-identity --image "$image" --restart=Never \
    --overrides='{"spec":{"serviceAccountName":"legion-daemon-other"}}' --command -- sleep infinity
  other_uid=$(kind_k -n legion-other get pod daemon-identity -o jsonpath='{.metadata.uid}')
  (
    umask 077
    kind_k -n legion-other create token legion-daemon-other --audience "$kind_broker_exchange_audience" --duration 1h \
      --bound-object-kind Pod --bound-object-name daemon-identity --bound-object-uid "$other_uid" >"$other_daemon_token"
  )
fi
note "broker controller grants: $pods"
(
  umask 077
  printf 'LEGION_TEST_PG_DSN=postgres://postgres:%s@127.0.0.1:5432/postgres?sslmode=disable\n' "$pg_password" >"$work/driver.env"
)
docker run --rm --name "$kind_cluster-driver" --network "container:$pg" --user "$(id -u):$(id -g)" \
  --cpus 4 --memory 12g -v "$root:$root" -v "$work:$work" -v "$evidence:$evidence" \
  -v "$kubectl_bin:/usr/local/bin/kubectl:ro" -w "$root" --env-file "$work/driver.env" \
  -e HOME="$work" -e TMPDIR="$work/tmp" \
  -e ISSUE_CREATE_PRODUCTION_EVIDENCE_DIR="$evidence" -e LEGION_OMP_PATH=/opt/omp/bin/omp -e LIVE_RIG_TEST_TIMEOUT=150m \
  -e LEGION_E2E_STREAM_HOST="$host" -e LEGION_E2E_IMAGE="$image" \
  -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="kind-$kind_cluster" \
  -e LEGION_E2E_BROKER_URL="$kind_broker_url" -e LEGION_E2E_BROKER_TOKEN_FILE="$kind_broker_token_file" -e SSL_CERT_DIR="$kind_broker_ca_dir" \
  -e LEGION_E2E_BROKER_EXCHANGE_TOKEN_FILE="$kind_broker_exchange_token_file" -e LEGION_E2E_BROKER_DISPATCH_TOKEN_FILE="$kind_broker_dispatch_token_file" \
  -e LEGION_E2E_ISSUE_CREATE_PROJECT="$project" -e LEGION_E2E_ISSUE_CREATE_PERSON="$person" \
  -e LEGION_E2E_ISSUE_CREATE_CONTROLLER_POD="$controller_pod" -e LEGION_E2E_ISSUE_CREATE_CONTROL_NAMESPACE="$control_namespace" \
  -e LEGION_E2E_ISSUE_CREATE_CONTROL_DISPATCH="$work/bin/dispatch-control" -e LEGION_E2E_ISSUE_CREATE_CANDIDATE_DISPATCH="$work/bin/dispatch-candidate" \
  -e LEGION_E2E_SCOPE_OTHER_DAEMON_TOKEN_FILE="$other_daemon_token" -e LEGION_E2E_ISSUE_CREATE_SCOPE_BUNDLE="$scope_bundle" \
  -e LEGION_E2E_ISSUE_CREATE_SCOPE_CONTROL="$scope_control" \
  -e LEGION_E2E_RACE="${LEGION_E2E_RACE:-}" \
  -e GOFLAGS="${GOFLAGS:-}" -e CGO_ENABLED=1 --entrypoint /bin/bash "$driver_image" -c \
  'set -euo pipefail; root=$1; test=$2; . "$root/scripts/e2e/lib/live-rig.sh"; live_rig_proof "issue-create production" issue-create-production "^$test\$" "$ISSUE_CREATE_PRODUCTION_EVIDENCE_DIR" pass standin' \
  issue-create-production "$root" "$test"
proof=$evidence/proof.log
if [ "$scope" = false ]; then
  grep -q '^ISSUE-CREATE control architect-create-refused FAIL: ' "$proof" || fail "the control did not fail architect-create-refused; see $proof"
  grep -q '^ISSUE-CREATE control closed .* with --status done (done): ' "$proof" || fail "the control did not close its probe issue; see $proof"
  for check in architect-create-refused architect-list-holds-no-probe controller-issue-created controller-issue-actor architect-whoami controller-whoami; do
    grep -q "^ISSUE-CREATE candidate $check PASS: " "$proof" || fail "the candidate did not pass $check; see $proof"
  done
  grep -qx 'CHECK v-issue-create-production candidate: PASS' "$proof" || fail "the candidate's check did not pass; see $proof"
fi
kind_broker_registrations ||
  fail "the broker's log could not be read, so its registrations are not counted; its log is $evidence/broker.log"
registrations=$kind_broker_registration_count
[ "${registrations:-0}" -gt 0 ] || fail "the broker wrote no registration of a pod's session; its log is $evidence/broker.log"
note "the broker wrote $registrations registrations of pods' sessions"
if [ "$scope" = false ] && [ -n "${ISSUE_CREATE_PRODUCTION_SUMMARY:-}" ]; then
  evidence_cases=$(go tool test2json -p github.com/sjawhar/legion/daemon/internal/daemon <"$proof" |
    jq -ce --slurp --arg test "$test" '
      [ .[] | select(.Action == "pass" or .Action == "fail" or .Action == "skip") |
        select(.Test == $test or .Test == ($test + "/control") or .Test == ($test + "/candidate")) |
        {test: .Test, terminal: .Action}
      ] | if length == 3 and (map(.test) | unique | length) == 3 and all(.[]; .terminal == "pass")
          then . else error("missing or nonpassing issue-create test terminal") end
    ') || fail 'cannot verify the named test terminals'
  read -r control_patch_digest _ < <(sha256sum "$control_patch")
  listener_sha=$(awk '$1 == "listener:" { print $3; exit }' "$evidence/listener.txt")
  grants_sha=$(awk '$1 == "grants:" { print $3; exit }' "$evidence/listener.txt")
  [[ $listener_sha =~ ^[0-9a-f]{40}$ && $grants_sha =~ ^[0-9a-f]{40}$ ]] ||
    fail 'the listener and grants evidence must name full source commits'
  jq -en --arg sha "$head" --arg project "$project" --arg image_id "${image_id:-${image##*@}}" \
    --arg worker_digest "${image##*@}" \
    --arg control "$control_commit" --arg patch_sha256 "$control_patch_digest" \
    --arg listener "$listener_sha" --arg grants "$grants_sha" \
    --argjson registrations "$registrations" --argjson tests "$evidence_cases" \
    --slurpfile old "$evidence/control/probes.json" --slurpfile new "$evidence/candidate/probes.json" '
      def verdicts:
        [.checks[] | {name, pass} |
          select(.name | IN("architect-create-refused", "architect-list-holds-no-probe",
            "controller-issue-created", "controller-issue-actor", "architect-whoami", "controller-whoami")) |
          select(.pass | type == "boolean")];
      def issue_key: strings | select(test("^ICPROBE-[0-9]+$"));
      def actor_session: strings | select(test("^[0-9a-f-]{36}$"));
      ($old[0].probe_key | issue_key) as $probe |
      ($new[0].controller_key | issue_key) as $created |
      ($new[0].controller_session | actor_session) as $session |
      {sha: $sha, project: $project, worker_image_id: $image_id, worker_digest: $worker_digest,
        daemon_sha: $sha, broker_sha: $sha,
        listener_sha: $listener, grants_sha: $grants, broker_registrations: $registrations, tests: $tests,
        control: {dispatch_sha: $control, patch_sha256: $patch_sha256, probe_issue: $probe,
          probe_done: true, checks: ($old[0] | verdicts)},
        candidate: {dispatch_sha: $sha, scope_on: true, controller_issue: $created,
          controller_session: $session, checks: ($new[0] | verdicts)}} |
      select(.candidate.checks | length == 6) | select(all(.candidate.checks[]; .pass))
    ' >"$ISSUE_CREATE_PRODUCTION_SUMMARY" || fail 'cannot write the issue-create evidence summary'
fi
