Captured: a real answer of GitHub's REST API to the pod's GitHub App, on a public head of cybermonklabs/legion.

# head-merged-check-runs.txt

- Command: `gh api -i 'repos/cybermonklabs/legion/commits/1fd857bf3fa19f73c0aa61a2ac7b0a46a3c0294b/check-runs?filter=all&per_page=100'`
- Time: 2026-12-07T11:20:39Z (`date -u +%FT%TZ` just before the call).
- The head: 1fd857bf3fa19f73c0aa61a2ac7b0a46a3c0294b, the head of cybermonklabs/legion#5874, merged at 2026-11-29T09:20:38Z (`gh api graphql` read of its `state`, `mergedAt` and `headRefOid` at 2026-12-07T11:52:08Z). It was chosen from the merged pull requests the query in head-open-check-runs.txt.source.md listed; its 78 check runs fit one page.
- What it holds: `HTTP/1.1 200 OK`, `total_count` 78 and 78 check runs (55 completed and skipped, 21 completed and successful, 2 queued). Each run's `pull_requests` is empty: GitHub lists no pull request on a head whose pull request has merged. No `Link` header: one page.
- Form: gh's own output, byte for byte (status line `\n`, header lines `\r\n`, an empty `\r\n` line, the body with no newline at its end).

## Redactions

None: the file is gh's output byte for byte (it names no issue key).
