#!/usr/bin/env bash
# usage: kind-case.sh --program omp|claude-code|codex --case CASE [--run RUN] [--runtime gvisor|microvm] [--patch FILE]
#   Runs one case of agent-restart.sh, agent-stop.sh, agent-tasks.sh or agent-report.sh on a copy of the whole system
#   that it makes for itself: Legion's daemon, its controller and the pods of the issues in a kind cluster with gVisor,
#   and Dispatch, Envoy, PostgreSQL, a stand-in for GitHub and a scripted model beside it on this machine.
#   --run RUN      one run of a case that has several
#   --runtime      what the pods of the controller and of the issues run in: gVisor, or a microVM of Kata Containers with
#                  Cloud Hypervisor, which needs KVM; the runs microvm-* take microvm where none is given, the others gvisor
#   --patch FILE   builds the system from this checkout with that patch, for a control that must fail
#   --case up      runs no case: the system starts, and one agent takes its task and answers
#   The last line is "CASE PROGRAM PASS|FAIL|UNKNOWN scripted-model REASON", and it exits 0, 1 or 2.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)

program='' case='' run='' runtime='' control=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --program) program=${2:-}; shift 2 ;;
    --case) case=${2:-}; shift 2 ;;
    --run) run=${2:-}; shift 2 ;;
    --runtime) runtime=${2:-}; shift 2 ;;
    --patch) control=$(realpath -e -- "${2:-}"); shift 2 ;;
    *) sed -n '/^# usage: /,/^set /{/^#/s/^# \{0,1\}//p}' "$0" >&2; exit 2 ;;
  esac
done
[ "$program" != claude ] || program=claude-code
case $program in omp | claude-code | codex) ;; *) echo "--program is omp, claude-code or codex" >&2; exit 2 ;; esac
[ -n "$case" ] || { echo "--case is needed" >&2; exit 2; }
if [ -z "$runtime" ]; then
  case $run in microvm-*) runtime=microvm ;; *) runtime=gvisor ;; esac
fi
case $runtime in gvisor | microvm) ;; *) echo "--runtime is gvisor or microvm" >&2; exit 2 ;; esac

started=$SECONDS
note() { printf '%s %4ss  %s\n' "$(date -u +%H:%M:%S)" "$((SECONDS - started))" "$*"; }
fail() { case_said=$*; exit 2; }
verdict=UNKNOWN case_said='' judged=''
# shellcheck source-path=SCRIPTDIR source=lib/kind-sandbox.sh
. "$root/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-microvm.sh
. "$root/scripts/e2e/lib/kind-microvm.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-broker.sh
. "$root/scripts/e2e/lib/kind-broker.sh"
# shellcheck source-path=SCRIPTDIR source=lib/kind-layer.sh
. "$root/scripts/e2e/lib/kind-layer.sh"

project=KIND
token=kind
repository=acme/widgets
reach=
pass_through=agent-staging.legion.svc.cluster.local
person="kind-proof-operator@example.com"
database_image=ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442

[ "$(uname -m)" = x86_64 ] || fail "the gVisor release and the programs it builds are for x86_64, and this machine is $(uname -m)"
for tool in docker go git kubectl curl jq bun openssl zstd tar; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[ -d "$root/node_modules" ] || fail "run \`bun install --frozen-lockfile\` at the checkout's root first"

script='' steps=''
if [ "$case" != up ]; then
  line=$(sed -n "s/^\(alone\|kind\) //; / --program $program / { / --case $case\( \|\$\)/p; }" "$root"/scripts/e2e/agent-*.runs |
    { if [ -n "$run" ]; then grep -E -- " --run $run( |\$)"; else sed -n 1p; fi; } | sed -n 1p)
  [ -n "$line" ] || fail "no file scripts/e2e/agent-*.runs has the case $case${run:+ with the run $run} for $program"
  script=${line%% *}
  spec=$(sed -n 's/.* --spec-file \([^ ]*\).*/\1/p' <<<"$line")
  for steps in "$root/scripts/e2e/${script%.sh}-steps/${run:-$case}-$program.json" "$root/scripts/e2e/${script%.sh}-steps/${run:-$case}.json" \
    "$root/scripts/e2e/${spec%.md}.model.json" "$root/scripts/e2e/${script%.sh}-steps/$(basename "${spec%.md}").json"; do
    [ ! -r "$steps" ] || break
  done
  [ -r "$steps" ] || fail "no list of steps for the scripted model: $steps"
