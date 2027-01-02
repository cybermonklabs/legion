# shellcheck shell=bash
# Shared helpers for the INFRA-6331 check drivers. Source this file; do not run it.
#
# The drivers run each check's heavy part in a build Job made by legion-remote-test
# (LEGION_REMOTE_TEST, /opt/legion-remote-test/legion-remote-test.sh in a Legion pod).
# The Job checks out HEAD. This directory travels with the Job's command as a base64 tar,
# so the Job needs nothing from the pod that submits it.

drivers_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

die() { printf 'infra-6331: %s\n' "$*" >&2; exit 1; }
say() { printf 'infra-6331: %s %s\n' "$(date -u +%H:%M:%SZ)" "$*" >&2; }

require_head() {
  [[ ${1:-} =~ ^[0-9a-f]{40}$ ]] || die "give HEAD as a full 40-character commit, got '${1:-}'"
}

require_remote_test() {
  rt=${LEGION_REMOTE_TEST:-/opt/legion-remote-test/legion-remote-test.sh}
  [ -x "$rt" ] || die "no legion-remote-test at $rt; set LEGION_REMOTE_TEST"
}

# payload prints a shell prefix that unpacks this directory to /work/tmp/drivers in the Job (/work itself is not writable
# by the Job's user; /work/tmp is its TMPDIR).
payload() {
  local b64
  b64=$(tar -C "$drivers_dir" -czf - --exclude='*.tar.gz' --exclude='results' . | base64 -w0)
  printf 'mkdir -p /work/tmp/drivers /work/out && printf %%s %q | base64 -d | tar -xzf - -C /work/tmp/drivers' "$b64"
}

# submit_job <ref> <name> <results dir> <job command> [extra legion-remote-test options...]
# Runs one build Job at <ref>, with the command after the payload. Writes <name>.log (the pod log),
# <name>.stdout (legion-remote-test's own output), <name>.exit and, when the Job stored
# /work/out, <name>.artifacts.tar.gz.
submit_job() {
  local ref=$1 name=$2 res=$3 cmd=$4
  shift 4
  require_remote_test
  mkdir -p "$res"
  say "submit $name at $ref"
  set +e
  "$rt" --ref "$ref" --owner "${INFRA6331_OWNER:-engineering}" --project "${INFRA6331_PROJECT:-infra}" \
    --title "INFRA-6331 check $name" --artifacts /work/out --small-artifacts \
    --out "$res/$name.log" --tail 60 "$@" \
    --sh "$(payload) && $cmd" >"$res/$name.stdout" 2>&1
  local rc=$?
  set -e
  printf '%s\n' "$rc" >"$res/$name.exit"
  local url
  url=$(grep -ohE 'gs://[A-Za-z0-9._/-]+/artifacts\.tar\.gz' "$res/$name.stdout" "$res/$name.log" 2>/dev/null | tail -n 1)
  if [ -n "$url" ]; then
    printf '%s\n' "$url" >"$res/$name.artifacts-url"
    gcloud storage cp --quiet "$url" "$res/$name.artifacts.tar.gz" >/dev/null 2>&1 ||
      say "could not copy $url"
  else
    say "$name: the log names no artifacts.tar.gz"
  fi
  say "$name ended: legion-remote-test exit $rc"
  return 0
}
