Captured: a real answer of GitHub's REST API to the pod's GitHub App, on a public head of cybermonklabs/legion.

# head-open-check-suites.txt

- Command: `gh api -i 'repos/cybermonklabs/legion/commits/e0144254f0243aac0805f7e5404b2f08f0af275d/check-suites?per_page=100'`
- Time: 2026-12-07T11:20:37Z (`date -u +%FT%TZ` just before the call).
- The head: the open head of head-open-check-runs.txt (cybermonklabs/legion#6837); how it was chosen is in that file's note.
- What it holds: `HTTP/1.1 200 OK`, `total_count` 13 and 13 check suites (apps `github-actions`, `legion-envoy`, `legion-implementer` and `legion-reviewer`; 4 completed and skipped, 3 completed and successful, 6 queued). No `Link` header: one page.
- Form: gh's own output, as head-open-check-runs.txt.source.md says (status line `\n`, header lines `\r\n`, an empty `\r\n` line, the body with no newline at its end; the body written back with `jq -c`).

## Redactions

- R1, issue keys: 39 occurrences, of 1 distinct key (`ACME-1`), in `check_suites[].head_branch`, `check_suites[].pull_requests[].head.ref` and `check_suites[].head_commit.message`, by the rule head-open-check-runs.txt.source.md gives; the numbers are shared by every capture of this directory.
- Nothing else was changed.
