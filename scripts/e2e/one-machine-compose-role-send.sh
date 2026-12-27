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

role_send=TestOneMachineComposeRoleSend
move=TestOneMachineComposeMove
cases=(
  "live-holder=$role_send/live-holder"
  "no-holder=$role_send/no-holder"
  "same-id=$role_send/same-id"
  "both-routes=$role_send/both-routes"
  "no-listener=$role_send/no-listener"
  "forged-hand-over=$role_send/forged-hand-over"
  "running-hub=$role_send/running-hub"
  "callout=$role_send/callout"
  "database-user=$role_send/database-user"
  "provisioning-rerun=$role_send/provisioning-rerun"
  "standalone-dispatch-credential=$role_send/standalone-dispatch-credential"
  "private-project=$role_send/private-project"
  "local-user=$role_send/local-user"
  "standalone-reconnect=$role_send/standalone-reconnect"
  "renewal=$role_send/renewal"
  "restart=$role_send/restart"
  "move-in-place=$move/move-in-place"
  "image-alone=$move/image-alone"
)
users=(envoy-scenario-session envoy-scenario-probe envoy-scenario-dispatch envoy-single-node)
groups=(envoy-sessions envoy-dispatch)
run=$(head -c 6 /dev/urandom | od -An -tx1 | tr -d ' \n')
project=onemachine-$run
image=
made=
work=
check=prerequisites
started=$(date +%s)

remove_leftovers() {
  local label user group parent
  for label in "com.docker.compose.project=$project-dispatch" "com.docker.compose.project=$project" "legion-e2e-run=$project"; do
    docker ps -aq --filter "label=$label" | xargs -r docker rm -f -v >/dev/null 2>&1 || :
    docker volume ls -q --filter "label=$label" | xargs -r docker volume rm -f >/dev/null 2>&1 || :
    docker network ls -q --filter "label=$label" | xargs -r docker network rm >/dev/null 2>&1 || :
  done
  docker image rm "ghcr.io/cybermonklabs/legion/envoy:0.0.0-$project" >/dev/null 2>&1 || :
  [ -n "$made" ] || return 0
  for parent in /srv /var/lib; do
    sudo -n umount "$parent/$project-setup/tmpfs" "$parent/$project-setup/opened/"* >/dev/null 2>&1 || :
    sudo -n rm -rf "$parent/$project-setup" || :
  done
  sudo -n rm -rf "/var/lib/$project" || :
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
  run_verdict "$status" "one machine compose role send e2e: PASS in $(($(date +%s) - started))s" \
    "one machine compose role send e2e: FAIL at $check after $(($(date +%s) - started))s; the evidence is in $evidence"
}
trap cleanup EXIT

fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}

for tool in docker go git python3 od sudo getent curl tar; do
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
PATH=$work/bin:$PATH
(cd "$root" && bun install --frozen-lockfile --ignore-scripts) >>"$evidence/bun.log" 2>&1 ||
  fail "bun install --frozen-lockfile --ignore-scripts failed in this checkout; see bun.log"

check=envoy-image
commit=$(git -C "$root" rev-parse HEAD)
image=legion-e2e-one-machine-envoy:$commit-$run
echo "building $image from packages/envoy/docker/Dockerfile (envoy-image.log)"
docker build -f "$root/packages/envoy/docker/Dockerfile" -t "$image" "$root" \
  >"$evidence/envoy-image.log" 2>&1 || fail "the Envoy image of $commit did not build; see envoy-image.log"
built=$(date +%s)
echo "the Envoy image built in $((built - started))s"
postgres_image=$(python3 -c 'import pathlib, re, sys; text = pathlib.Path(sys.argv[1]).read_text(); match = re.search(r"name = \"ci_pgvector_textsearch\",\s+digest = \"(sha256:[0-9a-f]{64})\",\s+image = \"(ghcr.io/cybermonklabs/legion/ci)\"", text); sys.exit("no ci_pgvector_textsearch row") if match is None else print(f"{match[2]}@{match[1]}")' "$root/bazel/images/images.MODULE.bazel") ||
  fail "bazel/images/images.MODULE.bazel pins no ci_pgvector_textsearch image for Dispatch's Postgres"

check=scenario
echo "running $role_send and $move as compose project $project (go-test.json, go-test.stderr)"
tested=0
(
  cd "$root/packages/envoy"
  ONEMACHINE_ENVOY_IMAGE=$image ONEMACHINE_PROJECT=$project \
    ONEMACHINE_POSTGRES_IMAGE=$postgres_image ONEMACHINE_EVIDENCE_DIR=$evidence \
    exec go test -tags onemachine -count=1 -timeout 75m -run "^($role_send|$move)\$" -v -json ./internal/singlenodetest/
) >"$evidence/go-test.json" 2>"$evidence/go-test.stderr" || tested=$?
echo "the scenario's go test exited $tested after $(($(date +%s) - built))s"

check=cases
echo "writing each named case's outcome to cases.tsv"
python3 - "$evidence/go-test.json" "$evidence/cases.tsv" "${cases[@]}" <<'PY'
import json
import re
import sys

path, written, cases = sys.argv[1], sys.argv[2], [entry.split("=", 1) for entry in sys.argv[3:]]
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
for parent in dict.fromkeys(test.split("/", 1)[0] for _, test in cases):
    print(f"{parent}: {outcomes.get(parent, 'missing')}")
    if outcomes.get(parent) == "fail":
        sys.stdout.write("".join(output.get(parent, [])))
with open(written, "w", encoding="utf-8") as table:
    for case, test in cases:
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
