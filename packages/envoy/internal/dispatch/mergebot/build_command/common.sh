# The shared part of the build-service Jobs' command (plan task t-build-tester). Dispatch sends
# it, never the staging tree. The route's pod runs it as the test user in the checkout of
# MB_COMMIT, with RUNNER_TEMP and the pod's identity (PROOF_POD_NAME, PROOF_POD_UID, PROOF_JOB_UID).
# The command stores its results and exits 0 whether the build and tests passed or failed: Bazel's
# exit is in group.exit. It exits nonzero only where it could not finish, which fails the Job.
set -euo pipefail
export LC_ALL=C
out=$RUNNER_TEMP/mb-out
mkdir -p "$out"
: >"$out/objects.jsonl"

mb_token() {
	curl -fsS --max-time 10 -H 'Metadata-Flavor: Google' \
		http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -er .access_token
}

# mb_put NAME FILE: stores FILE as gs://$MB_BUCKET/$MB_PREFIX$MB_JOB/NAME, create-only, and keeps
# the generation of the upload's own answer and the SHA-256 of the bytes it sent.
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

# mb_manifest: stores run-manifest.json last, then leaves its digest for the pod's finish, which
# gives it as the termination message's second line.
mb_manifest() {
	jq -n --arg pod "$PROOF_POD_NAME" --arg pod_uid "$PROOF_POD_UID" --arg job_uid "$PROOF_JOB_UID" \
		--arg commit "$MB_COMMIT" --arg targets "$(cat "$out/targets.sha256")" --slurpfile objects "$out/objects.jsonl" \
		'{pod: $pod, pod_uid: $pod_uid, job_uid: $job_uid, commit: $commit, targets_sha256: $targets, objects: $objects}' >"$out/run-manifest.json"
	mb_put run-manifest.json "$out/run-manifest.json"
	sha256sum "$out/run-manifest.json" | cut -d' ' -f1 >"$RUNNER_TEMP/legion-remote-test-manifest.sha256"
}

mb_check_checkout() {
	local commit dirty
	commit=$(git rev-parse HEAD) || exit 2
	dirty=$(git status --porcelain --untracked-files=normal) || exit 2
	[[ $commit == "$MB_COMMIT" && -z $dirty ]] ||
		{ echo "merge-bot: the checkout does not match the tree of $MB_COMMIT" >&2; exit 2; }
}
mb_check_checkout
# The base files that sandboxed tests read, staged as full_suite in bazel/full-suite.sh stages them.
snapshots=$(mktemp -d "$RUNNER_TEMP/change-base.XXXXXX")/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$MB_BASE" "$snapshots"
(cd "$snapshots" && find . -type f -print0 | sort -z | xargs -0r sha256sum) |
	jq -Rn '[inputs | capture("^(?<sha>[0-9a-f]{64})  \\./(?<path>.*)$")] | map({(.path): .sha}) | add // {}' >"$out/base-files.json"
read -r -a options <<<"$MB_BAZEL_OPTIONS"
bazel_args=(--config=ci "${options[@]}" "--repo_env=LEGION_BASE_SHA=$MB_BASE" --repo_env=LEGION_BASE_KIND=merged-range
	"--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots")
# The targets that full_suite's bazel test //... runs: every target of //... at the commit that is
# not tagged manual and is compatible with the native platform. A target that the native platform
# cannot run and MB_ARM_PLATFORM can runs in one Arm part after the native parts.
bazel query --output=label_kind '//...' >"$out/label-kinds.every"
bazel query --output=label_kind 'let t = //... in $t except attr(tags, "\bmanual\b", $t)' >"$out/label-kinds.all"
# Every target the plan leaves out, with its reason, so a reader can tell a target dropped on
# purpose from one the plan lost.
# NR == FNR would read the second file as the first when the first is empty, so each pass over
# two files names the first by its own file name.
awk 'FILENAME == ARGV[1] { kept[$NF] = 1; next } !kept[$NF] { print $NF, "manual" }' "$out/label-kinds.all" "$out/label-kinds.every" >"$out/dropped"
compatible() { # FILE OPTION...: the labels of FILE's label_kind lines that the platform can build
	{ printf 'set('; awk '{ printf "\"%s\" ", $NF }' "$1"; printf ')\n'; } >"$1.cquery"
	[[ -s $1 ]] || return 0
	bazel cquery "${bazel_args[@]}" "${@:2}" --query_file="$1.cquery" --output=starlark \
		--starlark:expr='"" if "IncompatiblePlatformProvider" in providers(target) else str(target.label)' |
		sed -E -e 's/^@{1,2}//' -e '/^$/d' | sort -u
}
compatible "$out/label-kinds.all" >"$out/native"
awk 'FILENAME == ARGV[1] { keep[$0] = 1; next } !keep[$NF]' "$out/native" "$out/label-kinds.all" >"$out/label-kinds.other"
compatible "$out/label-kinds.other" "--platforms=$MB_ARM_PLATFORM" >"$out/arm"
cat "$out/native" "$out/arm" >"$out/compatible"
awk 'FILENAME == ARGV[1] { ok[$0] = 1; next } !ok[$NF] { print $NF, "incompatible" }' "$out/arm" "$out/label-kinds.other" >>"$out/dropped"
sort -u -o "$out/dropped" "$out/dropped"
awk 'FILENAME == ARGV[1] { keep[$0] = 1; next } keep[$NF]' "$out/compatible" "$out/label-kinds.all" >"$out/label-kinds"
awk '{ print $NF }' "$out/label-kinds" | sort -u >"$out/targets.txt"
sha256sum "$out/targets.txt" | cut -d' ' -f1 >"$out/targets.sha256"
# The split: the sorted native labels, the ith to part i mod MB_PARTS, from 1; the Arm labels to
# part MB_PARTS + 1.
sort -u "$out/native" | awk -v parts="$MB_PARTS" '{ print (NR - 1) % parts + 1, $0 }' >"$out/split"
sort -u "$out/arm" | awk -v part="$((MB_PARTS + 1))" '{ print part, $0 }' >>"$out/split"
