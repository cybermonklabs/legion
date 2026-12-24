#!/usr/bin/env bash
# late-verdict-replay.sh [--source <module-relative file>] [--extra-forcing <json>] <downloaded patch> <forced-run arguments, without forcing.json>
# late-verdict-replay.sh [--source <module-relative file>] --baseline <package> <top-level TestName>
# Run from the tested tree's packages/envoy; the forced-run module argument is ".", for example:
#   bash /download/late-verdict-replay.sh /download/F-late-verdict.patch . internal/session TestALateSessionWriteIsRefusedOverADeleteMadeAfterItsRead '<recorded text>'
# Keep forced-run.sh, forced-run-test-file.py, module-h1.py and late-verdict-forcing.template.json beside this script.
# Resolve nats.go with go list and go mod download -json, record its version/path/checksums, and
# check a private copy's actual directory h1 against the tested Envoy module's go.sum. A mismatch
# exits 2. Go refuses overlays beneath GOMODCACHE, so the copy, map and a temporary go.work live
# under a fresh mktemp directory in TMPDIR. The workspace has only this Envoy module and one
# nats.go replacement. GOWORK applies only to commands creating it and the replay/baseline.
# Normal replay execs forced-run.sh --timeout 2m with the remaining arguments and generated map;
# a missing patch never selects baseline mode. Explicit --baseline runs the same named Go test
# with that workspace but no patch/overlay, requires PASS, and retains its output beside the
# workspace. Keep that HEAD baseline beside the control. Real go.mod/go.sum/cache stay unchanged.
# --source defaults to kv.go; nats.go selects the connection implementation in the same verified
# module copy. --extra-forcing adds module-relative local overlays; patch filenames in that JSON
# are relative to its own directory. Baseline accepts no extra map and always runs without overlays.
# Replay forwards forced-run options after <downloaded patch>, including --race, --test-file,
# --inverted, --require and repeated --forbid; the corrected sibling runner owns their verdicts.
set -u

die() {
	printf 'late-verdict-replay: exit 2: %s\n' "$*" >&2
	exit 2
}
source_rel=kv.go extra_forcing=""
while [ $# -gt 0 ]; do
	case $1 in
	--source | --extra-forcing)
		[ $# -ge 2 ] || die "$1 needs a value"
		if [ "$1" = --source ]; then source_rel=$2; else extra_forcing=$2; fi
		shift 2 ;;
	*) break ;;
	esac
