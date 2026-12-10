#!/usr/bin/env bash
# scripts/e2e/envoy-writer-hold-bundle.sh
#
# Builds every static linux/amd64 (CGO_ENABLED=0) binary required by
# scripts/e2e/envoy-writer-hold.sh into an output directory and writes
# manifest.json recording each binary's path, sha256, source revision and
# build inputs. Intended for CI or an external builds Job; the check script
# itself never compiles.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
FAULTS_DIR="$SCRIPT_DIR/envoy-writer-hold/faults"

# shellcheck source=envoy-writer-hold/lib.sh
. "$SCRIPT_DIR/envoy-writer-hold/lib.sh"

usage() {
  cat >&2 <<'EOF'
Usage: envoy-writer-hold-bundle.sh --out <dir> --nats-server-version <major.minor.patch>
                                   [--also-deployed-version]
EOF
  exit 2
}

OUT_DIR=""
NATS_VERSION=""
ALSO_DEPLOYED=false

while [ "$#" -gt 0 ]; do
  case "$1" in
    --out)
      [ "$#" -ge 2 ] || usage
      OUT_DIR="$2"
      shift 2
      ;;
    --out=*)
      OUT_DIR="${1#--out=}"
      shift
      ;;
    --nats-server-version)
      [ "$#" -ge 2 ] || usage
      NATS_VERSION="$2"
      shift 2
      ;;
    --nats-server-version=*)
      NATS_VERSION="${1#--nats-server-version=}"
      shift
      ;;
    --also-deployed-version)
      ALSO_DEPLOYED=true
      shift
      ;;
    *)
      echo "envoy-writer-hold-bundle: unknown argument: $1" >&2
      usage
      ;;
  esac
done

[ -n "$OUT_DIR" ] || usage
[ -n "$NATS_VERSION" ] || usage
if ! ewh_valid_version "$NATS_VERSION"; then
  echo "envoy-writer-hold-bundle: invalid --nats-server-version: $NATS_VERSION" >&2
  exit 2
fi

for tool in go jq patch sha256sum; do
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "envoy-writer-hold-bundle: missing required tool: $tool" >&2
    exit 1
  fi
done

VERSIONS=("$NATS_VERSION")
DEPLOYED_VERSION=""
DEPLOYED_SOURCE=""
if [ "$ALSO_DEPLOYED" = true ]; then
  resolved="$(ewh_resolve_deployed_version "$REPO_ROOT")"
  DEPLOYED_VERSION="${resolved%%	*}"
  DEPLOYED_SOURCE="${resolved#*	}"
  if [ "$DEPLOYED_VERSION" != "$NATS_VERSION" ]; then
    VERSIONS+=("$DEPLOYED_VERSION")
  fi
fi

mkdir -p "$OUT_DIR/bin" "$OUT_DIR/variants"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"

SCRATCH="$(mktemp -d "${TMPDIR:-/tmp}/envoy-writer-hold-bundle.XXXXXX")"
trap 'rm -rf "$SCRATCH"' EXIT

SOURCE_REV=""
VCS_MODIFIED="false"
if command -v jj >/dev/null 2>&1 && jj -R "$REPO_ROOT" root >/dev/null 2>&1; then
  SOURCE_REV="$(jj -R "$REPO_ROOT" log -r @- --no-graph -T 'commit_id')"
  if [ -n "$(jj -R "$REPO_ROOT" log -r @ --no-graph -T 'if(empty, "", "yes")')" ]; then
    VCS_MODIFIED="true"
  fi
else
  SOURCE_REV="$(git -C "$REPO_ROOT" rev-parse HEAD)"
  if [ -n "$(git -C "$REPO_ROOT" status --porcelain)" ]; then
    VCS_MODIFIED="true"
  fi
fi
GO_VERSION="$(go env GOVERSION)"

build_static_go() {
  local work_dir="$1"
  local go_work="$2"
  local pkg="$3"
  local out_file="$4"
  local extra_flags=("${@:5}")
  (
    cd "$work_dir"
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOTOOLCHAIN=go1.27.3 GOWORK="$go_work" \
      go build -trimpath "${extra_flags[@]}" -o "$out_file" "$pkg"
  )
}

