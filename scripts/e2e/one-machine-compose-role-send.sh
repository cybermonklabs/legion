#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
evidence=${ONE_MACHINE_COMPOSE_ROLE_SEND_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-one-machine.XXXXXXXX")}
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

cases=(
  installed-lifecycle=installed-lifecycle
  release-pins=release-pins
  straight-send=straight-send
  public-authority=public-authority
  operator-example=operator-example
  private-projection-controls=private-projection-controls
  authority-routes=authority-routes
  restore=restore
  durable-write=durable-write
  running-hub=running-hub
  callout=callout
  database-user=database-user
  token-file=token-file
  direct-preflight=direct-preflight
  local-user=local-user
  Postgres=local-user/Postgres
  Docker-group=local-user/Docker-group
  port-squat=local-user/port-squat
  port-refusal=local-user/port-refusal
  token-scan=local-user/token-scan
  same-release=same-release
  broker-first=broker-first
  provisioning-rerun=provisioning-rerun
  renewal=renewal
  restart=restart
  hub-config-reload=hub-config-reload
  reset=reset
  capture-authority=capture-authority
  host-adoption=host-adoption
  host-adoption-delivery-incomplete=host-adoption-delivery-incomplete
  host-release-pins=host-release-pins
  host-public-authority=host-public-authority
  host-operator-example=host-operator-example
  host-private-projection-controls=host-private-projection-controls
  host-authority-routes=host-authority-routes
  host-socket-protection=host-socket-protection
  host-socket-transport=host-socket-transport
  host-direct-preflight=host-direct-preflight
  host-interrupted-lifecycle=host-interrupted-lifecycle
  host-failed-replacement=host-failed-replacement
  host-updater-policy=host-updater-policy
  host-concurrent-deploy=host-concurrent-deploy
  host-issuer-required-reads=host-issuer-required-reads
  host-renewal=host-renewal
  host-restart=host-restart
  host-hub-config-reload=host-hub-config-reload
  host-reset=host-reset
  host-capture-authority=host-capture-authority
  host-disabled-adoption=host-disabled-adoption
  host-disabled-updater-policy=host-disabled-updater-policy
  host-disabled-public-authority=host-disabled-public-authority
  named-private=named-private
  named-settings=named-settings
  named-unlisted=named-unlisted
  standalone-dispatch-credential=standalone-dispatch-credential
  standalone-reconnect=standalone-reconnect
)
users=(envoy-scenario-session envoy-scenario-probe envoy-scenario-dispatch envoy-single-node)
authority_paths=(integrated host host-disabled named)
if [ -n "${ONEMACHINE_AUTHORITY_PATH:-}" ]; then
  case "$ONEMACHINE_AUTHORITY_PATH" in
    integrated|host|host-disabled|named) authority_paths=("$ONEMACHINE_AUTHORITY_PATH") ;;
    *) echo "ONEMACHINE_AUTHORITY_PATH must be integrated, host, host-disabled or named" >&2; exit 2 ;;
  esac
  selected_cases=()
  for entry in "${cases[@]}"; do
    partition=integrated
    case "$entry" in
      host-disabled-*) partition=host-disabled ;;
      host-*) partition=host ;;
      named-*|standalone-*) partition=named ;;
    esac
    [ "$partition" != "$ONEMACHINE_AUTHORITY_PATH" ] || selected_cases+=("$entry")
  done
  cases=("${selected_cases[@]}")
fi
groups=(envoy-sessions envoy-dispatch envoy-project-authority envoy-issuer-public envoy-single-node)
run=$(head -c 6 /dev/urandom | od -An -tx1 | tr -d ' \n')
project=onemachine-$run
image=
made=
work=
seed_input=${ONEMACHINE_SEED_INPUT:-}
seed_output=${ONEMACHINE_SEED_OUTPUT:-}
seed_output_ready=
test_parent=TestOneMachineComposeRoleSend
check=prerequisites
started=$(date +%s)

