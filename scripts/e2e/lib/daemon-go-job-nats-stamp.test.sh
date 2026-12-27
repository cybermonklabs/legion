#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-nats-stamp
daemon_go_repo
daemon_go_pod '{"step_exit_codes": [0, 0]}' $'1\tTestA\tPASS\t.' $'2\tTestStats\tPASS\t.'

cat >"$scratch/bin/uname" <<'BASH'
#!/usr/bin/env bash
echo x86_64
BASH
chmod +x "$scratch/bin/uname"
cat >"$repo/scripts/e2e/lib/daemon-go-job-run.sh" <<'BASH'
daemon_go_nats_build() { cat packages/envoy/scripts/nats-server-stamp.sh bazel/go/nats_server_stamp.bzl >"$1/nats-server"; }
BASH
printf 'module example.test/envoy\n' >"$repo/packages/envoy/go.mod"
: >"$repo/packages/envoy/go.sum"
stamp_script=$repo/packages/envoy/scripts/nats-server-stamp.sh
stamp_value=$repo/bazel/go/nats_server_stamp.bzl
stamped() {
  local status=0
  daemon_go_commit
  daemon_go_settings "$scratch/$1.json" null null
  "${git_env[@]}" LEGION_BUILD_JOB_SETTINGS="$scratch/$1.json" TMPDIR="$scratch/tmp" \
    bash "$repo/scripts/e2e/daemon-go-job.sh" --ref HEAD --step 'mod:.:TestA,TestStats' \
    --session s --session-title t --out "$scratch/$1" >"$scratch/$1.log" 2>&1 || status=$?
  expect "$1: the client reports a pass" "$status" 0
  expect "$1: the Job runs the nats-server built with the tested tree's own stamp" \
    "$(jq -r .nats_server.sha256 "$scratch/$1/config.json")" "$(cat "$stamp_script" "$stamp_value" | sha256sum | cut -d ' ' -f1)"
}
printf '#!/usr/bin/env bash\n' >"$stamp_script"
chmod +x "$stamp_script"
echo 'NATS_SERVER_GIT_COMMIT = "abc1234"' >"$stamp_value"
stamped first-stamp
echo 'NATS_SERVER_GIT_COMMIT = "def5678"' >"$stamp_value"
stamped another-stamp-value
echo 'exit 0' >>"$stamp_script"
stamped another-stamp-script

exit "$failed"