BUILD_LDFLAGS="-X github.com/sjawhar/envoy/internal/buildversion.commit=$SOURCE_REV"
echo "envoy-writer-hold-bundle: building baseline Go binaries..." >&2
build_static_go "$REPO_ROOT/packages/envoy" "$REPO_ROOT/go.work" ./cmd/cipherd "$OUT_DIR/bin/broker" -ldflags "$BUILD_LDFLAGS"
build_static_go "$REPO_ROOT/packages/envoy" "$REPO_ROOT/go.work" ./cmd/dev-oidc-issuer "$OUT_DIR/bin/dev-oidc-issuer"
build_static_go "$REPO_ROOT/packages/envoy/infra" "$REPO_ROOT/go.work" ./writerhold/holdnative/holddriver "$OUT_DIR/bin/holddriver" -ldflags "$BUILD_LDFLAGS"
BUILT_FROM_OUT="$(bash "$REPO_ROOT/scripts/e2e/lib/built-from.sh" "$REPO_ROOT" \
  "$OUT_DIR/bin/broker" "$OUT_DIR/bin/dev-oidc-issuer" "$OUT_DIR/bin/holddriver")"
printf '%s\n' "$BUILT_FROM_OUT" >"$OUT_DIR/built-from.txt"

# Build stock upstream nats-server binary for each distinct version.
NATS_SERVER_MOD='github.com/nats-io/nats-server/v2'
nats_entries_json="{}"
declare -A NATS_SRC_DIRS=()
for ver in "${VERSIONS[@]}"; do
  echo "envoy-writer-hold-bundle: building stock nats-server $ver..." >&2
  src_dir="$(cd "$SCRATCH" && GOWORK=off go list -m -json "$NATS_SERVER_MOD@v$ver" 2>/dev/null | jq -r '.Dir // empty')" || src_dir=""
  if [ -z "$src_dir" ] || [ ! -d "$src_dir" ]; then
    (cd "$SCRATCH" && GOWORK=off go mod download -json "$NATS_SERVER_MOD@v$ver") >"$SCRATCH/dl-$ver.json"
    src_dir="$(jq -r '.Dir // empty' "$SCRATCH/dl-$ver.json")"
  fi
  if [ -z "$src_dir" ] || [ ! -d "$src_dir" ]; then
    echo "envoy-writer-hold-bundle: failed to locate source for $NATS_SERVER_MOD@v$ver" >&2
    exit 1
  fi
  NATS_SRC_DIRS["$ver"]="$src_dir"
  nats_copy="$SCRATCH/nats-$ver"
  cp -R "$src_dir" "$nats_copy"
  chmod -R u+w "$nats_copy"
  if ! grep -qF "VERSION = \"$ver\"" "$nats_copy/server/const.go"; then
    echo "envoy-writer-hold-bundle: $src_dir does not declare VERSION = \"$ver\"" >&2
    exit 1
  fi
  out_nats="$OUT_DIR/bin/nats-server-$ver"
  (
    cd "$nats_copy"
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOTOOLCHAIN=go1.27.3 GOWORK=off \
      go build -trimpath -o "$out_nats" .
  )
  nats_sha="$(sha256sum "$out_nats" | cut -d' ' -f1)"
  nats_entries_json="$(jq -n \
    --argjson cur "$nats_entries_json" \
    --arg ver "$ver" \
    --arg path "bin/nats-server-$ver" \
    --arg sha "$nats_sha" \
    --arg src "$NATS_SERVER_MOD@v$ver" \
    --arg go_ver "$GO_VERSION" \
    '$cur + {($ver): {
      path: $path,
      sha256: $sha,
      source_revision: $src,
      inputs: {
        upstream_module: $src,
        upstream_version: $ver,
        kind: "stock",
        go_version: $go_ver,
        goos: "linux",
        goarch: "amd64",
        cgo_enabled: "0"
      }
    }}')"
done

