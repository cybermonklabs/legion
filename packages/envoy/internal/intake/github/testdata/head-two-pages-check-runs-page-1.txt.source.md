Captured: a real answer of GitHub's REST API to the pod's GitHub App, on a public head of cybermonklabs/legion.

# head-two-pages-check-runs-page-1.txt

- Command: `gh api -i 'repos/cybermonklabs/legion/commits/8aef1e2f9b9ff40615df2ab3e08c6da8276f681f/check-runs?filter=all&per_page=100'`
- Time: 2026-12-07T11:20:42Z (`date -u +%FT%TZ` just before the call).
- The head: 8aef1e2f9b9ff40615df2ab3e08c6da8276f681f, the head of cybermonklabs/legion#7474, merged at 2026-12-07T11:09:38Z (`gh api graphql` read at 2026-12-07T11:52:08Z), so its runs had settled when read. Of the seven heads counted (head-open-check-runs.txt.source.md), it held the most check runs: 115.
- `per_page`: 100, the value the plan's command names and the most GitHub serves; at it this head's runs take two pages. No other `per_page` was used.
- What it holds: `HTTP/1.1 200 OK`, `total_count` 115 and the first 100 check runs (48 completed and skipped, 52 completed and successful), and the header
  `Link: <https://api.github.com/repositories/1146927990/commits/8aef1e2f9b9ff40615df2ab3e08c6da8276f681f/check-runs?filter=all&per_page=100&page=2>; rel="next", <https://api.github.com/repositories/1146927990/commits/8aef1e2f9b9ff40615df2ab3e08c6da8276f681f/check-runs?filter=all&per_page=100&page=2>; rel="last"`
  (GitHub writes the next page under `repositories/<id>`, not `repos/<owner>/<name>`). Page 2 is head-two-pages-check-runs-page-2.txt.
- Form: gh's own output, as head-open-check-runs.txt.source.md says (the body written back with `jq -c`).

## Redactions

- R1, issue keys: 1 occurrence, of 1 distinct key (`ACME-3`), in the `output.summary` of the `merge-window` check run (`#7474 (P0, ACME-3; queued) is in the merge queue and lands.`), by the rule head-open-check-runs.txt.source.md gives; the numbers are shared by every capture of this directory.
- Nothing else was changed.
