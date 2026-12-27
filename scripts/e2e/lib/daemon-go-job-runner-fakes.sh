# shellcheck shell=bash
# shellcheck disable=SC2154 # daemon-go-job-fakes.sh, which the test sources first, sets lib, scratch, repo, git_env and origin.

# daemon_go_runner_fixture makes $tools, the runner as the Job extracts it, whose fixture preparer
# routes TestCI of step 2 to CI alone; fakes of curl, unzip, cc and daemon-go-job-auth; the Go and
# Bun releases curl serves, with $go_sha the Go archive's SHA-256; and $runner_tree, a tested tree
# whose origin is $origin (daemon_go_origin), which pins those releases and holds
# scripts/e2e/probe.sh. The fixture preparer, Bun and probe.sh write their environments to
# FAKE_CALLS; probe.sh also adds its directory to FAKE_CALLS/probe-ran, and reports the case
# the-probe-case unless PROBE_REPORTS_NOTHING is set.
daemon_go_runner_fixture() {
  tools=$scratch/tools
  mkdir -p "$tools/scripts/e2e/lib" "$scratch/downloads/go/bin"
  cp "$lib/daemon-go-job-run.sh" "$lib/report-port.sh" "$lib/daemon-go-events.jq" "$lib/pinned-toolchain.sh" "$tools/"
  cat >"$tools/scripts/e2e/lib/daemon-go-job-fixtures.py" <<'PY'
import json, os, pathlib, sys

if sys.argv[1] == "--select":
    routes = json.loads(pathlib.Path(sys.argv[2]).read_text())
    names = json.load(sys.stdin)
    ci_only = {}
    if "TestCI" in names:
        names.remove("TestCI")
        ci_only["TestCI"] = [{"package": ".", "targets": [{"requires": {"tags": ["requires-docker"], "services": []}}]}]
    print(json.dumps({"groups": [{"packages": routes, "tests": names}], "ci_only": ci_only}))
else:
    pathlib.Path(os.environ["FAKE_CALLS"], "fixtures.env").write_text(json.dumps(dict(os.environ)))
    directory = pathlib.Path(sys.argv[1])
    (directory / "notice").write_text("")
    for n, step in enumerate(json.loads(pathlib.Path(sys.argv[2]).read_text())["steps"], 1):
        if step.get("script"):
            continue
        (directory / f"{n}.routes").write_text(json.dumps(step["packages"]))
        (directory / f"{n}.fixtures.json").write_text('{"labels": [], "errors": [], "required": {}}')
        (directory / f"{n}.env").touch()
PY
  cat >"$scratch/bin/curl" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
out='' url=''
while [ "$#" -gt 0 ]; do
  case $1 in
    -o) out=$2; shift 2 ;;
    -*) shift ;;
    *) url=$1; shift ;;
  esac
done
case $url in
  https://go.dev/dl/*) cp "$FAKE_DOWNLOADS/go.tgz" "$out" ;;
  https://github.com/oven-sh/bun/releases/download/*) cp "$FAKE_DOWNLOADS/bun.zip" "$out" ;;
  *) exit 22 ;;
esac
BASH
  cat >"$scratch/bin/unzip" <<'PY'
#!/usr/bin/env python3
import os, sys, zipfile

quiet, overwrite, source, into, directory = sys.argv[1:]
if [quiet, overwrite, into] != ["-q", "-o", "-d"]:
    sys.exit(f"unzip: unexpected arguments: {sys.argv[1:]}")
with zipfile.ZipFile(source) as archive:
    for entry in archive.infolist():
        os.chmod(archive.extract(entry, directory), entry.external_attr >> 16)
PY
  printf '#!/usr/bin/env bash\n' >"$scratch/bin/cc"
  printf '#!/usr/bin/env bash\n' >"$scratch/bin/daemon-go-job-auth"
  chmod +x "$scratch/bin/curl" "$scratch/bin/unzip" "$scratch/bin/cc" "$scratch/bin/daemon-go-job-auth"
  export FAKE_DOWNLOADS="$scratch/downloads"
  cp "$scratch/bin/go" "$scratch/downloads/go/bin/go"
  tar -C "$scratch/downloads" -czf "$scratch/downloads/go.tgz" go
  go_sha=$(sha256sum <"$scratch/downloads/go.tgz" | cut -d ' ' -f1)
  python3 - "$scratch/downloads/bun.zip" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as archive:
    entry = zipfile.ZipInfo("bun-linux-x64/bun")
    entry.external_attr = 0o755 << 16
    archive.writestr(entry, '#!/usr/bin/env bash\nprintf "%s\\n" "$*" >>"$FAKE_CALLS/bun"\nenv -0 >"$FAKE_CALLS/bun.env"\n')
