Not captured: GitHub's own payload example for the `issues` event, action `unlabeled`, as octokit/webhooks records it at a pinned commit, scrubbed for the load corpus.

# issues-unlabeled.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/unlabeled.payload.json
- Time: 2026-12-09T21:04:46Z (`date -u +%FT%TZ` just before `curl -fsSL 'https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/unlabeled.payload.json'`, which wrote the raw body).
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, octokit/webhooks' `main` as `gh api repos/octokit/webhooks/commits/main --jq .sha` read it at 2026-12-09T21:02:52Z, the commit every other recorded payload here names.
- File name: `unlabeled.payload.json`, from the listing `gh api 'repos/octokit/webhooks/contents/payload-examples/api.github.com/issues?ref=aa80c24a3f55354465b8b1438d33dd5602956d0d' --jq '.[].name'` at 2026-12-09T21:04:46Z. It is the directory's file for this pair by name; the directory also holds `unlabeled.with-organization.payload.json`, not used.
- Scrub: `packages/envoy/scripts/scrub-github-fixture < raw.json > issues-unlabeled.json`, `raw.json` being the body `curl` wrote, with the script whose sha256 was `ef1cf53a6a0dc8bf7ea42165967294b344cd0944b05b6795538f1385992ec9fd`, under jaq 3.1.1 installed as `jq` (from the same raw body it writes `pull_request-opened.json` byte for byte as its note records it under jq 1.7). Exit 0, nothing on standard error.
- sha256 of the raw body: `4ad6f55fecb858ed8df3ad1cf63503922fc867f7069d89b6ba7a5bc6dc17aa7c`
- sha256 of this file: `d5db096b61b848b2422a697dce1e7fb8161f8097125c09d0e52e3d8f39bd84b0`

## Redactions

The scrub's alone: every URL's and git address's host is `example.invalid`; 1 login is `scrubbed-login-1`, in every place a login stands as a word of its own; each email is `<its login>@example.invalid`; the 4 distinct numbers under an `id` or `*_id` key are `1000001` onward and the 4 node ids `SCRUBBED_NODE_ID_1` onward. Every other value is the example's, numbers inside URLs and texts and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