else
  steps=$root/scripts/e2e/kind-case/up.json
fi

base=${RUNNER_TEMP:-${XDG_RUNTIME_DIR:-$HOME/.cache}}
mkdir -p "$base"
work=$(mktemp -d "$base/kind-case.XXXXXXXX")
evidence=${KIND_CASE_EVIDENCE_DIR:-$(mktemp -d "$base/kind-case-evidence.XXXXXXXX")}
mkdir -p "$evidence" "$work/storage" "$work/github"
database=kind-case-pg-$$
children=()

claude_logs() {
  [ "$program" = claude-code ] || return 0
  sudo -n find "$work/storage" -path '*/claude/*' -printf '%TT %M %s %P\n' 2>/dev/null | sort >"$work/claude.txt" || true
  [ -s "$work/claude.txt" ] || return 0
  sudo -n find "$work/storage" -type f \( -path '*/claude/debug/*' -o -path '*/claude/projects/*' -o -path '*/claude/envoy-*' \) -print0 2>/dev/null |
    sudo -n tar -C "$work/storage" --null --ignore-failed-read --warning=no-file-changed --transform "s|^${work#/}/storage/||" -czf - -T - >"$work/claude.tgz" 2>"$work/claude.err" || true
  tar -tzf "$work/claude.tgz" >/dev/null 2>&1 || { sed 1q "$work/claude.err" >&2; return 0; }
  mv "$work/claude.tgz" "$evidence/claude.tgz"
  mv "$work/claude.txt" "$evidence/claude.txt"
}

collect() {
  local pod
  {
    kind_k_within 60 get pods -A -o wide
    kind_k_within 60 get nodes -o wide
    kind_k_within 60 -n legion get sandboxes,persistentvolumeclaims,resourcequotas
    kind_k_within 60 -n legion get events --sort-by=.lastTimestamp
    kind_k_within 60 -n legion describe pods
  } >"$evidence/cluster.txt" 2>&1 || true
  kind_k_within 60 -n legion logs deployment/legion-daemon --tail=-1 >"$evidence/daemon.log" 2>&1 || true
  kind_k_within 60 -n legion logs deployment/legion-daemon --tail=-1 --previous >"$evidence/daemon-previous.log" 2>&1 || true
  kind_k_within 60 -n legion logs deployment/agent-staging --tail=-1 >"$evidence/agent-staging.log" 2>&1 || true
  kind_k_within 60 -n legion logs --all-containers --prefix --tail=-1 -l legion.dev/project >"$evidence/pods.log" 2>&1 || true
  # What the daemon knows of each launch and what Kubernetes says of each pod, for a run that must be explained.
  kind_k_within 60 -n legion get pods -o json | jq '[.items[] | {name: .metadata.name, uid: .metadata.uid,
    shareProcessNamespace: .spec.shareProcessNamespace, status: {phase: .status.phase, containerStatuses: .status.containerStatuses}}]' \
    >"$evidence/pod-status.json" 2>/dev/null || true
  docker exec "$database" psql -XAtq -U postgres -d legion -c 'select to_jsonb(l) from task_agent_launches l' \
    >"$evidence/launches.jsonl" 2>/dev/null || true
  docker exec "$database" psql -XAtq -U postgres -d legion -c "select event_id, processed_at from processed_events
    where source = 'supervise' and event_id like 'launch-started:%' order by processed_at" \
    >"$evidence/launch-started.txt" 2>/dev/null || true
  claude_logs
  # The launcher's record of each agent's turns, which says what an agent started anew was to be told.
  for pod in $(kind_k_within 60 -n legion get pods -l legion.dev/project -o name); do
    kind_k_within 120 -n legion exec "$pod" -- sh -c 'find /legion -type f -path "*journal*" -size -2048k 2>/dev/null | tar -czf - -T - 2>/dev/null' \
      >"$evidence/journal-${pod##*/}.tgz" 2>/dev/null || true
  done
  kind_k_within 60 -n kube-system logs deployment/coredns --tail=200 >"$evidence/dns.log" 2>&1 || true
  kind_broker_logs "$evidence/broker.log"
  if [ -s "$work/addresses.json" ]; then cp -r "$(jq -r .directory "$work/addresses.json")/logs" "$evidence/services" 2>/dev/null || true; fi
}

