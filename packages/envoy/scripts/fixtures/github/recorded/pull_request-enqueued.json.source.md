Captured from the `legion-envoy` App's own webhook delivery record for `pull_request`, action `enqueued`, not taken from GitHub's examples: the real merge-queue delivery for pull request cybermonklabs/legion#8461.

# pull_request-enqueued.json

- Source: GitHub's `GET /app/hook/deliveries/3858728900804739092` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `d2061e53-5b8a-47e6-9cd1-11fc5f9f0cd4`.
- Why #8461: 99 of the repository's last 100 merges (2026-12-09T15:02Z through 2026-12-10T19:41Z) had no merge-queue event, so no day's deliveries could be relied on for a queue pair. Pull request #8461 alone went through the queue: added at 2026-12-09T23:57:45Z and removed by hand at 2026-12-10T00:07:55Z. No test event and no test pull request was made for this capture.
- Approval: `sami@theorem.dev` at 2026-12-10T23:03:08Z (the broker decision records `2026-12-10T23:03:08.603682Z`), for 3600 s, of a request that named only #8461's three queue pairs near 2026-12-10T00:10Z.
- Seek: GitHub's listing cursors read `v1_<delivery id>` (the first page's `Link` header named `v1_3858907392225837072`). The listing `GET /app/hook/deliveries?per_page=100` was started, as approved, at the cursor `v1_3858730539041810616`, whose page ran from delivered_at `2026-12-10T00:10:30.136Z` back to `2026-12-10T00:10:24.672Z`, and read 132 pages back to `2026-12-09T23:57:46.752Z` between 2026-12-10T23:11:50Z and 2026-12-10T23:12:56Z. This body is that historical #8461 window's delivery, not one from a read of the listing's head.
- Delivery: id `3858728900804739092`, GUID `547730ea-f42c-11f1-84e8-7f4ea45dad41`, event `pull_request`, action `enqueued`, delivered_at `2026-12-09T23:57:47.345Z`. The payload's `number` is `8461`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before this body read, GitHub reported visibility `public` at read_at `2026-12-10T23:12:54Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-10T23:12:56Z`; found on page `132` of the listing counted from that cursor, as `captured/pull_request-enqueued.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Scrub: `packages/envoy/scripts/scrub-github-fixture /legion/scratch/tmp/infra7056-queue.oSRF4M/raw/pull_request-enqueued.json`, run from the repository root at `2026-12-10T23:17:02Z`; standard output was written to `/legion/workspaces/cybermonklabs/legion/infra-7056/packages/envoy/scripts/fixtures/github/recorded/pull_request-enqueued.json`. The script's sha256 was `8de8a3d919a22f54d595b5ab86b0b4daf755e2e0f2f0cadf70506ce5aab92a84`; `jq --version` in the script's shell (`/usr/bin/jq`) printed `jq-1.7`. Exit 0, nothing on standard error.
- sha256 of the raw body: `0bc341f3867e1185437ea9345c402c51c3bf833b9380751f277bf6849b5c044a`, equal to the capture record's `raw_sha256`.
- sha256 of the written payload `pull_request-enqueued.json`: `0f67e38f8e309e65b70a1fbe6fe6e2a071feba85a4703e73ebaa1b0894c03980`.

## Redactions

The scrub's alone, counted from its output: every URL's and git address's host is `example.invalid`; 2 logins are `scrubbed-login-1` to `scrubbed-login-2`, in every place a login stands as a word of its own, with any `[bot]` suffix kept. The output holds no email address. The 6 distinct numbers under an `id` or `*_id` key are `1000001` to `1000006`, and the 7 distinct node ids are `SCRUBBED_NODE_ID_1` to `SCRUBBED_NODE_ID_7`. Every other JSON value is the captured payload's, numbers inside URLs and texts and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order). Nothing else was changed.
