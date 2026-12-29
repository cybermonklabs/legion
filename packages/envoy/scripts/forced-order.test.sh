#!/usr/bin/env bash
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/forced-order-module.XXXXXX")
work=$(cd -- "$work" && pwd -P)
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
export GOTOOLCHAIN=local GOENV=off GOSUMDB=off GOFLAGS=-modcacherw GOWORK=off CGO_ENABLED=0
export GOPROXY=file://$work/proxy GOMODCACHE=$work/modcache
export GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''
unset LEGION_DEADLINE_END RUNNER_TEMP XML_OUTPUT_FILE

fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }

mkdir -p "$work/upstream/server" "$work/proxy/github.com/nats-io/nats-server/v2/@v"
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

case_module() (
  local gowork=$1 repo=$work/$1 envoy module_file expected_import before sum_before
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
  module_file=$repo/go.mod
  expected_import=github.com/cybermonklabs/legion/packages/envoy/fixture
  printf 'module github.com/cybermonklabs/legion\n\ngo 1.21\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n' >"$module_file"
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
  go -C "$envoy" mod tidy
  [[ $(go -C "$envoy" env GOMOD) == "$module_file" ]] || fail "$gowork selected the wrong fixture module"
  before=$(sha256sum <"$module_file")
  sum_before=$(sha256sum <"${module_file%.mod}.sum")
  if [[ $gowork == unset ]]; then unset GOWORK; fi
  bash "$envoy/scripts/forced-order.sh" -C "$envoy" -norace -build-only "$repo/binaries" ./fixture
  [[ $(<"$repo/binaries/manifest") == $'fixture.test\t'"$expected_import"$'\tfixture' ]] || fail "$gowork manifest has the wrong package identity"
  [[ $(<"$repo/binaries/nats-version") == v2.15.4 ]] || fail "$gowork changed the linked NATS version"
  bash "$envoy/scripts/forced-order.sh" -C "$envoy" -binaries "$repo/binaries" ./fixture
  [[ $(sha256sum <"$module_file") == "$before" ]] || fail "$gowork changed the source module file"
  [[ $(sha256sum <"${module_file%.mod}.sum") == "$sum_before" ]] || fail "$gowork changed the source checksum file"

  go -C "$envoy" mod edit -replace=github.com/nats-io/nats-server/v2="$work/upstream"
  if bash "$envoy/scripts/forced-order.sh" -C "$envoy" -norace -build-only "$repo/replaced" ./fixture >"$repo/refused.log" 2>&1; then
    fail "$gowork accepted an existing nats-server replacement"
  fi
  [[ ! -e $repo/replaced/manifest ]] || fail "$gowork built test binaries after refusing a replacement"
)

failed=0
case ${1:-all} in
  all | off | unset) ;;
  *) fail "unknown case: $1" ;;
esac
for gowork in off unset; do
  [[ ${1:-all} == all || $1 == "$gowork" ]] || continue
  set +e
  (set -e; case_module "$gowork") >"$work/output" 2>&1
  status=$?
  set -e
  if ((status)); then
    printf 'FAIL: %s forced-order module (exit %s)\n' "$gowork" "$status" >&2
    cat "$work/output" >&2
    failed=1
  else
    printf 'PASS: %s builds and runs hooked binaries without changing source metadata\n' "GOWORK $gowork"
  fi
done
mkdir -p "$work/missing/packages/envoy"
if bash "$here/forced-order.sh" -C "$work/missing/packages/envoy" -norace -build-only "$work/missing/binaries" ./fixture >"$work/missing.log" 2>&1; then
  fail 'forced-order accepted a directory with no module'
fi
[[ ! -e $work/missing/binaries/manifest ]] || fail 'forced-order wrote a manifest without module metadata'
printf 'PASS: forced-order refuses a directory with no module\n'
exit "$failed"
