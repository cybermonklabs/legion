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
	answer=$(curl -fsS --max-time 300 -X POST -H "Authorization: Bearer $token" \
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
jq -cn --arg token "$token" '{headers: {Authorization: ["Bearer " + $token]}}'
HELPER
	} >"$dir/credential-helper"
	chmod 700 "$dir/credential-helper"
	bazel_args+=(--config=remote "--remote_executor=$MB_REMOTE_EXECUTOR" "--remote_cache=$MB_REMOTE_EXECUTOR"
		"--remote_instance_name=$MB_REMOTE_INSTANCE_NAME" "--tls_certificate=$dir/ca.pem"
		"--credential_helper=$host=$dir/credential-helper"
		"--remote_default_exec_properties=container-image=$MB_REMOTE_EXEC_IMAGE")
}

# mb_main_test_env gives the tests of a part on amd64 the client values and flags that main's full
# suite (agent-infra cluster-grants/merge-bot-full/runner.sh) gives its own, so that each test action
# has the key of main's and the build service's action cache answers it: .bazelrc's ci-test-env
# passes CI, GITHUB_ACTIONS, LEGION_PLATFORM, GOROOT, GOCACHE, GOMODCACHE, GOPATH and GOPROXY from
# the client into every test. The suite runs in the runner image on Kata with HOME /work, its
# checkout at /work/run/source and Bazel's output root at /work/run/bazel-root, so its GOROOT is the
# Go SDK repository that host-go.sh finds, under that output base. It sets no GOPROXY, so a test
# fetches Go modules from the internet, as main's do. Main tests on Bazel's default platform, so a
# part that MB_NATIVE_PLATFORM moves to another has other keys.
mb_main_test_env() {
	local host_go=.github/actions/setup-bazel/host-go.sh go_env go_path goroot output_base
	if [[ ! -f $host_go ]]; then
		echo "merge-bot: the checkout has no $host_go, which gives main's GOROOT" >&2
		exit 2
	fi
	go_env=$(mktemp "$RUNNER_TEMP/mb-go-env.XXXXXX")
	go_path=$(mktemp "$RUNNER_TEMP/mb-go-path.XXXXXX")
	GITHUB_WORKSPACE=$PWD GITHUB_ENV=$go_env GITHUB_PATH=$go_path bash "$host_go"
	goroot=$(sed -n 's/^GOROOT=//p' "$go_env")
	output_base=$(bazel info output_base)
	if [[ $goroot != "$output_base"/external/* ]]; then
		echo "merge-bot: $host_go gave GOROOT $goroot, which is not a repository under the output base $output_base" >&2
		exit 2
	fi
	export CI=true LEGION_PLATFORM="$MB_REMOTE_EXEC_IMAGE/kata-amd64" GOTOOLCHAIN=local \
		GOROOT="/work/run/bazel-root/$(printf '%s' /work/run/source | md5sum | cut -d' ' -f1)/${goroot#"$output_base"/}" \
		GOCACHE=/work/.cache/go-build GOMODCACHE=/work/go/pkg/mod GOPATH=/work/go
	unset GOPROXY
	bazel_args+=(--repo_env=REGISTRY_MODE=merged-range "--repo_env=REGISTRY_BASE_SHA=$MB_BASE" "--repo_env=REGISTRY_HEAD_SHA=$MB_COMMIT")
	test_args+=(--test_env=GITHUB_ACTIONS=true --nozip_undeclared_test_outputs)
}

# bazel starts Bazel's server with the 4 GiB heap that main's hosted CI setup
# (.github/actions/setup-bazel/home-rc.sh) gives the full CI graph: the 1 GiB heap of the
# workspace's .bazelrc runs out of memory in the plan's cquery. It is exported, so that the
# Bazel commands of host-go.sh, which mb_main_test_env runs in a child shell, start the same server.
bazel() { command bazel --host_jvm_args=-Xmx4g "$@"; }
export -f bazel
mb_check_checkout
read -r -a options <<<"$MB_BAZEL_OPTIONS"
bazel_args=("${options[@]}")
test_args=()
base_metadata=()
base_hook=bazel/stage-change-base.py
if [[ -f $base_hook ]]; then
	snapshots=$(mktemp -d "$RUNNER_TEMP/change-base.XXXXXX")/snapshots
	python3 "$base_hook" --fetch-missing-blobs "$MB_BASE" "$snapshots"
	(cd "$snapshots" && find . -type f -print0 | sort -z | xargs -0r sha256sum) |
		jq -Rn '[inputs | capture("^(?<sha>[0-9a-f]{64})  \\./(?<path>.*)$")] | map({(.path): .sha}) | add // {}' >"$out/base-files.json"
	bazel_args=(--config=ci "${bazel_args[@]}" "--repo_env=LEGION_BASE_SHA=$MB_BASE" --repo_env=LEGION_BASE_KIND=merged-range
		"--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots")
else
	base_hook=''
	printf '{}\n' >"$out/base-files.json"
	base_metadata=("--build_metadata=BASE_SHA=$MB_BASE")
fi
if [[ -n ${MB_REMOTE_EXECUTOR:-} ]]; then
	mb_remote_execution
	if [[ $MB_ROLE == part && $MB_ARCH != arm64 ]]; then
		mb_main_test_env
	fi
fi
