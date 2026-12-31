#!/usr/bin/env bash
# ci.yaml's "Build and test": bazel test //... with the stamps Dispatch's one-job reader checks
# (packages/envoy/internal/dispatch/mergebot/mergebotgithub/bazel_bep.go, bazelCommandMatchesRoute):
#   staging push   LEGION_BASE_KIND=merged-range REGISTRY_MODE=merged-range, base = the parent of the
#                  staging branch's first commit that main does not hold
#   pull request   LEGION_BASE_KIND=pull-request REGISTRY_MODE=head, base = merge base of head and base
# and COMMIT_SHA, the commit tested, in the build metadata. Bazel's exit 4 (no test) passes.
set -uo pipefail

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
echo "event=$EVENT head=$head base=$base kind=$kind"

bazel test //... \
	--build_event_json_file=bep.json \
	--build_metadata=COMMIT_SHA="$head" \
	--repo_env=LEGION_BASE_SHA="$base" \
	--repo_env=LEGION_BASE_KIND="$kind" \
	--repo_env=REGISTRY_MODE="$mode" \
	--repo_env=REGISTRY_BASE_SHA="$base" \
	--repo_env=REGISTRY_HEAD_SHA="$head" \
	--test_output=errors
code=$?
if [ "$code" -eq 4 ]; then
	echo "no test to run: pass"
	code=0
fi
exit "$code"
