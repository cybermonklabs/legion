Captured from the `legion-envoy` App's own webhook delivery record for `pull_request_review`, action `edited`, not taken from GitHub's examples.

# pull_request_review-edited.json

- Source: GitHub's `GET /app/hook/deliveries/3858884815373819914` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `bef5ebb8-29b7-475e-b06c-bb6257735b4c`.
- Approval: `sami@theorem.dev` at 2026-12-10T21:39:54Z (the broker decision records `2026-12-10T21:39:54.88028Z`).
- Delivery: id `3858884815373819914`, GUID `5f2d0ccc-f4d5-11f1-94e6-66c1b7687124`, event `pull_request_review`, action `edited`, delivered_at `2026-12-10T20:07:50.706Z`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before the body read, GitHub reported visibility `public` at read_at `2026-12-10T21:40:00Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-10T21:48:03Z`; found on listing page `1230` (source `listing`), as `captured/pull_request_review-edited.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Scrub: `packages/envoy/scripts/scrub-github-fixture /legion/scratch/tmp/infra7056-capture.ZT4b6C/out/raw/pull_request_review-edited.json`, run from the repository root at `2026-12-10T23:03:18Z`; standard output was written to `/legion/workspaces/cybermonklabs/legion/infra-7056/packages/envoy/scripts/fixtures/github/recorded/pull_request_review-edited.json`. The script's sha256 was `8de8a3d919a22f54d595b5ab86b0b4daf755e2e0f2f0cadf70506ce5aab92a84`; `jq --version` printed `jq-1.7`. Exit 0, nothing on standard error.
- sha256 of the raw body: `4e16378de38c2311e8b840c1b59f8357d95fcd1a1777d96d728d98810aeb468a`, equal to the capture record's `raw_sha256`.
- sha256 of the written payload `pull_request_review-edited.json`: `deca519533452595d167f6c853a97376e9302ec7ad7ad54d63ab5d5a6f1de37e`.

## Redactions

Scrubbed under the corrected scrub rule, from the raw body whose sha256 is above, by `packages/envoy/scripts/scrub-github-fixture` at INFRA-8775's checkpoint `a4c54890e2dcf0b0e22fd7207045f0060b39aa82` (the script's sha256 `dba0b2edd5290ab70cc540c3dd3a519a3ae6678a559c1f4a0771bd4889f6181b`), run from the repository root at `2026-12-11T19:58:40Z` under jaq 3.1.1 installed as `jq`; exit 0, nothing on standard error. The Scrub line above records this body's first scrub, under the earlier rule; its output and digest are kept only as history in the linked campaign's archives. Counted from the output: 3 logins (`scrubbed-login-1` to `scrubbed-login-3`), 8 numeric ids (`1000001` to `1000008`), 9 node ids; ids mapped inside 9 string fields (`avatar_url`, `href`, `html_url`); hosts in 263 fields; no email addresses. Every other JSON value is the source's, as `packages/envoy/scripts/README.md` ("scrub-github-fixture") gives the rule: numbers that are not ids and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
