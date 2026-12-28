# shellcheck shell=bash
# shellcheck disable=SC2154 # daemon-go-job-fakes.sh, which this file sources, sets lib, e2e, scratch, repo, store and git_env.

# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)/daemon-go-job-fakes.sh"

module_job_setup() {
  local name=$1 real_go real_uname spec
  real_go=$(command -v go) || { echo 'FAIL the harness needs go on PATH' >&2; exit 1; }
  export MODULE_JOB_REAL_GO="$real_go"
  MODULE_JOB_GO_VERSION=$(GOTOOLCHAIN=local GOWORK=off "$real_go" env GOVERSION)
  MODULE_JOB_GO_VERSION=${MODULE_JOB_GO_VERSION#go}
  export MODULE_JOB_GO_VERSION
  real_uname=$(command -v uname)
  daemon_go_fakes "$name"
  cat >"$scratch/bin/go" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
if [[ $# == 6 && $1 == -C && $3 == mod && $4 == download && $5 == -json &&
      $6 == "golang.org/toolchain@v0.0.1-go$MODULE_JOB_GO_VERSION.linux-amd64" &&
      ${GOPROXY-} == "file://$GOMODCACHE/cache/download,$MODULE_JOB_PROXY" ]]; then
  export GOPROXY="$MODULE_JOB_PROXY"
fi
exec "$MODULE_JOB_REAL_GO" "$@"
BASH
  if [ "$("$real_uname" -m)" != x86_64 ]; then
    printf '#!/usr/bin/env bash\nif [ "${1-}" = -m ]; then echo x86_64; else exec %q "$@"; fi\n' "$real_uname" >"$scratch/bin/uname"
    chmod +x "$scratch/bin/uname"
  fi
  unset GOWORK GOPRIVATE GONOPROXY GONOSUMDB GOINSECURE
  export GOTOOLCHAIN=local GOSUMDB=off GOENV=off GOFLAGS=-modcacherw GOPROXY="file://$scratch/proxy" \
    GOMODCACHE="$scratch/gomodcache" GOCACHE="${GOCACHE:-$scratch/gocache}" GOPATH="${GOPATH:-$scratch/gopath}"
  export MODULE_JOB_PROXY="$GOPROXY"
  mkdir -p "$scratch/proxy" "$scratch/gen"
  python3 - "$scratch/proxy" "$MODULE_JOB_GO_VERSION" <<'PY'
import json
import sys
import zipfile
from pathlib import Path

proxy = Path(sys.argv[1])
go_version = sys.argv[2]


def publish(path, version, files):
    where = proxy / path / "@v"
    where.mkdir(parents=True, exist_ok=True)
    (where / f"{version}.info").write_text(json.dumps({"Version": version, "Time": "2026-01-01T00:00:00Z"}))
    (where / f"{version}.mod").write_text(files["go.mod"])
    with zipfile.ZipFile(where / f"{version}.zip", "w", zipfile.ZIP_DEFLATED) as archive:
        for name, content in sorted(files.items()):
            archive.writestr(f"{path}@{version}/{name}", content)


def server(path, version, says):
    publish(path, version, {
        "go.mod": f"module {path}\n\ngo 1.21.0\n",
        "main.go": '''package main

import (
    "fmt"
    "os"
    "os/signal"
    "syscall"
)

func main() {
    if len(os.Args) == 2 && os.Args[1] == "--version" {
        fmt.Println("nats-server: %s")
        return
    }
    fmt.Println("Listening for client connections on 127.0.0.1:4222")
    fmt.Println("Starting http monitor on 127.0.0.1:8222")
    fmt.Println("Server is ready")
    stopped := make(chan os.Signal, 1)
    signal.Notify(stopped, syscall.SIGTERM, syscall.SIGINT)
    <-stopped
}
''' % says,
    })


for version in ("v1.0.0", "v1.2.0"):
    publish("example.test/selected", version, {
        "go.mod": "module example.test/selected\n\ngo 1.21.0\n",
        "selected.go": f'package selected\n\nconst Name = "{version}"\n',
    })
for version in ("v2.14.0", "v2.15.4", "v2.16.0"):
    server("github.com/nats-io/nats-server/v2", version, version)
server("example.test/nats-fork/v2", "v2.13.0", "fork-v2.13.0")
publish("golang.org/toolchain", f"v0.0.1-go{go_version}.linux-amd64", {
    "go.mod": "module golang.org/toolchain\n",
    "VERSION": f"go{go_version}\n",
})
PY
  printf 'module example.test/gen\n\ngo 1.21.0\n' >"$scratch/gen/go.mod"
  : >"$scratch/gen/downloads.json"
  for spec in example.test/selected@v1.0.0 example.test/selected@v1.2.0 github.com/nats-io/nats-server/v2@v2.14.0 \
    github.com/nats-io/nats-server/v2@v2.15.4 github.com/nats-io/nats-server/v2@v2.16.0 example.test/nats-fork/v2@v2.13.0; do
    GOWORK=off GOMODCACHE="$scratch/gen-cache" go -C "$scratch/gen" mod download -json "$spec" >>"$scratch/gen/downloads.json" ||
      { echo "FAIL the module proxy fixture does not serve $spec" >&2; cat "$scratch/gen/downloads.json" >&2; exit 1; }
  done
  jq -r '"\(.Path) \(.Version) \(.Sum)", "\(.Path) \(.Version)/go.mod \(.GoModSum)"' "$scratch/gen/downloads.json" \
    >"$scratch/go.sum.fixture"
  GOWORK=off go -C "$scratch/gen" mod download -json \
    "golang.org/toolchain@v0.0.1-go$MODULE_JOB_GO_VERSION.linux-amd64" >"$scratch/toolchain-download.json" ||
    { cat "$scratch/toolchain-download.json" >&2; exit 1; }
  jq -c '{Path, Version, Sum, GoModSum}' "$scratch/toolchain-download.json"
  export MODULE_JOB_RULES="$scratch/rules.jsonl"
  python3 - "$MODULE_JOB_RULES" <<'PY'
import json
import sys
from pathlib import Path

rows = []


def rule(name, kind, **attributes):
    rows.append({"type": "RULE", "rule": {"name": name, "ruleClass": kind, "attribute": [
        {"name": key, "type": "STRING_LIST", "stringListValue": value} for key, value in attributes.items()
    ]}})


rule("//bazel/postgres:server_pg_stat", "postgres_server", args=["-c", "shared_preload_libraries=pg_stat_statements"])
for module in ("envoy", "daemon"):
    for package in ("jobfixture", "jobpolicy"):
        rule(f"//packages/{module}/internal/{package}:fixture_test", "go_test", args=["-test.skip", "^(TestOptIn)$$"])
        if module == "envoy":
            rule(f"//packages/{module}/internal/{package}:fixture_opt_in_test", "go_test",
                 tags=["ci-excluded"], args=["-test.run", "^(TestOptIn)$$"])
rule("//internal/jobordinary:fixture_test", "go_test")
Path(sys.argv[1]).write_text("".join(json.dumps(row) + "\n" for row in rows))
PY
  cat >"$scratch/bin/bazel" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
query=''
for arg in "$@"; do
  case $arg in --query_file=*) query=${arg#*=} ;; esac
done
[ -n "$query" ]
python3 - "$query" "$MODULE_JOB_RULES" <<'PY'
import json
import sys
from pathlib import Path

query = Path(sys.argv[1]).read_text()
for line in Path(sys.argv[2]).read_text().splitlines():
    name = json.loads(line)["rule"]["name"]
    if name in query or name.split(":", 1)[0] + ":*" in query:
        print(line)
PY
BASH
  chmod +x "$scratch/bin/bazel"
}

module_job_go_mod() {
  {
    printf 'module %s\n\ngo %s\n\nrequire (\n' "$2" "$MODULE_JOB_GO_VERSION"
    [ -z "$3" ] || printf '\texample.test/selected %s\n' "$3"
    [ -z "$4" ] || printf '\tgithub.com/nats-io/nats-server/v2 %s\n' "$4"
    printf ')\n'
    [ -z "$5" ] || printf '\nreplace github.com/nats-io/nats-server/v2 => %s\n' "$5"
  } >"$1/go.mod"
  cp "$scratch/go.sum.fixture" "$1/go.sum"
}

module_job_metadata() {
  local dir=$1 layout=$2
  mkdir -p "$dir/packages/envoy" "$dir/packages/daemon"
  case $layout in
    old)
      printf 'go %s\n\nuse (\n\t./packages/daemon\n\t./packages/envoy\n)\n' "$MODULE_JOB_GO_VERSION" >"$dir/go.work"
      module_job_go_mod "$dir/packages/envoy" github.com/sjawhar/envoy "$3" "$4" "${5-}"
      printf 'module github.com/sjawhar/legion/daemon\n\ngo %s\n\nrequire github.com/sjawhar/envoy v0.0.0\n\nreplace github.com/sjawhar/envoy => ../envoy\n' \
        "$MODULE_JOB_GO_VERSION" >"$dir/packages/daemon/go.mod"
      ;;
    root) module_job_go_mod "$dir" github.com/cybermonklabs/legion "$3" "$4" "${5-}" ;;
    *) return 2 ;;
  esac
}

