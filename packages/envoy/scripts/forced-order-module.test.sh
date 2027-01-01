#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/forced-order-module.XXXXXX")
work=$(cd -- "$work" && pwd -P)
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
real_go=$(command -v go)
export GOTOOLCHAIN=local GOENV=off GOSUMDB=off GOFLAGS=-modcacherw GOWORK=off CGO_ENABLED=0
export GOPROXY=file://$work/proxy GOMODCACHE=$work/modcache
export GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''
unset LEGION_DEADLINE_END RUNNER_TEMP XML_OUTPUT_FILE

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

mkdir -p "$work/upstream/server" "$work/proxy/github.com/nats-io/nats-server/v2/@v" "$work/bin"
printf 'module github.com/nats-io/nats-server/v2\n\ngo 1.21\n' >"$work/upstream/go.mod"
cat >"$work/upstream/server/const.go" <<'EOF'
package server

const VERSION = "2.15.4"

func Value() string { return "unhooked" }
EOF
cp "$work/upstream/go.mod" "$work/proxy/github.com/nats-io/nats-server/v2/@v/v2.15.4.mod"
printf '{"Version":"v2.15.4","Time":"2026-01-01T00:00:00Z"}\n' >"$work/proxy/github.com/nats-io/nats-server/v2/@v/v2.15.4.info"
python3 - "$work/upstream" "$work/proxy/github.com/nats-io/nats-server/v2/@v/v2.15.4.zip" <<'PY'
from pathlib import Path
import sys
from zipfile import ZIP_STORED, ZipFile

source = Path(sys.argv[1])
with ZipFile(sys.argv[2], "w", compression=ZIP_STORED) as archive:
    for path in sorted(source.rglob("*")):
        if path.is_file():
            archive.write(path, "github.com/nats-io/nats-server/v2@v2.15.4/" + path.relative_to(source).as_posix())
PY

cat >"$work/bin/go" <<'EOF'
#!/usr/bin/env bash
set -euo pipefail
modfile="" module_list=false
for arg in "$@"; do
  case $arg in
    -modfile=*) modfile=${arg#*=} ;;
    -m) module_list=true ;;
  esac
done
if [[ -n $modfile ]] && "$module_list"; then
  cmp -s "$FORCED_ORDER_EXPECTED_MOD" "$modfile" || exit 1
  cmp -s "${FORCED_ORDER_EXPECTED_MOD%.mod}.sum" "${modfile%.mod}.sum" || {
    printf 'FAIL: the isolated module did not copy the selected go.sum\n' >&2
    exit 1
  }
fi
exec "$FORCED_ORDER_REAL_GO" "$@"
EOF
chmod +x "$work/bin/go"
export FORCED_ORDER_REAL_GO=$real_go PATH=$work/bin:$PATH

early=$work/early-failure.sh
cat >"$early" <<'EOF'
#!/usr/bin/env bash
echo "forced-order.sh: go mod download could not fetch github.com/nats-io/nats-server/v2@v2.15.4" >&2
exit 1
EOF

fixture_module() {
  local layout=$1
  envoy=$repo/packages/envoy
  mkdir -p "$envoy/scripts" "$envoy/fixture" "$envoy/internal/testnats/testdata/hooked/v2.15.4"
  cp "$here"/{forced-order.sh,go-test-report.sh} "$envoy/scripts/"
  cat >"$envoy/internal/testnats/testdata/hooked/v2.15.4/server.patch" <<'EOF'
--- a/server/const.go
+++ b/server/const.go
@@ -5 +5 @@
-func Value() string { return "unhooked" }
+func Value() string { return measure("fixture.ready") }
EOF
  printf 'package server\n\nfunc measure(point string) string { return point }\n' >"$envoy/internal/testnats/testdata/hooked/zz_measure.go"
  printf 'package server\n' >"$envoy/internal/testnats/testdata/hooked/v2.15.4/zz_measure_write.go"
  case $layout in
    nested)
      module_file=$envoy/go.mod
      expected_import=github.com/sjawhar/envoy/fixture
      printf 'module github.com/sjawhar/envoy\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n' >"$module_file"
      ;;
    root-off | root-empty)
      module_file=$repo/go.mod
      expected_import=github.com/cybermonklabs/legion/packages/envoy/fixture
      printf 'module github.com/cybermonklabs/legion\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n' >"$module_file"
      ;;
    *) fail "unknown layout: $layout" ;;
  esac
  cat >"$envoy/fixture/fixture_test.go" <<'EOF'
