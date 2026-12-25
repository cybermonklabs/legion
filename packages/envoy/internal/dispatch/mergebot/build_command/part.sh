# A part Job: it lists //... again by itself, takes its own share of the split, and runs the full
# run's bazel test on that share. part.json records its listing's SHA-256, its share, its base and
# its staged files' digests, so Dispatch can check each against the plan. group.exit holds Bazel's
# exit, and bep.json the Build Event Protocol of the run.
awk -v part="$MB_PART" '$1 == part { print $2 }' "$out/split" >"$out/share"
jq -n --arg commit "$MB_COMMIT" --arg base "$MB_BASE" --arg options "$MB_BAZEL_OPTIONS" --arg sha "$(cat "$out/targets.sha256")" \
	--slurpfile files "$out/base-files.json" --rawfile share "$out/share" --argjson part "$MB_PART" --arg arch "$MB_ARCH" '
	{commit: $commit, base: $base, bazel_options: ($options | split(" ") | map(select(. != ""))), base_files: $files[0],
	 targets_sha256: $sha, part: $part, arch: $arch, share: ($share | split("\n") | map(select(. != "")))}' >"$out/part.json"
: >"$out/bep.json"
exit_code=4
if [[ -s $out/share ]]; then
	exit_code=0
	mapfile -t share <"$out/share"
	platform=$native_platform
	if [[ $MB_ARCH == arm64 ]]; then
		platform=$MB_ARM_PLATFORM
	fi
	bazel test "${bazel_args[@]}" "--platforms=$platform" "--build_event_json_file=$out/bep.json" "--build_metadata=COMMIT_SHA=$MB_COMMIT" -- "${share[@]}" || exit_code=$?
fi
printf '%s\n' "$exit_code" >"$out/group.exit"
mb_put part.json "$out/part.json"
mb_put bep.json "$out/bep.json"
mb_put group.exit "$out/group.exit"
mb_manifest
