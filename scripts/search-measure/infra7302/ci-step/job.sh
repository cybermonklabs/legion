#!/usr/bin/env bash
# The build-service half of route.sh. legion-remote-test --sh runs it at the repository root of HEAD,
# from the input that route.sh staged:
#
#   job.sh HEAD
#
# It sets Bazel up as the ci job of HEAD's ci.yaml does before its "Build and test" step, with
# HEAD's own scripts: setup-bazel's Bazel, home rc, host go and sandbox rc (where the pod gives
# unprivileged user namespaces), the change base staged, the isolated test Docker, and CI and
# GITHUB_ACTIONS as GitHub's runner sets them. Then it runs the step's bazel build over the whole
# selection and its bazel test over the labels CI left without a result, with the step's flags.
# /work/out holds build.json, bep.json, each step's log, the failed tests' logs and summary.txt,
# which names each fact of the environment beside the results.
# Exit: the bazel build's where it failed, else the bazel test's, with 4 (no eligible test) as 0.
set -uo pipefail
export LC_ALL=C

head=${1:?usage: job.sh HEAD}
in=$(dirname "$(realpath "${BASH_SOURCE[0]}")") || exit 2
out=/work/out
work=/work/tmp/ci-step
mkdir -p "$out" "$work/bin" || exit 2
: >"$out/steps.tsv"
facts=()
build_rc="not run" test_rc="not run"

fact() {
	facts+=("$*")
	printf 'job.sh: %s\n' "$*"
}
step() {
	local step_name=$1 rc
	shift
	printf '%s\tstart\t%s\n' "$step_name" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
	"$@" >"$out/$step_name.log" 2>&1
	rc=$?
	printf '%s\texit %d\t%s\n' "$step_name" "$rc" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
	printf '== %s: exit %d\n' "$step_name" "$rc"
	tail -n 40 "$out/$step_name.log"
	return "$rc"
}
# apply_env FILE: export each NAME=VALUE line, as GitHub's runner takes a step's GITHUB_ENV lines.
apply_env() {
	local line
	while IFS= read -r line; do
		[[ $line =~ ^[A-Za-z_][A-Za-z0-9_]*= ]] && export "${line?}"
	done <"$1"
}
# A stop can end Bazel inside an event, and the last line of its file is then partial.
events() {
	if [[ -n $(tail -c 1 "$1") ]]; then sed '$d' "$1"; else cat "$1"; fi
}