remove_leftovers() {
  local label user group parent
  for label in "com.docker.compose.project=$project-dispatch" "com.docker.compose.project=$project" "legion-e2e-run=$project"; do
    docker ps -aq --filter "label=$label" | xargs -r docker rm -f -v >/dev/null 2>&1 || :
    docker volume ls -q --filter "label=$label" | xargs -r docker volume rm -f >/dev/null 2>&1 || :
    docker network ls -q --filter "label=$label" | xargs -r docker network rm >/dev/null 2>&1 || :
  done
  docker image rm "ghcr.io/cybermonklabs/legion/envoy:$project" >/dev/null 2>&1 || :
  [ -n "$made" ] || return 0
  for parent in /srv /var/lib; do
    sudo -n umount "$parent/$project-setup/tmpfs" >/dev/null 2>&1 || :
    sudo -n rm -rf "$parent/$project-setup" || :
  done
  sudo -n rm -rf "/var/lib/$project" || :
  dispatch_uid=$(id -u envoy-scenario-dispatch 2>/dev/null || :)
  if [ -n "$dispatch_uid" ]; then
    sudo -n loginctl disable-linger envoy-scenario-dispatch >/dev/null 2>&1 || :
    sudo -n systemctl stop "user@$dispatch_uid.service" >/dev/null 2>&1 || :
  fi
  for user in "${users[@]}"; do
    sudo -n pkill -KILL -u "$user" >/dev/null 2>&1 || :
    sudo -n userdel -r "$user" >/dev/null 2>&1 || :
  done
  for group in "${groups[@]}"; do sudo -n groupdel "$group" >/dev/null 2>&1 || :; done
}

cleanup() {
  local status=$?
  if command -v docker >/dev/null; then
    remove_leftovers
    [ -z "$image" ] || docker image rm -f "$image" >/dev/null 2>&1 || :
  fi
  [ -z "$work" ] || rm -rf -- "$work"
  if [ "$status" -ne 0 ] && [ -n "$seed_output_ready" ]; then
    sudo -n rm -f -- "$seed_output/seed.tar" "$seed_output/manifest.json" "$seed_output/.manifest.json" || :
  fi
  run_verdict "$status" "one machine compose role send e2e: PASS in $(($(date +%s) - started))s" \
    "one machine compose role send e2e: FAIL at $check after $(($(date +%s) - started))s; the evidence is in $evidence"
}
trap cleanup EXIT

fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}

for tool in docker go git python3 od sudo getent curl tar ip; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
[ "$(uname -m)" = x86_64 ] || fail "this machine is $(uname -m): the Envoy image the setup runs is linux/amd64"
python3 -c 'import yaml' 2>/dev/null ||
  fail "python3 has no PyYAML: reading Bun's row of .github/ci-tools.yaml needs python3-yaml; install it"
sudo -n true 2>/dev/null || fail "sudo asks for a password: the proof makes OS users and runs the install script through sudo"
docker info >/dev/null 2>&1 || fail "docker info failed: this proof needs a rootful Docker Engine it may start containers on"
docker compose version >/dev/null 2>&1 || fail "docker compose is not installed: the proof runs the real compose file"
for user in "${users[@]}"; do
  ! getent passwd "$user" >/dev/null || fail "this machine has the user $user: the proof makes and removes the setup's users, so it runs on a disposable machine with no installation"
done
for group in "${groups[@]}"; do
  ! getent group "$group" >/dev/null || fail "this machine has the group $group: the proof runs on a disposable machine with no installation"
