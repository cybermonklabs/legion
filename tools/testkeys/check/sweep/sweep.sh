#!/usr/bin/env bash
# sweep.sh head|second: the keys of every program of the check's list on one tree, by the tool of this commit, in a
# build Job. A measurement of INFRA-9656 on a commit of its own, which is merged nowhere. It prints the keys files as
# one archive between two marks, and what silentnames says of each program.
set -uo pipefail
root=$PWD here=$PWD/tools/testkeys/check/sweep
case $1 in
head) tree=$root ;;
second) tree=${RT_SECOND_ROOT:?no second tree} ;;
*) exit 64 ;;
esac
W=$(mktemp -d /work/tmp/sweep.XXXXXX) || exit 70
mkdir -p "$W/keys" "$W/store"
# One hook directory in every Job: a binary built with the hook holds its path (debug.ReadBuildInfo), and so does
# each key of it, so a directory of its own in each Job would move every key of the odatrace programs.
H=/work/tmp/sweep-hook
rm -rf "$H" && mkdir -p "$H" || exit 70
go version
echo "MODE $1 tool $(git -C "$root" rev-parse HEAD 2>&1) tree $(git -C "$tree" rev-parse HEAD 2>&1)"
(cd "$root/tools" && go build -o "$W/testkeys" ./testkeys) || exit 70
if [ -d "$root/tools/testkeys/check/silentnames" ]; then
	(cd "$root/tools" && go build -o "$W/silentnames" ./testkeys/check/silentnames) || exit 70
fi
hook=$(cd "$tree/packages/envoy" && scripts/forced-order.sh -prepare "$H" 2>"$W/hook.err") || { cat "$W/hook.err"; exit 70; }
hook=${hook#GOWORK=}
echo "hooked workspace: $hook"
one() {
	local dir=$1 variant=$2 cgo=0 flags=() at=$tree pkg=$1 slug work=() status tags="" said
	case $variant in
	plain) ;;
	race) cgo=1 flags=(-race) tags=race ;;
	tags:*) tags=${variant#tags:} flags=(-tags "$tags") ;;
	race+tags:*) tags=${variant#race+tags:} cgo=1 flags=(-race -tags "$tags") tags=race,$tags ;;
	esac
	[[ $variant != *odatrace* ]] || work=(GOWORK="$hook")
	if [ -f "$tree/${dir#./}/go.mod" ] && [ "$dir" != ./packages/envoy ] && [ "$dir" != ./packages/envoy/infra ]; then
		at=$tree/${dir#./} pkg=. work=(GOWORK=off)
	fi
	slug=$(printf '%s.%s' "${dir#./}" "$variant" | tr '/:+,' '____')
	env CGO_ENABLED=$cgo GOFLAGS= "${work[@]}" BUILD_WORKSPACE_DIRECTORY="$at" LEGION_PLATFORM=sweep \
		"$W/testkeys" keys -store "$W/store" "${flags[@]}" "$pkg" >"$W/keys/$slug.tmp" 2>"$W/keys/$slug.log"
	status=$?
	if [ "$status" != 0 ]; then
		echo "FAILED $mode $slug exit $status: $(tail -n 1 "$W/keys/$slug.log" | cut -c1-300)"
		return 0
	fi
	mv "$W/keys/$slug.tmp" "$W/keys/$slug.keys"
	[ -x "$W/silentnames" ] || return 0
	said=$("$W/silentnames" -tags "$tags" "$tree/${dir#./}" <"$W/keys/$slug.keys" 2>&1)
	sed "s|^|SILENT $mode $slug: |" <<<"$said"
}
export -f one
export W tree hook
export GOMAXPROCS=3
mode=$1
export mode
xargs -P "${2:-4}" -L 1 bash -c 'one "$1" "$2"' _ <"$here/programs.tsv"
echo "$1: programs $(wc -l <"$here/programs.tsv"), keys files $(find "$W/keys" -name '*.keys' | wc -l)"
echo "ARCHIVE BEGIN $1"
tar -C "$W/keys" -czf - . | base64 -w 120
echo "ARCHIVE END $1"
