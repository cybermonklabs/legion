printf '%s\n' "$MB_TARGETS_SHA256" >"$out/targets.sha256"
: >"$out/split"
: >"$out/label-kinds"
if [[ -n $MB_SHARE ]]; then
	printf '%s\n' "$MB_SHARE" | sort -u >"$out/share-labels"
	{ printf 'set('; awk '{ printf "\"%s\" ", $0 }' "$out/share-labels"; printf ')\n'; } >"$out/share.query"
	bazel query --output=label_kind --query_file="$out/share.query" >"$out/label-kinds.share"
	awk 'FILENAME == ARGV[1] { share[$0] = 1; next } share[$NF]' "$out/share-labels" "$out/label-kinds.share" >"$out/label-kinds"
	awk 'FILENAME == ARGV[1] { kind[$NF] = 1; next } !kind[$0] { print "merge-bot: Bazel gave no kind of " $0 ", a target of the Arm part" >"/dev/stderr"; missing = 1 } END { exit missing }' \
		"$out/label-kinds" "$out/share-labels"
	awk -v part="$MB_PART" '{ print part, $0 }' "$out/share-labels" >"$out/split"
fi