done
if [ -n "$seed_input" ] || [ -n "$seed_output" ]; then
  [ -z "$seed_input" ] || [ -z "$seed_output" ] || fail "ONEMACHINE_SEED_INPUT and ONEMACHINE_SEED_OUTPUT are mutually exclusive"
  [[ ${ONEMACHINE_SEED_RUN:-} =~ ^[1-9][0-9]*-[1-9][0-9]*$ ]] || fail "ONEMACHINE_SEED_RUN must name this workflow run and attempt"
  seed_path=${seed_input:-$seed_output}
  seed_path=$(python3 - "$seed_path" "$evidence" "$seed_output" <<'PY'
import pathlib
import sys

path, evidence = pathlib.Path(sys.argv[1]), pathlib.Path(sys.argv[2]).resolve()
if not path.is_absolute():
    sys.exit("the seed directory must be absolute")
path = path.resolve(strict=False)
if path == evidence or path in evidence.parents or evidence in path.parents:
    sys.exit("the seed credentials must be outside and separate from the evidence directory")
if sys.argv[3]:
    path.mkdir(mode=0o700, parents=True, exist_ok=True)
    path = path.resolve(strict=True)
if not path.is_dir():
    sys.exit("the seed path must be a directory")
if sys.argv[3] and any(path.iterdir()):
    sys.exit("the seed output directory must be empty")
if not sys.argv[3] and not all((path / name).is_file() for name in ("seed.tar", "manifest.json")):
    sys.exit("the seed input needs seed.tar and manifest.json")
print(path)
PY
  ) || fail "invalid seed directory"
  if [ -n "$seed_output" ]; then
    [ "${ONEMACHINE_AUTHORITY_PATH:-}" = integrated ] || fail "the seed producer requires ONEMACHINE_AUTHORITY_PATH=integrated"
    seed_output=$seed_path
    seed_output_ready=1
    export ONEMACHINE_SEED_OUTPUT=$seed_output
    test_parent=TestOneMachineComposeSeed
    cases=(seed-first-install=seed-first-install)
  else
    seed_input=$seed_path
    export ONEMACHINE_SEED_INPUT=$seed_input
    for authority_path in "${authority_paths[@]}"; do
      prefix=
      [ "$authority_path" = integrated ] || prefix=$authority_path-
      cases+=("${prefix}seeded-install=${prefix}seeded-install")
    done
  fi
fi
made=1

check=bun
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-one-machine-work.XXXXXXXX")
row=bun-linux-x64
grep -q avx2 /proc/cpuinfo 2>/dev/null || row=bun-linux-x64-baseline
mkdir "$work/bin"
echo "fetching the Bun of .github/ci-tools.yaml's $row row and installing this checkout's node_modules (bun.log)"
# shellcheck disable=SC2016 # The nested shell expands $0, $1 and $2.
bash -c '. "$0" && ci_tools_fetch "$1" "$2"' "$root/.github/scripts/ci-tools.sh" "$row" "$work/bin/bun" \
  >"$evidence/bun.log" 2>&1 || fail "the Bun of the $row row of .github/ci-tools.yaml was not fetched; see bun.log"
chmod 0755 "$work/bin/bun"
# shellcheck disable=SC2016
bash -c '. "$0" && ci_tools_fetch jj "$1"' "$root/.github/scripts/ci-tools.sh" "$work/bin/jj" \
  >>"$evidence/bun.log" 2>&1 || fail "the pinned jj for the real autodeployer was not fetched; see bun.log"
chmod 0755 "$work/bin/jj"
PATH=$work/bin:$PATH
(cd "$root" && bun install --frozen-lockfile --ignore-scripts) >>"$evidence/bun.log" 2>&1 ||
  fail "bun install --frozen-lockfile --ignore-scripts failed in this checkout; see bun.log"

check=envoy-image
commit=$(git -C "$root" rev-parse HEAD)
if [ -n "${LEGION_COMMIT:-}" ] && [ "$LEGION_COMMIT" != "$commit" ]; then
  fail "LEGION_COMMIT does not name the checkout being tested"
fi
if [ -n "${ONEMACHINE_ENVOY_IMAGE:-}" ]; then
  image=$ONEMACHINE_ENVOY_IMAGE
  docker image inspect "$image" >"$evidence/envoy-image.json" || fail "the exact-head prebuilt image $image is not loaded"
else
  image=legion-e2e-one-machine-envoy:$commit-$run
  echo "building $image from packages/envoy/docker/Dockerfile (envoy-image.log)"
  docker build --build-arg "LEGION_COMMIT=$commit" -f "$root/packages/envoy/docker/Dockerfile" -t "$image" "$root" \
    >"$evidence/envoy-image.log" 2>&1 || fail "the Envoy image of $commit did not build; see envoy-image.log"
