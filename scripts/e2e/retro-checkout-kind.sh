#!/usr/bin/env bash
set -euo pipefail
umask 077
root=$(cd "$(dirname "$0")/../.." && pwd)

note() { :; }
fail() { printf 'BLOCKED %s\n' "$1" >&2; exit 1; }

publishable() {
  printf '%s\n' "$1" | LC_ALL=C awk '
    function masked(word, out, run) {
      out = ""
      while (match(word, /[A-Za-z0-9]+/)) {
        run = substr(word, RSTART, RLENGTH)
        if (RLENGTH >= 16 && (run ~ /[A-Z]/ || RLENGTH > 64 || (run ~ /[g-z]/ && run ~ /[0-9]/))) run = "[masked]"
        out = out substr(word, 1, RSTART - 1) run
        word = substr(word, RSTART + RLENGTH)
      }
      return out word
    }
    BEGIN {
      named = "(token|secret|passw|bearer|authoriz|credential|cookie|private.?key|api.?key|dsn|gh[opsur]_|github_pat_|glpat-|xox[a-z]-|(^|[^a-z0-9])sk-|akia|ya29|eyj)"
      outside = "[^][0-9A-Za-z /._:=,\"-]"
    }
    NR == 1 {
      gsub(outside, "_")
      n = split($0, field, " ")
      out = ""
      hide = 0
      for (i = 1; i <= n; i++) {
        word = field[i]
        if (hide) {
          word = "[masked]"
          hide = 0
        } else if (tolower(word) ~ named) {
          hide = word ~ /[:=]/
          word = "[masked]"
        }
        out = out (i > 1 ? " " : "") masked(word)
      }
      if (length(out) > 600) out = substr(out, 1, 597) "..."
      print (out == "" ? "(empty)" : out)
    }'
}

fixture_failure() {
  local found where message
  found=$(awk -v fixture="$fixture_log" '
    !seen && $1 ~ fixture && $2 != "CHECKOUT_PHASE" && $2 != "POD_IMAGE" && $2 != "WORKER_INPUT" && $2 != "RAN" &&
      $2 != "CHECKOUT_REFUSAL" && !($2 == "fixture" && $3 ~ /^base=/) {
        seen = 1
        where = $1
        sub(/:$/, "", where)
        message = $0
        sub(/^[ \t]*[^ \t]+[ \t]*/, "", message)
        indent = match($0, /[^ \t]/)
        next
      }
    seen && more < 20 && $1 !~ fixture && match($0, /[^ \t]/) > indent {
      message = message " // " substr($0, RSTART)
      more++
      next
    }
    seen { exit }
    END { if (seen) print where "\t" message }
  ' "$1") || found=
  if [[ -z $found ]]; then
    found=$(awk '/^panic: / || /^--- FAIL: / { print "none\t" $0; exit }' "$1") || found=
  fi
  if [[ -z $found ]]; then
    printf 'FAIL none the fixture printed no failure line, panic or test result\n'
    return 0
  fi
  where=${found%%$'\t'*} message=${found#*$'\t'}
  printf 'FAIL %s %s\n' "$where" "$(publishable "$message")"
}

stage_reason() {
  case $stage in
    archive) printf 'the worker archive did not match its manifest' ;;
    compile) printf 'the fixture did not compile against the tested source' ;;
    kind | controller | gvisor | import) printf 'the Kind cluster setup failed at this stage' ;;
    driver-image) printf 'the worker image could not be loaded into Docker for the driver container' ;;
    driver) printf 'the driver container did not start or has no address on the kind network' ;;
    session-store) printf 'the session database for the command arm did not start on the kind network' ;;
    bootstrap) printf 'the fixture did not reach bootstrap-ready; the FAIL row says where it stopped' ;;
    cases) printf '%s of %s cases have evidence; each BLOCKED row above says what its case lacks' "${passed:-0}" "${#arms[@]}" ;;
    *) printf 'the driver stopped at this stage' ;;
  esac
}

check_source() {
  local source=$1 head
  [[ $source =~ ^[0-9a-f]{40}$ ]] || fail 'invalid candidate commit'
  head=$(git -C "$root" rev-parse HEAD)
  if [[ $source != "$head" ]]; then
    [[ $(git -C "$root" show -s --format=%P "$head") == "$source" ]] || fail 'candidate is not the workflow commit or its sole parent'
    git -C "$root" diff --quiet "$source" "$head" -- . \
      ':(exclude).github/workflows/hub-file-restart-kind.yaml' \
      ':(exclude)scripts/e2e/retro-checkout-kind.sh' \
      ':(exclude)scripts/e2e/testdata/retro-checkout/**' || fail 'candidate and workflow differ outside the checkout proof'
  fi
}