summarize() {
	local status label
	{
		printf 'ci-step route of %s\n' "$head"
		printf 'bazel build: exit %s; bazel test: exit %s (4, no eligible test, counts as 0); job exit: %s\n' \
			"$build_rc" "$test_rc" "${job_rc:-none}"
		printf '\nenvironment:\n'
		((${#facts[@]} == 0)) || printf '  - %s\n' "${facts[@]}"
		printf '  - CPUs (nproc): %s; memory limit (cgroup memory.max): %s\n' \
			"$(nproc)" "$(cat /sys/fs/cgroup/memory.max 2>/dev/null || echo unknown)"
		if [[ -s $work/build.read.json ]]; then
			jq -r '"  - Bazel startup heap (build.json): \(.startup | join(" ") | if . == "" then "none given" else . end)",
				"  - spawn strategy options in effect (build.json): \(.strategy | join(" ") | if . == "" then "none: Bazel picks its own" else . end)"' \
				"$work/build.read.json"
		fi
		printf '\nbuild (build.json):\n'
		if [[ -s $work/build.read.json ]]; then
			jq -r '"  \(.configured) targets configured, \(.completed) completed, \(.failed | length) failed",
				(.aborted | to_entries[] | "  aborted \(.key): \(.value)"),
				(.failed[] | "  failed: \(.)")' "$work/build.read.json"
		else
			printf '  no build event file\n'
		fi
		printf '\ntests (bep.json):\n'
		if [[ -s $work/bep.read.json ]]; then
			jq -r 'def n($s; f): [$s[] | select(f)] | length;
				[.summaries | to_entries[] | .value] as $s
				| "  \($s | length) labels with a summary: passed \(n($s; . == "PASSED")), failed \(n($s; IN("PASSED", "FLAKY", "NO_STATUS") | not)), flaky \(n($s; . == "FLAKY")), no-status \(n($s; . == "NO_STATUS"))",
				"  by status: \([$s | group_by(.)[] | "\(.[0]) \(length)"] | join(", "))"' "$work/bep.read.json"
			printf '\nfailing labels:\n'
			jq -r '.summaries | to_entries[] | select(.value | IN("PASSED", "FLAKY", "NO_STATUS") | not) | "  \(.key) \(.value)"' \
				"$work/bep.read.json" | sort
			printf '\nno-status labels:\n'
			jq -r '.summaries | to_entries[] | select(.value == "NO_STATUS") | "  \(.key)"' "$work/bep.read.json" | sort
			printf '\nrequires-docker labels the test configured (status):\n'
			jq -r '. as $r | .docker | unique[] | "  \(.) \($r.summaries[.] // "no summary")"' "$work/bep.read.json"
		else
			printf '  no test event file\n'
		fi
	} >"$out/summary.txt"
	cat "$out/summary.txt"
}
stop() {
	fact "job.sh stopped: $1"
	job_rc=$2
	summarize
	exit "$2"
}

step sums bash -c 'cd "$1" && sha256sum --strict -c SHA256SUMS' _ "$in" || stop "the input's files do not match its SHA256SUMS" 2
mapfile -t flags_build <"$in/flags-build.txt"
mapfile -t flags_test <"$in/flags-test.txt"
identity() {
	local at commit
	at=$(git rev-parse HEAD) || return 1
	commit=$(sed -n 's/^--build_metadata=COMMIT_SHA=//p' "$in/flags-build.txt")
	printf 'checkout at %s; flags-build.txt names COMMIT_SHA %s\n' "$at" "$commit"
	[[ $at == "$head" && $commit == "$head" ]]
}
step identity identity || stop "the checkout or the flags are not at $head" 2

# The Bazel of the rows bazelisk and bazel of the head's .github/ci-tools.yaml, each held to its
# digest, with Bazel in bazelisk's cache as .github/actions/setup-bazel lays it out, so bazelisk
# downloads nothing.
export BAZELISK_HOME=$work/bazelisk PATH=$work/bin:$PATH
row() {
	awk -v want="$1" '/^  - name: / { name = $3; next }
		name == want && $1 == "version:" { v = $2 } name == want && $1 == "digest:" { d = $2 } name == want && $1 == "primary:" { p = $2 }
		END { print v, d, p }' .github/ci-tools.yaml
}
install_bazel() {
	local bazelisk_sha bazelisk_url bazel_version bazel_sha bazel_url pinned cached
	read -r _ bazelisk_sha bazelisk_url < <(row bazelisk)
	read -r bazel_version bazel_sha bazel_url < <(row bazel)
	pinned=$(tr -d '[:space:]' <.bazelversion)
	[[ $bazel_version == "$pinned" && $bazelisk_sha =~ ^[0-9a-f]{64}$ && $bazel_sha =~ ^[0-9a-f]{64}$ && $bazelisk_url == https://* && $bazel_url == https://* ]] ||
		{ echo "the rows bazelisk and bazel of .github/ci-tools.yaml do not pin .bazelversion's $pinned with a digest and an https address"; return 1; }
	cached=$BAZELISK_HOME/downloads/sha256/$bazel_sha/bin/bazel
	mkdir -p "${cached%/*}" "$BAZELISK_HOME/downloads/metadata/bazelbuild" &&
		curl -fsSL --retry 3 -o "$work/bin/bazel" "$bazelisk_url" && sha256sum -c - <<<"$bazelisk_sha  $work/bin/bazel" &&
		curl -fsSL --retry 3 -o "$cached" "$bazel_url" && sha256sum -c - <<<"$bazel_sha  $cached" &&
		chmod 0755 "$work/bin/bazel" "$cached" &&
		printf '%s' "$bazel_sha" >"$BAZELISK_HOME/downloads/metadata/bazelbuild/bazel-$bazel_version-linux-x86_64" &&
		BAZELISK_VERIFY_SHA256=$bazel_sha bazel --version
}
step bazel install_bazel || stop "no Bazel from .github/ci-tools.yaml" 1
read -r _ BAZELISK_VERIFY_SHA256 _ < <(row bazel)
export BAZELISK_VERIFY_SHA256
fact "Bazel: $(tail -n 1 "$out/bazel.log"), through bazelisk, each held to its row of .github/ci-tools.yaml"

home_rc() { TESTED_SHA=$head bash .github/actions/setup-bazel/home-rc.sh; }
if step home-rc home_rc; then
	fact "home rc: setup-bazel's home-rc.sh wrote $HOME/.bazelrc (copied to home.bazelrc)"
else
	fact "home rc: home-rc.sh failed (home-rc.log), so Bazel runs without setup-bazel's options, its 4g server heap among them"
fi

host_go() {
	: >"$work/host-go.env" && : >"$work/host-go.path" &&
		GITHUB_ENV=$work/host-go.env GITHUB_PATH=$work/host-go.path bash .github/actions/setup-bazel/host-go.sh
}
if step host-go host_go; then
	apply_env "$work/host-go.env"
	while IFS= read -r dir; do
		[[ -z $dir ]] || PATH=$dir:$PATH
	done <"$work/host-go.path"
	fact "host go: host-go.sh put Bazel's Go SDK first on PATH ($(tail -n 1 "$out/host-go.log"))"
else
	fact "host go: host-go.sh failed (host-go.log), so the host go is the pod's"
fi
go_env() {
	GOCACHE=$(go env GOCACHE) && GOMODCACHE=$(go env GOMODCACHE) && GOROOT=$(go env GOROOT) &&
		export GOCACHE GOMODCACHE GOROOT &&
		printf 'GOCACHE=%s GOMODCACHE=%s GOROOT=%s\n' "$GOCACHE" "$GOMODCACHE" "$GOROOT"
}
if step go-env go_env; then
	fact "go env, as setup-bazel's export-go-env exports it: $(tail -n 1 "$out/go-env.log")"
else
	fact "go env: go env failed (go-env.log), so GOCACHE, GOMODCACHE and GOROOT are the pod's"
fi

sandbox_rc() {
	unshare --user --map-root-user true || return 3
	bash .github/actions/setup-bazel/sandbox-rc.sh >>"$HOME/.bazelrc" || return 1
	local cache
	for cache in "${GOCACHE:-}" "${GOMODCACHE:-}"; do
		if [[ -n $cache ]]; then
			mkdir -p "$cache" && echo "build --sandbox_writable_path=$cache" >>"$HOME/.bazelrc" || return 1
		fi
	done
}
step sandbox sandbox_rc
case $? in
0) fact "spawn strategy: CI's, from sandbox-rc.sh (--spawn_strategy=worker,linux-sandbox,local, its block paths and LEGION_TEST_SANDBOX)" ;;
3) fact "spawn strategy: Bazel's own default; unshare --user --map-root-user failed here ($(tail -n 1 "$out/sandbox.log")), so no option of sandbox-rc.sh, where CI's setup-bazel would refuse the runner" ;;
*) fact "spawn strategy: sandbox-rc.sh failed after unshare worked (sandbox.log); $HOME/.bazelrc may hold part of its options" ;;
esac
cp "$HOME/.bazelrc" "$out/home.bazelrc" 2>/dev/null || fact "no $HOME/.bazelrc"

export CI=true GITHUB_ACTIONS=true
fact "CI=true and GITHUB_ACTIONS=true, as GitHub's runner sets them"

base=$(sed -n 's/^--repo_env=LEGION_BASE_SHA=//p' "$in/flags-build.txt")
stage_base() {
	[[ $base =~ ^[0-9a-f]{40}$ ]] || { echo "flags-build.txt names LEGION_BASE_SHA '$base', not one 40-hex commit"; return 1; }
	if ! GIT_NO_LAZY_FETCH=1 git cat-file -e "$base^{commit}" 2>/dev/null; then
		git -c protocol.version=2 fetch --no-tags --filter=blob:none origin "$base" || return 1
	fi
	python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "${RUNNER_TEMP:?}/change-base"
}
if step base stage_base; then
	export LEGION_BASE_SNAPSHOTS=$RUNNER_TEMP/change-base
	fact "change base: $base staged at $LEGION_BASE_SNAPSHOTS by bazel/stage-change-base.py, as CI's step stages it"
else
	fact "change base: $base NOT staged (base.log); each target that reads a change_base repository fails to resolve, a failure of the environment"
fi

docker_start() { bash bazel/tools/test-docker.sh start >"$work/test-docker.env"; }
step test-docker docker_start
docker_rc=$?
apply_env "$work/test-docker.env"
docker_settings=$(grep -E '^[A-Za-z_][A-Za-z0-9_]*=' "$work/test-docker.env" | tr '\n' ' ')
if [[ -n $docker_settings ]]; then
	fact "test Docker: test-docker.sh start exited $docker_rc and set $docker_settings"
else
	fact "test Docker: test-docker.sh start exited $docker_rc and set nothing ($(tr '\n' ' ' <"$out/test-docker.log")); LEGION_TEST_DOCKER_HOST is unset, so each requires-docker test runs without the isolated test Docker (listed below)"
fi

run_build() { bazel build "${flags_build[@]}" --target_pattern_file="$in/patterns-build.txt" --build_event_json_file="$out/build.json"; }
run_test() { bazel test "${flags_test[@]}" --target_pattern_file="$in/patterns-test.txt" --build_event_json_file="$out/bep.json"; }
step build run_build
build_rc=$?
step test run_test
test_rc=$?
[[ -z $docker_settings ]] || step test-docker-stop bash bazel/tools/test-docker.sh stop
step shutdown bazel shutdown

if [[ -f $out/build.json ]]; then
	events "$out/build.json" | jq -n 'reduce inputs as $e (
		{configured: 0, completed: 0, failed: [], aborted: {}, startup: [], strategy: []};
		if $e.configured then .configured += 1 else . end
		| if $e.completed then .completed += 1 else . end
		| if ($e.completed and ($e.completed.success | not))
			or (($e.aborted.reason // "") | IN("ANALYSIS_FAILURE", "LOADING_FAILURE"))
		  then .failed += [$e.id | to_entries[0].value | objects | .label // empty] else . end
		| if $e.aborted then .aborted[($e.id | keys[0]) + " " + ($e.aborted.reason // "UNKNOWN")] += 1 else . end
		| if $e.optionsParsed
		  then .startup = [$e.optionsParsed.startupOptions[]? | select(startswith("--host_jvm_args="))]
			| .strategy = [$e.optionsParsed.cmdLine[]? | select(startswith("--spawn_strategy="))]
		  else . end
	)' >"$work/build.read.json" || fact "build.json could not be read"
fi
if [[ -f $out/bep.json ]]; then
	events "$out/bep.json" | jq -n 'reduce inputs as $e (
		{summaries: {}, docker: [], logs: []};
		if $e.testSummary then .summaries[$e.id.testSummary.label] = ($e.testSummary.overallStatus // "NO_STATUS") else . end
		| if (($e.configured.tag // []) | any(. == "requires-docker")) then .docker += [$e.id.targetConfigured.label] else . end
		| if $e.testResult and (($e.testResult.status // "NO_STATUS") != "PASSED")
		  then .logs += [$e.id.testResult as $i | $e.testResult.testActionOutput[]?
			| select(.name == "test.log" or .name == "test.xml") | select(.uri | startswith("file://"))
			| [$i.label, ($i.run // 1), ($i.shard // 1), ($i.attempt // 1), .name, (.uri | ltrimstr("file://"))]]
		  else . end
	)' >"$work/bep.read.json" || fact "bep.json could not be read"
	# The failed attempts' test.log and test.xml, laid out as CI's Collect step lays out failed-tests.
	while IFS=$'\t' read -r label run shard attempt name path; do
		rel=${label#@@}
		rel=${rel#//}
		dest=$out/failed-tests/${rel/://}/run-$run-shard-$shard-attempt-$attempt
		mkdir -p "$dest" && cp "$path" "$dest/$name" 2>/dev/null || printf 'job.sh: no %s of %s at %s\n' "$name" "$label" "$path"
	done < <(jq -r '.logs[] | map(tostring) | @tsv' "$work/bep.read.json" 2>/dev/null)
fi

if [[ $build_rc != 0 ]]; then
	job_rc=$build_rc
elif [[ $test_rc == 4 ]]; then
	job_rc=0
else
	job_rc=$test_rc
fi
summarize
exit "$job_rc"
