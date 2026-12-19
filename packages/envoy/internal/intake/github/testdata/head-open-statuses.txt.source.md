Captured: a real answer of GitHub's REST API to the pod's GitHub App, on a public head of cybermonklabs/legion.

# head-open-statuses.txt

- Command: `gh api -i 'repos/cybermonklabs/legion/commits/e0144254f0243aac0805f7e5404b2f08f0af275d/statuses?per_page=100'`
- Time: 2026-12-07T11:20:38Z (`date -u +%FT%TZ` just before the call).
- The head: the open head of head-open-check-runs.txt (cybermonklabs/legion#6837).
- What it holds: `HTTP/1.1 200 OK` and the body `[]`: this head has no commit status, so the list holds no status and no `creator`. No `Link` header.
- Form: gh's own output, byte for byte (status line `\n`, header lines `\r\n`, an empty `\r\n` line, the body with no newline at its end).
- A head whose statuses hold a pending, a success and a failure of one context exists on no public head of cybermonklabs/legion; head-open-status.txt.source.md gives the reads that found none.

## Redactions

None: the file is gh's output byte for byte.