package fixture

import (
	"testing"

	"github.com/nats-io/nats-server/v2/server"
)

func TestForcedOrderMetadata(t *testing.T) {
	if value := server.Value(); value != "fixture.ready" {
		t.Fatalf("the test binary did not link the hooked dependency: %q", value)
	}
}
EOF
  "$real_go" -C "$envoy" mod tidy
  [[ $("$real_go" -C "$envoy" env GOMOD) == "$module_file" ]] || fail "$layout selected the wrong fixture module"
  export FORCED_ORDER_EXPECTED_MOD=$module_file
}

case_module() (
  local layout=$1 repo=$work/$1 envoy module_file expected_import before sum_before
  fixture_module "$layout"
  before=$(sha256sum <"$module_file")
  sum_before=$(sha256sum <"${module_file%.mod}.sum")
  if [[ $layout == root-empty ]]; then unset GOWORK; fi
  bash "$envoy/scripts/forced-order.sh" -C "$envoy" -norace -build-only "$repo/binaries" ./fixture
  [[ $(<"$repo/binaries/manifest") == $'fixture.test\t'"$expected_import"$'\tfixture' ]] || fail "$layout manifest has the wrong package identity"
  [[ $(<"$repo/binaries/nats-version") == v2.15.4 ]] || fail "$layout changed the linked NATS version"
  bash "$envoy/scripts/forced-order.sh" -C "$envoy" -binaries "$repo/binaries" ./fixture
  [[ $(sha256sum <"$module_file") == "$before" ]] || fail "$layout changed the source module file"
  [[ $(sha256sum <"${module_file%.mod}.sum") == "$sum_before" ]] || fail "$layout changed the source checksum file"

  "$real_go" -C "$envoy" mod edit -replace=github.com/nats-io/nats-server/v2="$work/upstream"
  if bash "$envoy/scripts/forced-order.sh" -C "$envoy" -norace -build-only "$repo/replaced" ./fixture >"$repo/refused.log" 2>&1; then
    fail "$layout accepted an existing nats-server replacement"
  fi
  [[ ! -e $repo/replaced/manifest ]] || fail "$layout built test binaries after refusing a replacement"
)

judge() {
  local script=$1 log=$2 message=$3 absent=$4 code=0
  shift 4
  bash "$script" "$@" >"$log" 2>&1 || code=$?
  if ((code == 0)); then
    echo "exit 0, want a refusal"
    return 1
  fi
  if ! grep -qF -- "$message" "$log"; then
    echo "exit $code without the refusal's message \"$message\"; its last line: $(tail -n 1 "$log")"
    return 1
  fi
  if grep -qE -- "$absent" "$log"; then
    echo "exit $code, but the output holds /$absent/: $(grep -E -- "$absent" "$log" | head -n 1)"
    return 1
  fi
  echo "exit $code: $(grep -F -- "$message" "$log" | head -n 1)"
}

refused() {
  local name=$1 message=$2 absent=$3 why
  shift 3
  if why=$(judge "$early" "$repo/$name.control" "$message" "$absent" "$@"); then
    fail "$name: the case passes a run that fails early for another reason ($why)"
  fi
  echo "control $name: a run that fails early for another reason fails the case ($why)"
  why=$(judge "$envoy/scripts/forced-order.sh" "$repo/$name" "$message" "$absent" "$@") ||
    fail "$name: $why: forced-order.sh $*"
  echo "PASS $name: $why"
}

selected() {
  local name=$1 want=$2 test=$3 status=0 passes
  shift 3
  bash "$envoy/scripts/forced-order.sh" "$@" >"$repo/$name.log" 2>&1 || status=$?
  passes=$(grep -cE "^[[:space:]]*--- PASS: $test " "$repo/$name.log") || true
  if ((status != 0 || passes != want)); then
    cat "$repo/$name.log"
    fail "$name: exit $status and $passes passes of $test, want exit 0 and $want: forced-order.sh $*"
  fi
  echo "PASS $name: exit 0 and $want passes of $test"
}

