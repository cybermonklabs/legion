Not captured: GitHub's own payload example for the `workflow_run` event, action `requested`, as octokit/webhooks records it at a pinned commit, scrubbed for the load corpus.

# workflow_run-requested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_run/requested.payload.json
- Time: 2026-12-07T12:06:22Z (`date -u +%FT%TZ` just before `curl -fsSL 'https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_run/requested.payload.json'`, which wrote the raw body).
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, octokit/webhooks' `main` as `gh api repos/octokit/webhooks/commits/main --jq .sha` read it once, between 2026-12-07T12:05:32Z and 2026-12-07T12:05:45Z.
- File name: `requested.payload.json`, from the listing `gh api 'repos/octokit/webhooks/contents/payload-examples/api.github.com/workflow_run?ref=aa80c24a3f55354465b8b1438d33dd5602956d0d' --jq '.[].name'` at 2026-12-07T12:05:45Z. It is the directory's file for this pair by name; the directory also holds `requested.with-conclusion.payload.json`, not used.
- Scrub: `packages/envoy/scripts/scrub-github-fixture < raw.json > workflow_run-requested.json`, `raw.json` being the body `curl` wrote, with the script whose sha256 was `ef1cf53a6a0dc8bf7ea42165967294b344cd0944b05b6795538f1385992ec9fd`, under jq 1.7. Exit 0, nothing on standard error.
- sha256 of the raw body: `7c138d81024bf83c6b15ef76fad884ec8d577e3e94be282d9a84b4c599b0871d`
- sha256 of this file: `d6a958e70c751a44f2b7b583a9d7544536f3c23bf18659ea8b21b637371e5de3`

## Redactions

The scrub's alone: every URL's and git address's host is `example.invalid`; 4 logins are `scrubbed-login-1` to `scrubbed-login-4`, in every place a login stands as a word of its own; each email is `<its login>@example.invalid`; the 6 distinct numbers under an `id` or `*_id` key are `1000001` onward and the 6 node ids `SCRUBBED_NODE_ID_1` onward. Every other value is the example's, numbers inside URLs and texts and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
