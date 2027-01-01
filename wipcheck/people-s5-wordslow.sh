#!/usr/bin/env bash
# people-s5-wordslow.sh MAIN: on the envoy package of MAIN alone, TestAPersonWhoBecomesLimitedComesBackLimited with a pause before its last wait, so that the silent client is back before that wait counts its sign-ins
set -uo pipefail; main=$1; T=//packages/envoy/cmd/cipherd:cipherd_test
git cat-file -e "$main^{commit}" 2>/dev/null || git fetch -q --no-tags --depth=1 origin "$main"
git rm -rq --cached packages/envoy >/dev/null; rm -rf packages/envoy; git checkout -q "$main" -- packages/envoy; git diff --stat "$main" -- packages/envoy | tail -1
python3 -I - <<'X'
p = "packages/envoy/cmd/cipherd/member_word_live_test.go"; s = open(p).read()
old = '\t\t\trequireBackAsBefore(t, "after the note that its person is limited", programs[1])\n'; assert s.count(old) == 1
open(p, "w").write(s.replace(old, "\t\t\ttime.Sleep(5 * time.Second)\n" + old))
X
bash wipcheck/people-losscipher-bazel.sh "$main" --test_filter=TestAPersonWhoBecomesLimitedComesBackLimited $T 2>&1 | grep -E '^//|^ *--- FAIL|EXIT|gave up waiting|^Executed' | cut -c1-420