cleanup() {
  local child status
  trap '' INT TERM
  trap - EXIT
  set +e
  if [ -n "$control_applied" ]; then patch --batch --reverse --fuzz=0 -p1 -d "$root" <"$control" >/dev/null; fi
  if [ -n "$kind_cluster" ]; then collect; fi
  for child in "${children[@]}"; do kill -TERM "$child" 2>/dev/null; done
  for child in "${children[@]}"; do wait "$child" 2>/dev/null; done
  kind_sandbox_teardown 0 "$evidence" || echo "the cluster was not removed" >&2
  kind_sandbox_remove_container "$database"
  sudo -n umount "$work/storage" 2>/dev/null
  sudo -n rm -rf "$work" 2>/dev/null || rm -rf "$work" 2>/dev/null || echo "could not remove $work" >&2
  case $judged in
    0) verdict=PASS status=0 case_said=${case_said:-the case holds} ;;
    1) verdict=FAIL status=1 case_said=${case_said:-the case does not hold} ;;
    *) verdict=UNKNOWN status=2 case_said=${case_said:-a step of the system did not work} ;;
  esac
  note "the evidence is in $evidence"
  printf '%s %s %s scripted-model %s\n' "$case${run:+:$run}" "$program" "$verdict" "$(tr '\n' ' ' <<<"$case_said" | cut -c1-400)"
  exit "$status"
}
control_applied=
trap cleanup EXIT
trap 'case_said="it was ended by a signal"; exit 2' INT TERM

filled() {
  local text name
  text=$(<"$1")
  for name in PODS_REACH LEGION_E2E_IMAGE PROJECT PASS_THROUGH BROKER_URL ACP_ROLES LEAK_CHECK_REPOSITORY LEAK_CHECK_SHA256 SANDBOX; do
    text=${text//"\${$name}"/${!name}}
  done
  printf '%s\n' "$text"
}

answers() {
  local url=$1 seconds=$2
  for _ in $(seq 1 "$seconds"); do
    if curl -fsS --max-time 5 -o /dev/null "$url" 2>/dev/null; then return 0; fi
    sleep 1
  done
  return 1
}

worker_image() {
  local commit
  for commit in $(git -C "$root" log --format=%H -n 150 HEAD); do
    if kind_sandbox_worker_image "$commit" >/dev/null 2>&1; then
      note "the worker image is the one of $commit, with the programs of this checkout laid over it"
      git -C "$root" diff --quiet "$commit" HEAD -- .omp-pin || omp=of-this-checkout
      return 0
    fi
  done
  return 1
}

if [ -n "$control" ]; then
  patch --batch --forward --fuzz=0 -p1 -d "$root" <"$control" || fail "the control's patch $control does not apply"
  control_applied=1
  note "the system is built with $control"
fi
"$root/scripts/e2e/agent-system-build.sh" "$work/system" >"$evidence/build.log" 2>&1 &
build=$!
children+=("$build")

omp=
image=${LEGION_E2E_IMAGE:-}
if [ -z "$image" ]; then
  worker_image || fail "none of the last 150 commits has a worker image"
  image=$kind_sandbox_image
fi

if [ "$case" = disk-sizes ]; then
  truncate -s 12G "$work/disk.img"
  mkfs.ext4 -q -F -m 0 -N 2500000 "$work/disk.img"
  sudo -n mount -o loop "$work/disk.img" "$work/storage"
  sudo -n chmod 0777 "$work/storage"
  export DISK_SIZES_DIRS=333334 DISK_SIZES_LINKS=60
fi
note "the cluster"
kind_sandbox_install_kind "$work"
case $run in silent-node*) agents_node=own ;; *) agents_node= ;; esac
case $run in *architect-fails) roles='architect implementer' ;; *) roles=implementer ;; esac
kind_sandbox_create "kind-case-$$" "$work" "$work/storage" "$agents_node"
kind_sandbox_install_agent_sandbox "$work"
kind_sandbox_install_gvisor "$work"
kind_sandbox_memory_volumes_as_gke
sandbox='{type: gvisor}'
if [ "$runtime" = microvm ]; then
  kind_microvm_install "$work" kind-microvm kind-microvm-nodes
  sandbox='{type: microvm, microvm: {compute_class: kind-microvm-nodes, runtime_class: kind-microvm, storage_class: standard}}'
