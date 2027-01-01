# The inventory Job: all-targets.json holds every rule of //... at the commit, from queries of its
# own and apart from the plan Job's: whether it is a test, the public tests that run a manual test
# a wrapper starts, and, for each target that a part may run (every rule not tagged manual, and
# each test that such a test suite names), the platform it builds for: amd64 where it is
# compatible with the native parts' platform, MB_NATIVE_PLATFORM or else Bazel's default, arm64
# where it is compatible with MB_ARM_PLATFORM alone, and none where with neither. Another manual
# target and a test suite have no platform: Bazel analyses only the targets a part may run, since
# a manual target can fail analysis where nothing builds it. Its manifest's list digest is the
# SHA-256 of its labels.
bazel query --output=label_kind '//...' >"$out/inventory.kinds"
bazel query --output=streamed_jsonproto 'attr(tags, "\bmanual\b", //...)' |
	jq -r 'select(any(.rule.attribute[]?; .name == "tags" and any(.stringListValue[]?; . == "manual"))) | .rule.name | sub("^@@"; "")' |
	sort -u >"$out/inventory.manual"
{
	printf 'let direct = //... except set('
	awk '{ printf "\"%s\" ", $0 }' "$out/inventory.manual"
	printf '%s\n' ') in $direct union tests(kind("^test_suite rule$", $direct))'
} >"$out/inventory-runs.query"
bazel query --output=label_kind --query_file="$out/inventory-runs.query" |
	awk '$1 != "test_suite" { print $NF }' | sed -E 's/^@{1,2}//' | sort -u >"$out/inventory.runs"
# inventory_compatible prints, of the labels that are the lines of $1, the ones whose targets are
# compatible with the platform that its other arguments give. It reads each label from
# str(target), since cquery's target.label of an alias names the target the alias names
# (bazelbuild/bazel#18421); it prints no label that $1 does not hold, and it fails where cquery
# gives no answer for a label of $1.
inventory_compatible() {
	{ printf 'set('; awk '{ printf "\"%s\" ", $0 }' "$1"; printf ')\n'; } >"$1.cquery"
	[[ -s $1 ]] || return 0
	bazel cquery "${bazel_args[@]}" "${@:2}" --query_file="$1.cquery" --output=starlark \
		--starlark:expr='("incompatible" if "IncompatiblePlatformProvider" in providers(target) else "compatible") + " " + str(target)' >"$1.answers"
	awk '
		FILENAME == ARGV[1] { asked[$0] = 1; next }
		($1 != "compatible" && $1 != "incompatible") || substr($2, 1, 1) != "<" {
			print "the inventory compatibility cquery printed a line that names no target: " $0 >"/dev/stderr"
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
				print "the inventory compatibility cquery gave no answer for " missing " labels, such as " example >"/dev/stderr"
				exit 1
			}
		}' "$1" "$1.answers" | sort -u
}
inventory_compatible "$out/inventory.runs" ${MB_NATIVE_PLATFORM:+"--platforms=$MB_NATIVE_PLATFORM"} >"$out/inventory.amd64"
comm -23 "$out/inventory.runs" "$out/inventory.amd64" >"$out/inventory.other"
inventory_compatible "$out/inventory.other" "--platforms=$MB_ARM_PLATFORM" >"$out/inventory.arm64"
bazel query --output=streamed_jsonproto --proto:output_rule_attrs=tags,args,env,srcs,test,service \
	'kind(".*_test rule|service_test_binary rule|sh_binary rule", //...)' >"$out/inventory-owners.jsonl"
jq -n --slurpfile graph "$out/inventory-owners.jsonl" --rawfile kinds "$out/inventory.kinds" \
	--rawfile amd64 "$out/inventory.amd64" --rawfile arm64 "$out/inventory.arm64" --rawfile runs "$out/inventory.runs" '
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
	($amd64 | split("\n") | map(select(. != "")) | INDEX(.)) as $on_amd64 |
	($arm64 | split("\n") | map(select(. != "")) | INDEX(.)) as $on_arm64 |
	($runs | split("\n") | map(select(. != "")) | INDEX(.)) as $may_run |
	[$kinds | split("\n")[] | select(. != "") | split(" ") | .[0] as $kind |
		{label: .[-1], test: ($kind | endswith("_test"))} |
		if $kind == "test_suite" then .
		elif $on_amd64[.label] then .platform = "amd64"
		elif $on_arm64[.label] then .platform = "arm64"
		elif $may_run[.label] then .platform = "none"
		else . end |
		. as $target | ($by_name[$target.label].tags // []) as $tags |
		if $target.test and ($tags | index("manual")) != null and
		   (($tags | index("ci-inner")) != null or ($tags | index("ci-service-inner")) != null)
		then .owners = ([public_owners($by_name; $parents; $target.label; [$target.label])] | unique)
		else . end]
' >"$out/all-targets.json"
awk '{ print $NF }' "$out/inventory.kinds" | sort -u >"$out/inventory.labels"
sha256sum "$out/inventory.labels" | cut -d' ' -f1 >"$out/targets.sha256"
mb_check_checkout
mb_put all-targets.json "$out/all-targets.json"
mb_manifest
