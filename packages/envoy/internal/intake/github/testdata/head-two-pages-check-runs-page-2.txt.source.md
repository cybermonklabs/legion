Captured: a real answer of GitHub's REST API to the pod's GitHub App, on a public head of cybermonklabs/legion.

# head-two-pages-check-runs-page-2.txt

- Command: `gh api -i 'repos/cybermonklabs/legion/commits/8aef1e2f9b9ff40615df2ab3e08c6da8276f681f/check-runs?filter=all&per_page=100&page=2'`
- Time: 2026-12-07T11:20:43Z (`date -u +%FT%TZ` just before the call), one second after page 1.
- The head: the two-page head of head-two-pages-check-runs-page-1.txt (cybermonklabs/legion#7474, merged).
- What it holds: `HTTP/1.1 200 OK`, `total_count` 115 and the last 15 check runs (3 completed and skipped, 12 completed and successful), and the header
  `Link: <https://api.github.com/repositories/1146927990/commits/8aef1e2f9b9ff40615df2ab3e08c6da8276f681f/check-runs?filter=all&per_page=100&page=1>; rel="prev", <https://api.github.com/repositories/1146927990/commits/8aef1e2f9b9ff40615df2ab3e08c6da8276f681f/check-runs?filter=all&per_page=100&page=1>; rel="first"`:
  no `rel="next"`, so this is the last page. The two pages hold 115 runs between them, as `total_count` says.
- Form: gh's own output, as head-open-check-runs.txt.source.md says (the body written back with `jq -c`).

## Redactions

- R1, issue keys: 1 occurrence, of 1 distinct key (`ACME-3`), in the `output.summary` of the `merge-window` check run, by the rule head-open-check-runs.txt.source.md gives; the numbers are shared by every capture of this directory.
- Nothing else was changed.
