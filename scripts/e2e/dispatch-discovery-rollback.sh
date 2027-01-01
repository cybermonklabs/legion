#!/usr/bin/env bash
set -euo pipefail
set +x

root=$(cd "$(dirname "$0")/../.." && pwd)
dispatch_tag=legion-envoy-v102.0.0
dispatch_commit=328134a6d8647e883f0ed6560cbe0c73fed35528
daemon_tag=legion-v50.0.3
daemon_commit=77cf3658d222a6a944a965239ebac14d02eff711
daemon_archive=legion-linux-amd64.tar.gz
daemon_sha=26d03b01c09d897dada3b911c80ffe19582da1c99e17662a7fe85f052daa422f
release_repo=https://github.com/cybermonklabs/legion

case "${1:-}:$#" in
  :0) ;;
  --help:1)
    printf '%s\n' 'Usage: set LEGION_TEST_PG_DSN to a private loopback PostgreSQL DSN and run bash scripts/e2e/dispatch-discovery-rollback.sh.' \
      'Exercise the pinned daemon and Dispatch releases, then verify bound fallback through each Dispatch build after the candidate daemon lease expires.' \
      'Set LEGION_E2E_ROLLBACK_EVIDENCE_DIR to keep evidence at a chosen path.' \
      'Set LEGION_E2E_ROLLBACK_DAEMON_ARCHIVE to the absolute path of the pinned legion-linux-amd64.tar.gz.' \
      'Set LEGION_E2E_ROLLBACK_DISPATCH_ARCHIVE to the absolute path of legion-envoy-v102.0.0-source.tar.gz containing the bare legion-envoy-v102.0.0.git directory.' \
      'Alternatively, set LEGION_E2E_ROLLBACK_RELEASE_GIT to an absolute checkout or bare repository containing the pinned Dispatch tag.'
    exit 0
    ;;
  *) echo 'usage: dispatch-discovery-rollback.sh [--help]' >&2; exit 2 ;;
esac

# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
require_test_pg_dsn go git tar sha256sum tmux jj python3 awk
[[ $(uname -s):$(uname -m) == Linux:x86_64 ]] || refuse "the pinned daemon archive requires Linux amd64"

