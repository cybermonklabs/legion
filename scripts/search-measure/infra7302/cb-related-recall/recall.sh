#!/usr/bin/env bash
set -uo pipefail
umask 077
export LC_ALL=C GOWORK=off GOFLAGS=-p=4

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
harness=$here/testdata/api__related_recall_measure_test.go
package_dir=packages/envoy/internal/dispatch/api
test_name=TestRelatedRecallOnDuplicates

usage() {
	printf '%s\n' 'recall.sh run|vet|build [--control recency|omit-target-markdown] <head>' \
		'recall.sh load <head>' 'recall.sh census <template database>' >&2
	exit 64
}
stop() {
	printf 'recall.sh: %s\n' "$1" >&2
	exit 2
}
need() {
	[[ -n ${!1:-} ]] || stop "$1 must $2"
}

mode=${1:-}
(($# > 0)) || usage
shift
control=""
case $mode in
run | vet | build)
	if [[ ${1:-} == --control ]]; then
		(($# >= 3)) || usage
		control=$2
		shift 2
		[[ $control == recency || $control == omit-target-markdown ]] || usage
	fi
	(($# == 1)) || usage
	head_given=$1
	;;
load)
	(($# == 1)) || usage
	head_given=$1
	test_name=TestLoadRelatedRecallCorpus
	;;
census)
	(($# == 1)) || usage
	template=$1
	;;
*) usage ;;
esac

if [[ $mode == census ]]; then
	need DISPATCH_TEST_DATABASE_URL 'name a database of the server that holds the template'
	need DISPATCH_RECALL_CORPUS 'name the export file the template was loaded from'
	[[ -r $DISPATCH_RECALL_CORPUS ]] || stop "cannot read $DISPATCH_RECALL_CORPUS"
	corpus_sha256=$(sha256sum "$DISPATCH_RECALL_CORPUS" | cut -d' ' -f1)
	template_url=$(python3 -c 'import sys, urllib.parse as u; p = u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/" + sys.argv[2])))' \
		"$DISPATCH_TEST_DATABASE_URL" "$template") || stop 'DISPATCH_TEST_DATABASE_URL does not parse'
	printf 'census of %s, corpus %s (sha256 %s)\n' "$template" "$DISPATCH_RECALL_CORPUS" "$corpus_sha256"
	psql "$template_url" -X -q -v corpus="$corpus_sha256" -f "$here/census.sql"
	status=$?
	case $status in
	0) exit 0 ;;
	3) printf 'census: FAILED\n'; exit 1 ;;
	*) printf 'census: psql could not run census.sql (exit %d)\n' "$status"; exit 2 ;;
	esac
fi

repo=${RECALL_REPO:-$(git -C "$here" rev-parse --show-toplevel 2>/dev/null)} || true
[[ -n $repo ]] || stop "RECALL_REPO must name a git repository that holds $head_given"
head=$(git -C "$repo" rev-parse --verify --quiet "$head_given^{commit}") ||
	stop "$repo holds no commit $head_given; fetch it there or set RECALL_REPO"
[[ -f $harness ]] || stop "no harness at $harness"
patch=""
case $control in
recency) patch=$here/control-recency.patch ;;
omit-target-markdown) patch=$here/control-title-first.patch ;;
esac
[[ -z $patch || -f $patch ]] || stop "no patch at $patch"
if [[ $mode == run || $mode == load ]]; then
	need DISPATCH_TEST_DATABASE_URL 'name a database of the server that holds the template'
	need DISPATCH_RECALL_CORPUS 'name the export file'
	need DISPATCH_RECALL_TEMPLATE 'name the template database of the kept load'
	[[ -r $DISPATCH_RECALL_CORPUS ]] || stop "cannot read $DISPATCH_RECALL_CORPUS"
fi
if [[ $mode == run ]]; then
	need DISPATCH_RECALL_MAIN_RATIO 'give the floor, such as 133/138'
	[[ -z $control ]] || need DISPATCH_RECALL_MAIN_COUNT 'give M from the unchanged harness on this exact kept load'
fi

out=${RECALL_OUT:-$(mktemp -d "${TMPDIR:-/tmp}/cb-related-recall.XXXXXX")} || stop 'cannot make an output directory'
mkdir -p -m 700 "$out" "$out/tmp" || stop "cannot make $out"
out=$(cd "$out" && pwd)
key=$({ printf '%s\n' "$head" "${control:-none}"; sha256sum "$harness" "$here/control-recency.patch" "$here/control-title-first.patch"; } | sha256sum | cut -d' ' -f1)

step() {
	local name=$1 rc
	shift
	{ printf '%s\t' "$name"; printf '%q ' "$@"; printf '\n'; } >>"$out/commands.log"
	"$@" >"$out/$name.log" 2>&1
	rc=$?
	printf '%s\t%d\t%s\n' "$name" "$rc" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
	printf '%d\n' "$rc" >"$out/$name.exit"
	printf '== %s: exit %d (%s); log %s/%s.log\n' "$name" "$rc" "$(date -u +%FT%TZ)" "$out" "$name"
	cat "$out/$name.log"
	return "$rc"
}
locked() {
	if [[ -n ${RECALL_BUILD_LOCK:-} ]]; then
		flock "$RECALL_BUILD_LOCK" "$@"
	else
		"$@"
	fi
}
copy() {
	mkdir -p "$src" && git -C "$repo" archive "$head" packages/envoy | tar -x -C "$src" &&
		cp "$harness" "$src/$package_dir/related_recall_measure_test.go" &&
		if [[ -n $patch ]]; then
			(cd "$src" && export GIT_CEILING_DIRECTORIES=$work && git apply --check -v "$patch" && git apply "$patch")
		fi &&
		sha256sum "$src/$package_dir/related_recall_measure_test.go" &&
		if [[ $control == recency ]]; then sha256sum "$src/$package_dir/related_statements.go"; fi
}
identity() {
	printf 'mode %s, control %s\n' "$mode" "${control:-none}"
	printf 'head %s tree %s\n' "$head" "$(git -C "$repo" rev-parse "$head^{tree}")"
	git -C "$repo" log -1 --format='head subject: %s' "$head"
	if git -C "$here" rev-parse --git-dir >/dev/null 2>&1; then
		printf 'measurement commit %s\n' "$(git -C "$here" rev-parse HEAD)"
		git -C "$here" status --porcelain -- .
	else
		printf 'measurement commit: %s is in no git checkout\n' "$here"
	fi
	(cd "$here" && sha256sum -- census.sql control-recency.patch control-title-first.patch parent-sequence.sh recall.sh README.md store-export.sh summary.py summary_test.py testdata/*)
	go version
	if [[ $mode == run || $mode == load ]]; then
		printf 'corpus %s: %s bytes, sha256 %s\n' "$DISPATCH_RECALL_CORPUS" \
			"$(stat -c %s "$DISPATCH_RECALL_CORPUS")" "$(sha256sum "$DISPATCH_RECALL_CORPUS" | cut -d' ' -f1)"
		printf 'DISPATCH_RECALL_TEMPLATE=%s DISPATCH_RECALL_MAIN_RATIO=%s DISPATCH_RECALL_MAIN_COUNT=%s\n' \
			"$DISPATCH_RECALL_TEMPLATE" "${DISPATCH_RECALL_MAIN_RATIO:-unset}" "${DISPATCH_RECALL_MAIN_COUNT:-unset}"
		psql "$DISPATCH_TEST_DATABASE_URL" -X -At -c 'select version()'
	fi
}

step identity identity || exit 2
cp "$out/identity.log" "$out/identity.txt" || exit 2
if [[ ($mode == run || $mode == load) && -n ${RECALL_BUILD_OUT:-} ]]; then
	built=$(cd "$RECALL_BUILD_OUT" && pwd) || stop "cannot read $RECALL_BUILD_OUT"
	[[ $(cat "$built/build-key.txt") == "$key" ]] || stop 'RECALL_BUILD_OUT was built for another head, control, or harness'
	src=$(cat "$built/source-dir.txt") || exit 2
	binary=$built/api.test
	[[ -d $src/$package_dir && -x $binary ]] || stop 'RECALL_BUILD_OUT holds no source directory or test binary'
	sha256sum --check "$built/binary.sha256" || stop 'RECALL_BUILD_OUT binary differs from the recorded build'
else
	work=$(mktemp -d "$out/work.XXXXXX") || stop "cannot make a work directory under $out"
	[[ $mode == build ]] || trap 'rm -rf -- "$work"' EXIT
	src=$work/src
	binary=$out/api.test
	step copy copy || exit 2
	if [[ $mode == vet ]]; then
		step vet locked bash -c 'cd "$1/packages/envoy" && go vet -tags measure ./internal/dispatch/api' _ "$src"
		exit $(($? == 0 ? 0 : 2))
	fi
	step build locked bash -c 'cd "$1/packages/envoy" && go test -c -vet=off -tags measure -o "$2" ./internal/dispatch/api' _ "$src" "$binary" || exit 2
	printf '%s\n' "$key" >"$out/build-key.txt"
	printf '%s\n' "$src" >"$out/source-dir.txt"
	sha256sum "$binary" >"$out/binary.sha256" || exit 2
	[[ $mode != build ]] || exit 0
fi

{ printf 'test\t'; printf '%q ' "$binary" -test.run "^$test_name\$" -test.v -test.count=1 -test.parallel=1 "-test.timeout=${RECALL_TIMEOUT:-12h}"; printf '\n'; } >>"$out/commands.log"
printf '== test: started %s; output %s/test.log\n' "$(date -u +%FT%TZ)" "$out"
(cd "$src/$package_dir" && TEST_UNDECLARED_OUTPUTS_DIR=$out/tmp "$binary" -test.run "^$test_name\$" -test.v -test.count=1 \
	-test.parallel=1 -test.timeout="${RECALL_TIMEOUT:-12h}") >"$out/test.log" 2>&1
test_status=$?
printf '%d\n' "$test_status" >"$out/test.exit"
printf 'test\t%d\t%s\n' "$test_status" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
python3 "$here/summary.py" "$out/test.log" "$test_status" "$test_name" "${control:-none}" "$out" >"$out/summary.txt"
verdict=$?
cat "$out/summary.txt"
exit "$verdict"
