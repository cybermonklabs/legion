#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd -- "$lib/../../.." && pwd -P)
# shellcheck source=bazel/sh/test-lib.sh
. "$root/bazel/sh/test-lib.sh"
work=$(mktemp -d "${TMPDIR:-/tmp}/daemon-go-job-credentials.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT

unset "${!GIT_@}"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_CEILING_DIRECTORIES="$work"
export GIT_AUTHOR_NAME=test GIT_AUTHOR_EMAIL=test@example.invalid
export GIT_COMMITTER_NAME=test GIT_COMMITTER_EMAIL=test@example.invalid

repo=$work/repo
bin=$work/bin
mkdir -p "$bin" "$repo/scripts/e2e/lib" "$repo/scripts/e2e/docs" "$repo/.github/scripts" "$repo/bazel/tools/prepush-strace"
cp "$root/scripts/e2e/daemon-go-job.sh" "$root/scripts/e2e/daemon-go-job.yaml" "$repo/scripts/e2e/"
cp "$lib/daemon-go-job-bazel.py" "$lib/daemon-go-job-run.sh" "$lib/daemon-go-ci-only-report.jq" "$repo/scripts/e2e/lib/"
printf 'exit 0\n' >"$repo/scripts/e2e/step.sh"
# shellcheck disable=SC2016 # The backticks are Markdown's code marks.
printf 'Tools: `bash`\nCases: `a-case`\n' >"$repo/scripts/e2e/docs/step.md"
printf 'tools: []\n' >"$repo/.github/ci-tools.yaml"
printf 'ci_tools_digest() { printf %%064d 0; }\nci_tools_field() { echo 1; }\n' >"$repo/.github/scripts/ci-tools.sh"
printf '#!/usr/bin/env bash\necho postgres -c fsync=off\n' >"$repo/.github/scripts/postgres-service-settings.sh"
printf 'printf "inputs=%%064d\\n" 0\n' >"$repo/bazel/tools/prepush-strace/install.sh"
chmod +x "$repo/.github/scripts/postgres-service-settings.sh"
git init -q --template= -b main "$repo"
git -C "$repo" add -A
git -C "$repo" commit -qm base
git -C "$repo" update-ref refs/remotes/origin/main HEAD

cat >"$bin/gcloud" <<'BASH'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$GCLOUD_CALLS"
case "$*" in
  *' objects list '*) echo '[{}]' ;;
  *'/legion-snapshot/'*custom_fields.sha256*) ! grep -q ' cp .*/legion-snapshot/' "$GCLOUD_CALLS" || printf '1 %064d\n' 0 ;;
  *'/nats-server/'*custom_fields.sha256*) sed -n 's|.* cp .*--custom-metadata=sha256=\([0-9a-f]*\) .*/nats-server$|1 \1|p' "$GCLOUD_CALLS" ;;
  *custom_fields.sha256*) printf '1 %064d\n' 0 ;;
  *' objects describe '*) echo 1 ;;
  *' cp '*/install-identity.json*) printf '{"inputs_sha256": "%064d", "binary_sha256": "%064d"}\n' 0 0 >"$4" ;;
  *' cp gs://'*/verdict.tsv*) printf '1\tscripts/e2e/step.sh\tPASS\tscript\n' >"$4" ;;
  *' cp gs://'*/run.json*) echo '{"step_exit_codes": [0], "build_dispatch": []}' >"$4" ;;
  *' cp gs://'*) : >"$4" ;;
esac
BASH
cat >"$bin/bazel" <<'BASH'
#!/usr/bin/env bash
echo '{"rule": {"name": "//bazel/postgres:server_pg_stat"}}'
BASH
cat >"$bin/tar" <<'BASH'
#!/usr/bin/env bash
: >"$2"
BASH
cat >"$bin/kubectl" <<'BASH'
#!/usr/bin/env bash
case " $* " in
  *' --dry-run=server '*) printf kueue.x-k8s.io/multikueue ;;
  *' create '*) printf a-job ;;
  *' get job '*) echo '{"status": {"conditions": [{"type": "Complete", "status": "True"}]}}' ;;
esac
BASH
cat >"$bin/envoy" <<'BASH'
#!/usr/bin/env bash
settings=$(jq '.worker.bucket = .bucket' "$LEGION_BUILD_JOB_SETTINGS") && printf '%s\n' "$settings" >"$LEGION_BUILD_JOB_SETTINGS"
echo '[]'
BASH
# The nats-server it builds is a script that names the flags of its build.
cat >"$bin/go" <<'BASH'
#!/usr/bin/env bash
case " $* " in
  *' mod edit '*) echo '{"Replace": [{"Old": {"Path": "github.com/nats-io/nats-server/v2"}}]}' ;;
  ' -C packages/envoy build '*) printf '#!/usr/bin/env bash\n# %s\n' "${*:4:$#-7}" >"${*: -2:1}" && chmod +x "${*: -2:1}" ;;
  ' version -m '*) printf '\tmod\tgithub.com/nats-io/nats-server/v2\tv2.15.4\n' ;;
  *) echo go1.0 ;;
