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

# bazel starts Bazel's server with the heap that main's CI gives the full CI graph: the 1 GiB heap
# of the workspace's .bazelrc runs out of memory in the plan's cquery.
bazel() { command bazel --host_jvm_args=-Xmx4g "$@"; }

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

mb_check_checkout
read -r -a options <<<"$MB_BAZEL_OPTIONS"
bazel_args=("${options[@]}")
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
fi
bazel query --output=label_kind '//...' >"$out/label-kinds.every"
bazel query --output=streamed_jsonproto 'attr(tags, "\bmanual\b", //...)' |
	jq -r 'select(any(.rule.attribute[]?; .name == "tags" and any(.stringListValue[]?; . == "manual"))) | .rule.name | @json' >"$out/manual-labels"
{
	printf 'let direct = //... except set('
	tr '\n' ' ' <"$out/manual-labels"
	printf '%s\n' ') in $direct union tests(kind("^test_suite rule$", $direct))'
} >"$out/selected.query"
bazel query --output=label_kind --query_file="$out/selected.query" >"$out/label-kinds.selected"
awk '$1 != "test_suite"' "$out/label-kinds.selected" >"$out/label-kinds.all"
awk '$1 == "test_suite" { print $NF, "test_suite" }' "$out/label-kinds.selected" >"$out/dropped"
awk 'FILENAME == ARGV[1] { kept[$NF] = 1; next } !kept[$NF] { print $NF, "manual" }' "$out/label-kinds.selected" "$out/label-kinds.every" >>"$out/dropped"
# compatible prints, of the labels that end the lines of $1, the ones whose targets are compatible
# with the platform that its other arguments give. It reads each target's label from str(target),
# which names an alias itself, where cquery's target.label names the target the alias names
# (bazelbuild/bazel#18421). It prints no label that $1 does not hold, such as a file label that
# cquery prints beside a target, and it fails where cquery gives no answer for a label of $1.
compatible() {
	{ printf 'set('; awk '{ printf "\"%s\" ", $NF }' "$1"; printf ')\n'; } >"$1.cquery"
	[[ -s $1 ]] || return 0
	bazel cquery "${bazel_args[@]}" "${@:2}" --query_file="$1.cquery" --output=starlark \
		--starlark:expr='("incompatible" if "IncompatiblePlatformProvider" in providers(target) else "compatible") + " " + str(target)' >"$1.answers"
	awk '
		FILENAME == ARGV[1] { asked[$NF] = 1; next }
		($1 != "compatible" && $1 != "incompatible") || substr($2, 1, 1) != "<" {
			print "the compatibility cquery printed a line that names no target: " $0 >"/dev/stderr"
			failed = 1
			exit
		}
		{
			label = ($2 == "<alias" && $3 == "target") ? $4 : $NF
			sub(/>$/, "", label)
			sub(/^@@?/, "", label)
			answered[label] = 1
			if ($1 == "compatible" && label in asked) print label
		}
		END {
			if (failed) exit 1
			for (label in asked) if (!(label in answered)) { missing++; example = label }
			if (missing) {
				print "the compatibility cquery gave no answer for " missing " labels, such as " example >"/dev/stderr"
				exit 1
			}
		}' "$1" "$1.answers" | sort -u
}
compatible "$out/label-kinds.all" ${MB_NATIVE_PLATFORM:+"--platforms=$MB_NATIVE_PLATFORM"} >"$out/native"
awk 'FILENAME == ARGV[1] { keep[$0] = 1; next } !keep[$NF]' "$out/native" "$out/label-kinds.all" >"$out/label-kinds.other"
compatible "$out/label-kinds.other" "--platforms=$MB_ARM_PLATFORM" >"$out/arm"
cat "$out/native" "$out/arm" >"$out/compatible"
awk 'FILENAME == ARGV[1] { ok[$0] = 1; next } !ok[$NF] { print $NF, "incompatible" }' "$out/arm" "$out/label-kinds.other" >>"$out/dropped"
sort -u -o "$out/dropped" "$out/dropped"
awk 'FILENAME == ARGV[1] { keep[$0] = 1; next } keep[$NF]' "$out/compatible" "$out/label-kinds.all" >"$out/label-kinds"
awk '{ print $NF }' "$out/label-kinds" | sort -u >"$out/targets.txt"
sha256sum "$out/targets.txt" | cut -d' ' -f1 >"$out/targets.sha256"
sort -u "$out/native" | awk -v parts="$MB_PARTS" '{ print (NR - 1) % parts + 1, $0 }' >"$out/split"
sort -u "$out/arm" | awk -v part="$((MB_PARTS + 1))" '{ print part, $0 }' >>"$out/split"