done
case $source_rel in /* | '') die '--source must name a module-relative file' ;; esac
baseline=0
if [ "${1:-}" = --baseline ]; then
	[ $# -eq 3 ] || die 'usage: late-verdict-replay.sh --baseline <package> <TestName>'
	baseline=1 package=$2 name=$3
	[ -z "$extra_forcing" ] || die 'baseline runs without extra forcing overlays'
else
	[ $# -ge 5 ] || die 'usage: late-verdict-replay.sh <patch> [forced-run options] . <package> <TestName> <recorded text>'
	patch=$(realpath -e -- "$1") || die "no patch file $1"
	[ -f "$patch" ] || die "no patch file $patch"
	shift
fi
if [ -n "$extra_forcing" ]; then
	extra_forcing=$(realpath -e -- "$extra_forcing") || die 'cannot read the extra forcing map'
fi
module=$(pwd -P) || die 'cannot resolve the current module directory'
[ -f "$module/go.mod" ] || die "$module has no go.mod; run in packages/envoy"
dir=$(cd -P -- "$(dirname -- "$0")" && pwd -P) || die "cannot find the script's directory"
work=$(mktemp -d "${TMPDIR:-/tmp}/late-verdict-replay.XXXXXX") || die 'mktemp failed'
printf 'late-verdict-replay: evidence directory: %s\n' "$work"
# This is a local cache lookup, not an invitation to fetch or edit module metadata.
if ! GOPROXY=off GOSUMDB=off go list -mod=readonly -m -f '{{.Version}} {{.Dir}}' github.com/nats-io/nats.go >"$work/go-list.txt" 2>"$work/go-list.err"; then
	cat "$work/go-list.err" >&2
	die 'cannot resolve module github.com/nats-io/nats.go'
fi
printf 'late-verdict-replay: go-list: '
cat "$work/go-list.txt"
IFS=' ' read -r version source_dir <"$work/go-list.txt"
{ [ -n "$version" ] && [ -n "$source_dir" ]; } || die 'module lookup has no version or source directory'
[ -f "$source_dir/$source_rel" ] || die "missing source file $source_dir/$source_rel"
source=$(realpath -e -- "$source_dir/$source_rel") || die "cannot resolve $source_rel"
source_root=$(realpath -e -- "$source_dir") || die 'cannot resolve the module directory'
[[ "$source" == "$source_root/"* ]] || die '--source leaves the dependency module'
checksum=$(sha256sum -- "$source") || die "cannot checksum $source"
printf 'late-verdict-replay: module version: %s\n' "$version"
printf 'late-verdict-replay: source: %s\n' "$source"
printf 'late-verdict-replay: source sha256: %s\n' "${checksum%% *}"
expected=$(awk -v version="$version" '$1 == "github.com/nats-io/nats.go" && $2 == version { print $3 }' "$module/go.sum") ||
	die 'cannot read the tested module go.sum'
[[ "$expected" == h1:* && "$expected" != *$'\n'* ]] || die "go.sum has no unique nats.go $version h1"
if ! GOPROXY=off GOSUMDB=off go mod download -json "github.com/nats-io/nats.go@$version" >"$work/go-download.json"; then
	die 'cannot read cached module download metadata'
fi
download_dir=$(jq -er '.Dir' "$work/go-download.json") || die 'module download metadata has no source directory'
download_sum=$(jq -er '.Sum' "$work/go-download.json") || die 'module download metadata has no h1'
[ "$(realpath -e "$download_dir")" = "$(realpath -e "$source_dir")" ] || die 'resolved source differs from the versioned module download'
printf 'late-verdict-replay: download h1: %s\n' "$download_sum"
printf 'late-verdict-replay: go.sum h1: %s\n' "$expected"
[ "$download_sum" = "$expected" ] || die 'download h1 differs from go.sum'
# A local module replacement avoids Go's ban on overlaying files beneath GOMODCACHE.
# Go keys its files by the path a replacement names, and forced-run.sh keys its overlay by the file's
# real path, so the copy lives at the scratch directory's resolved path (TMPDIR can be a symlink).
copy_dir="$(realpath -e -- "$work")/nats.go" || die 'cannot resolve the scratch directory'
cp -a --reflink=auto -- "$source_dir" "$copy_dir" || die 'cannot copy the dependency module'
# Cached modules have read-only directories; make only the private copy removable.
chmod -R u+w -- "$copy_dir" || die 'cannot make the private dependency copy writable'
python3 "$dir/module-h1.py" "$copy_dir" "github.com/nats-io/nats.go@$version" "$expected" ||
	die 'copied module h1 differs from go.sum'
workspace="$work/go.work"
GOWORK="$workspace" go work init "$module" || die 'cannot initialize the temporary workspace'
GOWORK="$workspace" go work edit "-replace=github.com/nats-io/nats.go=$copy_dir" || die 'cannot replace nats.go in the temporary workspace'
copy_source=$(realpath -e -- "$copy_dir/$source_rel") || die 'cannot resolve the private source copy'
[[ "$copy_source" == "$copy_dir/"* ]] || die '--source leaves the private module copy'
printf 'late-verdict-replay: overlay source: %s\n' "$copy_source"
printf 'late-verdict-replay: workspace: %s\n' "$workspace"
cat "$workspace"
if [ "$baseline" -eq 1 ]; then
	escaped=$(printf '%s' "$name" | sed 's/[][\.*^$+?(){}|]/\\&/g')
	package=${package#./}
	package=${package%/}
	cmd=(go test -count=1 -v -timeout 2m -run "^${escaped}$" "./$package/")
	out="$work/baseline-output.txt"
	printf 'late-verdict-replay: baseline command: GOMAXPROCS=2 GOWORK=%s %s\n' "$workspace" "${cmd[*]}"
	printf 'late-verdict-replay: baseline output: %s\n' "$out"
	(GOWORK="$workspace" GOMAXPROCS=2 "${cmd[@]}") >"$out" 2>&1
	rc=$?
	cat "$out"
	[ "$rc" -eq 0 ] || die "workspace-only baseline go test exited $rc"
	awk -v name="$name" 'index($0, "--- PASS: " name " (") == 1 { pass = 1 } END { exit !pass }' "$out" ||
		die 'workspace-only baseline has no named PASS'
	printf 'late-verdict-replay: workspace-only baseline: PASS\n'
	exit 0
fi
relative=$(realpath --relative-to="$module" -- "$copy_source") || die 'cannot make the source path relative to this module'
map="$work/forcing.json"
jq --arg source "$relative" --arg patch "$patch" 'with_entries(.key = $source | .value = $patch)' \
	"$dir/late-verdict-forcing.template.json" >"$work/dependency-forcing.json" || die 'cannot write the dependency forcing map'
if [ -n "$extra_forcing" ]; then
	extra_dir=$(dirname -- "$extra_forcing")
	jq --arg base "$extra_dir/" '
		if type != "object" or length == 0 then error("extra forcing must be a non-empty object")
		else with_entries(.value |= (
			if type != "string" or length == 0 then error("extra patch must be a path")
			elif startswith("/") then . else $base + . end
		)) end
	' "$extra_forcing" >"$work/extra-forcing.json" || die 'cannot read the extra forcing map'
	jq -s --arg source "$relative" '
		if (.[1] | has($source)) then error("extra map replaces the dependency forcing")
		else .[0] + .[1] end
	' "$work/dependency-forcing.json" "$work/extra-forcing.json" >"$map" || die 'cannot merge the forcing maps'
else
	cp -- "$work/dependency-forcing.json" "$map" || die 'cannot write the forcing map'
fi
printf 'late-verdict-replay: forcing map: %s\n' "$map"
cat "$map"
GOWORK="$workspace" exec bash "$dir/forced-run.sh" --timeout 2m "$@" "$map"