module_job_packages() {
  local module package
  for module in envoy daemon; do
    package=$1/packages/$module/internal/jobfixture
    mkdir -p "$package"
    printf 'package jobfixture\n' >"$package/fixture.go"
    cat >"$package/fixture_test.go" <<'GO'
package jobfixture

import "testing"

func TestPass(t *testing.T)       {}
func TestAllowed(t *testing.T)    { t.Skip("fixture allowance") }
func TestOptIn(t *testing.T)      { t.Skip("fixture opt-in capability") }
func TestUnexpected(t *testing.T) { t.Skip("fixture unexpected skip") }
GO
    : >"$package/BUILD.bazel"
  done
  for module in envoy daemon; do
    package=$1/packages/$module/internal/jobpolicy
    mkdir -p "$package"
    printf 'package jobpolicy\n\nconst helperKind = "%s"\n' "$module" >"$package/fixture.go"
    cat >"$package/fixture_test.go" <<'GO'
package jobpolicy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParent(t *testing.T) {
	if os.Getenv("MODULE_JOB_ALLOWED_SUBTEST") != "0" {
		t.Run("allowed", func(t *testing.T) { t.Skip("fixture allowance") })
	}
	if os.Getenv("MODULE_JOB_UNEXPECTED_SKIP") == "1" {
		t.Run("unexpected", func(t *testing.T) { t.Skip("fixture unexpected skip") })
	}
}

func TestOptIn(t *testing.T) { t.Skip("fixture opt-in capability") }
func TestAllowed(t *testing.T) { t.Skip("fixture allowance") }

func TestNATSHelper(t *testing.T) {
	want := os.Getenv("MODULE_JOB_WANT_HELPER")
	if want == "" {
		return
	}
	if want == "by-package" {
		want = helperKind
	}
	helper := os.Getenv("LEGION_TEST_NATS_IMAGE_HELPER")
	if want == "absent" {
		absent := ""
		if helperKind == "daemon" {
			absent = "not-run"
		}
		if helper != "" || os.Getenv("LEGION_TEST_IMAGE_HELPER_ABSENT") != absent {
			t.Fatalf("helper=%q absent=%q", helper, os.Getenv("LEGION_TEST_IMAGE_HELPER_ABSENT"))
		}
		return
	}
	if want == "daemon" {
		if helper != "natsimage" || os.Getenv("RUNFILES_DIR") == "" {
			t.Fatalf("helper=%q runfiles=%q", helper, os.Getenv("RUNFILES_DIR"))
		}
		helper = filepath.Join(os.Getenv("RUNFILES_DIR"), helper)
	} else if want == "envoy" {
		if !filepath.IsAbs(helper) || filepath.Base(helper) != "natsimage-go" {
			t.Fatalf("helper=%q runfiles=%q", helper, os.Getenv("RUNFILES_DIR"))
		}
		if os.Getenv("TESTNATS_SERVER_2_15_4") == "" {
			t.Fatal("Envoy step has no staged server variable")
		}
	} else {
		t.Fatalf("unknown helper kind %q", want)
	}
	if info, err := os.Stat(helper); err != nil || info.Mode()&0111 == 0 {
		t.Fatalf("helper %q is not executable: %v", helper, err)
	}
}
GO
    : >"$package/BUILD.bazel"
  done
  package=$1/internal/jobordinary
  mkdir -p "$package"
  printf 'package jobordinary\n' >"$package/fixture.go"
  cat >"$package/fixture_test.go" <<'GO'
package jobordinary

import (
	"os"
	"testing"
)

func TestOrdinary(t *testing.T) {}

func TestNATSHelper(t *testing.T) {
	helper, absent := os.Getenv("LEGION_TEST_NATS_IMAGE_HELPER"), os.Getenv("LEGION_TEST_IMAGE_HELPER_ABSENT")
	if helper != "" || absent != "" {
		t.Fatalf("helper=%q absent=%q", helper, absent)
	}
}
GO
  : >"$package/BUILD.bazel"
  package=$1/packages/envoy/internal/testnats/cmd/natsimage
  mkdir -p "$package"
  printf 'package main\n\nfunc main() {}\n' >"$package/process.go"
}

