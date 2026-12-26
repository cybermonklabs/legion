# The plan Job: plan.json holds every target of //... at the commit, its SHA-256, the base and its
# staged files' digests, the Bazel options, and the split into MB_PARTS parts.
jq -n --arg commit "$MB_COMMIT" --arg base "$MB_BASE" --arg options "$MB_BAZEL_OPTIONS" --arg sha "$(cat "$out/targets.sha256")" \
	--slurpfile files "$out/base-files.json" --rawfile kinds "$out/label-kinds" --rawfile split "$out/split" --argjson parts "$MB_PARTS" \
	--rawfile dropped "$out/dropped" '
	($kinds | split("\n") | map(select(. != "") | split(" ") | {label: .[-1], test: (.[0] | endswith("_test"))})
		| unique_by(.label)) as $targets |
	($split | split("\n") | map(select(. != "") | split(" ") | {part: (.[0] | tonumber), label: .[1]})) as $rows |
	{commit: $commit, base: $base, bazel_options: ($options | split(" ") | map(select(. != ""))), base_files: $files[0],
	 targets_sha256: $sha, targets: $targets,
	 dropped: ($dropped | split("\n") | map(select(. != "") | split(" ") | {label: .[0], reason: .[1]})),
	 parts: ([range(1; $parts + 1) as $p | {part: $p, arch: "amd64", targets: [$rows[] | select(.part == $p) | .label]}]
		+ ([$rows[] | select(.part == $parts + 1) | .label] as $arm | if $arm == [] then [] else [{part: ($parts + 1), arch: "arm64", targets: $arm}] end))}' >"$out/plan.json"
bazel query --output=streamed_jsonproto --proto:output_rule_attrs=tags,data,args,env,test,service \
	'kind(".*_test rule", //...)' >"$out/test-owners.jsonl"
jq -n --slurpfile graph "$out/test-owners.jsonl" --rawfile kinds "$out/label-kinds.every" '
	def attributes($r; $key): first($r.attribute[]? | select(.name == $key)) // {};
	def labels($owner):
		sub("^@@"; "") | if startswith(":") then ($owner | split(":")[0]) + . else . end;
	def words($r):
		attributes($r; "args").stringListValue[]?, attributes($r; "env").stringDictValue[]?.value;
	def runner_links($r):
		(if $r.ruleClass == "timed_service_test" then attributes($r; "service").stringValue // empty
		elif $r.ruleClass == "service_test" then attributes($r; "test").stringValue // empty
		else empty end),
		((attributes($r; "data").stringListValue // [] | map(labels($r.name))) as $data |
			words($r) | scan("\\$\\((?:rootpath|rlocationpath|location) ([^[:space:]()]+)\\)") | .[0] |
			labels($r.name) | select(. as $label | $data | index($label)));
	def public_owners($rules; $parents; $label; $seen):
		($parents[$label] // [])[] | select(. as $p | ($seen | index($p)) == null) | . as $p |
		if ($rules[$p].tags | index("manual")) == null then $p
		else public_owners($rules; $parents; $p; $seen + [$p]) end;
	[$graph[] | select(.type == "RULE") | .rule | .name |= sub("^@@"; "")] as $rules |
	INDEX($rules[] | {name, tags: attributes(.; "tags").stringListValue // []}; .name) as $by_name |
	(reduce $rules[] as $r ({}; reduce (runner_links($r) | labels($r.name)) as $child
		(.; .[$child] += [$r.name]))) as $parents |
	[$kinds | split("\n")[] | select(. != "") | split(" ") |
		{label: .[-1], test: (.[0] | endswith("_test"))} |
		. as $target | ($by_name[$target.label].tags // []) as $tags |
		if $target.test and ($tags | index("manual")) != null and
		   (($tags | index("ci-inner")) != null or ($tags | index("ci-service-inner")) != null)
		then .owners = ([public_owners($by_name; $parents; $target.label; [$target.label])] | unique)
		else . end]
' >"$out/all-targets.json"
mb_check_checkout
mb_put all-targets.json "$out/all-targets.json"
mb_put plan.json "$out/plan.json"
mb_manifest
