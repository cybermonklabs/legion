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
compatible "$out/label-kinds.all" ${MB_SELECT_NATIVE_PLATFORM:+"--platforms=$MB_SELECT_NATIVE_PLATFORM"} >"$out/native"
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
