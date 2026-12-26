set -euo pipefail
root=$PWD
source "$root/.github/scripts/ci-tools.sh"
case $(uname -m) in
  x86_64) row=bazel ;;
  aarch64 | arm64) row=bazel-aarch64 ;;
  *) echo 'step1: CI has no Bazel pin for this architecture.' >&2; exit 3 ;;
esac
[[ $(ci_tools_field "$row" version) == "$(< "$root/.bazelversion")" ]]
ci_tools_fetch "$row" "$setup/bazel-pinned"
chmod +x "$setup/bazel-pinned"
cat > "$setup/resources.bazelrc" <<RC
common --jobs=4
build --local_resources=cpu=4
build --local_resources=memory=8192
test --local_test_jobs=1
RC
cat > "$setup/bazel" <<SH
#!/usr/bin/env bash
exec "$setup/bazel-pinned" --output_user_root="$setup/output" --host_jvm_args=-Xmx4g --bazelrc="$setup/resources.bazelrc" "\$@"
SH
chmod +x "$setup/bazel"
export BAZEL=$setup/bazel
trap '"$BAZEL" shutdown' EXIT
if [[ $service == gate ]]; then
  bash "$setup/job.sh"
  exit $?
fi
package=frozen-step1-service
[[ ! -e $root/$package ]] || { echo 'step1: the scratch service package already exists.' >&2; exit 3; }
mkdir "$root/$package"
cat > "$root/$package/BUILD.bazel" <<'BUILD'
load("//bazel/tools:defs.bzl", "tool_harness_test")
tool_harness_test(
    name = "run",
    src = "run.sh",
    tools = ["postgresql"],
    checkout = True,
    services = ["postgres"],
    tags = ["no-sandbox"],
    timeout = "eternal",
)
BUILD
export -p > "$setup/environment.sh"
cat > "$root/$package/run.sh" <<SH
#!/usr/bin/env bash
set -uo pipefail
database=\$DISPATCH_TEST_DATABASE_URL
broker=\$BROKER_TEST_DATABASE_URL
dsn=\$LEGION_TEST_PG_DSN
clients=\$PGBIN
source "$setup/environment.sh"
export DISPATCH_TEST_DATABASE_URL=\$database BROKER_TEST_DATABASE_URL=\$broker LEGION_TEST_PG_DSN=\$dsn
export PATH=\$clients:\$PATH PGBIN=\$clients
export TEST_TMPDIR="$setup/child-tmp"
mkdir -p "\$TEST_TMPDIR"
unset TEST_SRCDIR TEST_WORKSPACE RUNFILES_DIR RUNFILES_MANIFEST_FILE XML_OUTPUT_FILE
cd "$root"
bash "$setup/job.sh"
status=\$?
printf '%s\\n' "\$status" > "$setup/child.status"
exit "\$status"
SH
chmod +x "$root/$package/run.sh"
"$BAZEL" test --nocache_test_results --test_output=streamed --test_timeout=14400 \
  --jobs=4 --local_test_jobs=1 --local_resources=cpu=4 --local_resources=memory=8192 \
  --build_event_json_file="$setup/service-bep.json" "//$package:run" || status=$?
if [[ -f $setup/child.status ]]; then
  read -r child < "$setup/child.status"
  [[ $child =~ ^[0-9]+$ ]] || exit 3
  if [[ $child != 0 ]]; then exit "$child"; fi
  [[ ${status:-0} == 0 ]] || exit 3
else
  echo 'step1: the declared-service child did not record an exit.' >&2
  exit 3
fi
