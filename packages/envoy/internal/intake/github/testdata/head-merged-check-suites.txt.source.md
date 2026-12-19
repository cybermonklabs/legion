Captured: a real answer of GitHub's REST API to the pod's GitHub App, on a public head of cybermonklabs/legion.

# head-merged-check-suites.txt

- Command: `gh api -i 'repos/cybermonklabs/legion/commits/1fd857bf3fa19f73c0aa61a2ac7b0a46a3c0294b/check-suites?per_page=100'`
- Time: 2026-12-07T11:20:40Z (`date -u +%FT%TZ` just before the call).
- The head: the merged head of head-merged-check-runs.txt (cybermonklabs/legion#5874).
- What it holds: `HTTP/1.1 200 OK`, `total_count` 20 and 20 check suites (apps `github-actions`, `github-advanced-security`, `legion-implementer` and `legion-reviewer`; 2 completed and cancelled, 8 completed and skipped, 6 completed and successful, 4 queued). No `Link` header: one page.
- Form: gh's own output, as head-open-check-runs.txt.source.md says (the body written back with `jq -c`).

## Redactions

- R1, issue keys: 40 occurrences, of 1 distinct key (`ACME-2`, so this head's branch is `legion/ACME-2`), in `check_suites[].head_branch` and `check_suites[].head_commit.message`, by the rule head-open-check-runs.txt.source.md gives; the numbers are shared by every capture of this directory.
- Nothing else was changed.
