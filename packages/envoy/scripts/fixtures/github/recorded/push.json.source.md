Not captured: GitHub's own payload example for the `push` event (a push has no `action`), as octokit/webhooks records it at a pinned commit, scrubbed for the load corpus.

# push.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/push/payload.json
- Time: 2026-12-07T12:06:22Z (`date -u +%FT%TZ` just before `curl -fsSL 'https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/push/payload.json'`, which wrote the raw body).
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, octokit/webhooks' `main` as `gh api repos/octokit/webhooks/commits/main --jq .sha` read it once, between 2026-12-07T12:05:32Z and 2026-12-07T12:05:45Z.
- File name: `payload.json`, from the listing `gh api 'repos/octokit/webhooks/contents/payload-examples/api.github.com/push?ref=aa80c24a3f55354465b8b1438d33dd5602956d0d' --jq '.[].name'` at 2026-12-07T12:05:45Z. It is the directory's file for this pair by name; the directory also holds `1.payload.json`, `with-installation.payload.json`, `with-new-branch.payload.json`, `with-no-username-committer.payload.json`, `with-organization.payload.json`, not used.
- Scrub: `packages/envoy/scripts/scrub-github-fixture < raw.json > push.json`, `raw.json` being the body `curl` wrote, with the script whose sha256 was `ef1cf53a6a0dc8bf7ea42165967294b344cd0944b05b6795538f1385992ec9fd`, under jq 1.7. Exit 0, nothing on standard error.
- sha256 of the raw body: `909b4665b3d1ee7c6c0430f0d4d25167169954e57bfb0c80c9f70152b5fed288`
- sha256 of this file: `ec077a8be81c2f7bb1fd2d5587400f4dd21c4a4d4ee293dc4d4b25a950fe866b`

## Redactions

The scrub's alone: every URL's and git address's host is `example.invalid`; 1 login is `scrubbed-login-1`, in every place a login stands as a word of its own; each email is `<its login>@example.invalid`; the 2 distinct numbers under an `id` or `*_id` key are `1000001` onward and the 2 node ids `SCRUBBED_NODE_ID_1` onward. Every other value is the example's, numbers inside URLs and texts and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
