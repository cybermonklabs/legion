Not captured: GitHub's own payload example for the `check_suite` event, action `rerequested`, as octokit/webhooks records it at a pinned commit, scrubbed for the load corpus.

# check_suite-rerequested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_suite/rerequested.payload.json
- Time: 2026-12-09T21:04:38Z (`date -u +%FT%TZ` just before `curl -fsSL 'https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_suite/rerequested.payload.json'`, which wrote the raw body).
- Commit: `aa80c24a3f55354465b8b1438d33dd5602956d0d`, octokit/webhooks' `main` as `gh api repos/octokit/webhooks/commits/main --jq .sha` read it at 2026-12-09T21:02:52Z, the commit every other recorded payload here names.
- File name: `rerequested.payload.json`, from the listing `gh api 'repos/octokit/webhooks/contents/payload-examples/api.github.com/check_suite?ref=aa80c24a3f55354465b8b1438d33dd5602956d0d' --jq '.[].name'` at 2026-12-09T21:04:37Z. It is the directory's file for this pair by name; the directory also holds `rerequested.with-organization.payload.json`, not used.
- Scrub: `packages/envoy/scripts/scrub-github-fixture < raw.json > check_suite-rerequested.json`, `raw.json` being the body `curl` wrote, with the script whose sha256 was `ef1cf53a6a0dc8bf7ea42165967294b344cd0944b05b6795538f1385992ec9fd`, under jaq 3.1.1 installed as `jq` (from the same raw body it writes `pull_request-opened.json` byte for byte as its note records it under jq 1.7). Exit 0, nothing on standard error.
- sha256 of the raw body: `ea073f821bb1b16dab364d0e34dd711e601763471fc8de1ace190d373a23fd16`
- sha256 of this file: `4db4776921fcc013d2a6ecb5731db44a67dde78e600bf3475b25eb2a510cf7de`

## Redactions

Scrubbed under the corrected scrub rule, from the raw body whose sha256 is above, by `packages/envoy/scripts/scrub-github-fixture` at INFRA-8775's checkpoint `a4c54890e2dcf0b0e22fd7207045f0060b39aa82` (the script's sha256 `dba0b2edd5290ab70cc540c3dd3a519a3ae6678a559c1f4a0771bd4889f6181b`), run from the repository root at `2026-12-11T19:58:27Z` under jaq 3.1.1 installed as `jq`; exit 0, nothing on standard error. The Scrub line above records this body's first scrub, under the earlier rule; its output and digest are kept only as history in the linked campaign's archives. Counted from the output: 3 logins (`scrubbed-login-1` to `scrubbed-login-3`), 8 numeric ids (`1000001` to `1000008`), 7 node ids; ids mapped inside 5 string fields (`avatar_url`, `check_runs_url`, `url`); hosts in 87 fields; 1 email address (`scrubbed-login-2@example.invalid`). Every other JSON value is the source's, as `packages/envoy/scripts/README.md` ("scrub-github-fixture") gives the rule: numbers that are not ids and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