# Build the hooked nats-server of each version testdata/hooked holds hooks for, by
# packages/envoy/scripts/forced-order.sh's method: a fresh copy of the upstream module, the
# version's server.patch applied, the shared zz_measure.go and the version's zz_measure_write.go
# added, and the control socket's patch applied. A version with no hooks gets an entry with no
# binary (available: false), which the check reads as UNKNOWN. The hooked binary is the forced
# arrangement's alone: it goes into no image or deployment.
hooked_entries_json="{}"
for ver in "${VERSIONS[@]}"; do
  if ! ewh_has_hooks "$REPO_ROOT" "$ver"; then
    echo "envoy-writer-hold-bundle: no hooks for nats-server $ver (packages/envoy/internal/testnats/testdata/hooked/v$ver); its hooked entry is unavailable" >&2
    hooked_entries_json="$(jq -n \
      --argjson cur "$hooked_entries_json" \
      --arg ver "$ver" \
      '$cur + {($ver): {
        available: false,
        kind: "hooked",
        upstream_version: $ver,
        reason: ("packages/envoy/internal/testnats/testdata/hooked/v" + $ver + " holds no server.patch and zz_measure_write.go")
      }}')"
    continue
  fi
  echo "envoy-writer-hold-bundle: building hooked nats-server $ver..." >&2
  inputs_json="{}"
  for input in "${EWH_HOOKED_INPUTS[@]}"; do
    input_rel="$(ewh_hooked_input_path "$ver" "$input")"
    if [ ! -f "$REPO_ROOT/$input_rel" ]; then
      echo "envoy-writer-hold-bundle: missing hooked input $input_rel" >&2
      exit 1
    fi
    input_sha="$(sha256sum "$REPO_ROOT/$input_rel" | cut -d' ' -f1)"
    inputs_json="$(jq -n \
      --argjson cur "$inputs_json" \
      --arg key "$input" \
      --arg rel "$input_rel" \
      --arg sha "$input_sha" \
      '$cur + {($key + "_path"): $rel, ($key + "_sha256"): $sha}')"
  done
  hooked_copy="$SCRATCH/hooked-nats-$ver"
  cp -R "${NATS_SRC_DIRS[$ver]}" "$hooked_copy"
  chmod -R u+w "$hooked_copy"
  if ! grep -qF "VERSION = \"$ver\"" "$hooked_copy/server/const.go"; then
    echo "envoy-writer-hold-bundle: ${NATS_SRC_DIRS[$ver]} does not declare VERSION = \"$ver\"" >&2
    exit 1
  fi
  server_patch="$REPO_ROOT/$(ewh_hooked_input_path "$ver" server_patch)"
  if ! patch --batch --forward --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$hooked_copy" <"$server_patch"; then
    echo "envoy-writer-hold-bundle: $server_patch does not apply to nats-server v$ver's own files" >&2
    exit 1
  fi
  cp "$REPO_ROOT/$(ewh_hooked_input_path "$ver" zz_measure)" "$hooked_copy/server/zz_measure.go"
  cp "$REPO_ROOT/$(ewh_hooked_input_path "$ver" zz_measure_write)" "$hooked_copy/server/zz_measure_write.go"
  socket_patch="$REPO_ROOT/$(ewh_hooked_input_path "$ver" socket_patch)"
  if ! patch --batch --forward --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$hooked_copy" <"$socket_patch"; then
    echo "envoy-writer-hold-bundle: $socket_patch does not apply to hooked nats-server v$ver" >&2
    exit 1
  fi
  out_hooked="$OUT_DIR/bin/nats-server-hooked-$ver"
  (
    cd "$hooked_copy"
    CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOTOOLCHAIN=go1.27.3 GOWORK=off \
      go build -trimpath -o "$out_hooked" .
  )
  hooked_sha="$(sha256sum "$out_hooked" | cut -d' ' -f1)"
  hooked_entries_json="$(jq -n \
    --argjson cur "$hooked_entries_json" \
    --argjson inputs "$inputs_json" \
    --arg ver "$ver" \
    --arg path "bin/nats-server-hooked-$ver" \
    --arg sha "$hooked_sha" \
    --arg src "$NATS_SERVER_MOD@v$ver" \
    --arg rev "$SOURCE_REV" \
    --arg go_ver "$GO_VERSION" \
    '$cur + {($ver): {
      available: true,
      kind: "hooked",
      upstream_version: $ver,
      path: $path,
      sha256: $sha,
      source_revision: $rev,
      inputs: ({
        upstream_module: $src,
        upstream_version: $ver,
        kind: "hooked",
        go_version: $go_ver,
        goos: "linux",
        goarch: "amd64",
        cgo_enabled: "0"
      } + $inputs)
    }}')"
done

