set -euo pipefail
umask 077
out=/work/w7
mkdir -p "$out"
[[ $(git rev-parse HEAD) == 5aceb73bc8d377b0256ef7cd1bc32d6431463f4e ]]
[[ $(git rev-parse HEAD^{tree}) == bd34eabe399e4788da810be65687da1e46f02be6 ]]
git diff --exit-code HEAD
printf 'Access parent %s\n' "$(git rev-parse HEAD)" | tee "$out/source.txt"
git apply --index --binary "$RT_INPUTS/w7.patch"
[[ $(git write-tree) == cc0fecd0582a4ba57b24b1906e174040cc1779df ]]
printf 'W7 tree %s\n' "$(git write-tree)" | tee -a "$out/source.txt"
sha256sum "$RT_INPUTS/w7.patch" | tee -a "$out/source.txt"
df -B1 /work | tee "$out/scratch-start.txt"

role_cases='TestWithRolesAFailedMigrateJobRegistersNoDeployment|TestDispatchRendersADeploymentForEachRoleEntry|TestWithRolesEveryDeploymentWaitsForTheMigrateJob|TestTheMigrateJobRunsTheAPIEntrysPodBeforeEveryEntry|TestDispatchRendersAnEntrysPoolSizes'
rc=0
(cd packages/envoy/infra && go test -p 4 -count=1 -timeout=10m -v -run "^($role_cases)$" ./gcp) 2>&1 | tee "$out/gcp.log" || rc=$?
python3 - "$out/gcp.log" "$role_cases" <<'PY' || rc=$?
import pathlib, re, sys
expected = set(sys.argv[2].split("|"))
actual = set(re.findall(r"^--- PASS: ([^ ]+) ", pathlib.Path(sys.argv[1]).read_text(), re.M))
assert actual == expected, (actual, expected)
print(f"{len(actual)} named Google Cloud deployment-render checks passed")
PY
printf '%s\n' "$rc" > "$out/command-exit.txt"
df -B1 /work | tee "$out/scratch-end.txt"
exit "$rc"