fi
(kind_sandbox_load_image "$image") >"$evidence/image-pull.log" 2>&1 &
pull=$!
children+=("$pull")
reach=$(docker network inspect kind -f '{{range .IPAM.Config}}{{println .Gateway}}{{end}}' | grep -E '^[0-9.]+$' | sed -n 1p)
[ -n "$reach" ] || fail "docker names no IPv4 gateway of the network kind"

note "the database"
(umask 077 && printf 'POSTGRES_PASSWORD=%s\n' "$(openssl rand -hex 24)" >"$work/database.env")
password=$(sed -n 's/^POSTGRES_PASSWORD=//p' "$work/database.env")
docker run -d --init --name "$database" --cpus 2 --memory 2g --shm-size 1g --tmpfs /var/lib/postgresql -p 5432:5432 \
  --env-file "$work/database.env" "$database_image" postgres -c max_connections=400 >/dev/null
for _ in $(seq 1 90); do
  ! docker exec "$database" pg_isready -h 127.0.0.1 -p 5432 -U postgres >/dev/null 2>&1 || break
  sleep 1
done
docker exec "$database" psql -XAtq -v ON_ERROR_STOP=1 -U postgres -d postgres -c 'create database kind_broker' >/dev/null ||
  fail "the database did not start within 90s"

note "the programs of this checkout"
wait "$build" || { tail -n 20 "$evidence/build.log" >&2; fail "the programs did not build; see build.log"; }
if [ -n "$control_applied" ]; then
  patch --batch --reverse --fuzz=0 -p1 -d "$root" <"$control" >/dev/null
  control_applied=
fi
standin=$root/scripts/e2e/lib/github-standin.ts
bun "$standin" certificate --ca-cert "$work/github/ca.pem" --ca-key "$work/github/ca.key" \
  --out-cert "$work/github/tls.pem" --out-key "$work/github/tls.key" || fail "the certificate of the GitHub stand-in was not made"

note "the image"
wait "$pull" || fail "the node could not pull $image; see image-pull.log"
mkdir -p "$work/layer/opt/legion" "$work/layer/etc/ssl/certs"
cp -a "$work/system/legion/." "$work/layer/opt/legion/"
read -ra shims < <(sed -n 's#^COPY --chmod=0755 \(packages/.*\) /rootfs/opt/legion/bin/$#\1#p' "$root/packages/daemon/docker/worker.Dockerfile") ||
  fail "worker.Dockerfile names no files of the checkout for /opt/legion/bin"
(cd "$root" && install -m 0755 "${shims[@]}" "$work/layer/opt/legion/bin/") || fail "the files for /opt/legion/bin were not copied"
if [ -n "$omp" ]; then
  IFS='@' read -r omp_repository omp_version < <(sed 's/^github://' "$root/.omp-pin")
  kind_sandbox_deadline 600 curl -fsSLo "$work/omp.tar.gz" "https://github.com/$omp_repository/releases/download/v$omp_version/omp-v$omp_version-linux-x64.tar.gz"
  echo "$(sed -n 's/^ARG OMP_SHA256=//p' "$root/packages/daemon/docker/worker.Dockerfile")  $work/omp.tar.gz" | sha256sum -c -
  mkdir -p "$work/layer/opt/omp"
  tar -xzf "$work/omp.tar.gz" -C "$work/layer/opt/omp" --strip-components=1 --no-same-owner
  rm "$work/omp.tar.gz"
  : >"$work/layer/opt/omp/.wh..wh..opq"
  note "Oh My Pi is $omp_version, of this checkout's .omp-pin"
