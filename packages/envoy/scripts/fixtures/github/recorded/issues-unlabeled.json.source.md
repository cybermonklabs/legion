Not captured: GitHub's own payload example for the `issues` event, action `unlabeled`, as octokit/webhooks records it at a pinned commit, scrubbed for the load corpus.

# issues-unlabeled.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/unlabeled.payload.json
- Time: 2026-12-09T21:04:46Z (`date -u +%FT%TZ` just before `curl -fsSL 'https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/unlabeled.payload.json'`, which wrote the raw body).
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, octokit/webhooks' `main` as `gh api repos/octokit/webhooks/commits/main --jq .sha` read it at 2026-12-09T21:02:52Z, the commit every other recorded payload here names.
- File name: `unlabeled.payload.json`, from the listing `gh api 'repos/octokit/webhooks/contents/payload-examples/api.github.com/issues?ref=aa80c24a3f55354465b8b1438d33dd5602956d0d' --jq '.[].name'` at 2026-12-09T21:04:46Z. It is the directory's file for this pair by name; the directory also holds `unlabeled.with-organization.payload.json`, not used.
- Scrub: `packages/envoy/scripts/scrub-github-fixture < raw.json > issues-unlabeled.json`, `raw.json` being the body `curl` wrote, with the script whose sha256 was `ef1cf53a6a0dc8bf7ea42165967294b344cd0944b05b6795538f1385992ec9fd`, under jaq 3.1.1 installed as `jq` (from the same raw body it writes `pull_request-opened.json` byte for byte as its note records it under jq 1.7). Exit 0, nothing on standard error.
- sha256 of the raw body: `4ad6f55fecb858ed8df3ad1cf63503922fc867f7069d89b6ba7a5bc6dc17aa7c`
- sha256 of this file: `8d86b9d59057fbf5e537b0360eef09ae0bc624c6b9ddee85d0f51dee44a9280f`

## Redactions

Scrubbed under the corrected scrub rule, from the raw body whose sha256 is above, by `packages/envoy/scripts/scrub-github-fixture` as INFRA-7056's change in cybermonklabs/legion#8551 writes it on INFRA-8775's merge `ed2c0b3a1225d84ea230a69b442dff09de67dc3f` (the script's sha256 `59f7f3815f7342ecca2c486612b89ff862383b010e609c216b464d4935ce5134`), with the corpus generator of the same tree named by `WEBHOOK_CORPUS`, run from the repository root at `2026-12-13T11:16:09Z` under jq 1.7 (`/usr/bin/jq --version`: `jq-1.7`); exit 0, nothing on standard error. The Scrub line above records this body's first scrub, under the earlier rule; its output and digest are kept only as history in the linked campaign's archives. Counted from the output: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 4 numeric ids (`1000001` to `1000004`), 4 node ids; ids mapped inside 4 string fields (`avatar_url`); hosts in 99 fields; no email addresses. Every other JSON value is the source's, as `packages/envoy/scripts/README.md` ("scrub-github-fixture") gives the rule: numbers that are not ids and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