esac
BASH
printf '#!/usr/bin/env bash\necho x86_64\n' >"$bin/uname"
chmod +x "$bin"/*
export GCLOUD_CALLS=$work/gcloud-calls

nats=(--no-nats)
client() {
  local worker=$1 bucket=${2:-example-shared}
  jq -n --arg bucket "$bucket" --argjson worker "$worker" '{bucket: $bucket, labelDomain: "example.test", managerKubeconfig: "none",
    nodeSelector: {pool: "build"}, owner: "o", project: "p", worker: $worker}' >"$work/settings.json"
  : >"$GCLOUD_CALLS"
  rm -rf -- "$work/out"
  status=0
  PATH="$bin:$PATH" TMPDIR="$work" LEGION_BUILD_JOB_SETTINGS="$work/settings.json" \
    bash "$repo/scripts/e2e/daemon-go-job.sh" "${nats[@]}" --ref HEAD --step script:scripts/e2e/step.sh \
    --session s --session-title "${title-t}" --out "$work/out" >"$work/client.log" 2>&1 || status=$?
}
submit() {
  local name=$1
  client "$2"
  check "$name: the run passes" "$([ "$status" = 0 ] && grep -qx 'VERDICT pass' "$work/client.log" && echo true || echo false)"
  [ "$status" = 0 ] || cat "$work/client.log"
  check "$name: it uploads to the shared bucket and the worker's" \
    "$([ -n "$(uploads_to example-shared)" ] && [ -n "$(uploads_to example-worker)" ] && echo true || echo false)"
}
refused() {
  local name=$1
  shift
  client "$@"
  check "$name: the client refuses it and calls no bucket" \
    "$([ "$status" = 2 ] && [ ! -s "$GCLOUD_CALLS" ] && echo true || echo false)"
}
calls_on() { grep -F "gs://$1/" "$GCLOUD_CALLS" || true; }
uploads_to() { calls_on "$1" | grep -F ' cp --if-generation-match=0 ' || true; }

account='--impersonate-service-account=stager@example.test'
worker='{"cluster": "worker-a", "bucket": "example-worker", "account": "stager@example.test"}'
submit account "$worker"
check "the worker's account: every call on the worker's bucket uses it" "$(is "$(calls_on example-worker | grep -vF -- "$account")" '')"
check "the worker's account: no call on the shared bucket uses it" "$(is "$(calls_on example-shared | grep -F -- "$account")" '')"
title='' submit changed-settings "$worker"
check "settings that name the shared bucket for the worker after the client's check: no call on it uses the account" \
  "$([ "$(jq -r .worker.bucket "$work/settings.json")" = example-shared ] && is "$(calls_on example-shared | grep -F -- "$account")" '')"
submit no-account '{"cluster": "worker-a", "bucket": "example-worker"}'
check 'no account in the settings: no call uses one' "$(is "$(grep -F -- --impersonate-service-account "$GCLOUD_CALLS")" '')"

same='{"cluster": "worker-a", "bucket": "example-shared", "account": "stager@example.test"}'
refused 'an account for the shared bucket' "$same"
refused 'an account for the shared bucket, written with a line break' "$same" $'example-shared\n'
refused 'an account for the shared bucket, written with a slash' "$same" example-shared/
refused 'an account that is a line break' '{"cluster": "worker-a", "bucket": "example-worker", "account": "\n"}'
refused 'an account without a bucket for the worker' '{"cluster": "worker-a", "account": "stager@example.test"}'

stamp_script=$repo/packages/envoy/scripts/nats-server-stamp.sh
mkdir -p "${stamp_script%/*}" "$repo/bazel/go"
touch "$repo/packages/envoy/go.mod" "$repo/packages/envoy/go.sum" "$stamp_script"
chmod +x "$stamp_script"
nats=()
declare -A nats_objects=()
stamped() {
  # shellcheck disable=SC2016 # The stamp's script expands this in the tree it stamps.
  printf '#!/usr/bin/env bash\necho %s "$(cat bazel/go/nats_server_stamp.bzl)"\n' "$2" >"$stamp_script"
  echo "$3" >"$repo/bazel/go/nats_server_stamp.bzl"
  git -C "$repo" add -A
  git -C "$repo" commit -qm "$1"
  git -C "$repo" update-ref refs/remotes/origin/main HEAD
  submit "$1" "$worker"
  nats_objects[$(jq -r .nats_server.object "$work/out/config.json")]=1
  check "$1: the Job runs the nats-server built with the tested tree's own stamp" \
    "$(is "$(jq -r .nats_server.sha256 "$work/out/config.json")" "$(printf '#!/usr/bin/env bash\n# %s %s\n' "$2" "$3" | sha256sum | cut -d ' ' -f1)")"
}
stamped 'a nats-server stamp' script value
stamped 'another stamp value' script other-value
stamped 'another stamp script' other-script other-value
check 'the tested tree: each nats-server stamp names a shared nats-server of its own' "$(is "${#nats_objects[@]}" 3)"

mkdir -p "$work/tested/scripts/e2e" "$work/step/artifacts"
# shellcheck disable=SC2016 # The step's own shell expands this.
printf 'env\necho a-case >>"$LEGION_E2E_CASE_RECEIPTS"\n' >"$work/tested/scripts/e2e/step.sh"
go_tests=postgres://postgres:ci@localhost:5432/postgres
(
  cd "$work/tested"
  # shellcheck source-path=SCRIPTDIR source=daemon-go-job-run.sh
  . "$lib/daemon-go-job-run.sh"
  psql() { :; }
  export DISPATCH_TEST_DATABASE_URL=$go_tests BROKER_TEST_DATABASE_URL=$go_tests DISPATCH_PG_STAT_DATABASE_URL=$go_tests
  export LEGION_TEST_PG_DSN=$go_tests LEGION_E2E_PG_DSN=$go_tests
  daemon_go_script_step 1 '{"script": "scripts/e2e/step.sh", "tools": ["bash"], "cases": ["a-case"]}' \
    "$go_tests" "$work/step/scratch" "$work/step" "$PATH"
) >"$work/step.log" 2>&1 || cat "$work/step.log"
check 'a script step: it has a database of its own' \
  "$(grep -q '^DATABASE_URL=.*/script_step_1?' "$work/step/step-1.log" && echo true || echo false)"
