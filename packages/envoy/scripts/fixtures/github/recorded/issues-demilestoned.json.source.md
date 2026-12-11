Not captured: GitHub's own payload example for the `issues` event, action `demilestoned`, as octokit/webhooks records it at a pinned commit, scrubbed for the load corpus.

# issues-demilestoned.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/demilestoned.payload.json
- Time: 2026-12-09T21:04:40Z (`date -u +%FT%TZ` just before `curl -fsSL 'https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/demilestoned.payload.json'`, which wrote the raw body).
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, octokit/webhooks' `main` as `gh api repos/octokit/webhooks/commits/main --jq .sha` read it at 2026-12-09T21:02:52Z, the commit every other recorded payload here names.
- File name: `demilestoned.payload.json`, from the listing `gh api 'repos/octokit/webhooks/contents/payload-examples/api.github.com/issues?ref=aa80c24a3f55354465b8b1438d33dd5602956d0d' --jq '.[].name'` at 2026-12-09T21:04:40Z. It is the directory's file for this pair by name; the directory also holds `demilestoned.with-organization.payload.json`, not used.
- Scrub: `packages/envoy/scripts/scrub-github-fixture < raw.json > issues-demilestoned.json`, `raw.json` being the body `curl` wrote, with the script whose sha256 was `ef1cf53a6a0dc8bf7ea42165967294b344cd0944b05b6795538f1385992ec9fd`, under jaq 3.1.1 installed as `jq` (from the same raw body it writes `pull_request-opened.json` byte for byte as its note records it under jq 1.7). Exit 0, nothing on standard error.
- sha256 of the raw body: `0346704dea941c884cd216abfaa1e2f42833b74595a40ae50cb23740a88d1dd2`
- sha256 of this file: `e373b82f83caf407b6ca9604bee20534fd51a0f8e90d3bfe59a7d34734b85180`

## Redactions

Scrubbed under the corrected scrub rule, from the raw body whose sha256 is above, by `packages/envoy/scripts/scrub-github-fixture` at INFRA-8775's checkpoint `15edc0b64d4b0b30e03520a14f30e467fe5c3d50` (the script's sha256 `4ae62fe523a6dc761b815869c448ac7c1b3375650d403722dadf1b9daa1e194f`), run from the repository root at `2026-12-11T16:10:43Z` under jaq 3.1.1 installed as `jq`; exit 0, nothing on standard error. The Scrub line above records this body's first scrub, under the earlier rule; its output and digest are kept only as history in the linked campaign's archives. Counted from the output: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 5 numeric ids (`1000001` to `1000005`), 5 node ids; ids mapped inside 5 string fields (`avatar_url`); hosts in 117 fields; no email addresses. Every other JSON value is the source's, as `packages/envoy/scripts/README.md` ("scrub-github-fixture") gives the rule: numbers that are not ids and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
