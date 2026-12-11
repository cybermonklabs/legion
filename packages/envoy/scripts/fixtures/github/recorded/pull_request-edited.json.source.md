Captured from the `legion-envoy` App's own webhook delivery record for `pull_request`, action `edited`, not taken from GitHub's examples.

# pull_request-edited.json

- Source: GitHub's `GET /app/hook/deliveries/3858896564227424268` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `bef5ebb8-29b7-475e-b06c-bb6257735b4c`.
- Approval: `sami@theorem.dev` at 2026-12-10T21:39:54Z (the broker decision records `2026-12-10T21:39:54.88028Z`).
- Delivery: id `3858896564227424268`, GUID `1c4c4c76-f4e2-11f1-943c-b48cff5f97ad`, event `pull_request`, action `edited`, delivered_at `2026-12-10T21:39:01.734Z`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before the body read, GitHub reported visibility `public` at read_at `2026-12-10T21:40:00Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-10T21:40:07Z`; found on listing page `9` (source `listing`), as `captured/pull_request-edited.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Scrub: `packages/envoy/scripts/scrub-github-fixture /legion/scratch/tmp/infra7056-capture.ZT4b6C/out/raw/pull_request-edited.json`, run from the repository root at `2026-12-10T23:03:18Z`; standard output was written to `/legion/workspaces/cybermonklabs/legion/infra-7056/packages/envoy/scripts/fixtures/github/recorded/pull_request-edited.json`. The script's sha256 was `8de8a3d919a22f54d595b5ab86b0b4daf755e2e0f2f0cadf70506ce5aab92a84`; `jq --version` printed `jq-1.7`. Exit 0, nothing on standard error.
- sha256 of the raw body: `acb24b59b37025fdb86060c18bcc2a8541f7ca778f77cb96f47e594f053e7029`, equal to the capture record's `raw_sha256`.
- sha256 of the written payload `pull_request-edited.json`: `780ff2e04109075c2e28084f7662785a5ff4f31c308b426458febe7144b79938`.

## Redactions

Scrubbed under the corrected scrub rule, from the raw body whose sha256 is above, by `packages/envoy/scripts/scrub-github-fixture` at INFRA-8775's checkpoint `a4c54890e2dcf0b0e22fd7207045f0060b39aa82` (the script's sha256 `dba0b2edd5290ab70cc540c3dd3a519a3ae6678a559c1f4a0771bd4889f6181b`), run from the repository root at `2026-12-11T19:58:35Z` under jaq 3.1.1 installed as `jq`; exit 0, nothing on standard error. The Scrub line above records this body's first scrub, under the earlier rule; its output and digest are kept only as history in the linked campaign's archives. Counted from the output: 3 logins (`scrubbed-login-1` to `scrubbed-login-3`), 20 numeric ids (`1000001` to `1000020`), 21 node ids; ids mapped inside 7 string fields (`avatar_url`); hosts in 260 fields; 1 email address (`scrubbed-login-3@example.invalid`). Every other JSON value is the source's, as `packages/envoy/scripts/README.md` ("scrub-github-fixture") gives the rule: numbers that are not ids and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