fi
for replaced in "$work"/layer/opt/legion/*/; do
  [ "$(basename "$replaced")" = bin ] || : >"$replaced/.wh..wh..opq"
done
kind_sandbox_deadline 300 docker exec "$kind_node" sh -c 'mkdir -p /run/base-image && ctr -n k8s.io images mount "$1" /run/base-image >/dev/null &&
  cat /run/base-image/etc/ssl/certs/ca-certificates.crt && ctr -n k8s.io images unmount --rm /run/base-image >/dev/null' sh "$image" \
  >"$work/layer/etc/ssl/certs/ca-certificates.crt" || fail "the certificates of $image could not be read"
sed -n p "$work/github/ca.pem" >>"$work/layer/etc/ssl/certs/ca-certificates.crt"
# shellcheck disable=SC2086 # kind_agents_node is empty in a cluster of one node
kind_layer_add "$work" "$image" "$work/layer" "legion-kind-case:$kind_cluster" "$kind_node" $kind_agents_node
worker=$kind_layer_image

note "the secrets broker"
controller=legion-$token-controller
(
  umask 077
  {
    printf 'BROKER_DATABASE_URL=postgres://postgres:%s@%s:5432/kind_broker?sslmode=disable\n' "$password" "$reach"
    printf 'BROKER_EXCHANGE_ACCOUNTS=%s=%s=%s=legion-daemon:%s system:serviceaccount:legion:legion-worker=%s=%s\n' \
      "$kind_broker_registrar" "$project" "$person" "$project" "$project" "$person"
    printf 'BROKER_EXCHANGE_ISSUE_CREATE_PODS=system:serviceaccount:legion:legion-worker=%s\n' "$controller"
  } >"$work/broker.env"
)
kind_broker_start_cipherd "$root" "$work" "$worker" "$work/system/bin/broker" "$work/broker.env"

note "Dispatch, Envoy and NATS"
(umask 077 && openssl rand -hex 24 >"$work/webhook-secret")
cat >"$work/dispatch.env" <<EOF
DISPATCH_PROOF_ORIGINS=http://127.0.0.1:8766,http://$pass_through:8766
DISPATCH_AGENT_SECRETS_URL=$kind_broker_url
DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=$kind_broker_dispatch_token_file
DISPATCH_ISSUE_CREATE_SCOPE=off
SSL_CERT_DIR=$kind_broker_ca_dir
EOF
: >"$work/listener.env"
bun "$root/scripts/e2e/agent-system.ts" --services-only --listen 0.0.0.0 --ports dispatch=8766,listener=9020,nats=4222 \
  --postgres "postgres://postgres:$password@127.0.0.1:5432/postgres?sslmode=disable" \
  --dispatch-env "$work/dispatch.env" --listener-env "$work/listener.env" --webhook-secret "$work/webhook-secret" \
  --binaries "$work/system" --project "$project" --repository "$repository" --person "$person" --addresses "$work/addresses.json" \
  >"$evidence/services.log" 2>&1 &
children+=("$!")
for _ in $(seq 1 180); do
  [ ! -s "$work/addresses.json" ] || break
  kill -0 "${children[-1]}" 2>/dev/null || break
  sleep 1
done
[ -s "$work/addresses.json" ] || { tail -n 20 "$evidence/services.log" >&2; fail "Dispatch, Envoy and NATS did not start; see services.log"; }
address() { jq -er "$1" "$work/addresses.json" || fail "addresses.json has no $1"; }

note "the stand-ins for GitHub and the model"
bun "$standin" serve --repository "$repository" --dir "$work/github/repository" --listen 0.0.0.0 --tls-port 8443 --http-port 8770 \
  --tls-cert "$work/github/tls.pem" --tls-key "$work/github/tls.key" --log "$evidence/github.jsonl" \
  --webhook "http://127.0.0.1:9020/webhook/github" --webhook-secret-file "$work/webhook-secret" >"$evidence/github.log" 2>&1 &
children+=("$!")
bun "$root/scripts/e2e/lib/scripted-model.ts" --listen 0.0.0.0:8790 --steps "$steps" --log "$evidence/model.jsonl" >"$evidence/model.log" 2>&1 &
children+=("$!")
answers "http://127.0.0.1:8770/__standin/state" 30 || { tail -n 20 "$evidence/github.log" >&2; fail "the GitHub stand-in does not answer"; }

note "the pass-through"
kind_k_within 60 -n legion create configmap agent-staging --from-file="$root/scripts/e2e/agent-staging.ts" >/dev/null
# shellcheck disable=SC2034 # filled reads each of these by its name
PODS_REACH=$reach LEGION_E2E_IMAGE=$worker PROJECT=$project PASS_THROUGH=$pass_through BROKER_URL=$kind_broker_url \
  ACP_ROLES=${roles/ /, } SANDBOX=$sandbox
# shellcheck disable=SC2034
LEAK_CHECK_REPOSITORY=$(grep -m1 '"leakCheck"' "$evidence/github.log" | jq -er .leakCheck.repository) &&
  LEAK_CHECK_SHA256=$(grep -m1 '"leakCheck"' "$evidence/github.log" | jq -er .leakCheck.manifest_sha256) ||
  fail "the GitHub stand-in names no leak check"
filled "$root/scripts/e2e/kind-case/agent-staging.yaml" | kind_k_within 60 apply -f - >/dev/null

note "the daemon"
(
  umask 077
  mkdir "$work/daemon"
  openssl rand -hex 24 >"$work/daemon/operator-token"
  openssl genrsa -traditional -out "$work/daemon/implement-app.pem" 2048 2>/dev/null
  openssl genrsa -traditional -out "$work/daemon/review-app.pem" 2048 2>/dev/null
  cp "$(address .listener.token_file)" "$work/daemon/envoy-token"
  printf 'postgres://postgres:%s@%s:5432/legion?sslmode=disable' "$password" "$reach" >"$work/daemon/postgres-dsn"
  printf 'postgres://postgres:%s@%s:5432/sessions?sslmode=disable' "$password" "$pass_through" >"$work/SESSION_DSN"
)
kind_k_within 60 -n legion create secret generic legion-daemon-files --from-file="$work/daemon" >/dev/null
kind_k_within 60 -n legion create secret generic "legion-$token-providers" --from-file="$work/SESSION_DSN" >/dev/null
filled "$root/scripts/e2e/kind-case/legion.yaml" >"$work/legion.yaml"
case $program in
  claude-code) printf 'worker_backends: {%s: claude}\n' "${roles/ /: claude, }" >>"$work/legion.yaml" ;;
  codex) printf 'worker_backends: {%s: codex}\n' "${roles/ /: codex, }" >>"$work/legion.yaml" ;;
esac
if [ "$case" = hung-call ]; then
  printf 'tool_call_limit_seconds: 120\nmodel_call_limit_seconds: 240\nwait_call_limit_seconds: 480\n' >>"$work/legion.yaml"
fi
case $run in
  sandbox | sandbox-paused | microvm-sandbox | create-refused | old-pod-stays) sed -i 's/^worker_boot_timeout_seconds: .*/worker_boot_timeout_seconds: 120/' "$work/legion.yaml" ;;
  six-saves-fail) sed -i 's/^\( *issue: .*memory: \)3Gi,/\16Gi,/' "$work/legion.yaml" ;;