(
  umask 077
  inputs=$(mktemp -d "${TMPDIR:-/tmp}/discovery-rollback-inputs.XXXXXXXX")
  source_repo=${LEGION_E2E_ROLLBACK_RELEASE_GIT:-$root}
  source_archive=${LEGION_E2E_ROLLBACK_DISPATCH_ARCHIVE:-}
  printf 'Private release inputs %s\n' "$inputs"
  if [[ -n $source_archive ]]; then
    [[ -z ${LEGION_E2E_ROLLBACK_RELEASE_GIT:-} ]] || refuse 'supply either a Dispatch source archive or a Git repository'
    [[ $source_archive == /* && -f $source_archive && -r $source_archive ]] ||
      refuse 'LEGION_E2E_ROLLBACK_DISPATCH_ARCHIVE must name a readable absolute archive'
    source_repo=$inputs/$dispatch_tag.git
    tar -xzf "$source_archive" -C "$inputs" "$dispatch_tag.git"
    [[ -f $source_repo/HEAD && -d $source_repo/objects ]] ||
      refuse "the supplied Dispatch archive must contain the bare $dispatch_tag.git directory"
    GIT_NO_LAZY_FETCH=1 git --git-dir="$source_repo" fsck --no-reflogs "$dispatch_commit"
    printf 'Previous Dispatch source archive %s\n' "$source_archive"
  fi
  [[ $source_repo == /* ]] || refuse 'LEGION_E2E_ROLLBACK_RELEASE_GIT must be absolute'
  if ! GIT_NO_LAZY_FETCH=1 git -C "$source_repo" rev-parse --verify -q "refs/tags/$dispatch_tag^{commit}" >/dev/null; then
    [[ -z $source_archive && -z ${LEGION_E2E_ROLLBACK_RELEASE_GIT:-} ]] || refuse "the supplied Dispatch source does not hold $dispatch_tag"
    source_repo=$inputs/releases.git
    git init --bare -q "$source_repo"
    git -C "$source_repo" fetch --depth=1 --no-tags "$release_repo.git" "refs/tags/$dispatch_tag:refs/tags/$dispatch_tag"
  fi
  actual=$(GIT_NO_LAZY_FETCH=1 git -C "$source_repo" rev-parse --verify "refs/tags/$dispatch_tag^{commit}")
  [[ $actual == "$dispatch_commit" ]] || refuse "$dispatch_tag resolves to $actual, want $dispatch_commit"
  printf 'Previous Dispatch release %s source %s (schema rollback floor)\n' "$dispatch_tag" "$dispatch_commit"
  mkdir -p "$inputs/dispatch-source"
  GIT_NO_LAZY_FETCH=1 git -C "$source_repo" archive "$dispatch_commit" | tar -xf - -C "$inputs/dispatch-source"

  archive=${LEGION_E2E_ROLLBACK_DAEMON_ARCHIVE:-$inputs/$daemon_archive}
  if [[ -z ${LEGION_E2E_ROLLBACK_DAEMON_ARCHIVE:-} ]]; then
    command -v curl >/dev/null || refuse 'install curl or supply LEGION_E2E_ROLLBACK_DAEMON_ARCHIVE'
    curl --fail --silent --show-error --location --retry 2 "$release_repo/releases/download/$daemon_tag/$daemon_archive" --output "$archive"
  else
    [[ $archive == /* && -f $archive && -r $archive ]] ||
      refuse 'LEGION_E2E_ROLLBACK_DAEMON_ARCHIVE must name a readable absolute archive'
    printf 'Previous daemon archive %s\n' "$archive"
  fi
  actual=$(sha256sum <"$archive")
  [[ ${actual%% *} == "$daemon_sha" ]] || refuse "the daemon archive's digest differs from $daemon_tag's SHA-256"
  tar -xzf "$archive" -C "$inputs" legion-linux-amd64/legiond legion-linux-amd64/legion
  printf 'Previous daemon release %s source %s archive SHA-256 %s\n' "$daemon_tag" "$daemon_commit" "$daemon_sha"
  env GOWORK=off GOMAXPROCS=2 GOFLAGS='-p=1 -mod=readonly' go -C "$inputs/dispatch-source/packages/envoy" build \
    -ldflags "-X main.buildCommit=$dispatch_commit" -o "$inputs/previous-dispatch" ./cmd/dispatch

  candidate_rev=$(git -C "$root" rev-parse --verify HEAD)
  changed=$(git -C "$root" status --porcelain --untracked-files=normal -- packages/envoy packages/daemon packages/contracts packages/atefake)
  if [[ -n $changed ]]; then
    candidate_rev+=+working-tree
  fi
  printf 'Candidate Dispatch and daemon source %s\n' "$candidate_rev"
  env GOWORK=off GOMAXPROCS=2 GOFLAGS='-p=1 -mod=readonly' go -C "$root/packages/envoy" build \
    -ldflags "-X main.buildCommit=$candidate_rev" -o "$inputs/candidate-dispatch" ./cmd/dispatch
  sha256sum "$inputs/previous-dispatch" "$inputs/legion-linux-amd64/legiond" "$inputs/candidate-dispatch"

  unset LEGION_E2E_DRIVER
  BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
    LEGION_E2E_REPO_ROOT="$root" \
    LEGION_E2E_ROLLBACK_DISPATCH="$inputs/previous-dispatch" \
    LEGION_E2E_ROLLBACK_LEGIOND="$inputs/legion-linux-amd64/legiond" \
    LEGION_E2E_ROLLBACK_CANDIDATE_DISPATCH="$inputs/candidate-dispatch" \
    LEGION_E2E_ROLLBACK_CANDIDATE_REVISION="$candidate_rev" \
    GOWORK=off GOMAXPROCS=2 GOFLAGS='-p=1 -mod=readonly' \
    live_daemon_proof 'Dispatch daemon discovery rollback' dispatch-discovery-rollback TestDispatchDiscoveryRollbackLive \
      "${LEGION_E2E_ROLLBACK_EVIDENCE_DIR:-}" 20m
)
