#!/usr/bin/env bash
# people-s5-word.sh MAIN: the vet of the module in three modes, then the whole cipherd_test six times with this tree and six times with the envoy package of MAIN
set -uo pipefail; main=$1; T=//packages/envoy/cmd/cipherd:cipherd_test
bash wipcheck/people-losscipher-fixgo.sh ./internal/cipher/hold/
git cat-file -e "$main^{commit}" 2>/dev/null || git fetch -q --no-tags --depth=1 origin "$main"
say() { grep -E '^//|^--- FAIL|^ *--- FAIL|EXIT|gave up waiting|^Executed' | cut -c1-420; }
echo S5_WORD_OURS; bash wipcheck/people-losscipher-bazel.sh "$main" --runs_per_test=6 $T 2>&1 | say
git rm -rq --cached packages/envoy >/dev/null; rm -rf packages/envoy; git checkout -q "$main" -- packages/envoy; git diff --stat "$main" -- packages/envoy | tail -1
echo S5_WORD_MAIN; bash wipcheck/people-losscipher-bazel.sh "$main" --runs_per_test=6 $T 2>&1 | say
