#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
evidence=${AWS_SETUP_EVIDENCE_DIR:-}
if [ -z "$evidence" ]; then
  echo "FAIL setup: AWS_SETUP_EVIDENCE_DIR is unset; set it to the directory the evidence goes to" >&2
  exit 1
fi
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
transcript_to "$evidence/transcript.log"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

run=aws-setup-$$
image=$run-envoy
check=prerequisites
started=$SECONDS

fail() { echo "FAIL $check: $*" >&2; exit 1; }

cleanup() {
  local status=$?
  docker ps -aq --filter "label=aws-setup=$run" | xargs -r docker rm -f -v >/dev/null 2>&1 || :
  docker volume ls -q --filter "name=$run-" | xargs -r docker volume rm -f >/dev/null 2>&1 || :
  docker network rm "$run" >/dev/null 2>&1 || :
  docker image rm -f "$image" >/dev/null 2>&1 || :
  run_verdict "$status" "AWS setup e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "AWS setup e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)"
}
trap cleanup EXIT

for tool in docker go sed; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
docker version --format 'Docker {{.Server.Version}}, client {{.Client.Version}}' || fail "Docker does not answer"

check=images
digest=$(sed -n '/name = "ci_pgvector_textsearch"/,/image = /s/.*digest = "\(sha256:[0-9a-f]*\)".*/\1/p' "$root/bazel/images/images.MODULE.bazel")
[ -n "$digest" ] || fail "bazel/images/images.MODULE.bazel pins no ci_pgvector_textsearch"
echo "building $image (image.log)"
docker build -f "$root/packages/envoy/docker/Dockerfile" -t "$image" "$root" >"$evidence/image.log" 2>&1 ||
  fail "the Envoy image of this checkout did not build; see image.log"
echo "the Envoy image built after $((SECONDS - started))s"

check=setup
(
  cd "$root/packages/envoy/infra"
  AWS_SETUP_RUN=$run AWS_SETUP_ENVOY_IMAGE=$image AWS_SETUP_POSTGRES_IMAGE=ghcr.io/cybermonklabs/legion/ci@$digest AWS_SETUP_EVIDENCE_DIR=$evidence \
    go test -tags awssetup -count=1 -timeout 45m -run '^TestTheAWSSetup$' -v ./aws/
)

run_end