# Build each fault variant by applying its patch to a fresh candidate copy and
# compiling only the single binary the patch touches.
variants_json="{}"
for fault in "${EWH_ALL_FAULTS[@]}"; do
  patch_rel="scripts/e2e/envoy-writer-hold/faults/$fault.patch"
  patch_file="$FAULTS_DIR/$fault.patch"
  if [ ! -f "$patch_file" ]; then
    echo "envoy-writer-hold-bundle: missing fault patch $patch_file" >&2
    exit 1
  fi
  patch_sha="$(sha256sum "$patch_file" | cut -d' ' -f1)"
  target_bin="$(ewh_fault_target_binary "$fault")"

  echo "envoy-writer-hold-bundle: building fault variant $fault ($target_bin)..." >&2
  copy_root="$SCRATCH/fault-$fault"
  mkdir -p "$copy_root/packages"
  cp "$REPO_ROOT/go.work" "$copy_root/go.work"
  [ ! -f "$REPO_ROOT/go.work.sum" ] || cp "$REPO_ROOT/go.work.sum" "$copy_root/go.work.sum"
  cp -R "$REPO_ROOT/packages/envoy" "$copy_root/packages/envoy"
  chmod -R u+w "$copy_root"

  go work edit \
    -dropuse=./packages/daemon -use="$REPO_ROOT/packages/daemon" \
    -dropuse=./tools -use="$REPO_ROOT/tools" \
    -dropuse=./packages/envoy -use="$copy_root/packages/envoy" \
    -dropuse=./packages/envoy/infra -use="$copy_root/packages/envoy/infra" \
    "$copy_root/go.work"

  patch --batch --forward --fuzz=0 --no-backup-if-mismatch --quiet -p1 -d "$copy_root" <"$patch_file"

  mkdir -p "$OUT_DIR/variants/$fault"
  out_variant="$OUT_DIR/variants/$fault/$target_bin"
  case "$target_bin" in
    broker)
      v_pkg="./cmd/cipherd"
      v_dir="$copy_root/packages/envoy"
      ;;
    holddriver)
      v_pkg="./writerhold/holdnative/holddriver"
      v_dir="$copy_root/packages/envoy/infra"
      ;;
    *)
      echo "envoy-writer-hold-bundle: unexpected fault target binary $target_bin" >&2
      exit 1
      ;;
  esac
  build_static_go "$v_dir" "$copy_root/go.work" "$v_pkg" "$out_variant" -buildvcs=false -ldflags "$BUILD_LDFLAGS"
  variant_sha="$(sha256sum "$out_variant" | cut -d' ' -f1)"

  variants_json="$(jq -n \
    --argjson cur "$variants_json" \
    --arg fault "$fault" \
    --arg target "$target_bin" \
    --arg path "variants/$fault/$target_bin" \
    --arg sha "$variant_sha" \
    --arg rev "$SOURCE_REV" \
    --arg patch_rel "$patch_rel" \
    --arg patch_sha "$patch_sha" \
    --arg pkg "$v_pkg" \
    --arg go_ver "$GO_VERSION" \
    '$cur + {($fault): {
      path: $path,
      sha256: $sha,
      source_revision: $rev,
      inputs: {
        fault: $fault,
        target_binary: $target,
        base_revision: $rev,
        patch_path: $patch_rel,
        patch_sha256: $patch_sha,
        package: $pkg,
        go_version: $go_ver,
        goos: "linux",
        goarch: "amd64",
        cgo_enabled: "0"
      }
    }}')"
done

broker_sha="$(sha256sum "$OUT_DIR/bin/broker" | cut -d' ' -f1)"
issuer_sha="$(sha256sum "$OUT_DIR/bin/dev-oidc-issuer" | cut -d' ' -f1)"
driver_sha="$(sha256sum "$OUT_DIR/bin/holddriver" | cut -d' ' -f1)"

jq -n \
  --arg source_rev "$SOURCE_REV" \
  --arg vcs_mod "$VCS_MODIFIED" \
  --arg go_ver "$GO_VERSION" \
  --arg deployed_ver "$DEPLOYED_VERSION" \
  --arg deployed_src "$DEPLOYED_SOURCE" \
  --arg broker_sha "$broker_sha" \
  --arg issuer_sha "$issuer_sha" \
  --arg driver_sha "$driver_sha" \
  --argjson hooked "$hooked_entries_json" \
  --argjson nats "$nats_entries_json" \
  --argjson variants "$variants_json" \
  '{
    schema_version: 1,
    source_revision: $source_rev,
    vcs_modified: ($vcs_mod == "true"),
    deployed_version: $deployed_ver,
    deployed_version_source: $deployed_src,
    binaries: {
      broker: {
        path: "bin/broker",
        sha256: $broker_sha,
        source_revision: $source_rev,
        inputs: {
          module: "packages/envoy",
          package: "./cmd/cipherd",
          go_version: $go_ver,
          goos: "linux",
          goarch: "amd64",
          cgo_enabled: "0"
        }
      },
      "dev-oidc-issuer": {
        path: "bin/dev-oidc-issuer",
        sha256: $issuer_sha,
        source_revision: $source_rev,
        inputs: {
          module: "packages/envoy",
          package: "./cmd/dev-oidc-issuer",
          go_version: $go_ver,
          goos: "linux",
          goarch: "amd64",
          cgo_enabled: "0"
        }
      },
      holddriver: {
        path: "bin/holddriver",
        sha256: $driver_sha,
        source_revision: $source_rev,
        inputs: {
          module: "packages/envoy/infra",
          package: "./writerhold/holdnative/holddriver",
          go_version: $go_ver,
          goos: "linux",
          goarch: "amd64",
          cgo_enabled: "0"
        }
      }
    },
    nats_servers: $nats,
    hooked_nats_servers: $hooked,
    variants: $variants
  }' >"$OUT_DIR/manifest.json"

echo "envoy-writer-hold-bundle: wrote $OUT_DIR/manifest.json" >&2
