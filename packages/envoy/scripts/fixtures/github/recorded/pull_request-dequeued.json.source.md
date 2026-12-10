Captured from the `legion-envoy` App's own webhook delivery record for `pull_request`, action `dequeued`, not taken from GitHub's examples: the real merge-queue delivery for pull request cybermonklabs/legion#8461.

# pull_request-dequeued.json

- Source: GitHub's `GET /app/hook/deliveries/3858730212516691976` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `d2061e53-5b8a-47e6-9cd1-11fc5f9f0cd4`.
- Why #8461: 99 of the repository's last 100 merges (2026-12-09T15:02Z through 2026-12-10T19:41Z) had no merge-queue event, so no day's deliveries could be relied on for a queue pair. Pull request #8461 alone went through the queue: added at 2026-12-09T23:57:45Z and removed by hand at 2026-12-10T00:07:55Z. No test event and no test pull request was made for this capture.
- Approval: `sami@theorem.dev` at 2026-12-10T23:03:08Z (the broker decision records `2026-12-10T23:03:08.603682Z`), for 3600 s, of a request that named only #8461's three queue pairs near 2026-12-10T00:10Z.
- Seek: GitHub's listing cursors read `v1_<delivery id>` (the first page's `Link` header named `v1_3858907392225837072`). The listing `GET /app/hook/deliveries?per_page=100` was started, as approved, at the cursor `v1_3858730539041810616`, whose page ran from delivered_at `2026-12-10T00:10:30.136Z` back to `2026-12-10T00:10:24.672Z`, and read 132 pages back to `2026-12-09T23:57:46.752Z` between 2026-12-10T23:11:50Z and 2026-12-10T23:12:56Z. This body is that historical #8461 window's delivery, not one from a read of the listing's head.
- Delivery: id `3858730212516691976`, GUID `c084cef4-f42d-11f1-9a9a-7228fb61185e`, event `pull_request`, action `dequeued`, delivered_at `2026-12-10T00:07:58.145Z`. The payload's `number` is `8461`, and its `reason` is `MANUAL`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before this body read, GitHub reported visibility `public` at read_at `2026-12-10T23:12:05Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-10T23:12:08Z`; found on page `33` of the listing counted from that cursor, as `captured/pull_request-dequeued.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Scrub: `packages/envoy/scripts/scrub-github-fixture /legion/scratch/tmp/infra7056-queue.oSRF4M/raw/pull_request-dequeued.json`, run from the repository root at `2026-12-10T23:17:02Z`; standard output was written to `/legion/workspaces/cybermonklabs/legion/infra-7056/packages/envoy/scripts/fixtures/github/recorded/pull_request-dequeued.json`. The script's sha256 was `8de8a3d919a22f54d595b5ab86b0b4daf755e2e0f2f0cadf70506ce5aab92a84`; `jq --version` in the script's shell (`/usr/bin/jq`) printed `jq-1.7`. Exit 0, nothing on standard error.
- sha256 of the raw body: `5d8c04ded22a4f0fc31b5a297b637f962fb02759a113d5f8f0cb95b9b3e0f423`, equal to the capture record's `raw_sha256`.
- sha256 of the written payload `pull_request-dequeued.json`: `53106d9414b0e792575123c7811c580bb33cebd302d89011e468c35811c5ad21`.

## Redactions

The scrub's alone, counted from its output: every URL's and git address's host is `example.invalid`; 3 logins are `scrubbed-login-1` to `scrubbed-login-3`, in every place a login stands as a word of its own, with any `[bot]` suffix kept. The output holds no email address. The 7 distinct numbers under an `id` or `*_id` key are `1000001` to `1000007`, and the 8 distinct node ids are `SCRUBBED_NODE_ID_1` to `SCRUBBED_NODE_ID_8`. Every other JSON value is the captured payload's, numbers inside URLs and texts and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order). Nothing else was changed.
