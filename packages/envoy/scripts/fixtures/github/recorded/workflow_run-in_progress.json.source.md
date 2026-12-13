Captured from the `legion-envoy` App's own webhook delivery record for `workflow_run`, action `in_progress`, not taken from GitHub's examples.

# workflow_run-in_progress.json

- Source: GitHub's `GET /app/hook/deliveries/3858896643944357900` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `bef5ebb8-29b7-475e-b06c-bb6257735b4c`.
- Approval: `sami@theorem.dev` at 2026-12-10T21:39:54Z (the broker decision records `2026-12-10T21:39:54.88028Z`).
- Delivery: id `3858896643944357900`, GUID `3252b816-f4e2-11f1-93bc-c096977db554`, event `workflow_run`, action `in_progress`, delivered_at `2026-12-10T21:39:38.828Z`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before the body read, GitHub reported visibility `public` at read_at `2026-12-10T21:40:00Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-10T21:40:01Z`; found on listing page `2` (source `listing`), as `captured/workflow_run-in_progress.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Scrub: `packages/envoy/scripts/scrub-github-fixture /legion/scratch/tmp/infra7056-capture.ZT4b6C/out/raw/workflow_run-in_progress.json`, run from the repository root at `2026-12-10T23:03:18Z`; standard output was written to `/legion/workspaces/cybermonklabs/legion/infra-7056/packages/envoy/scripts/fixtures/github/recorded/workflow_run-in_progress.json`. The script's sha256 was `8de8a3d919a22f54d595b5ab86b0b4daf755e2e0f2f0cadf70506ce5aab92a84`; `jq --version` printed `jq-1.7`. Exit 0, nothing on standard error.
- sha256 of the raw body: `c84f2bc3238e2f1c202a2c59f500bfd02b56e249d35959e493d93f060590bcdb`, equal to the capture record's `raw_sha256`.
- sha256 of the written payload `workflow_run-in_progress.json`: `b94d5b938736ac279643b517df235fe6b447913c3785a02a55ca26a52a805634`.

## Redactions

Scrubbed under the corrected scrub rule, from the raw body whose sha256 is above, by `packages/envoy/scripts/scrub-github-fixture` as INFRA-7056's change in cybermonklabs/legion#8551 writes it on INFRA-8775's merge `ed2c0b3a1225d84ea230a69b442dff09de67dc3f` (the script's sha256 `59f7f3815f7342ecca2c486612b89ff862383b010e609c216b464d4935ce5134`), with the corpus generator of the same tree named by `WEBHOOK_CORPUS`, run from the repository root at `2026-12-13T11:16:32Z` under jq 1.7 (`/usr/bin/jq --version`: `jq-1.7`); exit 0, nothing on standard error. The Scrub line above records this body's first scrub, under the earlier rule; its output and digest are kept only as history in the linked campaign's archives. Counted from the output: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 9 numeric ids (`1000001` to `1000009`), 9 node ids; ids mapped inside 15 string fields (`artifacts_url`, `avatar_url`, `cancel_url`, `check_suite_url`, `html_url`, `jobs_url`, `logs_url`, `rerun_url`, `url`, `workflow_url`); hosts in 219 fields; 1 email address (`scrubbed-login-1@example.invalid`). Every other JSON value is the source's, as `packages/envoy/scripts/README.md` ("scrub-github-fixture") gives the rule: numbers that are not ids and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order).