PY
  runner_tree=$scratch/runner-tree
  mkdir -p "$runner_tree/packages/daemon/docker" "$runner_tree/.github/scripts" "$runner_tree/scripts/e2e" "$runner_tree/mod"
  printf 'ARG GO_VERSION=1.27.3\nARG GO_SHA256=%s\n' "$go_sha" >"$runner_tree/packages/daemon/docker/worker.Dockerfile"
  printf '1.4.4\n' >"$runner_tree/.bun-version"
  cat >"$runner_tree/.github/scripts/ci-tools.sh" <<'BASH'
ci_tools_field() { echo 1.4.4; }
ci_tools_digest() { printf '%064d\n' 0; }
ci_tools_source_name() { echo github-release; }
ci_tools_verify() { [ -f "$2" ]; }
BASH
  cat >"$runner_tree/scripts/e2e/probe.sh" <<'BASH'
#!/usr/bin/env bash
env -0 >"$FAKE_CALLS/script.env"
printf '%s\n' "$PWD" >>"$FAKE_CALLS/probe-ran"
echo "DATABASE_URL=$DATABASE_URL"
if [ -n "${DISPATCH_BIN-}" ]; then echo "the server: $(<"$DISPATCH_BIN")"; else echo 'no DISPATCH_BIN'; fi
[ -n "${PROBE_REPORTS_NOTHING-}" ] || echo the-probe-case >>"$LEGION_E2E_CASE_RECEIPTS"
BASH
  : >"$FAKE_CALLS/probe-ran"
  "${git_env[@]}" git -C "$runner_tree" init -q
  "${git_env[@]}" git -C "$runner_tree" remote add origin "file://$origin"
}

# runner NAME CONFIG [TREE] runs the runner of $tools on the configuration CONFIG from TREE
# ($runner_tree by default), with the output $scratch/NAME-out, the destination $scratch/NAME-dest
# and the scratch $scratch/NAME-scratch. Its exit status is in runner_status, its output in
# $scratch/NAME.log, and the environment it started with in $scratch/NAME-start.env.
# shellcheck disable=SC2034 # The caller reads runner_status.
runner() {
  local name=$1 config=$2 tree=${3:-$runner_tree}
  mkdir -p "$scratch/$name-out" "$scratch/$name-dest"
  runner_status=0
  (
    cd "$tree"
    env -0 >"$scratch/$name-start.env"
    bash "$tools/daemon-go-job-run.sh" "$config" "$scratch/$name-out" "$scratch/$name-dest" "$scratch/$name-scratch"
  ) >"$scratch/$name.log" 2>&1 || runner_status=$?
}

# runner_config STEP prints a configuration of the one step STEP (JSON), with no build, no caller
# environment and no NATS server.
runner_config() {
  jq -n --argjson step "$1" '{
    steps: [$step],
    postgres_settings: ["fsync=off"], postgres_pg_stat_settings: ["fsync=off"],
    nats: false, race: false, timeout: "60m", prepush_strace: null, jj: null, nats_server: null, env: {}
  }'
}

# daemon_go_go_faults puts in front of the fake go one that fails as the test asks: with GO_LIST_FAILS
# set, go test -list writes GO_LIST_STDERR to stderr and exits 1; with MALFORMED_GO set, a go test run
# adds the line NOT_A_GO_EVENT to its output and GO_STDERR_MARK to its stderr. Call it before
# daemon_go_runner_fixture.
daemon_go_go_faults() {
  mv "$scratch/bin/go" "$scratch/bin/go-fake"
  cat >"$scratch/bin/go" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
if [[ -n ${GO_LIST_FAILS:-} && " $* " == *' -list '* ]]; then
  echo GO_LIST_STDERR >&2
  exit 1
fi
go-fake "$@"
if [[ $1 == -C && ${3:-} == test && " $* " != *' -list '* && -n ${MALFORMED_GO:-} ]]; then
  echo NOT_A_GO_EVENT
  echo GO_STDERR_MARK >&2
fi
BASH
  chmod +x "$scratch/bin/go"
}
