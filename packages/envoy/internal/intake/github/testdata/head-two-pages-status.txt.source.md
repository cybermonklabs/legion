Captured: a real answer of GitHub's REST API to the pod's GitHub App, on a public head of cybermonklabs/legion.

# head-two-pages-status.txt

- Command: `gh api -i 'repos/cybermonklabs/legion/commits/8aef1e2f9b9ff40615df2ab3e08c6da8276f681f/status?per_page=100'`
- Time: 2026-12-07T11:20:45Z (`date -u +%FT%TZ` just before the call).
- The head: the two-page head of head-two-pages-check-runs-page-1.txt (cybermonklabs/legion#7474, merged).
- What it holds: `HTTP/1.1 200 OK`, the combined status of a head with no commit status: `"state":"pending"`, `"total_count":0`, `"statuses":[]`.
- Form: gh's own output, byte for byte (status line `\n`, header lines `\r\n`, an empty `\r\n` line, the body with no newline at its end).
- No public head of cybermonklabs/legion holds a commit status; head-open-status.txt.source.md gives the reads that found none.

## Redactions

None: the file is gh's output byte for byte.
