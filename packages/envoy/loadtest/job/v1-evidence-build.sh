#!/usr/bin/env bash
set -euo pipefail

case ${1:-} in
  -h | --help)
    cat <<'EOF'
usage: bash v1-evidence-build.sh EXPORTED_TREE SOURCE_SHA FIXED_UTC EVIDENCE_DIR BINARY [LATER_BINARY]
       bash v1-evidence-build.sh -h | --help

Builds an evidence envoy-dispatch for the issue list's v1-same check (job/issue-list-run.sh
--help): in EXPORTED_TREE it wires a clock whose Now() answers FIXED_UTC into the router
(internal/dispatch/routes/router.go), just before the line that mounts the API, and builds
cmd/dispatch into BINARY, and with LATER_BINARY a second one whose Now() answers FIXED_UTC plus 1 ns.
EVIDENCE_DIR gets this script, the router before and after, the overlay and its sha256s, the build
commands, go env and the executables' sha256s.

The line that mounts the API is one of these, with ctx or r.ctx:
  background := mount(mux, ctx.lifetime, deps)          in routes.mountOn
  background := api.Register(mux, ctx.lifetime, deps)   in an older tree

  EXPORTED_TREE  a `git archive` export of packages/envoy at SOURCE_SHA; the overlay changes it
  SOURCE_SHA     the commit the tree was exported from, 40 lowercase hex characters
  FIXED_UTC      the instant Now() answers, YYYY-MM-DDTHH:MM:SSZ (v1CompareNow)
  EVIDENCE_DIR   the directory the evidence goes into; it must not exist
  BINARY         the envoy-dispatch to build
  LATER_BINARY   the second envoy-dispatch, at FIXED_UTC plus 1 ns
  -h, --help     print this help

A wrong argument exits 2, and so does a tree that has no router, that already has the overlay, or
whose router has none or more than one of those lines.
EOF
    exit 0
    ;;
esac

if (($# < 5 || $# > 6)); then
  printf 'usage: bash v1-evidence-build.sh EXPORTED_TREE SOURCE_SHA FIXED_UTC EVIDENCE_DIR BINARY [LATER_BINARY]\n' >&2
  exit 2
fi

tree=$1 revision=$2 instant=$3 evidence=$4 binary=$5 later_binary=${6:-}
[[ $tree == /* ]] || tree=$PWD/$tree
[[ $evidence == /* ]] || evidence=$PWD/$evidence
[[ $binary == /* ]] || binary=$PWD/$binary
if [ -n "$later_binary" ] && [[ $later_binary != /* ]]; then later_binary=$PWD/$later_binary; fi
[[ $revision =~ ^[0-9a-f]{40}$ ]] || { printf 'source revision must be 40 lowercase hex characters\n' >&2; exit 2; }
[[ $instant =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] || { printf 'fixed UTC instant must be YYYY-MM-DDTHH:MM:SSZ\n' >&2; exit 2; }
router_rel=packages/envoy/internal/dispatch/routes/router.go
overlay_rel=packages/envoy/internal/dispatch/routes/zz_v1_evidence_clock.go
router=$tree/$router_rel
[ -f "$router" ] || { printf 'exported tree has no %s\n' "$router_rel" >&2; exit 2; }
[ ! -e "$tree/$overlay_rel" ] || { printf 'exported tree already has %s\n' "$overlay_rel" >&2; exit 2; }
[ ! -e "$evidence" ] || { printf 'evidence directory already exists: %s\n' "$evidence" >&2; exit 2; }
source=$(<"$router")
mount=$'\tbackground := (api\\.Register|mount)\\(mux, (r\\.)?ctx\\.lifetime, deps\\)'
[[ $source =~ $mount ]] || { printf 'router has no API mount anchor\n' >&2; exit 2; }
anchor=${BASH_REMATCH[0]}
after=${source#*"$anchor"}
[[ ! $after =~ $mount ]] || { printf 'router has more than one API mount anchor\n' >&2; exit 2; }
mkdir -p -- "$evidence"
cp -- "${BASH_SOURCE[0]}" "$evidence/v1-evidence-build.sh"
cp -- "$router" "$evidence/router.original.go"
before=${source%%"$anchor"*}
printf '%s\tdeps.Clock = v1EvidenceClock()\n%s%s\n' "$before" "$anchor" "$after" >"$router"
cat >"$tree/$overlay_rel" <<'GO'
package routes

import (
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
)

var v1EvidenceNow string

func v1EvidenceClock() clock.Clock {
	fixed, err := time.Parse(time.RFC3339Nano, v1EvidenceNow)
	if err != nil {
		panic(err)
	}
	return clocktest.WithNow(clock.Real(), func() time.Time { return fixed })
}
GO
cp -- "$router" "$evidence/router.go"
cp -- "$tree/$overlay_rel" "$evidence/zz_v1_evidence_clock.go"
printf '%s\n%s\n' "$router_rel" "$overlay_rel" >"$evidence/changed-files.txt"
printf 'source_sha=%s\nfixed_now=%s\nbinary=%s\n' "$revision" "$instant" "$binary" >"$evidence/build.txt"
go env GOFLAGS GOTOOLCHAIN GOVERSION GOOS GOARCH >"$evidence/go-env.txt"
printf 'bash ' >"$evidence/commands.sh"
printf '%q ' "${BASH_SOURCE[0]}" "$tree" "$revision" "$instant" "$evidence" "$binary" >>"$evidence/commands.sh"
[ -z "$later_binary" ] || printf '%q ' "$later_binary" >>"$evidence/commands.sh"
printf '\n' >>"$evidence/commands.sh"
diff_status=0
git diff --no-index -- "$evidence/router.original.go" "$router" >"$evidence/router.patch" || diff_status=$?
((diff_status == 1)) || { printf 'router overlay produced no single readable diff (status %s)\n' "$diff_status" >&2; exit 2; }
(
  cd -- "$tree"
  sha256sum "$router_rel" "$overlay_rel"
) >"$evidence/overlay.sha256"

build() {
  local at=$1 target=$2 label=$3
  local -a command=(env GOWORK=off go -C "$tree/packages/envoy" build -mod=readonly -tags testhooks
    -ldflags "-X github.com/sjawhar/envoy/internal/dispatch/routes.v1EvidenceNow=$at" -o "$target" ./cmd/dispatch)
  printf '%q ' "${command[@]}" >>"$evidence/commands.sh"
  printf '\n' >>"$evidence/commands.sh"
  "${command[@]}" 2>&1 | tee "$evidence/$label.build.log"
  sha256sum "$target" >>"$evidence/executables.sha256"
  go version "$target" >>"$evidence/build.txt"
  printf '%s_now=%s\n' "$label" "$at" >>"$evidence/build.txt"
}

build "$instant" "$binary" fixed
if [ -n "$later_binary" ]; then
  build "${instant%Z}.000000001Z" "$later_binary" later
fi
cat -- "$evidence/build.txt" "$evidence/executables.sha256"
