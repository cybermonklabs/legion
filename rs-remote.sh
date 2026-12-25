#!/bin/bash
# rs-remote.sh <workspace> <out-prefix> <body-file>
# remote-go-test.sh with the runner's body taken from <body-file>, run from the checkout's root
# after the workspace's change applies.
set -u
base=${BASE:-e0f6bc98337d2aff35f6c8770adf30e2af44cae9}
ws=$1
out=$2
body=$3
[ -d "$ws/.jj" ] || { echo "rs-remote: $ws is no jj workspace" >&2; exit 2; }
if [ -n "${DIFF:-}" ]; then
	cp "$DIFF" "$out.diff"
else
	jj -R "$ws" diff --git --from "$base" >"$out.diff" 2>"$out.jjerr" || { echo "rs-remote: jj diff failed: $(cat "$out.jjerr")" >&2; exit 2; }
fi
runner=$(mktemp "$TMPDIR/rsr.XXXXXX.sh")
{
	echo '#!/bin/bash'
	echo 'set -u'
	echo 'if [ -s "$RT_INPUTS/change.diff" ]; then'
	echo '	git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "remote-go-test: the change does not apply at $(git rev-parse HEAD)"; exit 3; }'
	echo 'fi'
	echo 'echo "remote-go-test: applied $(git diff --stat | tail -1)"'
	cat "$body"
} >"$runner"
stage() {
	local f=$1 name=$2 sha obj gen
	sha=$(sha256sum "$f" | cut -c1-64)
	obj="legion/INFRA-8633/rgt-$name-${sha:0:16}"
	timeout 1200 gcloud storage cp -q "$f" "gs://theorem-build-io/in/$obj" >/dev/null 2>&1 || return 1
	gen=$(timeout 600 gcloud storage objects describe "gs://theorem-build-io/in/$obj" --format='value(generation)') || return 1
	echo "$obj#$gen@$sha"
}
diffpin=$(stage "$out.diff" diff) || { echo "rs-remote: staging the diff failed" >&2; exit 2; }
runpin=$(stage "$runner" run) || { echo "rs-remote: staging the runner failed" >&2; exit 2; }
rm -f "$runner"
echo "rs-remote: staged" >"$out.staged"
bash "$LEGION_REMOTE_TEST" --ref "$base" --owner engineering --project infra-8633 \
	--class build-nosandbox-spot --cpus 7 --mem 12Gi --deadline 5400 \
	--out "$out.log" --input "change.diff=$diffpin" --input "run.sh=$runpin" \
	--sh 'bash "$RT_INPUTS/run.sh"' >"$out.launcher" 2>&1
echo $? >"$out.exit"
grep -E '^(--- (FAIL|PASS)|ok |FAIL|panic:|remote-go-test:|test-rules.sh:)' "$out.log" | tail -120
