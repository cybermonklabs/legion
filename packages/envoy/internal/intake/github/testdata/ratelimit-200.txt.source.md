Captured: a real answer of GitHub's REST API to the pod's GitHub App, on a public head of cybermonklabs/legion; it is head-open-status.txt, copied whole.

# ratelimit-200.txt

- Command: `gh api -i 'repos/cybermonklabs/legion/commits/e0144254f0243aac0805f7e5404b2f08f0af275d/status?per_page=100'` (the capture of head-open-status.txt; this file is a byte-for-byte copy of it).
- Time: 2026-12-07T11:20:38Z (`date -u +%FT%TZ` just before the call).
- What it holds: `HTTP/1.1 200 OK` with the rate-limit headers whole, as GitHub sent them and as gh prints them (gh writes each name in Go's canonical form, `X-Ratelimit-…`):
  `X-Ratelimit-Limit: 15000`, `X-Ratelimit-Remaining: 10793`, `X-Ratelimit-Reset: 1796642593`, `X-Ratelimit-Resource: core`, `X-Ratelimit-Used: 4207`; and its `Date: Mon, 07 Dec 2026 11:20:38 GMT`.
- Why this capture: a small body (the combined status of a head with none), so a test reads the headers without a large body.
- Form: gh's own output, byte for byte (status line `\n`, header lines `\r\n`, an empty `\r\n` line, the body with no newline at its end).

## Redactions

None: the file is gh's output byte for byte.
