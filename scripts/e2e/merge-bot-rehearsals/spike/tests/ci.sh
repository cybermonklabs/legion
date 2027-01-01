#!/usr/bin/env bash
# ci.yaml's "Build and test": bazel test //... with the stamps Dispatch's one-job reader checks
# (packages/envoy/internal/dispatch/mergebot/mergebotgithub/bazel_bep.go, bazelCommandMatchesRoute):
#   staging push   LEGION_BASE_KIND=merged-range REGISTRY_MODE=merged-range, base = the parent of the
#                  staging branch's first commit that main does not hold
#   pull request   LEGION_BASE_KIND=pull-request REGISTRY_MODE=head, base = merge base of head and base
# and COMMIT_SHA, the commit tested, in the build metadata. Bazel's exit 4 (no test) passes.
# A push to a test branch (refs/heads/automation/merge-bot/...) gives the tests CI_TEST_BRANCH=1 and
# CI_RUN_ATTEMPT, GitHub's try number of the run, so //tests:planted_failure_absent fails on a
# planted fail-on-test-branch file on every try and on a planted fail-once file on the first try.
# A pull request gives CI_TEST_BRANCH=0, so both files pass there.
set -uo pipefail

test_branch=0

case "${EVENT:-}" in
push)
	# The checkout (fetch-depth 0) holds every branch as refs/remotes/origin/*; it keeps no
	# credential, so a fetch here would fail on a private repository.
	first=$(git rev-list --first-parent HEAD --not refs/remotes/origin/main | tail -n 1)
	if [ -n "$first" ]; then
		base=$(git rev-parse "$first^1") || exit 1
	else
		base=$(git rev-parse HEAD) || exit 1
	fi
	kind=merged-range mode=merged-range head=$(git rev-parse HEAD)
	case "${GITHUB_REF:-}" in
	refs/heads/automation/merge-bot/*) test_branch=1 ;;
	esac
	;;
pull_request)
	base=$(git merge-base "$PR_HEAD" "$PR_BASE") || exit 1
	kind=pull-request mode=head head=$PR_HEAD
	;;
*)
	echo "ci.sh: unknown event ${EVENT:-<none>}" >&2
	exit 1
	;;
esac
attempt=${GITHUB_RUN_ATTEMPT:-1}
echo "event=$EVENT head=$head base=$base kind=$kind test_branch=$test_branch run_attempt=$attempt"

bazel test //... \
	--build_event_json_file=bep.json \
	--build_metadata=COMMIT_SHA="$head" \
	--repo_env=LEGION_BASE_SHA="$base" \
	--repo_env=LEGION_BASE_KIND="$kind" \
	--repo_env=REGISTRY_MODE="$mode" \
	--repo_env=REGISTRY_BASE_SHA="$base" \
	--repo_env=REGISTRY_HEAD_SHA="$head" \
	--test_env=CI_TEST_BRANCH="$test_branch" \
	--test_env=CI_RUN_ATTEMPT="$attempt" \
	--test_output=errors
code=$?
if [ "$code" -eq 4 ]; then
	echo "no test to run: pass"
	code=0
fi
exit "$code"
