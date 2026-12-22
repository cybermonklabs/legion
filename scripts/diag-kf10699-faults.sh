#!/usr/bin/env bash
# Diagnosis only, never merged (INFRA-6469, #10699): re-proves the planted-defect list's defects
# at the merge base (/work/second) and the head (/work/src). For each row of $RT_INPUTS/defects.tsv
# (id, patch id, go|bazel, test pattern), each side runs the tests clean, with
# $RT_INPUTS/<patch id>.patch applied (git apply), and again after git apply -R with no change left
# in the tree. Everything it writes is under /work/out/kf.
set -uo pipefail
out=/work/out/kf
mkdir -p "$out"
(cd "$RT_INPUTS" && sha256sum ./*) > "$out/inputs.sha256"
b=$(command -v bazel || command -v bazelisk || true)
if [ -z "$b" ]; then
	curl -fsSL --max-time 120 -o /work/bazelisk https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 || exit 70
	echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  /work/bazelisk" | sha256sum -c - || exit 70
	chmod +x /work/bazelisk
	b=/work/bazelisk
fi
summary=$out/summary.tsv
printf 'side\tid\tphase\texit\tfailed_tests\n' > "$summary"
run() { # run <side> <dir> <id> <mode> <pattern> <phase>
	local side=$1 dir=$2 id=$3 mode=$4 pat=$5 phase=$6 log=$out/$1-$3-$6 ex failed
	if [ "$mode" = go ]; then
		(cd "$dir/packages/daemon" && go test -json -count=1 -timeout 4m -run "$pat" ./internal/api/) > "$log.json" 2> "$log.err"
		ex=$?
		failed=$(grep -oE '"Action":"fail","Package":"[^"]*","Test":"[^"/]+"' "$log.json" | sed -E 's/.*"Test":"([^"]+)"/\1/' | sort -u | paste -sd, -)
	else
		(cd "$dir" && "$b" test --config=ci --nocache_test_results --spawn_strategy=processwrapper-sandbox,local \
			--test_output=all --test_filter="$pat" //packages/daemon/internal/api:api_test) > "$log.log" 2>&1
		ex=$?
		failed=$(grep -oE '^--- FAIL: Test[A-Za-z0-9_]+' "$log.log" | cut -d' ' -f3 | sort -u | paste -sd, -)
	fi
	printf '%s\t%s\t%s\t%s\t%s\n' "$side" "$id" "$phase" "$ex" "${failed:--}" | tee -a "$summary"
}
while IFS=$'\t' read -r id patch mode pat; do
	[ -n "$id" ] || continue
	for side in base head; do
		dir=/work/src
		[ "$side" = base ] && dir=/work/second
		run "$side" "$dir" "$id" "$mode" "$pat" clean
		if ! (cd "$dir" && git apply "$RT_INPUTS/$patch.patch"); then
			printf '%s\t%s\tplanted\tAPPLY-FAILED\t-\n' "$side" "$id" | tee -a "$summary"
			continue
		fi
		run "$side" "$dir" "$id" "$mode" "$pat" planted
		(cd "$dir" && git apply -R "$RT_INPUTS/$patch.patch")
		left=$(cd "$dir" && git status --porcelain --untracked-files=no | wc -l)
		printf '%s\t%s\trevert\t%s\t-\n' "$side" "$id" "left=$left" | tee -a "$summary"
		run "$side" "$dir" "$id" "$mode" "$pat" restored
	done
done < "$RT_INPUTS/defects.tsv"
(cd "$out" && sha256sum ./* > SHA256SUMS)
exit 0
