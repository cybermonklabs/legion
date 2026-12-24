#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
evidence=${ONE_MACHINE_COMPOSE_ROLE_SEND_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-one-machine.XXXXXXXX")}
mkdir -p "$evidence"
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

# Each named case of the one-machine setup, then the subtest of TestOneMachineComposeRoleSend that
# carries it.
cases=(
  straight-send=straight-send
  restore=restore
  durable-write=durable-write
  running-hub=running-hub
  callout=callout
  database-user=database-user
  token-file=token-file
  local-user=local-user
  Postgres=local-user/Postgres
  Docker-group=local-user/Docker-group
  port-squat=local-user/port-squat
  port-refusal=local-user/port-refusal
  token-scan=local-user/token-scan
  provisioning-rerun=provisioning-rerun
  renewal=renewal
  restart=restart
)
users=(envoy-scenario-session envoy-scenario-probe envoy-scenario-dispatch envoy-single-node)
groups=(envoy-sessions envoy-dispatch)
run=$(head -c 6 /dev/urandom | od -An -tx1 | tr -d ' \n')
project=onemachine-$run
image=
made=
check=prerequisites
started=$(date +%s)

remove_leftovers() {
  local label user group
  for label in "com.docker.compose.project=$project" "legion-e2e-run=$project"; do
    docker ps -aq --filter "label=$label" | xargs -r docker rm -f -v >/dev/null 2>&1 || :
    docker volume ls -q --filter "label=$label" | xargs -r docker volume rm -f >/dev/null 2>&1 || :
    docker network ls -q --filter "label=$label" | xargs -r docker network rm >/dev/null 2>&1 || :
  done
  docker image rm "ghcr.io/cybermonklabs/legion/envoy:$project" >/dev/null 2>&1 || :
  [ -n "$made" ] || return 0
  sudo -n umount "/opt/$project/tmpfs" >/dev/null 2>&1 || :
  sudo -n rm -rf "/opt/$project" "/var/lib/$project" || :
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
  run_verdict "$status" "one machine compose role send e2e: PASS in $(($(date +%s) - started))s" \
    "one machine compose role send e2e: FAIL at $check after $(($(date +%s) - started))s; the evidence is in $evidence"
}
trap cleanup EXIT

fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}

for tool in docker go git bun python3 od sudo getent; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
sudo -n true 2>/dev/null || fail "sudo asks for a password: the proof makes OS users and runs the install script through sudo"
docker info >/dev/null 2>&1 || fail "docker info failed: this proof needs a rootful Docker Engine it may start containers on"
docker compose version >/dev/null 2>&1 || fail "docker compose is not installed: the proof runs the real compose file"
[ -d "$root/node_modules" ] || fail "this checkout has no node_modules: run bun install --frozen-lockfile --ignore-scripts first, since the session's client is packages/envoy-client's"
for user in "${users[@]}"; do
  ! getent passwd "$user" >/dev/null || fail "this machine has the user $user: the proof makes and removes the setup's users, so it runs on a disposable machine with no installation"
done
for group in "${groups[@]}"; do
  ! getent group "$group" >/dev/null || fail "this machine has the group $group: the proof runs on a disposable machine with no installation"
done
made=1

check=envoy-image
commit=$(git -C "$root" rev-parse HEAD)
image=legion-e2e-one-machine-envoy:$commit-$run
echo "building $image from packages/envoy/docker/Dockerfile (envoy-image.log)"
docker build -f "$root/packages/envoy/docker/Dockerfile" --build-arg "LEGION_COMMIT=$commit" -t "$image" "$root" \
  >"$evidence/envoy-image.log" 2>&1 || fail "the Envoy image of $commit did not build; see envoy-image.log"
built=$(date +%s)
echo "the Envoy image built in $((built - started))s"

check=scenario
echo "running TestOneMachineComposeRoleSend as compose project $project (go-test.json, go-test.stderr)"
tested=0
(
  cd "$root/packages/envoy"
  ONEMACHINE_ENVOY_IMAGE=$image ONEMACHINE_PROJECT=$project \
    exec go test -tags onemachine -count=1 -timeout 45m -run '^TestOneMachineComposeRoleSend$' -v -json ./internal/singlenodetest/
) >"$evidence/go-test.json" 2>"$evidence/go-test.stderr" || tested=$?
echo "the scenario's go test exited $tested after $(($(date +%s) - built))s"

check=cases
echo "writing each named case's outcome to cases.tsv"
python3 - "$evidence/go-test.json" "$evidence/cases.tsv" TestOneMachineComposeRoleSend "${cases[@]}" <<'PY'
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