case_selection() (
  local repo=$work/selection envoy module_file expected_import status=0
  fixture_module nested
  cat >"$envoy/fixture/selection_test.go" <<'EOF'
package fixture

import "testing"

func TestForcedOrderUnselected(t *testing.T) {
	t.Fatal("a -run that names another test ran this one")
}

func TestForcedOrderSubtests(t *testing.T) {
	t.Run("natural", func(t *testing.T) {})
	t.Run("forced", func(t *testing.T) {
		t.Fatal("a -run that names another subtest ran this one")
	})
}
EOF
  refused run-empty "forced-order.sh: -run '' selects no test" \
    '^=== RUN' -C "$envoy" -norace -run '' ./fixture
  refused run-not-forced-order 'forced-order.sh: -run ^TestOther does not start with ^TestForcedOrder' \
    '^=== RUN' -C "$envoy" -norace -run '^TestOther' ./fixture
  refused run-alternation 'forced-order.sh: -run ^TestForcedOrderMetadata|TestOther does not start with ^TestForcedOrder' \
    '^=== RUN' -C "$envoy" -norace -run '^TestForcedOrderMetadata|TestOther' ./fixture
  refused count-zero "forced-order.sh: -count '0' is no whole number of 1 or more" \
    '^=== RUN' -C "$envoy" -norace -count 0 ./fixture
  refused run-and-tests 'forced-order.sh: -run and -tests both select tests' \
    '^=== RUN' -C "$envoy" -norace -run '^TestForcedOrderMetadata$' -tests TestForcedOrderMetadata ./fixture
  refused run-subtest-none "forced-order.sh: no TestForcedOrder test ran in: $expected_import" \
    '^ok[[:space:]]' -C "$envoy" -norace -run '^TestForcedOrderMetadata$/^none$' ./fixture

  selected count 3 TestForcedOrderMetadata -C "$envoy" -norace -run '^TestForcedOrderMetadata$' -count 3 ./fixture
  selected subtest-count 3 TestForcedOrderSubtests/natural \
    -C "$envoy" -norace -run '^TestForcedOrderSubtests$/^natural$' -count 3 ./fixture
  bash "$envoy/scripts/forced-order.sh" -C "$envoy" -norace -build-only "$repo/binaries" ./fixture >"$repo/build.log" 2>&1 ||
    { status=$?; cat "$repo/build.log"; fail "build-only: exit $status"; }
  selected binaries-subtest-count 3 TestForcedOrderSubtests/natural \
    -C "$envoy" -binaries "$repo/binaries" -run '^TestForcedOrderSubtests$/^natural$' -count 3 ./fixture
)

failed=0
case ${1:-all} in
  all | nested | root-off | root-empty | selection) ;;
  *) fail "unknown case: $1" ;;
esac
for layout in nested root-off root-empty; do
  [[ ${1:-all} == all || $1 == "$layout" ]] || continue
  set +e
  (set -e; case_module "$layout") >"$work/output" 2>&1
  status=$?
  set -e
  if ((status)); then
    printf 'FAIL: %s forced-order module (exit %s)\n' "$layout" "$status" >&2
    cat "$work/output" >&2
    failed=1
  else
    printf 'PASS: %s builds and runs hooked binaries without changing source metadata\n' "$layout"
  fi
done
if [[ ${1:-all} == all || $1 == selection ]]; then
  set +e
  (set -e; case_selection) >"$work/output" 2>&1
  status=$?
  set -e
  if ((status)); then
    printf 'FAIL: forced-order selection and repetition (exit %s)\n' "$status" >&2
    cat "$work/output" >&2
    failed=1
  else
    grep -E '^(control|PASS) ' "$work/output"
  fi
fi
mkdir -p "$work/missing/packages/envoy"
if bash "$here/forced-order.sh" -C "$work/missing/packages/envoy" -norace -build-only "$work/missing/binaries" ./fixture >"$work/missing.log" 2>&1; then
  fail 'forced-order accepted a directory with no module'
fi
[[ ! -e $work/missing/binaries/manifest ]] || fail 'forced-order wrote a manifest without module metadata'
printf 'PASS: forced-order refuses a directory with no module\n'
exit "$failed"
