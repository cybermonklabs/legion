Captured: a real answer of GitHub's REST API to the pod's GitHub App, on a public head of cybermonklabs/legion.

# head-two-pages-check-suites.txt

- Command: `gh api -i 'repos/cybermonklabs/legion/commits/8aef1e2f9b9ff40615df2ab3e08c6da8276f681f/check-suites?per_page=100'`
- Time: 2026-12-07T11:20:44Z (`date -u +%FT%TZ` just before the call).
- The head: the two-page head of head-two-pages-check-runs-page-1.txt (cybermonklabs/legion#7474, merged).
- What it holds: `HTTP/1.1 200 OK`, `total_count` 21 and 21 check suites (apps `github-actions`, `legion-envoy`, `legion-implementer` and `legion-reviewer`; 7 completed and skipped, 12 completed and successful, 2 queued). No `Link` header: one page.
- Form: gh's own output, as head-open-check-runs.txt.source.md says (the body written back with `jq -c`).

## Redactions

- R1, issue keys: 21 occurrences, of 1 distinct key (`ACME-3`, so this head's branch is `legion/ACME-3`), in `check_suites[].head_branch`, by the rule head-open-check-runs.txt.source.md gives; the numbers are shared by every capture of this directory.
- Nothing else was changed.
