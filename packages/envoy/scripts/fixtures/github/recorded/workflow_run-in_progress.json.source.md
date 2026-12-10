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
- sha256 of the written payload `workflow_run-in_progress.json`: `7c783a3992681ab38ac75845ac5644ced3f9ae91ed7a1f0316e95c82ff4f3783`.

## Redactions

The scrub's alone, counted from its output: every URL's and git address's host is `example.invalid`; 2 logins are `scrubbed-login-1` to `scrubbed-login-2`, in every place a login stands as a word of its own, with any `[bot]` suffix kept. The output holds 1 distinct email address, `scrubbed-login-1@example.invalid`, in 2 occurrences: the head commit's author and committer. The 9 distinct numbers under an `id` or `*_id` key are `1000001` to `1000009`, and the 9 distinct node ids are `SCRUBBED_NODE_ID_1` to `SCRUBBED_NODE_ID_9`. Every other JSON value is the captured payload's, numbers inside URLs and texts and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order). Nothing else was changed.
