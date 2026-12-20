#!/usr/bin/env bash
# goroot-replay.sh [forced-run options] <F-D74 control directory> <module dir> <package> <TestName> '<recorded assertion>'
# Prepare a private source overlay; never edit GOROOT. Delegate the actual test to forced-run.sh.
# Keep forced-run.sh and forced-run-test-file.py beside this script.
# Prefix options: --timeout, --inverted, --require, repeated --forbid, --race and --test-file.
# --timeout defaults to 2m only when no override is given. F-short-ttl-fixture takes
# --timeout 45s --require '-test.timeout=45s'; those values reach the sibling runner unchanged.
# The last five positional arguments remain control, module, package, test and assertion.
set -u

die() {
	printf 'goroot-replay: exit 2: %s\n' "$*" >&2
	exit 2
}

timeout=2m
options=()
while [ "$#" -gt 0 ]; do
	case $1 in
	--timeout)
		[ "$#" -ge 2 ] || die "--timeout needs a value"
		timeout=$2; shift 2 ;;
	--timeout=*) timeout=${1#--timeout=}; shift ;;
	--race | --inverted) options+=("$1"); shift ;;
	--test-file | --require | --forbid)
		[ "$#" -ge 2 ] || die "$1 needs a value"
		options+=("$1" "$2"); shift 2 ;;
	--test-file=* | --require=* | --forbid=*) options+=("$1"); shift ;;
	--) shift; break ;;
	-*) die "unknown option $1" ;;
	*) break ;;
	esac
done
[ "$#" -eq 5 ] || die "want control directory, module, package, test and recorded assertion"
control=$(realpath -e -- "$1") || die 'cannot resolve the control directory'
module=$(realpath -e -- "$2") || die 'cannot resolve the tested module'
package=$3 name=$4 text=$5
metadata="$control/dependency.json"
expected_version=$(jq -er '.version' "$metadata") || die 'missing version'
expected_hash=$(jq -er '.source_sha256' "$metadata") || die 'missing source hash'
source_rel=$(jq -er '.source_relative' "$metadata") || die 'missing GOROOT-relative source'
expected_test=$(jq -er '.test' "$metadata") || die 'missing exact test selector'
[ "$name" = "$expected_test" ] || die 'the requested test differs from the control selector'
version=$(cd -- "$module" && go env GOVERSION) || die 'cannot resolve the tested toolchain version'
goroot=$(cd -- "$module" && go env GOROOT) || die 'cannot resolve the tested GOROOT'
[ "$version" = "$expected_version" ] || die "toolchain $version differs from pinned $expected_version"
source=$(realpath -e -- "$goroot/$source_rel") || die 'cannot resolve the selected GOROOT source'
checksum=$(sha256sum -- "$source") || die 'cannot hash the selected GOROOT source'
[ "${checksum%% *}" = "$expected_hash" ] || die 'GOROOT source hash differs from the recorded source'
patch_rel=$(jq -er --arg source "$source_rel" '.[$source]' "$control/forcing.json") || die 'missing GOROOT patch mapping'
case $patch_rel in */* | '') die 'the patch mapping must use a bare patch filename' ;; esac
patch_file=$(realpath -e -- "$control/$patch_rel") || die 'missing patch file'
# The caller names its scratch directory: the issue pod's scratch volume, or a build Job's work
# directory, which the Job's runner sets as TMPDIR.
[ -n "${TMPDIR:-}" ] && [ -d "$TMPDIR" ] && [ -w "$TMPDIR" ] || die 'TMPDIR must name a writable directory'
dir=$(cd -P -- "$(dirname -- "$0")" && pwd -P) || die "cannot find the script's directory"
[ -f "$dir/forced-run.sh" ] || die "no forced-run.sh beside this script in $dir"
work=$(mktemp -d "$TMPDIR/goroot-replay.XXXXXX") || die 'mktemp failed'
relative=$(realpath --relative-to="$module" -- "$source") || die 'cannot make the GOROOT source module-relative'
jq -n --arg source "$relative" --arg patch "$patch_file" '{($source): $patch}' >"$work/forcing.json" || die 'cannot write the resolved map'
printf 'goroot-replay: toolchain: %s\ngoroot-replay: GOROOT: %s\ngoroot-replay: source: %s\ngoroot-replay: sha256: %s\ngoroot-replay: map: %s\n' "$version" "$goroot" "$source" "${checksum%% *}" "$work/forcing.json"
exec bash "$dir/forced-run.sh" --timeout "$timeout" "${options[@]}" "$module" "$package" "$name" "$text" "$work/forcing.json"
