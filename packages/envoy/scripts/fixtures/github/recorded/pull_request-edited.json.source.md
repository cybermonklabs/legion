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
- sha256 of the written payload `pull_request-edited.json`: `8cd6a99eaa7ebf0f182a818df7cf88e53f0305d635e38ce9634907988fafbd48`.

## Redactions

Scrubbed under the corrected scrub rule, from the raw body whose sha256 is above, by `packages/envoy/scripts/scrub-github-fixture` as INFRA-7056's change in cybermonklabs/legion#8551 writes it on INFRA-8775's merge `ed2c0b3a1225d84ea230a69b442dff09de67dc3f` (the script's sha256 `59f7f3815f7342ecca2c486612b89ff862383b010e609c216b464d4935ce5134`), with the corpus generator of the same tree named by `WEBHOOK_CORPUS`, run from the repository root at `2026-12-13T11:16:17Z` under jq 1.7 (`/usr/bin/jq --version`: `jq-1.7`); exit 0, nothing on standard error. The Scrub line above records this body's first scrub, under the earlier rule; its output and digest are kept only as history in the linked campaign's archives. Counted from the output: 4 logins (`scrubbed-login-1` to `scrubbed-login-4`), 1 of them only in a mention, 20 numeric ids (`1000001` to `1000020`), 21 node ids; ids mapped inside 7 string fields (`avatar_url`); hosts in 260 fields; 1 email address (`scrubbed-login-3@example.invalid`). Every other JSON value is the source's, as `packages/envoy/scripts/README.md` ("scrub-github-fixture") gives the rule: numbers that are not ids and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