check "a script step: no variable holds the Go tests' database connection" \
  "$(is "$(grep -F "=$go_tests" "$work/step/step-1.log")" '')"

# go_test_arguments prints the arguments the Job's runner gives the Go tests of $work/tested, one a
# line. The runner stops there: its servers, its fixtures and its logs in the bucket are not started.
go_test_arguments() (
  cd "$work/tested"
  # shellcheck source-path=SCRIPTDIR source=daemon-go-job-run.sh
  . "$lib/daemon-go-job-run.sh"
  daemon_go_postgres() { server='{}'; }
  daemon_go_fixtures() { :; }
  daemon_go_fixture_env() { :; }
  daemon_go_select_tests() { echo '{"ci_only": {}, "groups": [{"packages": ["."], "tests": ["TestA"]}]}'; }
  daemon_go_publish_logs() { :; }
  daemon_go_run_tests() { printf '%s\n' "${@:3}" >&3; exit 0; }
  go() { echo '{"Module": {"Path": "example.test/mod"}}'; }
  cc() { :; }
  echo '{"steps": [{"dir": "mod", "packages": ["."], "tests": ["TestA"]}], "nats": false, "race": false, "timeout": "60m"}' >"$work/runner.json"
  daemon_go_main "$work/runner.json" "$work/runner-out" gs://example-shared/out "$work/runner-scratch" 3>&1 >"$work/runner.log" 2>&1 ||
    cat "$work/runner.log" >&2
)
printf '%s\n' -count=1 -timeout 60m >"$work/unstamped-flags"
printf '%s\n' -count=1 -timeout 60m -buildvcs=false '-ldflags=-s -X=the.tested/stamp' >"$work/stamped-flags"
go_flags() { go_test_arguments | sed -n '/^-count=1$/,/^-run$/{/^-run$/!p}'; }
check 'a Go step of a tested tree with no nats-server stamp: its Go tests take no flag of one' \
  "$(is "$(go_flags)" "$(cat "$work/unstamped-flags")")"
mkdir -p "$work/tested/packages/envoy/scripts"
printf '#!/usr/bin/env bash\nprintf "%%s\\n" -buildvcs=false "-ldflags=-s -X=the.tested/stamp"\n' >"$work/tested/packages/envoy/scripts/nats-server-stamp.sh"
chmod +x "$work/tested/packages/envoy/scripts/nats-server-stamp.sh"
check "a Go step of a tested tree with a nats-server stamp: its Go tests take that stamp's flags" \
  "$(is "$(go_flags)" "$(cat "$work/stamped-flags")")"

summary daemon-go-job-credentials
