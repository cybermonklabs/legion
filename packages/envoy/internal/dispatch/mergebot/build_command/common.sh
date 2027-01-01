set -euo pipefail
export LC_ALL=C
out=$RUNNER_TEMP/mb-out
mkdir -p "$out"
: >"$out/objects.jsonl"

mb_token() {
	curl -fsS --max-time 10 -H 'Metadata-Flavor: Google' \
		http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -er .access_token
}

mb_put() {
	local name=$1 file=$2 object answer generation digest token size
	object=$MB_PREFIX$MB_JOB/$name
	token=$(mb_token)
	answer=$(curl -fsS --max-time 300 -X POST -H @<(printf 'Authorization: Bearer %s' "$token") \
		-H 'Content-Type: application/octet-stream' --data-binary "@$file" \
		"https://storage.googleapis.com/upload/storage/v1/b/$MB_BUCKET/o?uploadType=media&ifGenerationMatch=0&name=$(jq -rn --arg o "$object" '$o|@uri')")
	generation=$(jq -er --arg o "$object" 'select(.name == $o) | .generation' <<<"$answer")
	digest=$(sha256sum "$file" | cut -d' ' -f1)
	size=$(stat -c %s "$file")
	jq -cn --arg name "$name" --argjson generation "$generation" --argjson size "$size" --arg sha256 "$digest" \
		'{name: $name, generation: $generation, size: $size, sha256: $sha256}' >>"$out/objects.jsonl"
}

mb_manifest() {
	local manifest="$out/run-manifest.json"
	if [[ -z ${PROOF_POD_NAME:-} || -z ${PROOF_POD_UID:-} || -z ${PROOF_JOB_UID:-} ]]; then
		echo "merge-bot: the command has incomplete pod identity" >&2
		exit 2
	fi
	jq -n --arg commit "$MB_COMMIT" --arg targets "$(cat "$out/targets.sha256")" --slurpfile objects "$out/objects.jsonl" \
		--arg pod "$PROOF_POD_NAME" --arg pod_uid "$PROOF_POD_UID" --arg job_uid "$PROOF_JOB_UID" \
		'{commit: $commit, targets_sha256: $targets, pod: $pod, pod_uid: $pod_uid, job_uid: $job_uid, objects: $objects}' >"$manifest"
	mb_put run-manifest.json "$manifest"
	sha256sum "$manifest" | cut -d' ' -f1 >"$RUNNER_TEMP/legion-remote-test-manifest.sha256"
}

mb_check_checkout() {
	local commit dirty
	commit=$(git rev-parse HEAD) || exit 2
	dirty=$(git status --porcelain --untracked-files=normal) || exit 2
	[[ $commit == "$MB_COMMIT" && -z $dirty ]] ||
		{ echo "merge-bot: the checkout does not match the tree of $MB_COMMIT" >&2; exit 2; }
}

