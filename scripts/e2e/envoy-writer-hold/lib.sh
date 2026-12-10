# shellcheck shell=bash
# Shared helpers for scripts/e2e/envoy-writer-hold.sh and
# scripts/e2e/envoy-writer-hold-bundle.sh. Sourced, never run.

readonly EWH_ALL_CASES=(
  existing-client
  new-client
  reconnect
  new-ordinary-credential
  operator-auth-only
  queued-work
  server-originated-write
  unknown-row
  unenforcing-replica
  incomplete-restart
  unsupported-topology
  release
  abort
)

readonly EWH_ALL_FAULTS=(
  admit-ordinary-client
  skip-server-restart
  skip-stream-barrier
  run-callback-on-failure
  allow-server-originated-write
)

ewh_valid_version() {
  [[ "$1" =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]
}

ewh_is_known_case() {
  local want="$1" c
  for c in "${EWH_ALL_CASES[@]}"; do
    if [ "$c" = "$want" ]; then
      return 0
    fi
  done
  return 1
}

ewh_is_known_fault() {
  local want="$1" f
  for f in "${EWH_ALL_FAULTS[@]}"; do
    if [ "$f" = "$want" ]; then
      return 0
    fi
  done
  return 1
}

ewh_fault_target_binary() {
  case "$1" in
    admit-ordinary-client) echo "broker" ;;
    skip-server-restart | skip-stream-barrier | run-callback-on-failure | allow-server-originated-write) echo "holddriver" ;;
    *) return 1 ;;
  esac
}

# ewh_resolve_deployed_version REPO_ROOT
# Reads testnats.HubImage via scripts/e2e/lib/nats-image.sh and resolves its
# digest row in .github/ci-images.yaml to the clustered hub's pinned
# major.minor.patch nats-server release. Prints "<version>\t<source>".
ewh_resolve_deployed_version() {
  local repo_root="$1"
  local root="$repo_root"
  local nats_image=""
  # shellcheck source=../lib/nats-image.sh
  . "$repo_root/scripts/e2e/lib/nats-image.sh"

  local digest="${nats_image#*@}"
  if [ -z "$digest" ] || [ "$digest" = "$nats_image" ]; then
    echo "envoy-writer-hold: testnats.HubImage has no @sha256 digest: $nats_image" >&2
    return 1
  fi

  local ci_images="$repo_root/.github/ci-images.yaml"
  if [ ! -f "$ci_images" ]; then
    echo "envoy-writer-hold: missing $ci_images" >&2
    return 1
  fi

  local upstream=""
  upstream="$(awk -v want="$digest" '
    /^[[:space:]]*-[[:space:]]*upstream:[[:space:]]*/ {
      u = $0
      sub(/^[[:space:]]*-[[:space:]]*upstream:[[:space:]]*/, "", u)
      gsub(/[[:space:]]+$/, "", u)
    }
    /^[[:space:]]*digest:[[:space:]]*/ {
      d = $0
      sub(/^[[:space:]]*digest:[[:space:]]*/, "", d)
      gsub(/[[:space:]]+$/, "", d)
      if (d == want && u != "") {
        print u
        exit 0
      }
    }
  ' "$ci_images")"
  if [ -z "$upstream" ]; then
    echo "envoy-writer-hold: no upstream row in .github/ci-images.yaml matches testnats.HubImage digest $digest" >&2
    return 1
  fi

  local ref_no_digest="${upstream%%@*}"
  local tag="${ref_no_digest##*:}"
  local version=""
  if [[ "$tag" =~ ^((0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*))(-.*)?$ ]]; then
    version="${BASH_REMATCH[1]}"
  fi
  if [ -z "$version" ] || ! ewh_valid_version "$version"; then
    echo "envoy-writer-hold: cannot parse major.minor.patch nats-server version from upstream $upstream" >&2
    return 1
  fi

  printf '%s\t%s\n' "$version" "packages/envoy/internal/testnats/nats.go:HubImage -> .github/ci-images.yaml ($upstream)"
}

