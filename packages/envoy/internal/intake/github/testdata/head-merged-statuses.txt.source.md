Captured: a real answer of GitHub's REST API to the pod's GitHub App, on a public head of cybermonklabs/legion.

# head-merged-statuses.txt

- Command: `gh api -i 'repos/cybermonklabs/legion/commits/1fd857bf3fa19f73c0aa61a2ac7b0a46a3c0294b/statuses?per_page=100'`
- Time: 2026-12-07T11:20:41Z (`date -u +%FT%TZ` just before the call).
- The head: the merged head of head-merged-check-runs.txt (cybermonklabs/legion#5874).
- What it holds: `HTTP/1.1 200 OK` and the body `[]`. No `Link` header.
- Form: gh's own output, byte for byte (status line `\n`, header lines `\r\n`, an empty `\r\n` line, the body with no newline at its end).
- No public head of cybermonklabs/legion holds a commit status; head-open-status.txt.source.md gives the reads that found none.

## Redactions

None: the file is gh's output byte for byte.