fi
image_revision=$(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$image") ||
  fail "cannot read the tested image revision"
[ "$image_revision" = "$commit" ] || fail "the prebuilt image revision does not name the tested checkout"
image_id=$(docker image inspect --format '{{.Id}}' "$image") || fail "cannot read the tested image identity"
printf '%s\n' "$commit" "$image_id" >"$evidence/tested-image.txt"
built=$(date +%s)
echo "the Envoy image built in $((built - started))s"
postgres_image=$(python3 -c 'import pathlib, re, sys; text = pathlib.Path(sys.argv[1]).read_text(); match = re.search(r"^const Image = \"(ghcr.io/cybermonklabs/legion/ci@sha256:[0-9a-f]{64})\"$", text, re.M); sys.exit("testpg.Image has no pinned repository image") if match is None else print(match[1])' "$root/packages/envoy/internal/testpg/testpg.go")

check=scenario
tested=0
: >"$evidence/go-test.json"
: >"$evidence/go-test.stderr"
base_project=$project
for authority_path in "${authority_paths[@]}"; do
  project=$base_project-$authority_path
  mkdir -p "$evidence/$authority_path"
  echo "running $test_parent for $authority_path as $project"
  scenario_status=0
  (
    cd "$root/packages/envoy"
    ONEMACHINE_ENVOY_IMAGE=$image ONEMACHINE_PROJECT=$project \
      ONEMACHINE_AUTHORITY_PATH=$authority_path \
      ONEMACHINE_POSTGRES_IMAGE=$postgres_image ONEMACHINE_EVIDENCE_DIR=$evidence/$authority_path \
      exec go test -tags onemachine -count=1 -timeout 75m -run "^$test_parent\$" -v -json ./internal/singlenodetest/
  ) >"$evidence/$authority_path/go-test.json" 2>"$evidence/$authority_path/go-test.stderr" || scenario_status=$?
  cat "$evidence/$authority_path/go-test.json" >>"$evidence/go-test.json"
  cat "$evidence/$authority_path/go-test.stderr" >>"$evidence/go-test.stderr"
  [ "$scenario_status" -eq 0 ] || tested=$scenario_status
  remove_leftovers
done
echo "the scenario invocations exited with aggregate status $tested after $(($(date +%s) - built))s"

check=cases
echo "writing each named case's outcome to cases.tsv"
python3 - "$evidence/go-test.json" "$evidence/cases.tsv" "$test_parent" "${cases[@]}" <<'PY'
import json
import re
import sys

path, written, parent, cases = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4:]
outcomes, output = {}, {}
with open(path, encoding="utf-8") as events:
    for line in events:
        try:
            event = json.loads(line)
        except ValueError:
            continue
        test = event.get("Test")
        if not test:
            continue
        action = event.get("Action")
        if action == "output":
            output.setdefault(test, []).append(event.get("Output", ""))
        elif action in ("pass", "fail", "skip"):
            outcomes[test] = action


def said(test):
    lines = [re.sub(r"^\s+\S+\.go:\d+: ", "", line).strip() for line in output.get(test, []) if re.match(r"^\s+\S+\.go:\d+: ", line)]
    return lines[-1] if lines else ""


problems, named = [], set()
print(f"{parent}: {outcomes.get(parent, 'missing')}")
if outcomes.get(parent) == "fail":
    sys.stdout.write("".join(output.get(parent, [])))
with open(written, "w", encoding="utf-8") as table:
    for entry in cases:
        case, subtest = entry.split("=", 1)
        test = f"{parent}/{subtest}"
        named.add(test)
        outcome = outcomes.get(test, "missing")
        why = said(test) if outcome == "skip" else ""
        table.write(f"{case}\t{outcome}\t{why}\n" if why else f"{case}\t{outcome}\n")
        print(f"{case} ({test}): {outcome}" + (f": {why}" if why else ""))
        if outcome != "pass":
            problems.append(f"{case} is {outcome}")
            if outcome == "fail":
                sys.stdout.write("".join(output.get(test, [])))
for test, outcome in sorted(outcomes.items()):
    if outcome == "skip" and test not in named:
        problems.append(f"{test} skipped")
if problems:
    sys.exit("the scenario's cases did not all pass: " + "; ".join(problems))
PY
[ "$tested" -eq 0 ] || fail "go test exited $tested though every case passed; see go-test.json and go-test.stderr"
run_end