module_job_git() { "${git_env[@]}" git -C "$repo" "$@"; }

module_job_commit() {
  module_job_git add -A
  module_job_git commit -q -m "$1"
  module_job_git rev-parse HEAD
}

# shellcheck disable=SC2034 # The caller reads base_sha, old_sha, bare_sha and root_sha.
module_job_history() {
  daemon_go_repo
  cp "$lib/daemon-go-job-run.sh" "$lib/daemon-go-skip-report.jq" "$lib/daemon-go-events.jq" "$repo/scripts/e2e/lib/"
  printf '#!/usr/bin/env bash\n' >"$repo/scripts/e2e/probe.sh"
  printf '# probe.sh\n\nTools: `bash`\nCases: `the-probe-case`\n' >"$repo/scripts/e2e/docs/probe.md"
  daemon_go_commit
  base_sha=$(module_job_git rev-parse HEAD)
  module_job_metadata "$repo" old v1.0.0 v2.14.0
  module_job_packages "$repo"
  old_sha=$(module_job_commit 'old layout')
  module_job_git checkout -q --detach "$base_sha"
  module_job_packages "$repo"
  bare_sha=$(module_job_commit 'packages with no module')
  module_job_git checkout -q --detach "$base_sha"
  module_job_metadata "$repo" root v1.2.0 v2.16.0
  module_job_packages "$repo"
  root_sha=$(module_job_commit 'root layout')
}

