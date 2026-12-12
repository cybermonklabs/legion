Not captured: GitHub's own payload example for the `pull_request` event, action `ready_for_review`, as octokit/webhooks records it at a pinned commit, scrubbed for the load corpus.

# pull_request-ready_for_review.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/ready_for_review.payload.json
- Time: 2026-12-07T12:06:20Z (`date -u +%FT%TZ` just before `curl -fsSL 'https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/ready_for_review.payload.json'`, which wrote the raw body).
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, octokit/webhooks' `main` as `gh api repos/octokit/webhooks/commits/main --jq .sha` read it once, between 2026-12-07T12:05:32Z and 2026-12-07T12:05:45Z.
- File name: `ready_for_review.payload.json`, from the listing `gh api 'repos/octokit/webhooks/contents/payload-examples/api.github.com/pull_request?ref=aa80c24a3f55354465b8b1438d33dd5602956d0d' --jq '.[].name'` at 2026-12-07T12:05:45Z. It is the directory's file for this pair by name; the directory also holds `ready_for_review.with-installation.payload.json`, `ready_for_review.with-organization.payload.json`, not used.
- Scrub: `packages/envoy/scripts/scrub-github-fixture < raw.json > pull_request-ready_for_review.json`, `raw.json` being the body `curl` wrote, with the script whose sha256 was `ef1cf53a6a0dc8bf7ea42165967294b344cd0944b05b6795538f1385992ec9fd`, under jq 1.7. Exit 0, nothing on standard error.
- sha256 of the raw body: `5813ae8083eed1f8325fdffd56742e3815af2172d472204da9f67b57eb0b5407`
- sha256 of this file: `59fd936d9ed52e9e739896ee7caa9d6c1705fc995e8ebe6fcfd3bc06e0f737d2`

## Redactions

The scrub's alone: every URL's and git address's host is `example.invalid`; 2 logins are `scrubbed-login-1` to `scrubbed-login-2`, in every place a login stands as a word of its own; each email is `<its login>@example.invalid`; the 5 distinct numbers under an `id` or `*_id` key are `1000001` onward and the 4 node ids `SCRUBBED_NODE_ID_1` onward. Every other value is the example's, numbers inside URLs and texts and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
