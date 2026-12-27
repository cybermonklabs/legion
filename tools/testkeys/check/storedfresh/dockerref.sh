#!/usr/bin/env bash
# Starts the executed reference of the rows in docker.tsv: one run of test-target.yaml for each
# commit, with the targets of docker.tsv. Prints `<commit> <run id>` for each run it starts.
#
#   dockerref.sh <commit>...
#
# It takes at most three commits a call, so that the hosted runners stay free for others. Give each
# line it prints to dockerref.py when that run has completed. A run in which a test failed ends as a
# failure and is still a reference.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
(($# > 0 && $# <= 3)) || { echo "usage: dockerref.sh <commit>... (one to three)" >&2; exit 64; }
mapfile -t labels < <(grep -v '^#' "$here/docker.tsv" | cut -f3)
for commit in "$@"; do
	[[ $commit =~ ^[0-9a-f]{40}$ ]] || { echo "'$commit' is no full commit hash" >&2; exit 64; }
	for label in "${labels[@]}"; do
		awk -F'\t' -v l="$label" '{n = split($3, t, " "); for (i = 1; i <= n; i++) if (t[i] == l) f = 1} END {exit !f}' \
			"$here/labels/$commit.labels.tsv" || { echo "$commit has no target $label" >&2; exit 65; }
	done
done
for commit in "$@"; do
	# The command prints the address of the run it made.
	url=$(gh workflow run test-target.yaml --repo cybermonklabs/legion --ref main \
		-f "request_id=storedfresh-docker-${commit:0:12}" -f "tested_sha=$commit" -f "labels=${labels[*]}" \
		-f evidence=target-exit)
	[[ $url =~ /runs/([0-9]+)$ ]] || { echo "the run of $commit started, and its id is not in: $url" >&2; exit 70; }
	echo "$commit ${BASH_REMATCH[1]}"
done
