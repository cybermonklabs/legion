#!/usr/bin/env bash
# Run the release's inventory checker against the loaded native image and a control image
# containing the real listener binary. The native Go tests load the receiver before calling this.
set -euo pipefail
usage='usage: test-intake-receiver-image.sh IMAGE CHECKER LISTENER'
test "$#" -eq 3 || { echo "$usage" >&2; exit 2; }
image=$1
checker=$2
listener=$3
out=${TEST_UNDECLARED_OUTPUTS_DIR:?Bazel must provide the test output directory}
scratch=$(mktemp -d "${TMPDIR:-${TEST_TMPDIR:?}}/intake-image-control.XXXXXXXX")
cleanup() {
  local status=$? cidfile container control_image
  for cidfile in "$scratch/mutation.cid" "$scratch/control.cid"; do
    if [ -s "$cidfile" ]; then
      container=$(<"$cidfile")
      docker rm -f "$container" >/dev/null || status=1
    fi
  done
  if [ -s "$scratch/control.image" ]; then
    control_image=$(<"$scratch/control.image")
    docker image rm "$control_image" >/dev/null || status=1
  fi
  rm -rf "$scratch" || status=1
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
mkdir -p "$out/normal" "$out/control"
test -f "$listener" && test -x "$listener" || {
  echo "test-intake-receiver-image.sh: no executable listener at $listener; the target's deps must hold //packages/envoy/cmd/listener" >&2
  exit 1
}
printf 'target: //packages/envoy/cmd/listener:listener\npath: %s\n' "$listener" > "$out/listener.txt"
sha256sum "$listener" > "$out/listener.sha256"

# Each checker runs in its own shell, so capturing its exit does not disable its errexit.
check_image() {
  local checked_image=$1 evidence=$2
  checker_status=0
  bash "$checker" "$checked_image" > "$evidence/checker.log" 2>&1 || checker_status=$?
  printf '%s\n' "$checker_status" > "$evidence/checker.exit"
  cat "$evidence/checker.log"
  printf 'receiver image checker exit (%s): %s\n' "$checked_image" "$checker_status"
}

docker create --pull=never --cidfile "$scratch/mutation.cid" "$image" >/dev/null
mutation_container=$(<"$scratch/mutation.cid")
docker cp -L "$listener" "$mutation_container:/usr/local/bin/envoy-listener"
docker commit "$mutation_container" > "$scratch/control.image"
control_image=$(<"$scratch/control.image")
docker image inspect "$image" "$control_image" > "$out/images.json"

# Read the committed image itself, not the mutation container or a fabricated rootfs list.
docker create --cidfile "$scratch/control.cid" "$control_image" >/dev/null
control_container=$(<"$scratch/control.cid")
docker export "$control_container" | tar -t > "$out/control/files.txt"
cat "$out/control/files.txt"
docker cp "$control_container:/usr/local/bin/envoy-listener" "$scratch/envoy-listener"
cmp "$listener" "$scratch/envoy-listener"
check_image "$control_image" "$out/control"
# Only the checker's explicit inventory rejection counts. Docker and setup failures do not.
test "$checker_status" -eq 65
grep -Fx 'receiver-image-check: unexpected Envoy binaries' "$out/control/checker.log" >/dev/null
printf 'actual-listener image control: rejected as expected\n'

check_image "$image" "$out/normal"
test "$checker_status" -eq 0
