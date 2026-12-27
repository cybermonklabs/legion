#!/usr/bin/env bash
# The controls of dockerref.py on one stored run, with no network and no Job.
#
#   SF_INVENTORY=<checkout of tools/inventory> dockerref_selftest.sh
#
# dockerref_run.tar.gz holds the evidence of GitHub run 52137806515 at f2129c8d5a47 (`run`), what the
# reader takes from the workdir there (`plan.json` with the targets of these rows alone, `refused.0`,
# `lists`), and the report that infra/aws left in a pod without a container runtime (`died`).
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
: "${SF_INVENTORY:?SF_INVENTORY: a checkout that holds tools/inventory and bazel/casecap}"
T=$(mktemp -d)
trap 'rm -rf "$T"' EXIT
C=f2129c8d5a47abdca7008ca3f919157ad9c0ad33
AWS=packages/envoy/infra/aws/aws_natslive_test
count=0 wrong=0

world() { # the stored run, and a workdir that holds what reference.sh and collect leave
	rm -rf "$T/w" "$T/s"
	mkdir -p "$T/s" "$T/w/bazel/$C" "$T/w/inventory/$C"
	tar -xzf "$here/dockerref_run.tar.gz" -C "$T/s" || exit 70
	cp "$T/s/plan.json" "$T/s/refused.0" "$T/w/bazel/$C/"
	cp "$T/s/lists/"*.list "$T/w/inventory/$C/"
}
expect() { # name, exit status, rows copied to the inventory, words
	local out status copied
	out=$(python3 "$here/dockerref.py" "$T/w" "$C" "$T/s/run" 2>&1)
	status=$?
	copied=$(find "$T/w/inventory/$C" -name '*.run.status' | wc -l)
	count=$((count + 1))
	if [ "$status" = "$2" ] && [ "$copied" = "$3" ] && [[ $out == *"$4"* ]]; then
		echo "OK   $1"
	else
		wrong=$((wrong + 1))
		printf 'BAD  %s: exit %s with %s row(s), wanted %s with %s and "%s"\n%s\n' "$1" "$status" "$copied" "$2" "$3" "$4" "$out"
	fi
}
edit() { # file, text, its replacement; the text must be there
	grep -qF -- "$2" "$1" || { echo "the fixture has no '$2' in $1" >&2; exit 70; }
	python3 -c 'import sys; p, a, b = sys.argv[1:]; s = open(p).read(); open(p, "w").write(s.replace(a, b))' "$1" "$2" "$3"
}

world
expect "the stored run" 0 5 "5 of 5 rows are whole"
world
expect "its one failed test, which is an executed one" 0 5 "infra/host tags:pulumilive: WHOLE, 26 of 26 listed tests ended, without an end: []; failed: ['TestLiveGoConsumersCanUseTheSDK']"
world
cp "$T/s/died/aws_natslive_test/"test.* "$T/s/run/test-reports/$AWS/run-1-shard-1-attempt-1/"
expect "a target that died before any test" 1 4 "infra/aws tags:natslive: NOT WHOLE, 0 of 6"
world
rm -r "$T/s/run/test-reports/$AWS"
expect "a target without a report" 1 4 "infra/aws tags:natslive: NOT WHOLE"
world
cp -r "$T/s/run/test-reports/$AWS/run-1-shard-1-attempt-1" "$T/s/run/test-reports/$AWS/run-1-shard-1-attempt-2"
expect "a target that ran twice" 1 4 "infra/aws:aws_natslive_test: 2 reports, so it is left out"
world
echo TestNobodyRan >>"$T/w/inventory/$C/packages_envoy_internal_smoke.tags:smoke.list"
expect "a listed test that did not run" 1 4 "internal/smoke tags:smoke: NOT WHOLE, 3 of 4 listed tests ended, without an end: ['TestNobodyRan']"
world
edit "$T/s/run/request.json" "$C" 91fc06795e922adecf7af82c96afa1c066fe5e2a
expect "a run of another commit" 1 0 "STOP: that run tested 91fc06795e92"
world
edit "$T/s/run/command.json" --nocache_test_results --cache_test_results
expect "a run that may hold a cached result" 1 0 "STOP: that run may hold a cached result"

echo "dockerref.py self-test: $((count - wrong)) of $count cases as wanted"
exit $((wrong > 0))