# mb_remote_execution runs Bazel's actions on the build service's instance by remote execution, as
# main's full suite does. The credential helper gives Bazel an ID token of the Job's Google identity
# for the build service's audience. The build service refuses a client's action-cache write, so
# Bazel reads the action cache and uploads nothing to it (the repository's --config=remote).
mb_remote_execution() {
	local host dir
	if [[ ! $MB_REMOTE_EXECUTOR =~ ^grpcs://([A-Za-z0-9.-]+):[0-9]+$ ]]; then
		echo "merge-bot: the remote executor $MB_REMOTE_EXECUTOR is not grpcs://<host>:<port>" >&2
		exit 2
	fi
	host=${BASH_REMATCH[1]}
	if [[ -z ${MB_REMOTE_INSTANCE_NAME:-} || -z ${MB_REMOTE_AUDIENCE:-} || -z ${MB_REMOTE_CA:-} || -z ${MB_REMOTE_EXEC_IMAGE:-} ]]; then
		echo 'merge-bot: remote execution needs its instance name, audience, certificate authority and container image' >&2
		exit 2
	fi
	dir=$(mktemp -d "$RUNNER_TEMP/mb-remote.XXXXXX")
	printf '%s\n' "$MB_REMOTE_CA" >"$dir/ca.pem"
	{
		printf '#!/usr/bin/env bash\nset -euo pipefail\naudience=%q\n' "$MB_REMOTE_AUDIENCE"
		cat <<'HELPER'
[[ ${1-} == get ]]
cat >/dev/null
token=$(curl -fsS --max-time 10 --noproxy '*' -H 'Metadata-Flavor: Google' --get \
	--data-urlencode "audience=$audience" --data-urlencode format=full \
	http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/identity)
[[ -n $token ]]
# printf is a builtin, so the token reaches jq on its input and is on no command line.
printf '%s' "$token" | jq -cRs '{headers: {Authorization: ["Bearer " + .]}}'
HELPER
	} >"$dir/credential-helper"
	chmod 700 "$dir/credential-helper"
	bazel_args+=(--config=remote "--remote_executor=$MB_REMOTE_EXECUTOR" "--remote_cache=$MB_REMOTE_EXECUTOR"
		"--remote_instance_name=$MB_REMOTE_INSTANCE_NAME" "--tls_certificate=$dir/ca.pem"
		"--credential_helper=$host=$dir/credential-helper"
		"--remote_default_exec_properties=container-image=$MB_REMOTE_EXEC_IMAGE")
}

mb_main_test_env() {
	local helper=$MB_SUITE_GO_SDK_HELPER go_env go_path goroot output_base
	if [[ ! -f $helper ]]; then
		echo "merge-bot: the checkout has no $helper, which gives main's GOROOT; the part tests without main's test settings" >&2
		return 0
	fi
	go_env=$(mktemp "$RUNNER_TEMP/mb-go-env.XXXXXX")
	go_path=$(mktemp "$RUNNER_TEMP/mb-go-path.XXXXXX")
	GITHUB_WORKSPACE=$PWD GITHUB_ENV=$go_env GITHUB_PATH=$go_path bash "$helper"
	goroot=$(sed -n 's/^GOROOT=//p' "$go_env")
	output_base=$(bazel info output_base)
	if [[ $goroot != "$output_base"/external/* ]]; then
		echo "merge-bot: $helper gave GOROOT $goroot, which is not a repository under the output base $output_base" >&2
		exit 2
	fi
	export CI=true LEGION_PLATFORM="$MB_REMOTE_EXEC_IMAGE/$MB_SUITE_PLATFORM_SUFFIX" GOTOOLCHAIN=local \
		GOROOT="$MB_SUITE_OUTPUT_ROOT/$(printf '%s' "$MB_SUITE_CHECKOUT" | md5sum | cut -d' ' -f1)/${goroot#"$output_base"/}" \
		GOCACHE="$MB_SUITE_HOME/.cache/go-build" GOMODCACHE="$MB_SUITE_HOME/go/pkg/mod" GOPATH="$MB_SUITE_HOME/go"
	unset GOPROXY
	executed_entries+=("$helper")
	bazel_args+=(--repo_env=REGISTRY_MODE=merged-range "--repo_env=REGISTRY_BASE_SHA=$MB_BASE" "--repo_env=REGISTRY_HEAD_SHA=$MB_COMMIT")
	test_args+=(--test_env=GITHUB_ACTIONS=true --nozip_undeclared_test_outputs)
}

bazel() { command bazel --host_jvm_args=-Xmx4g "$@"; }
export -f bazel
mb_check_checkout
read -r -a options <<<"$MB_BAZEL_OPTIONS"
bazel_args=("${options[@]}")
test_args=()
executed_entries=()
base_metadata=()
base_hook=bazel/stage-change-base.py
if [[ -f $base_hook ]]; then
	executed_entries+=("$base_hook")
	snapshots=$(mktemp -d "$RUNNER_TEMP/change-base.XXXXXX")/snapshots
	python3 "$base_hook" --fetch-missing-blobs "$MB_BASE" "$snapshots"
	(cd "$snapshots" && find . -type f -print0 | sort -z | xargs -0r sha256sum) |
		jq -Rn '[inputs | capture("^(?<sha>[0-9a-f]{64})  \\./(?<path>.*)$")] | map({(.path): .sha}) | add // {}' >"$out/base-files.json"
	bazel_args=(--config=ci "${bazel_args[@]}" "--repo_env=LEGION_BASE_SHA=$MB_BASE" --repo_env=LEGION_BASE_KIND=merged-range
		"--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots")
else
	printf '{}\n' >"$out/base-files.json"
	base_metadata=("--build_metadata=BASE_SHA=$MB_BASE")
fi
if [[ -n ${MB_REMOTE_EXECUTOR:-} ]]; then
	mb_remote_execution
	if [[ -n ${MB_SUITE_GO_SDK_HELPER:-} ]]; then
		mb_main_test_env
	fi
fi