archive_config() {
  local archive=$1 digest=$2 source=$3 manifest config bytes
  manifest=$(tar -xOf "$archive" index.json | jq -er '
    .manifests | select(length == 1) | .[0]
    | select(.mediaType == "application/vnd.oci.image.manifest.v1+json")
    | .digest | select(test("^sha256:[0-9a-f]{64}$"))') || fail 'worker OCI archive has no single manifest'
  [[ $manifest == "$digest" ]] || fail 'worker OCI manifest differs from the expected digest'
  bytes=$(tar -xOf "$archive" "blobs/sha256/${manifest#sha256:}" | sha256sum)
  [[ sha256:${bytes%% *} == "$digest" ]] || fail 'worker OCI manifest bytes do not match the digest'
  config=$(tar -xOf "$archive" "blobs/sha256/${manifest#sha256:}" | jq -er '
    .config | select(.mediaType == "application/vnd.oci.image.config.v1+json")
    | .digest | select(test("^sha256:[0-9a-f]{64}$"))') || fail 'worker OCI manifest has no config'
  bytes=$(tar -xOf "$archive" "blobs/sha256/${config#sha256:}" | sha256sum)
  [[ sha256:${bytes%% *} == "$config" ]] || fail 'worker OCI config bytes do not match the digest'
  tar -xOf "$archive" "blobs/sha256/${config#sha256:}" | jq -e --arg source "$source" '
    .os == "linux" and .architecture == "amd64" and .config.Labels["org.opencontainers.image.revision"] == $source' >/dev/null ||
    fail 'worker OCI platform or source revision differs from the handoff'
  printf '%s\n' "$config"
}

if [[ $# == 2 && $1 == source-check ]]; then
  check_source "$2"
  exit
fi
if [[ $# == 4 && $1 == archive-check ]]; then
  [[ $2 == /* && -f $2 && $3 =~ ^sha256:[0-9a-f]{64}$ && $4 =~ ^[0-9a-f]{40}$ ]] || fail 'invalid archive check inputs'
  archive_config "$2" "$3" "$4"
  exit
fi
[[ $# == 6 ]] || fail 'usage: retro-checkout-kind.sh CANDIDATE ARCHIVE MANIFEST PUBLISHER_RUN worker|command RESULT_FILE'
source=$1 archive=$2 digest=$3 publisher=$4 mode=$5 result=$6
[[ ${GITHUB_ACTIONS:-} == true && ${RUNNER_OS:-} == Linux && ${RUNNER_ARCH:-} == X64 && ${GITHUB_EVENT_NAME:-} == workflow_dispatch ]] ||
  fail 'use the manual hosted Linux checkout proof'
[[ $archive == /* && -f $archive && $digest =~ ^sha256:[0-9a-f]{64}$ && $publisher =~ ^[1-9][0-9]*$ && $result == "$RUNNER_TEMP/retrospective-checkout-$mode.txt" ]] ||
  fail 'worker archive, expected manifest, publisher and result path are required'
case $mode in
  worker)
    testname=TestCheckout643MountedRetro
    arms=(wrong-provenance fresh same-pod-replacement physical-pod-replacement) ;;
  command)
    testname=TestCheckout643CommandRetro
    arms=(command-refusal-no-adapter command-fresh command-wrong-directory) ;;
  *) fail 'select worker or command' ;;
esac

check_source "$source"
tree=$(git -C "$root" rev-parse "$source^{tree}")
repo=ghcr.io/cybermonklabs/legion-worker
image=$repo@$digest
work=$(mktemp -d "$RUNNER_TEMP/retro-checkout.XXXXXXXX")
stage=archive
kind_cluster=
checkout=
cleanup() {
  local status=$?
  trap - EXIT HUP INT TERM
  if [[ -n $kind_cluster ]]; then
    if ! { kind_sandbox_remove_container "$kind_cluster-retro-$mode" && kind_sandbox_remove_container "$kind_cluster-retro-$mode-pg"; } >"$work/driver-cleanup.private" 2>&1; then
      printf 'BLOCKED %s driver-cleanup\n' "$mode" >>"$result"
      status=1
    fi
    if kind_sandbox_teardown 0 "$work" >"$work/cleanup.private" 2>&1; then
      printf 'CLEANUP %s removed\n' "$mode" >>"$result"
    else
      printf 'BLOCKED %s cleanup\n' "$mode" >>"$result"
      status=1
    fi
  fi
  if [[ -n $checkout ]] && ! git -C "$root" worktree remove "$checkout" >"$work/checkout-cleanup.private" 2>&1; then
    printf 'BLOCKED %s source-cleanup\n' "$mode" >>"$result"
    status=1
  fi
  if (( status != 0 )); then
    printf 'BLOCKED %s %s exit=%s %s\n' "$mode" "$stage" "$status" "$(stage_reason)" >>"$result"
  fi
  cat "$result"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
printf 'CHECKOUT_PROOF v=1 workflow=%s source=%s tree=%s manifest=%s publisher_run=%s arm=%s\n' \
  "$(git -C "$root" rev-parse HEAD)" "$source" "$tree" "$digest" "$publisher" "$mode" >"$result"

config_id=$(archive_config "$archive" "$digest" "$source" 2>"$work/archive.private")
stage=compile
checkout=$work/source
if ! git -C "$root" worktree add --detach "$checkout" "$source" >"$work/source.private" 2>&1; then
  checkout=
  fail 'could not materialize the tested source'
fi
fixture=$root/scripts/e2e/testdata/retro-checkout
pkg=$checkout/packages/daemon/internal/daemon
jq -n --arg pkg "$pkg" --arg fixture "$fixture" '{Replace:{
  ($pkg+"/installed_checkout_mounted_test.go"):($fixture+"/mounted.go.txt"),
  ($pkg+"/installed_checkout_command_test.go"):($fixture+"/command.go.txt")}}' >"$work/overlay.json"
cp -- "$fixture/acp-observer.cjs" "$work/observe.cjs"
mkdir -p "$work/tmp" "$work/storage"
stamp=$(/usr/bin/bash "$checkout/packages/envoy/scripts/nats-server-stamp.sh" 2>"$work/stamp.private")
mapfile -t stamp_flags <<<"$stamp"
CGO_ENABLED=0 go -C "$checkout/packages/daemon" test -c "${stamp_flags[@]}" -tags e2e \
  -overlay "$work/overlay.json" -o "$work/retro-checkout.test" ./internal/daemon >"$work/compile.private" 2>&1

stage=kind
# shellcheck source=lib/kind-sandbox.sh
. "$checkout/scripts/e2e/lib/kind-sandbox.sh"
# shellcheck source=lib/role-namespaces.sh
. "$checkout/scripts/e2e/lib/role-namespaces.sh"
# shellcheck source=lib/go-tests-passed.sh
. "$checkout/scripts/e2e/lib/go-tests-passed.sh"
suffix=${work##*.}
{
  kind_sandbox_install_kind "$work"
  kind_sandbox_create "retro-checkout-${suffix,,}" "$work" "$work/storage"
} >"$work/kind.private" 2>&1
stage=controller
controller=registry.k8s.io/agent-sandbox/agent-sandbox-controller
controller_digest=sha256:b2160ee08dd4f2285b382d4b5073948891adfacbc9808a4ba9cf247766243c8c
{
  kind_sandbox_deadline 180 curl -fsSLo "$work/sandbox.yaml" "$kind_agent_sandbox_url"
  printf '%s  %s\n' "$kind_agent_sandbox_sha256" "$work/sandbox.yaml" | sha256sum -c -
  sed "s|image: $controller:v1.0.3$|image: $controller@$controller_digest|" "$work/sandbox.yaml" >"$work/sandbox-pinned.yaml"
  grep -Fq "image: $controller@$controller_digest" "$work/sandbox-pinned.yaml"
  kind_sandbox_load_image "$controller@$controller_digest"
  kind_k_within 120 apply -f "$work/sandbox-pinned.yaml"
  kind_k_within 360 -n agent-sandbox-system rollout status deployment/agent-sandbox-controller --timeout=300s
} >"$work/controller.private" 2>&1
stage=gvisor
kind_sandbox_install_gvisor "$work" >"$work/gvisor.private" 2>&1
stage=import
{
  kind_sandbox_deadline 1800 docker exec -i "$kind_node" ctr -n k8s.io images import --digests --base-name "$repo" - <"$archive"
  kind_sandbox_deadline 60 docker exec "$kind_node" crictl inspecti -o json "$image" |
    jq -e --arg image "$image" --arg source "$source" --arg config "$config_id" '
      (.status.repoDigests | any(. == $image)) and .status.id == $config and
      .info.imageSpec.config.Labels["org.opencontainers.image.revision"] == $source'
  kind_sandbox_internal_kubeconfig "$work/kubeconfig-internal"
} >"$work/import.private" 2>&1
printf 'INSTALLED_IMAGE image=%s config=%s revision=%s controller=%s@%s\n' "$image" "$config_id" "$source" "$controller" "$controller_digest" >>"$result"

# The driver serves the run's git origin with git's http-backend, so it runs in the worker image,
# the one image here that holds git, loaded into Docker from the same checked archive.
stage=driver-image
driver_image=localhost/legion-retro-checkout-driver:${config_id#sha256:}
{
  kind_sandbox_deadline 900 skopeo copy --quiet "oci-archive:$archive" "docker-daemon:$driver_image"
  [[ $(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$driver_image") == "$source" ]]
} >"$work/driver-image.private" 2>&1

stage=driver
driver=$kind_cluster-retro-$mode
docker run -d --name "$driver" --cpus 2 --memory 2g --network kind --user "$(id -u):$(id -g)" \
  -v "$work:$work" -e HOME=/tmp --entrypoint sleep "$driver_image" infinity >"$work/driver-start.private" 2>&1
driver_host=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$driver")
[[ $driver_host =~ ^[0-9]+[.][0-9]+[.][0-9]+[.][0-9]+$ ]]

# The installed launcher keeps a Claude Code session in the session database before any checkout
# step, so the command arm gets a database of its own; the worker arm's observer agent keeps none.
session_dsn=
if [[ $mode == command ]]; then
  stage=session-store
  pg=$kind_cluster-retro-$mode-pg
  {
    kind_sandbox_deadline 600 docker run -d --init --name "$pg" --cpus 2 --memory 2g --shm-size 1g --tmpfs /var/lib/postgresql --network kind \
      -e POSTGRES_PASSWORD=p ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442 \
      postgres -c max_connections=200
    ready=false
    for _ in {1..90}; do
      if docker exec "$pg" pg_isready -h 127.0.0.1 -p 5432 -U postgres; then ready=true; break; fi
      sleep 1
    done
    [[ $ready == true ]]
    docker exec "$pg" psql -q -U postgres -c 'create database sessions'
  } >"$work/session-store.private" 2>&1
  pg_ip=$(docker inspect -f '{{(index .NetworkSettings.Networks "kind").IPAddress}}' "$pg")
  [[ $pg_ip =~ ^[0-9]+[.][0-9]+[.][0-9]+[.][0-9]+$ ]]
  session_dsn="postgres://postgres:p@$pg_ip:5432/sessions?sslmode=disable"
fi

stage=cases
driver_status=0
# shellcheck disable=SC2016
docker exec -e LEGION_E2E_KUBECONFIG="$work/kubeconfig-internal" -e LEGION_E2E_KUBE_CONTEXT="$kind_context" \
  -e LEGION_E2E_IMAGE="$image" -e LEGION_E2E_IMAGE_CONFIG_ID="$config_id" -e LEGION_E2E_WORK="$work" \
  -e CHECKOUT630_ROLE_ENTER="$role_enter_sh" -e CHECKOUT643_ACP_PRELOAD="$work/observe.cjs" -e CHECKOUT643_MODE="$mode" -e TMPDIR="$work/tmp" \
  -e LEGION_E2E_STREAM_HOST="$driver_host" -e CHECKOUT643_SESSION_DSN="$session_dsn" "$driver" \
  sh -c 'set -eu
    printf "CHECKOUT_DRIVER_SHELL\n"
    test -n "$LEGION_E2E_STREAM_HOST"
    printf "CHECKOUT_DRIVER_ADDRESS\n"
    exec "$0" -test.count=1 -test.timeout=14m -test.v -test.run "^$1$"' \
  "$work/retro-checkout.test" "$testname" >"$work/cases.private" 2>&1 || driver_status=$?
fixture_log='^(installed_checkout_(mounted|command)_test[.]go|(mounted|command)[.]go[.]txt):[0-9]+:$'
{
  printf 'DRIVER %s exit=%s\n' "$mode" "$driver_status"
  awk -v mode="$mode" -v test="$testname" -v fixture="$fixture_log" '
    $0=="CHECKOUT_DRIVER_SHELL" { print "PHASE", mode, "driver-shell" }
    $0=="CHECKOUT_DRIVER_ADDRESS" { print "PHASE", mode, "driver-address" }
    NF==3 && $1=="===" && $2=="RUN" && $3==test { print "PHASE", mode, "driver-test" }
    NF==3 && $1 ~ fixture && $2=="CHECKOUT_PHASE" &&
      $3 ~ /^(environment|configuration|runtime|issue-pod|roles-image|architect-worker|history|wrong-copy|bootstrap-ready|wrong-provenance|fresh|unpublished-edits|same-pod-replacement|physical-pod-replacement|command-observer|command-refusal-no-adapter|command-fresh|command-wrong-directory)$/ {
        print "PHASE", mode, $3
      }
  ' "$work/cases.private"
  awk -v fixture="$fixture_log" -v image="$image" -v config="$config_id" '
    NF==5 && $1 ~ fixture && $2=="POD_IMAGE" && $3 ~ /^uid=[0-9a-f-]+$/ && $4=="image=" image &&
      ($5=="imageID=" image || $5=="imageID=" config) { print $2, $3, $4, $5 }
  ' "$work/cases.private"
  refusal=$(awk -v fixture="$fixture_log" '
    $1 ~ fixture && $2=="CHECKOUT_REFUSAL" { $1 = ""; $2 = ""; sub(/^ +/, ""); print; exit }
  ' "$work/cases.private") || refusal=
  if [[ -n $refusal ]]; then
    printf 'REFUSAL %s %s\n' "${arms[0]}" "$(publishable "$refusal")"
  fi
  if (( driver_status != 0 )); then
    fixture_failure "$work/cases.private"
  fi
} >>"$result"
status=$driver_status
go_tests_passed "$work/cases.private" "$testname" >/dev/null || status=1
if [[ $(grep -Fxc "PHASE $mode bootstrap-ready" "$result") != 1 ]]; then
  stage=bootstrap
  exit 1
fi
passed=0
for arm in "${arms[@]}"; do
  if case_evidence=$(awk -v arm="$arm" -v status="$status" -v fixture="$fixture_log" '
    FILENAME==ARGV[1] && $1=="POD_IMAGE" { matching[$2]++; next }
    $1 ~ fixture && $2=="POD_IMAGE" { reported[$3]++ }
    $1 ~ fixture && $2=="RAN" && $3==arm && $4 ~ /^uid=[0-9a-f-]+$/ {
      count++
      pod=$4
      line=(status ? "PARTIAL" : "RAN") " " arm " " pod
      if (arm=="physical-pod-replacement" && $5=="->" && $6 ~ /^[0-9a-f-]+$/) {
        replacement="uid=" $6
        line=line " new-uid=" $6
      }
      for (i=5; i<=NF; i++) {
        if ($i ~ /^(generation|generations|sibling-generation|pid:start|old-worker|no-retro-connection)=[0-9,:]+$/ ||
            $i ~ /^(head|wrong|unpublished|HEAD|jj-parent|origin-pull|origin-master)=[0-9a-f]+$/ ||
            $i ~ /^(edit|files)=unchanged$/ || $i ~ /^review-env=(absent|reviewed)$/ ||
            (arm=="physical-pod-replacement" && ($i ~ /^workspace=(same|other)$/ || $i ~ /^carried-(unpublished|edits)=(yes|no)$/)) ||
            ((arm=="wrong-provenance" || arm=="command-refusal-no-adapter") && ($i ~ /^refusal=(spawn|role-init)$/ || $i ~ /^launcher-exit=-?[0-9]+$/ ||
              $i ~ /^(no-process|reason-text)=(true|false)$/))) line=line " " $i
      }
      if (arm=="command-fresh") line=line " process-cwd=match workspace-cwd=match acp-cwd=match"
      if (arm=="command-wrong-directory") line=line " process-cwd=mismatch workspace-cwd=mismatch acp-cwd=mismatch"
    }
    END {
      if (count==0) { print "no RAN line: the fixture stopped before this case finished"; exit 1 }
      if (count!=1) { print count " RAN lines for one case"; exit 1 }
      if (matching[pod]!=1) { print "no published POD_IMAGE line with the installed image for the case pod " pod; exit 1 }
      if (reported[pod]!=1) { print "the fixture reported the case pod " pod " " (reported[pod]+0) " times in POD_IMAGE"; exit 1 }
      if (arm=="physical-pod-replacement") {
        if (replacement=="" || replacement==pod) { print "no new pod uid after the physical replacement of " pod; exit 1 }
        if (matching[replacement]!=1 || reported[replacement]!=1) { print "no single published POD_IMAGE line for the new pod " replacement; exit 1 }
      }
      print line
    }' "$result" "$work/cases.private"); then
    printf '%s\n' "$case_evidence" >>"$result"
    passed=$((passed + 1))
  else
    printf 'BLOCKED %s %s\n' "$arm" "${case_evidence:-the case evidence could not be read}" >>"$result"
    status=1
  fi
done
(( status == 0 )) || exit 1
printf 'CASES %s %s/%s\n' "$mode" "${#arms[@]}" "${#arms[@]}" >>"$result"
