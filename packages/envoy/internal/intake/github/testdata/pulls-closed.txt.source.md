Captured: a real answer of GitHub's REST API to the pod's GitHub App, on cybermonklabs/legion, a public repository.

# pulls-closed.txt

- Command: `gh api -i 'repos/cybermonklabs/legion/pulls?state=closed&sort=updated&direction=desc&per_page=10'`
- Time: 2026-12-07T12:04:45Z (`date -u +%FT%TZ` just before the call).
- `per_page=10`: the plan's command names `per_page=100`, whose answer was 1.68 MB once redacted (a capture at 2026-12-07T11:20:47Z, replaced by this one); ten pull requests keep the same shape, a full page with a real `Link`, at a tenth of the size.
- What it holds: `HTTP/1.1 200 OK` and the first page of the closed pull requests, most recently updated first, 10 of them (9 merged, `merged_at` set, and 1 closed unmerged, `merged_at` null; one comes from a fork, so its `head.repo` is the fork's), with
  `Link: <https://api.github.com/repositories/1146927990/pulls?state=closed&sort=updated&direction=desc&per_page=10&page=2>; rel="next", <https://api.github.com/repositories/1146927990/pulls?state=closed&sort=updated&direction=desc&per_page=10&page=686>; rel="last"`.
  The rate-limit headers are whole.
- Form: gh's own output, as head-open-check-runs.txt.source.md says: the header block byte for byte, the body written back with `jq -c` after the redactions below, every other byte as GitHub sent it.

## Redactions

- R1, issue keys: 24 occurrences, of 10 distinct keys (8 of the occurrences written in lower case), in `title`, `head.ref`, `head.label`, `base.ref` and `base.label`, by the rule pulls-open.txt.source.md gives; the numbers are shared by every capture of this directory.
- R2, the fork's owner: 68 occurrences of the fork owner's login, in any letter case, became `example-fork-org`, by the rule pulls-open.txt.source.md gives.
- R3, the bodies: each of the 10 pull requests' `body` (none was null) became the string `[removed from this fixture: a pull request body names private infrastructure; see the .source.md beside this file]`, for the reason pulls-open.txt.source.md gives.
- Fields checked: every string field of each of the 10 pull requests, the free-text ones as pulls-open.txt.source.md lists them (`title`, `body`, `head.ref`, `base.ref`, `head.label`, `base.label`, each label's `name` and `description`, `milestone` and `auto_merge`, both null in all 10, `requested_teams`, empty, and the two repositories' `description`, `homepage` and `topics`), every login and every URL, for a private repository, bucket, cloud project, host, account or Dispatch key of the deployment (dispatch://INFRA-8421/comment/432634de-7f0b-44f7-acdb-ddd40b75d5f5). Only issue keys (R1) and the fork owner's login (R2) were found outside the bodies; after R1 and R2 no field names any of these, and the scan pulls-open.txt.source.md names finds none in this file.
- Nothing else was changed.