esac
[ "$case" != disk-sizes ] || sed -i 's/^\( *issue: .*memory: \)3Gi,/\16Gi,/' "$work/legion.yaml"
cp "$work/legion.yaml" "$evidence/legion.yaml"
kind_k_within 60 -n legion create configmap legion-config --from-file=legion.yaml="$work/legion.yaml" --dry-run=client -o yaml |
  kind_k_within 60 apply -f - >/dev/null
filled "$root/scripts/e2e/kind-case/daemon.yaml" | kind_k_within 60 apply -f - >/dev/null
kind_k_within 60 -n kube-system get configmap coredns -o json |
  jq '.data.Corefile |= sub("\\.:53 \\{\n"; ".:53 {\n    rewrite name exact github.com github-standin.legion.svc.cluster.local\n    rewrite name exact api.github.com github-standin.legion.svc.cluster.local\n    rewrite name exact uploads.github.com github-standin.legion.svc.cluster.local\n    rewrite name exact codeload.github.com github-standin.legion.svc.cluster.local\n")' |
  kind_k_within 60 apply -f - >/dev/null 2>&1
kind_k_within 60 -n kube-system rollout restart deployment/coredns >/dev/null
kind_k_within 200 -n kube-system rollout status deployment/coredns --timeout=180s >/dev/null || fail "the cluster's DNS did not come back"
kind_k_within 200 -n legion rollout status deployment/agent-staging --timeout=180s >/dev/null || fail "the pass-through did not become ready"
kind_k_within 620 -n legion rollout status deployment/legion-daemon --timeout=600s >/dev/null || {
  kind_k_within 60 -n legion logs deployment/legion-daemon --tail=40 >&2 || true
  fail "the daemon did not become ready within 600s"
}
note "the daemon is ready"
if [ "$program" = claude-code ]; then
  (while sleep 20; do claude_logs; done) >"$evidence/claude-logs.err" 2>&1 &
  children+=("$!")
