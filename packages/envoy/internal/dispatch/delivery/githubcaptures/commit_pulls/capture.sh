#!/usr/bin/env bash
# packages/envoy/internal/dispatch/delivery/githubcaptures/commit_pulls/capture.sh
#
# Captures, from GitHub's REST API, the answers the tests of a commit's pull requests
# (delivery's fetchCommitPullPayloads), of the check-result retention's default-branch reads
# (delivery/retention_branch.go) and of the retention pass itself (api/results_retention.go)
# serve from their stand-in GitHub. Each file holds one answer as `gh api -i` prints it: the
# status line, the headers, a blank line and the body. githubcaptures.Capture reads it and
# githubcaptures.Answer.Serve answers with its status, its `Link`, `Content-Type` and
# `X-Ratelimit-*` headers and its body.
#
# Run it from this directory with a gh signed in to an account that reads cybermonklabs/legion,
# which is public. Every request is a GET. Captured on 2026-12-02:
#
#   merged.http          the pull requests of 655c3613a8b6, the squash commit of #6358 on main:
#                        one pull request, merged.
#   none.http            the pull requests of 044d78a547e3, the head of the branch `272`, which
#                        no pull request was opened from: an empty list.
#   paged-1.http         the first page, one pull request a page, of the pull requests of
#   paged-2.http         c0fb89bbc027, the head of a branch stacked on another's, which GitHub
#                        names seven pull requests for; paged-1's Link header names the next
#                        page.
#   unknown-422.http     GitHub's 422 for a commit the repository does not hold.
#   repository.http      the repository, whose default_branch is main.
#   ref-main.http        main's tip, read as githubapp.Client.Branch reads it
#                        (git/ref/heads/main).
#   compare-identical.http, compare-behind.http, compare-diverged.http
#                        the comparison githubapp.Client.CommitOnBranch asks for, of main's tip
#                        with itself, with 655c3613a8b6 (an older commit of main) and with
#                        044d78a547e3 (the head of `272`).
#
# The bodies are cut to what a reader decodes where they are large and nothing reads the rest:
# the repository's to its name, its id and its default branch, and each comparison's to its
# status and counts. In every string of every other body, an issue key of a deployment's Dispatch
# becomes ACME-<n>, keeping its number, and a tailnet host name becomes <name>.<tailnet>.ts.net,
# since this repository is public (AGENTS.md, "Conventions"). LEGION-<n> keys stay.
set -euo pipefail

readonly repo=cybermonklabs/legion
readonly merged=655c3613a8b6a39dd1d8d6277e9902979b6af3e1
readonly none=044d78a547e372dda26165a115bbe68ae2475eca
readonly stacked=c0fb89bbc027f22bbbed4ec0d0ce6f9b8d28ee51
readonly unknown=0000000000000000000000000000000000000001

# keys rewrites every key of a deployment's Dispatch in a JSON document's strings to ACME-<n>.
readonly keys='
  def rekey: gsub("(?<k>\\b(?!LEGION-)[A-Z][A-Z0-9]+)-(?<n>[0-9]+)\\b"; "ACME-\(.n)")
    | gsub("[A-Za-z0-9-]+\\.tail[0-9a-f]+\\.ts\\.net"; "<name>.<tailnet>.ts.net");
  walk(if type == "string" then rekey else . end)'

# capture writes the answer of GET path to file through filter, the headers untouched. gh exits
# non-zero on a status that is not 2xx, which a capture of GitHub's 422 is, so its status is read
# from the answer's own status line.
capture() {
  local path=$1 file=$2 filter=$3 answer
  answer=$(gh api -i "$path" 2>/dev/null || true)
  [[ $answer == HTTP/* ]] || { echo "capture.sh: GET $path answered no HTTP status line" >&2; exit 1; }
  {
    sed -n '1,/^\r\{0,1\}$/p' <<<"$answer"
    sed '1,/^\r\{0,1\}$/d' <<<"$answer" | jq -c "$filter"
  } >"$file"
}

capture "repos/$repo/commits/$merged/pulls?per_page=100" merged.http "$keys"
capture "repos/$repo/commits/$none/pulls?per_page=100" none.http "$keys"
capture "repos/$repo/commits/$stacked/pulls?per_page=1&page=1" paged-1.http "$keys"
capture "repos/$repo/commits/$stacked/pulls?per_page=1&page=2" paged-2.http "$keys"
capture "repos/$repo/commits/$unknown/pulls" unknown-422.http "$keys"
capture "repos/$repo" repository.http '{id, name, full_name, default_branch}'
capture "repos/$repo/git/ref/heads/main" ref-main.http '.'
tip=$(sed '1,/^\r\{0,1\}$/d' ref-main.http | jq -r .object.sha)
readonly comparison='{status, ahead_by, behind_by, total_commits}'
capture "repos/$repo/compare/$tip...$tip?per_page=1&page=2" compare-identical.http "$comparison"
capture "repos/$repo/compare/$tip...$merged?per_page=1&page=2" compare-behind.http "$comparison"
capture "repos/$repo/compare/$tip...$none?per_page=1&page=2" compare-diverged.http "$comparison"
