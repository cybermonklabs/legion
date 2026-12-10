Not captured: GitHub's own payload example for the `merge_group` event, action `checks_requested`, as octokit/webhooks records it at a pinned commit, scrubbed for the load corpus.

# merge_group-checks_requested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/merge_group/checks_requested.payload.json
- Time: 2026-12-07T12:06:19Z (`date -u +%FT%TZ` just before `curl -fsSL 'https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/merge_group/checks_requested.payload.json'`, which wrote the raw body).
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, octokit/webhooks' `main` as `gh api repos/octokit/webhooks/commits/main --jq .sha` read it once, between 2026-12-07T12:05:32Z and 2026-12-07T12:05:45Z.
- File name: `checks_requested.payload.json`, from the listing `gh api 'repos/octokit/webhooks/contents/payload-examples/api.github.com/merge_group?ref=aa80c24a3f55354465b8b1438d33dd5602956d0d' --jq '.[].name'` at 2026-12-07T12:05:45Z. It is the directory's one file for this pair.
- Scrub: `packages/envoy/scripts/scrub-github-fixture < raw.json > merge_group-checks_requested.json`, `raw.json` being the body `curl` wrote, with the script whose sha256 was `ef1cf53a6a0dc8bf7ea42165967294b344cd0944b05b6795538f1385992ec9fd`, under jq 1.7. Exit 0, nothing on standard error.
- sha256 of the raw body: `aad36521fd4aaa2398dd87a06ec1b4aca49b4be9d52ece82a91d104f50204874`
- sha256 of this file: `fb90a772fa0fa3c141229d6c7d851fa7b2971ab6d30b39006347a9bdb6a5eb8f`

## Redactions

The scrub's alone: every URL's and git address's host is `example.invalid`; 2 logins are `scrubbed-login-1` to `scrubbed-login-2`, in every place a login stands as a word of its own; each email is `<its login>@example.invalid`; the 4 distinct numbers under an `id` or `*_id` key are `1000001` onward and the 3 node ids `SCRUBBED_NODE_ID_1` onward. Every other value is the example's, numbers inside URLs and texts and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
