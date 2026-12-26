#!/usr/bin/env bash
# The executed reference of the two programs of packages/envoy that no Bazel test target runs.
#
#   tools/testkeys/check/storedfresh/gotestref.sh <commit>...
#
# This one runs INSIDE a build Job: `--ref <run ref> --script
# tools/testkeys/check/storedfresh/gotestref.sh <commit>...`. The script is of the run ref, and the
# tests are of each window commit, which the Job's own clone holds, as run.sh's worktrees do.
#
# bazel/test-inventory.sh names both programs as deliberate exclusions, which is why bazelref.sh
# has no target for them:
#
#   packages/envoy/alerts/check  a module of its own, outside go.work, whose expression tests
#                                //packages/envoy/alerts:test_rules runs as four named checks.
#   .../frontdoor-tailscale/servetest  a module of its own, outside go.work, on tailscale.com,
#                                "which no Bazel repository holds: the front-door image build runs
#                                it" (frontdoor-tailscale.Dockerfile, which builds the patched
#                                tailscaled first and hands it over as SERVETEST_TAILSCALED).
#
# Neither needs PostgreSQL or NATS, so `go test -v` in a build Job is their full run. A reference
# counts only where every test of the program ended in a pass or a failure: a skipped test leaves
# that name without evidence either way, so the program is reported as incomplete and named, with
# `skipped` as its status, which compare.py reads as no executed reference.
#
# Each program's events leave the pod through this log, since a --script Job gives back nothing
# else: gzip, then base64, between two marker lines that the launcher reads.
set -uo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../../.." && pwd)
(($#)) || { echo "usage: gotestref.sh <commit>..." >&2; exit 64; }

W=${SF_GOTEST_OUT:-${TMPDIR:-/tmp}/storedfresh-gotest}
mkdir -p "$W" || { echo "FATAL: cannot make $W" >&2; exit 70; }
say() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"; }
say "the reference of two programs at $# commit(s), from $root"

# emit NAME STATUS FILE: one program's events, where the launcher can read them.
emit() {
	echo "SF_GOTEST_BEGIN $1 $2"
	gzip -9c "$3" | base64 -w 200
	echo "SF_GOTEST_END $1"
}

# verdicts FILE: pass/fail/skip of every test of a run, so a skip is seen.
verdicts() {
	python3 - "$1" <<'PY'
import json, sys
counts = {}
for line in open(sys.argv[1]):
    if not line.startswith("{"):
        continue
    try:
        event = json.loads(line)
    except ValueError:
        continue
    if event.get("Test") and event.get("Action") in ("pass", "fail", "skip"):
        counts[event["Action"]] = counts.get(event["Action"], 0) + 1
print("%d %d %d" % (counts.get("pass", 0), counts.get("fail", 0), counts.get("skip", 0)))
PY
}

one_program() { # commit tree slug importpath dir setup-command...
	local commit=$1 tree=$2 slug=$3 import_path=$4 dir=$5
	shift 5
	local work=$W/$commit/$slug out=$W/$commit/$slug.run.jsonl status=0 counts
	mkdir -p "$work"
	say "===== $commit $dir"
	if ! (cd "$tree/$dir" && "$@" >"$work/setup.out" 2>&1); then
		say "$commit $dir: the build of what the test needs failed; the last lines:"
		tail -n 12 "$work/setup.out"
		emit "$commit $slug" "setup-failed" /dev/null
		return 0
	fi
	(cd "$tree/$dir" && GOWORK=off GOTOOLCHAIN="${SF_GOTOOLCHAIN:-auto}" SERVETEST_TAILSCALED=$work/tailscaled \
		go test -v -count=1 -timeout "${SF_GOTEST_TIMEOUT:-20m}" ./...) >"$work/text" 2>&1
	status=$?
	go tool test2json -t -p "$import_path" <"$work/text" >"$out"
	counts=$(verdicts "$out")
	say "$commit $dir: go test exited $status; pass fail skip = $counts"
	read -r passed failed skipped <<<"$counts"
	if ((skipped > 0)); then
		say "$commit $dir: $skipped test(s) skipped, so this is no complete reference"
		emit "$commit $slug" "skipped" "$out"
	elif ((passed + failed == 0)); then
		say "$commit $dir: no test ended in a pass or a failure; the last lines:"
		tail -n 12 "$work/text"
		emit "$commit $slug" "no-result" "$out"
	else
		emit "$commit $slug" "$status" "$out"
	fi
}

# tailscaled: what servetest needs, built as frontdoor-tailscale.Dockerfile builds it, from the
# tailscale.com the commit's own go.mod names, with the repository's own patch applied.
build_tailscaled() { # work dir-of-servetest
	local work=$1
	set -e
	export GOWORK=off GOFLAGS=-modcacherw GOTOOLCHAIN="${SF_GOTOOLCHAIN:-auto}"
	go mod download tailscale.com
	local src
	src=$(go list -m -f '{{.Dir}}' tailscale.com)
	rm -rf "$work/tailscale"
	cp -R "$src" "$work/tailscale"
	chmod -R u+w "$work/tailscale"
	patch --batch --forward --fuzz=0 --no-backup-if-mismatch -d "$work/tailscale" -p1 \
		<../serve-disable-compression.patch
	go -C "$work/tailscale" build -trimpath -tags ts_kube,ts_package_container \
		-o "$work/tailscaled" ./cmd/tailscaled
	"$work/tailscaled" --version
}
export -f build_tailscaled

for commit in "$@"; do
	tree=$W/trees/$commit
	if [ ! -e "$tree/.git" ]; then
		git -C "$root" worktree add -f --detach -q "$tree" "$commit" || {
			say "FATAL: cannot make a worktree at $commit"
			exit 70
		}
	fi
	got=$(git -C "$tree" rev-parse HEAD)
	[ "$got" = "$commit" ] || { say "FATAL: the worktree of $commit holds $got"; exit 70; }
	one_program "$commit" "$tree" packages_envoy_alerts_check.plain \
		github.com/sjawhar/envoy/alerts/check packages/envoy/alerts/check true
	one_program "$commit" "$tree" packages_envoy_infra_frontdoor-tailscale_servetest.plain \
		servetest packages/envoy/infra/frontdoor-tailscale/servetest \
		bash -c 'build_tailscaled "$0"' "$W/$commit/packages_envoy_infra_frontdoor-tailscale_servetest.plain"
done
say "done; the events of $# commit(s) are in this log"