module_job_force_module_cache_miss() {
  mv "$scratch/bin/gcloud" "$scratch/bin/gcloud-fixture"
  cat >"$scratch/bin/gcloud" <<'BASH'
#!/usr/bin/env bash
set -euo pipefail
if [[ ${1-} == storage && ${2-} == objects && ${3-} == describe && ${4-} == */gomodcache/*.tar && ! -f "$FAKE_GCS/${4#gs://}" ]]; then
  echo "no object $4" >&2
  exit 1
fi
exec gcloud-fixture "$@"
BASH
  chmod +x "$scratch/bin/gcloud"
}

# shellcheck disable=SC2034 # The caller reads status.
module_job_run() {
  local name=$1 ref=$2
  shift 2
  rm -rf "$FAKE_GCS/example-west/out/builds/p/gomodcache" "$FAKE_GCS/example-west/out/builds/p/nats-server"
  if [[ " $* " == *' script:'* ]]; then
    daemon_go_pod '{"step_exit_codes": [0], "database_skip_checks": [null]}' $'1\tscripts/e2e/probe.sh\tPASS\tscript'
  else
    daemon_go_pod '{"step_exit_codes": [0, 0], "database_skip_checks": [{"status": 0, "tests": []}, null]}' \
      $'1\tTestPass\tPASS\t./internal/jobfixture' $'2\tTestPass\tPASS\t./internal/jobfixture'
  fi
  status=0
  TMPDIR="$scratch/tmp" "${git_env[@]}" LEGION_BUILD_JOB_SETTINGS="$scratch/settings.json" \
    bash "$repo/scripts/e2e/daemon-go-job.sh" --ref "$ref" --session s --session-title t --out "$scratch/$name" \
    "$@" >"$scratch/$name.log" 2>&1 || status=$?
}

# shellcheck disable=SC2034 # The caller reads status.
module_job_client_config() {
  local name=$1
  shift
  status=0
  TMPDIR="$scratch/tmp" "${git_env[@]}" LEGION_BUILD_JOB_SETTINGS="$scratch/settings.json" \
    bash "$repo/scripts/e2e/daemon-go-job.sh" --ref HEAD --dry-run --session s --session-title t \
    --out "$scratch/$name-config" "$@" >"$scratch/$name-config.log" 2>&1 || status=$?
}

# shellcheck disable=SC2034 # The caller reads status.
module_job_client_result() {
  local name=$1 destination=$2
  shift 2
  rm -rf "$FAKE_POD"
  mkdir -p "$FAKE_POD"
  cp -a "$destination/." "$FAKE_POD/"
  tar -xf "$destination/artifacts.tar" -C "$FAKE_POD"
  status=0
  TMPDIR="$scratch/tmp" "${git_env[@]}" LEGION_BUILD_JOB_SETTINGS="$scratch/settings.json" \
    bash "$repo/scripts/e2e/daemon-go-job.sh" --ref HEAD --no-nats --session s --session-title t \
    --out "$scratch/$name-client" "$@" >"$scratch/$name-client.log" 2>&1 || status=$?
}

module_job_policy_result() {
  local name=$1 destination=$2 mode=$3 tests=TestParent,TestAllowed,TestOptIn
  case $mode in
    named) ;;
    named-unexpected) tests=TestParent ;;
    *) tests='*' ;;
  esac
  module_job_client_result "$name" "$destination" --step "packages//envoy/./internal/jobpolicy/:.:$tests"
}

# shellcheck disable=SC2034 # The caller reads tools.
module_job_runner_tools() {
  local source_root
  source_root=$(cd -- "$e2e/../.." && pwd -P)
  tools=$scratch/tools
  mkdir -p "$tools/scripts/e2e/lib" "$tools/bazel/go" "$tools/packages/envoy/scripts"
  cp "$lib/daemon-go-job-run.sh" "$lib/report-port.sh" "$lib/daemon-go-events.jq" "$lib/pinned-toolchain.sh" "$lib/daemon-go-nats-image.py" "$tools/"
  cp "$lib/daemon-go-job-envoy.py" "$tools/scripts/e2e/lib/"
  cp "$source_root/bazel/bazel_patterns.py" "$tools/bazel/"
  cp "$source_root/bazel/go/go_name_lists.py" "$source_root/bazel/go/go_build_tags.py" "$tools/bazel/go/"
  cp "$source_root/packages/envoy/scripts/database-skips.sh" "$tools/packages/envoy/scripts/"
  cat >"$tools/scripts/e2e/lib/daemon-go-job-fixtures.py" <<'PY'
import json, pathlib, sys

if sys.argv[1] == "--select":
    routes = json.loads(pathlib.Path(sys.argv[2]).read_text())
    print(json.dumps({"groups": [{"packages": routes, "tests": json.load(sys.stdin)}], "ci_only": {}}))
else:
    directory = pathlib.Path(sys.argv[1])
    (directory / "notice").write_text("")
    for n, step in enumerate(json.loads(pathlib.Path(sys.argv[2]).read_text())["steps"], 1):
        (directory / f"{n}.routes").write_text(json.dumps(step["packages"]))
        (directory / f"{n}.fixtures.json").write_text('{"labels": [], "errors": [], "required": {}}')
        (directory / f"{n}.env").touch()
PY
  if ! command -v cc >/dev/null; then
    printf '#!/usr/bin/env bash\n' >"$scratch/bin/cc"
    chmod +x "$scratch/bin/cc"
  fi
  printf '#!/usr/bin/env bash\n' >"$scratch/bin/daemon-go-job-auth"
  chmod +x "$scratch/bin/daemon-go-job-auth"
}

module_job_runner_tree() {
  local dir=$1 layout=$2 package=github.com/sjawhar/envoy/internal/jobfixture policy_package
  [ "$layout" = old ] || package=github.com/cybermonklabs/legion/packages/envoy/internal/jobfixture
  policy_package=${package%/jobfixture}/jobpolicy
  module_job_packages "$dir"
  if [ "$layout" = nested-envoy ]; then
    module_job_metadata "$dir" root '' '' ''
    module_job_go_mod "$dir/packages/envoy/internal/jobpolicy" example.test/jobpolicy '' '' ''
    policy_package=example.test/jobpolicy
  else
    module_job_metadata "$dir" "$layout" '' '' ''
  fi
  mkdir -p "$dir/packages/envoy/scripts"
  printf "EXPECTED_SKIPS='%s TestAllowed fixture allowance\n%s TestAllowed fixture allowance\n%s TestParent/allowed fixture allowance'\n" \
    "$package" "$policy_package" "$policy_package" >"$dir/packages/envoy/scripts/database-skips.sh"
}

# shellcheck disable=SC2034 # The caller reads nats_status and nats_version.
module_job_nats_build() {
  local name=$1 tree=$2
  rm -rf "$scratch/$name-bin"
  mkdir -p "$scratch/$name-bin"
  nats_status=0
  # shellcheck source=/dev/null
  (cd "$tree" && . "$lib/daemon-go-job-run.sh" && daemon_go_nats_build "$scratch/$name-bin") \
    >"$scratch/$name.log" 2>&1 || nats_status=$?
  nats_version=$("$scratch/$name-bin/nats-server" --version 2>/dev/null) || nats_version=none
}
