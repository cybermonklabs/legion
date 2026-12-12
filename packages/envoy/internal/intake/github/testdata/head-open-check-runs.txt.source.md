Captured: a real answer of GitHub's REST API to the pod's GitHub App, on a public head of cybermonklabs/legion.

# head-open-check-runs.txt

- Command: `gh api -i 'repos/cybermonklabs/legion/commits/e0144254f0243aac0805f7e5404b2f08f0af275d/check-runs?filter=all&per_page=100'`
- Time: 2026-12-07T11:20:36Z (`date -u +%FT%TZ` just before the call; the answer's `Date` header is in the file).
- The head: e0144254f0243aac0805f7e5404b2f08f0af275d, the head of cybermonklabs/legion#6837, a same-repository pull request that was open and not a draft (`gh api graphql` read of its `state`, `isDraft` and `headRefOid` at 2026-12-07T11:52:08Z).
- How it was chosen: `gh api graphql -f query='query{repository(owner:"cybermonklabs",name:"legion"){open:pullRequests(states:OPEN,first:100,orderBy:{field:UPDATED_AT,direction:DESC}){totalCount nodes{number isDraft headRefName headRefOid isCrossRepository updatedAt}} merged:pullRequests(states:MERGED,first:30,orderBy:{field:UPDATED_AT,direction:DESC}){nodes{number headRefOid isCrossRepository mergedAt mergeCommit{oid}}}}}'` listed the heads (its answer was written at 2026-12-07T11:17:23Z), and `gh api "repos/cybermonklabs/legion/commits/<sha>/check-runs?filter=all&per_page=1" --jq .total_count` counted the check runs of seven of them (5, 86, 105, 104, 78, 108 and 115). This head's 86 fit one page at `per_page=100`.
- What it holds: `HTTP/1.1 200 OK`, `total_count` 86 and 86 check runs (47 completed and skipped, 7 completed and successful, 32 queued), each with `pull_requests` naming #6837. No `Link` header: one page. The rate-limit headers are whole (`X-Ratelimit-Limit`, `-Remaining`, `-Reset`, `-Resource: core`, `-Used`).
- Form: gh's own output: the status line ends in `\n`, each header line in `\r\n`, then an empty `\r\n` line and the body, one line of JSON with no newline at its end. The header block is byte for byte what gh printed; the body is GitHub's JSON with the redaction below, written back with `jq -c`, whose output of the unchanged body is byte for byte the body GitHub sent (checked on every capture of this directory).

## Redactions

- R1, issue keys: 86 occurrences, of 1 distinct key, in `check_runs[].pull_requests[].head.ref`. Each issue key of a Dispatch project (a key `dispatch projects` listed at 2026-12-07T11:52:08Z, then `-` and digits, in any letter case, standing as a token of its own) became `ACME-<n>` (`acme-<n>` where it was written in lower case). The numbers <n> count the distinct keys over all fifteen captures of this directory, in the order head-open, head-merged, head-two-pages, pulls-open, pulls-closed, each file in document order and outside the pull requests' bodies, so one key is one `ACME-<n>` in every file here. This head's branch is `legion/ACME-1`. The original keys are written nowhere in this repository.
- Nothing else was changed.