# ewh_verify_manifest_binary BUNDLE_DIR MANIFEST_JSON JQ_ENTRY_EXPR
# Verifies that the entry exists in manifest.json, its relative path resolves
# to an executable regular file inside BUNDLE_DIR, and its sha256 matches.
# Prints "<abs_path>\t<sha256>" on success; returns 1 on any mismatch/missing file.
ewh_verify_manifest_binary() {
  local bundle_dir="$1"
  local manifest="$2"
  local expr="$3"

  local rel_path expected_sha
  rel_path="$(jq -r "($expr).path // empty" "$manifest")"
  expected_sha="$(jq -r "($expr).sha256 // empty" "$manifest")"
  if [ -z "$rel_path" ] || [ -z "$expected_sha" ]; then
    echo "envoy-writer-hold: manifest entry missing path or sha256 for $expr" >&2
    return 1
  fi
  case "$rel_path" in
    /* | *../* | ..)
      echo "envoy-writer-hold: unsafe manifest path $rel_path" >&2
      return 1
      ;;
  esac
  local abs_path="$bundle_dir/$rel_path"
  if [ ! -f "$abs_path" ] || [ ! -x "$abs_path" ]; then
    echo "envoy-writer-hold: bundle binary missing or not executable: $abs_path" >&2
    return 1
  fi
  local actual_sha
  actual_sha="$(sha256sum "$abs_path" | cut -d' ' -f1)"
  if [ "$actual_sha" != "$expected_sha" ]; then
    echo "envoy-writer-hold: sha256 mismatch for $rel_path: manifest=$expected_sha actual=$actual_sha" >&2
    return 1
  fi
  printf '%s\t%s\n' "$abs_path" "$actual_sha"
}

# ewh_fault_required_pairs FAULT
# Prints "<case>:<assertion>" lines that must FAIL for a fault control to pass.
ewh_fault_required_pairs() {
  case "$1" in
    admit-ordinary-client)
      printf '%s\n' "new-client:held-write" "new-ordinary-credential:held-write"
      ;;
    skip-server-restart)
      printf '%s\n' "existing-client:existing-client"
      ;;
    skip-stream-barrier)
      # Judged in the forced-arrangements hooked queued-work pair; stock result decides nothing.
      ;;
    run-callback-on-failure)
      printf '%s\n' \
        "unknown-row:unchanged-protected-state" \
        "unenforcing-replica:unchanged-protected-state" \
        "incomplete-restart:unchanged-protected-state" \
        "unsupported-topology:unchanged-protected-state"
      ;;
    allow-server-originated-write)
      printf '%s\n' "server-originated-write:write-exclusion"
      ;;
    *) return 1 ;;
  esac
}

# The four inputs of a hooked nats-server binary, by their manifest keys
# (hooked_nats_servers[<version>].inputs.<key>_path and .<key>_sha256): the
# version's server.patch, the shared zz_measure.go and the version's
# zz_measure_write.go (packages/envoy/internal/testnats/testdata/hooked), and
# the control socket's patch (envoy-writer-hold/hooked/socket.patch).
readonly EWH_HOOKED_INPUTS=(server_patch zz_measure zz_measure_write socket_patch)

# ewh_hooked_input_path VERSION INPUT
# Prints INPUT's repository-relative path for nats-server VERSION.
ewh_hooked_input_path() {
  local hooked="packages/envoy/internal/testnats/testdata/hooked"
  case "$2" in
    server_patch) printf '%s\n' "$hooked/v$1/server.patch" ;;
    zz_measure) printf '%s\n' "$hooked/zz_measure.go" ;;
    zz_measure_write) printf '%s\n' "$hooked/v$1/zz_measure_write.go" ;;
    socket_patch) printf '%s\n' "scripts/e2e/envoy-writer-hold/hooked/socket.patch" ;;
    *) return 1 ;;
  esac
}

# ewh_has_hooks REPO_ROOT VERSION
# Succeeds when the checkout holds hooks for nats-server VERSION: a
# testdata/hooked/v<VERSION> directory with its server.patch and
# zz_measure_write.go.
ewh_has_hooks() {
  local dir="$1/packages/envoy/internal/testnats/testdata/hooked/v$2"
  [ -f "$dir/server.patch" ] && [ -f "$dir/zz_measure_write.go" ]
}

# ewh_judge_hooked_queued_work FAULT STATUS ASSERTION FAILURE_KIND ENGAGED
# Judges one version's hooked queued-work arrangement (the "forced
# arrangements" section) from its driver report, and prints one word:
#   pass      the baseline passed; or, under skip-stream-barrier, the control
#             failed the queued-work assertion itself by a stale read
#             (failure_kind stale-read), its fault engaged
#   fail      the baseline failed; or the control passed, or failed another way
#   unknown   an UNKNOWN or missing result, or a control whose fault never
#             engaged: a timeout, a setup failure or a missing barrier request
#             is never the control's failure
#   recorded  a run under another fault: recorded, it decides nothing
ewh_judge_hooked_queued_work() {
  local fault="$1" status="$2" assertion="$3" kind="$4" engaged="$5"
  case "$fault" in
    "")
      case "$status" in
        PASS) echo "pass" ;;
        FAIL) echo "fail" ;;
        *) echo "unknown" ;;
      esac
      ;;
    skip-stream-barrier)
      if [ "$status" != "PASS" ] && [ "$status" != "FAIL" ]; then
        echo "unknown"
      elif [ "$engaged" != "true" ]; then
        echo "unknown"
      elif [ "$status" = "FAIL" ] && [ "$assertion" = "queued-work" ] && [ "$kind" = "stale-read" ]; then
        echo "pass"
      else
        echo "fail"
      fi
      ;;
    *) echo "recorded" ;;
  esac
}