fi

export KUBECONFIG=$kind_kubeconfig
export AGENT_STAGING=$root/scripts/e2e/agent-staging.ts AGENT_STAGING_CONTEXT=$kind_context AGENT_STAGING_NAMESPACE=legion \
  AGENT_STAGING_DAEMON=legion-daemon AGENT_STAGING_DISPATCH_HOST=$reach
export STAGING_RUN_TARGET=scratch STAGING_RUN_PROJECT=$project STAGING_RUN_REPOSITORY=$repository \
  STAGING_RUN_DISPATCH_URL=http://127.0.0.1:8766 STAGING_RUN_GITHUB_URL=http://127.0.0.1:8770
STAGING_RUN_DISPATCH_BIN=$work/dispatch
printf '#!/bin/sh\nexec bun %q "$@"\n' "$root/packages/envoy-client/bin/dispatch.ts" >"$STAGING_RUN_DISPATCH_BIN"
for move in stop=backlog back=todo; do
  cat >"$work/${move%=*}" <<EOF
#!/usr/bin/env bash
# usage: ${move%=*} --issue KEY --expected-sequence N
set -euo pipefail
curl -fsS -X PATCH -H 'content-type: application/json' -H 'x-dispatch-user: $person' "http://127.0.0.1:8766/api/v2/issues/\$2" \
  --data "{\"status\":\"${move#*=}\",\"expected_sequence\":\$4}"
EOF
done
chmod +x "$STAGING_RUN_DISPATCH_BIN" "$work/stop" "$work/back"
STAGING_RUN_SCRATCH_TOKEN=$(<"$(address .dispatch.token_file)")
KIND_CASE_MODEL_LOG=$evidence/model.jsonl KIND_CASE_GITHUB_LOG=$evidence/github.jsonl KIND_CASE_NODE=$kind_node KIND_CASE_RUNTIME=$runtime
export STAGING_RUN_STOP_COMMAND=$work/stop STAGING_RUN_BACK_COMMAND=$work/back
export STAGING_RUN_DISPATCH_BIN STAGING_RUN_SCRATCH_TOKEN KIND_CASE_MODEL_LOG KIND_CASE_GITHUB_LOG KIND_CASE_NODE KIND_CASE_RUNTIME

answered=0
if [ "$case" = up ]; then
  note "one agent takes its task"
  "$root/scripts/e2e/kind-case/up.sh" "$evidence/case" 2>&1 | tee "$evidence/case.log" || answered=$?
else
  note "$line"
  "$root/scripts/e2e/$script" --program "$program" --case "$case" ${run:+--run "$run"} ${spec:+--spec-file "$root/scripts/e2e/$spec"} \
    --run-dir "$evidence/case" 2>&1 | tee "$evidence/case.log" || answered=$?
fi
case_said=$(awk '/^(PASS|FAIL|UNKNOWN)/ { said = $0; more = /^FAIL/ ? 3 : 0; next } more > 0 && !/^[{]/ { said = said " " $0; more-- }
  { last = $0 } END { print said == "" ? last : said }' "$evidence/case.log")
judged=$answered
