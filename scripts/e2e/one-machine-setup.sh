#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
evidence=${ONE_MACHINE_EVIDENCE_DIR:-}
if [ -z "$evidence" ]; then
  echo "FAIL setup: ONE_MACHINE_EVIDENCE_DIR is unset; set it to the directory the evidence goes to" >&2
  exit 1
fi
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

project=envoy-single-node
tag=0.0.0-one-machine-$$
image=ghcr.io/cybermonklabs/legion/envoy:$tag
check=prerequisites
started=$SECONDS
made=

fail() { echo "FAIL $check: $*" >&2; exit 1; }
of_project() { docker "$@" --filter "label=com.docker.compose.project=$project"; }

cleanup() {
  local status=$?
  if [ -n "$made" ]; then
    docker compose -p "$project" logs --timestamps >"$evidence/compose.log" 2>&1 || :
    docker compose -p "$project" ps --all --format json >"$evidence/containers.json" || :
    docker image rm -f "$image" >/dev/null 2>&1 || :
    if ! docker compose -p "$project" down --volumes --rmi local && run_passed "$status"; then
      check="the removal of the setup"
      status=1
    fi
  fi
  run_verdict "$status" "one machine setup e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "one machine setup e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

for tool in docker go sudo systemctl; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
docker compose version || fail "docker compose is not installed"
docker version --format 'Docker {{.Server.Version}}, client {{.Client.Version}}' || fail "Docker does not answer"
sudo -n true || fail "sudo asks for a password, and the proof restarts Docker"
containers=$(of_project ps -aq) || fail "Docker does not list its containers"
volumes=$(of_project volume ls -q) || fail "Docker does not list its volumes"
[ -z "$containers$volumes" ] ||
  fail "this machine holds containers or a volume of $project: the proof makes and removes them, so it runs on a machine without the setup"
made=1

check=image
echo "building $image (image.log)"
docker build -f "$root/packages/envoy/docker/Dockerfile" -t "$image" "$root" >"$evidence/image.log" 2>&1 ||
  fail "the Envoy image of this checkout did not build; see image.log"
echo "the Envoy image built after $((SECONDS - started))s"

check=setup
(
  cd "$root/packages/envoy"
  ENVOY_IMAGE_TAG=$tag ENVOY_MACHINE_ID=one-machine \
    go test -tags onemachine -count=1 -timeout 20m -run '^TestTheOneMachineSetup$' -v ./internal/singlenodetest
) | tee "$evidence/driver.log"
grep -q '^    --- PASS: TestTheOneMachineSetup/docker-restart ' "$evidence/driver.log" ||
  fail "the driver's last case did not run"

run_end
