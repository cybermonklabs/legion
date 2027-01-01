#!/usr/bin/env bash
# people-s5-wordload.sh MAIN: the whole cipherd_test under load, four times with this tree and four times with the envoy package of MAIN; for each shard with the limited-member test: when its notes went out, when the binary ended, and how the rows ended. The whole log of a red shard is printed
set -uo pipefail; main=$1; T=//packages/envoy/cmd/cipherd:cipherd_test
git cat-file -e "$main^{commit}" 2>/dev/null || git fetch -q --no-tags --depth=1 origin "$main"
look() {
	find /work/tmp/bazel/*/execroot/_main/bazel-out/k8-fastbuild/testlogs/packages/envoy/cmd/cipherd/ -name test.log -newer /tmp/wordmark 2>/dev/null | sort | while read -r f; do
		grep -q "PersonWhoBecomesLimited" "$f" || continue
		echo "S5_WORD $1 $(basename "$(dirname "$f")") $(grep -oE '"limited":true.*recorded_at":"[^"]*' "$f" | grep -oE 'T[0-9:.]*' | tr '\n' ' ') $(grep -oE '^[0-9:.]+ Test duration: [0-9.]+m?s?[0-9.]*s?' "$f" | tr '\n' ' ')"
		grep -E -- "--- (PASS|FAIL): .*PersonWhoBecomesLimited|gave up waiting" "$f" | cut -c1-420
		if grep -q -- "--- FAIL" "$f"; then echo "S5_WHOLE $1 $f"; cat "$f"; echo S5_WHOLE_END; fi
	done
}
for tree in ours main; do
	if [ $tree = main ]; then git rm -rq --cached packages/envoy >/dev/null; rm -rf packages/envoy; git checkout -q "$main" -- packages/envoy; fi
	echo "S5_TREE $tree: $(git diff --stat "$main" -- packages/envoy | tail -1)"; touch /tmp/wordmark
	bash wipcheck/people-losscipher-bazel.sh "$main" --runs_per_test=4 --jobs=24 --local_test_jobs=24 --test_arg=-test.v $T >/tmp/word-$tree.log 2>&1
	grep -E '^//|^Executed|_EXIT' /tmp/word-$tree.log | cut -c1-240; look $tree
done
