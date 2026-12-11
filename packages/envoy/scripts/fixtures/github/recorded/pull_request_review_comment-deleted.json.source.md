Not captured: GitHub's own payload example for the `pull_request_review_comment` event, action `deleted`, as octokit/webhooks records it at a pinned commit, scrubbed for the load corpus.

# pull_request_review_comment-deleted.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request_review_comment/deleted.payload.json
- Time: 2026-12-09T21:04:56Z (`date -u +%FT%TZ` just before `curl -fsSL 'https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request_review_comment/deleted.payload.json'`, which wrote the raw body).
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, octokit/webhooks' `main` as `gh api repos/octokit/webhooks/commits/main --jq .sha` read it at 2026-12-09T21:02:52Z, the commit every other recorded payload here names.
- File name: `deleted.payload.json`, from the listing `gh api 'repos/octokit/webhooks/contents/payload-examples/api.github.com/pull_request_review_comment?ref=aa80c24a3f55354465b8b1438d33dd5602956d0d' --jq '.[].name'` at 2026-12-09T21:04:56Z. It is the directory's file for this pair by name.
- Scrub: `packages/envoy/scripts/scrub-github-fixture < raw.json > pull_request_review_comment-deleted.json`, `raw.json` being the body `curl` wrote, with the script whose sha256 was `ef1cf53a6a0dc8bf7ea42165967294b344cd0944b05b6795538f1385992ec9fd`, under jaq 3.1.1 installed as `jq` (from the same raw body it writes `pull_request-opened.json` byte for byte as its note records it under jq 1.7). Exit 0, nothing on standard error.
- sha256 of the raw body: `df6d4c3782435492cdd2f09cc48069303a680151908645195ea8af1de3304246`
- sha256 of this file: `d47a5dd5627e2f53b5a32473903036d4b5f56bf278fd1d1508ba0aa1e17ac40d`

## Redactions

Scrubbed under the corrected scrub rule, from the raw body whose sha256 is above, by `packages/envoy/scripts/scrub-github-fixture` at INFRA-8775's checkpoint `15edc0b64d4b0b30e03520a14f30e467fe5c3d50` (the script's sha256 `4ae62fe523a6dc761b815869c448ac7c1b3375650d403722dadf1b9daa1e194f`), run from the repository root at `2026-12-11T16:10:55Z` under jaq 3.1.1 installed as `jq`; exit 0, nothing on standard error. The Scrub line above records this body's first scrub, under the earlier rule; its output and digest are kept only as history in the linked campaign's archives. Counted from the output: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 8 numeric ids (`1000001` to `1000008`), 6 node ids; ids mapped inside 15 string fields (`avatar_url`, `href`, `html_url`, `url`); hosts in 272 fields; no email addresses. Every other JSON value is the source's, as `packages/envoy/scripts/README.md` ("scrub-github-fixture") gives the rule: numbers that are not ids and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
