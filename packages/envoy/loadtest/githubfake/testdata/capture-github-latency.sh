#!/usr/bin/env bash
# capture-github-latency.sh: GitHub's time for the reads the load test's GitHub fake answers, as
# the fake's sample holds it, written to standard output. The sample is githubfake/github-latency.json,
# beside the code that embeds it; from the repository root:
#
#   capture-github-latency.sh <source> <raw-dir> > packages/envoy/loadtest/githubfake/github-latency.json
#
# <source> names the class of machine the reads ran from, never its host name: the fixture is
# public, and the path from that machine to GitHub is not the path of a load Job. <raw-dir> is an
# empty or new directory that keeps each answer's body and the timing curl wrote for it.
#
# It reads public cybermonklabs/legion: the 200 pull request heads GitHub last updated, the check
# runs of each (one page of 100, the read the results route makes), and the first 50 of them for
# each of the other reads the fake has a sample for: the pull requests of a commit, the repository,
# a comparison page in the form Dispatch reads (page 2 of one commit) and a pull request. That is
# 402 requests: the two pages of the pull request list and the 400 timed reads.
#
# The token is GITHUB_TOKEN when it is set, else `gh auth token`. It reaches curl on standard
# input (-H @-), so no process's arguments hold it.
set -euo pipefail

if [[ $# -ne 2 || -z "$1" || -z "$2" ]]; then
    echo "usage: capture-github-latency.sh <source> <raw-dir> > packages/envoy/loadtest/githubfake/github-latency.json" >&2
    exit 2
fi
source_class="$1"
raw="$2"
mkdir -p "$raw"
if [[ -n "$(ls -A "$raw")" ]]; then
    echo "capture-github-latency.sh: $raw is not empty" >&2
    exit 2
fi

token="${GITHUB_TOKEN:-}"
if [[ -z "$token" ]]; then
    token="$(gh auth token)"
fi

api=https://api.github.com
repo=cybermonklabs/legion
captured_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

# get <path> <body file>: one GET of the API path, its body written to the file, and the curl
# timing line "status time_starttransfer time_total bytes" on standard output.
get() {
    printf 'Authorization: Bearer %s\n' "$token" |
        curl -sS -o "$2" -H @- -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' \
            -w '%{http_code} %{time_starttransfer} %{time_total} %{size_download}\n' "$api/$1"
}

for page in 1 2; do
    listing="$raw/pulls-page-$page.json"
    status="$(get "repos/$repo/pulls?state=all&per_page=100&sort=updated&direction=desc&page=$page" "$listing")"
    if [[ "${status%% *}" != 200 ]]; then
        echo "capture-github-latency.sh: the pull request list page $page answered $status" >&2
        exit 1
    fi
    jq -r '.[] | "\(.number) \(.head.sha)"' "$listing" >> "$raw/heads.txt"
done
mapfile -t heads < <(head -n 200 "$raw/heads.txt")
if [[ ${#heads[@]} -ne 200 ]]; then
    echo "capture-github-latency.sh: the pull request list named ${#heads[@]} heads, not 200" >&2
    exit 1
fi

# timed <endpoint> <path> <name>: one timed read, appended to reads.jsonl as its fixture entry; a
# check-runs read also records how many check runs GitHub says the head has.
timed() {
    local body="$raw/$3.json" line status starttransfer total bytes count
    line="$(get "$2" "$body")"
    printf '%s\n' "$line" >> "$raw/timings.txt"
    read -r status starttransfer total bytes <<< "$line"
    if [[ "$1" == check_runs ]]; then
        count="$(jq -e '.total_count' "$body")"
        jq -nc --arg endpoint "$1" --argjson status "$status" --argjson starttransfer "$starttransfer" \
            --argjson total "$total" --argjson bytes "$bytes" --argjson count "$count" \
            '{endpoint: $endpoint, status: $status, time_starttransfer: $starttransfer, time_total: $total, bytes: $bytes, check_runs: $count}'
    else
        jq -nc --arg endpoint "$1" --argjson status "$status" --argjson starttransfer "$starttransfer" \
            --argjson total "$total" --argjson bytes "$bytes" \
            '{endpoint: $endpoint, status: $status, time_starttransfer: $starttransfer, time_total: $total, bytes: $bytes}'
    fi >> "$raw/reads.jsonl"
}

for i in "${!heads[@]}"; do
    read -r number sha <<< "${heads[$i]}"
    timed check_runs "repos/$repo/commits/$sha/check-runs?per_page=100" "check-runs-$i"
    if ((i < 50)); then
        timed commit_pulls "repos/$repo/commits/$sha/pulls" "commit-pulls-$i"
        timed repository "repos/$repo" "repository-$i"
        timed compare "repos/$repo/compare/main...$sha?per_page=1&page=2" "compare-$i"
        timed pull_request "repos/$repo/pulls/$number" "pull-request-$i"
    fi
done

jq -s --arg captured_at "$captured_at" --arg source "$source_class" --arg repository "$repo" \
    --arg command "testdata/capture-github-latency.sh <source> <raw-dir>" \
    '{captured_at: $captured_at, source: $source, repository: $repository, command: $command, reads: .}' \
    "$raw/reads.jsonl"
