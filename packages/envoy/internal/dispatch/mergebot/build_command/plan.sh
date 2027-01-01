# The plan Job: plan.json holds the targets of //... at the commit that the full suite runs, their
# SHA-256, the base and its staged files' digests, the Bazel options, the platforms it read the
# targets' compatibility on, which its parts test on, the targets it drops and why, and the split
# into MB_PARTS parts. The inventory Job lists every target apart from it.
jq -n --arg commit "$MB_COMMIT" --arg base "$MB_BASE" --arg options "$MB_BAZEL_OPTIONS" --arg sha "$(cat "$out/targets.sha256")" \
	--arg native_platform "$MB_NATIVE_PLATFORM" --arg arm_platform "$MB_ARM_PLATFORM" \
	--slurpfile files "$out/base-files.json" --rawfile kinds "$out/label-kinds" --rawfile split "$out/split" --argjson parts "$MB_PARTS" \
	--rawfile dropped "$out/dropped" '
	($kinds | split("\n") | map(select(. != "") | split(" ") | {label: .[-1], test: (.[0] | endswith("_test"))})
		| unique_by(.label)) as $targets |
	($split | split("\n") | map(select(. != "") | split(" ") | {part: (.[0] | tonumber), label: .[1]})) as $rows |
	{commit: $commit, base: $base, bazel_options: ($options | split(" ") | map(select(. != ""))), base_files: $files[0],
	 targets_sha256: $sha, platforms: {native: $native_platform, arm: $arm_platform}, targets: $targets,
	 dropped: ($dropped | split("\n") | map(select(. != "") | split(" ") | {label: .[0], reason: .[1]})),
	 parts: ([range(1; $parts + 1) as $p | {part: $p, arch: "amd64", targets: [$rows[] | select(.part == $p) | .label]}]
		+ ([$rows[] | select(.part == $parts + 1) | .label] as $arm | if $arm == [] then [] else [{part: ($parts + 1), arch: "arm64", targets: $arm}] end))}' >"$out/plan.json"
mb_check_checkout
mb_put plan.json "$out/plan.json"
mb_manifest
