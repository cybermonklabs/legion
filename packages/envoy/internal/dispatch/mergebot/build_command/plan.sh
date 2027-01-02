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
bazel query --output=streamed_jsonproto --proto:output_rule_attrs=tags,args,env,srcs,test,service \
	'kind(".*_test rule|service_test_binary rule|sh_binary rule", //...)' >"$out/test-owners.jsonl"
jq -n --slurpfile graph "$out/test-owners.jsonl" --rawfile kinds "$out/label-kinds.every" '
	def attributes($r; $key): first($r.attribute[]? | select(.name == $key)) // {};
	def labels($owner):
		sub("^@@"; "") | if startswith(":") then ($owner | split(":")[0]) + . else . end;
	def runfile($owner):
		select(type == "string") |
		capture("^\\$\\((?:rootpath|rlocationpath|location) (?<label>[^[:space:]()]+)\\)$").label | labels($owner);
	def env($r; $name):
		first(attributes($r; "env").stringDictValue[]? | select(.key == $name) | .value) // "";
	def go_inner:
		if .[0] == "--tagged" then .[4:] | go_inner
		elif .[0] == "--shard" then .[3:] | go_inner
		elif .[0] == "--check" or .[0] == "--native" then .[2:] | go_inner
		else .[0] end;
	def shell_launch($r; $entry; $args):
		if $entry == "//bazel/sh:deadline.sh" then
			($args[1] | runfile($r.name)) as $real | shell_launch($r; $real; $args[2:])
		elif $entry == "//bazel/tools:with-tools.sh" then
			(env($r; "LEGION_WRAPPED_TEST") | runfile($r.name)) as $real |
			select($real != $entry and $real != "//bazel/sh:deadline.sh") | shell_launch($r; $real; $args)
		elif $entry == "//bazel/go:wrapper.sh" then $args | go_inner | runfile($r.name)
		else $entry end;
	def service_launch($owner; $service; $by_name; $args):
		(attributes($service; "test").stringValue | labels($service.name)) as $run | $by_name[$run] as $runner |
		$run,
		(select((attributes($runner; "srcs").stringListValue // [] | map(labels($runner.name))) == ["//bazel/go:service-test-run.sh"]) |
			select((env($runner; "SERVICE_TEST_INNER") | runfile($runner.name)) == "//bazel/go:wrapper.sh") |
			$args | go_inner | runfile($owner));
	def runner_links($r; $by_name):
		(attributes($r; "args").stringListValue // []) as $args |
		(if $r.ruleClass == "timed_service_test" then
			(attributes($r; "service").stringValue | labels($r.name)) as $service |
			select(($args[1] | runfile($r.name)) == $service) |
			$service,
			($by_name[$service] | select(.ruleClass == "service_test" or .ruleClass == "service_test_binary") |
				service_launch($r.name; .; $by_name; $args[2:]))
		elif $r.ruleClass == "service_test" then service_launch($r.name; $r; $by_name; $args)
		elif $r.ruleClass == "sh_test" then
			(attributes($r; "srcs").stringListValue // []) as $srcs |
			select($srcs | length == 1) | shell_launch($r; ($srcs[0] | labels($r.name)); $args)
		else empty end) | . as $child | select($by_name[$child] != null);
	def public_owners($rules; $parents; $label; $seen):
		($parents[$label] // [])[] | select(. as $p | ($seen | index($p)) == null) | . as $p |
		if ($rules[$p].class | endswith("_test")) and ($rules[$p].tags | index("manual")) == null then $p
		else public_owners($rules; $parents; $p; $seen + [$p]) end;
	[$graph[] | select(.type == "RULE") | .rule | .name |= sub("^@@"; "")] as $rules |
	INDEX($rules[] | {name, class: .ruleClass, tags: (attributes(.; "tags").stringListValue // [])}; .name) as $by_name |
	INDEX($rules[]; .name) as $graph_by_name |
	(reduce $rules[] as $r ({}; reduce runner_links($r; $graph_by_name) as $child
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
