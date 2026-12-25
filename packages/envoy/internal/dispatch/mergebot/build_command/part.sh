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
	testlogs='' output_base=''
	if [[ -n ${MB_WRITER_URL:-} ]]; then
		testlogs=$(bazel info "${bazel_args[@]}" bazel-testlogs) || testlogs=
		output_base=$(bazel info "${bazel_args[@]}" output_base) || output_base=
	fi
	read -r machine_before cgroup_before <<<"$(mb_oom_counts)"
	bazel test "${bazel_args[@]}" "--build_event_json_file=$out/bep.json" "--build_metadata=COMMIT_SHA=$MB_COMMIT" -- "${share[@]}" || exit_code=$?
	oom_after=$(mb_oom_counts)
fi
printf '%s\n' "$exit_code" >"$out/group.exit"
mb_put part.json "$out/part.json"
mb_put bep.json "$out/bep.json"
mb_put group.exit "$out/group.exit"
if [[ $exit_code == 1 || $exit_code == 3 ]]; then
	if mb_failed_targets; then
		mb_put failed-targets.json "$out/failed-targets.json"
	else
		echo 'merge-bot: could not write failed-target evidence for this part' >&2
	fi
fi
mb_manifest
