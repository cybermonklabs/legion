Not captured: GitHub's own payload example for the `check_suite` event, action `completed`, as octokit/webhooks records it at a pinned commit, scrubbed for the load corpus.

# check_suite-completed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_suite/completed.payload.json
- Time: 2026-12-07T12:06:18Z (`date -u +%FT%TZ` just before `curl -fsSL 'https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_suite/completed.payload.json'`, which wrote the raw body).
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, octokit/webhooks' `main` as `gh api repos/octokit/webhooks/commits/main --jq .sha` read it once, between 2026-12-07T12:05:32Z and 2026-12-07T12:05:45Z.
- File name: `completed.payload.json`, from the listing `gh api 'repos/octokit/webhooks/contents/payload-examples/api.github.com/check_suite?ref=aa80c24a3f55354465b8b1438d33dd5602956d0d' --jq '.[].name'` at 2026-12-07T12:05:45Z. It is the directory's file for this pair by name; the directory also holds `completed.1.payload.json`, `completed.with-organization.payload.json`, not used.
- Scrub: `packages/envoy/scripts/scrub-github-fixture < raw.json > check_suite-completed.json`, `raw.json` being the body `curl` wrote, with the script whose sha256 was `ef1cf53a6a0dc8bf7ea42165967294b344cd0944b05b6795538f1385992ec9fd`, under jq 1.7. Exit 0, nothing on standard error.
- sha256 of the raw body: `d5b668706ebe781379d7357a477b226b389d151218e864536970a80d24274703`
- sha256 of this file: `cea4524b277483ad5bd8a0ef04c9de1752b475e452072b8c600d3ab6bc348e9e`

## Redactions

The scrub's alone: every URL's and git address's host is `example.invalid`; 2 logins are `scrubbed-login-1` to `scrubbed-login-2`, in every place a login stands as a word of its own; each email is `<its login>@example.invalid`; the 6 distinct numbers under an `id` or `*_id` key are `1000001` onward and the 5 node ids `SCRUBBED_NODE_ID_1` onward. Every other value is the example's, numbers inside URLs and texts and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
