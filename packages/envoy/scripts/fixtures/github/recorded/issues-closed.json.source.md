Captured from the `legion-envoy` App's own webhook delivery record for `issues`, action `closed`, not taken from GitHub's examples: the delivery of an event that this issue's fixture run made in cybermonklabs/legion, the repository the person selected (dispatch://INFRA-6725/ask/28d87f1d-c111-424b-9ab8-e146405920fd#b-b5).

# issues-closed.json

- Source: GitHub's `GET /app/hook/deliveries/3858955152287342612` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `3e2dfdb5-af51-439a-aa0f-6600a9bb73c7`.
- Approval: `sami@theorem.dev` at 2026-12-11T06:29:26Z (the broker decision records `2026-12-11T06:29:26.513568Z`), for 3600 s.
- Fixture: The fixture run `20261211T050417Z-ef79bcde` opened and closed the one fixture-only issue cybermonklabs/legion#8809 to produce this event; GitHub recorded the close at 2026-12-11T05:13:42Z. The payload's `issue.number` is `8809`. The run's record is dispatch://INFRA-7056/artifact/fixture-run-20261211t050417z-ef79bcde-zip.
- Delivery: id `3858955152287342612`, GUID `a22c4a50-f521-11f1-89e7-6146db62b488`, event `issues`, action `closed`, delivered_at `2026-12-11T05:13:43.939Z`, redelivery `false`, status `200`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before this body read, GitHub reported visibility `public` at read_at `2026-12-11T06:36:24Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-11T06:36:26Z`; found on listing page `1138` of a read from the head of the listing, which took only deliveries of that repository made at or after the run's start (2026-12-11T05:04:17Z) and kept a body only when its payload named the run's own issue or pull request, as `captured/issues-closed.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Scrub: `packages/envoy/scripts/scrub-github-fixture /legion/scratch/tmp/infra7056-capture5.csGRyV/out/raw/issues-closed.json`, run from the repository root at `2026-12-11T06:41:11Z`; standard output was written to `/legion/workspaces/cybermonklabs/legion/infra-7056/packages/envoy/scripts/fixtures/github/recorded/issues-closed.json`. The script's sha256 was `8de8a3d919a22f54d595b5ab86b0b4daf755e2e0f2f0cadf70506ce5aab92a84`; `jq --version` in the script's shell (`/usr/bin/jq`) printed `jq-1.7`. Exit 0, nothing on standard error.
- sha256 of the raw body: `8b24c2048654c905a1337c19a07f37e7901fce7cb342da766144755cbab6826c`, equal to the capture record's `raw_sha256`.
- sha256 of the written payload `issues-closed.json`: `89aebccd205f0af6c9ec492931009e90862cd0a677eff6a206f45f6026c844d9`.

## Redactions

The scrub's alone, counted from its output: every URL's and git address's host is `example.invalid`; 2 logins are `scrubbed-login-1` to `scrubbed-login-2`, in every place a login stands as a word of its own, with any `[bot]` suffix kept. The output holds no email address; the `git@example.invalid:` addresses are the repository's SSH clone addresses (`repository.ssh_url`). The 7 distinct numbers under an `id` or `*_id` key are `1000001` to `1000007`, and the 7 distinct node ids are `SCRUBBED_NODE_ID_1` to `SCRUBBED_NODE_ID_7`. Every other JSON value is the captured payload's, numbers inside URLs and texts and people's display names included; the form is jq's (two spaces of indentation, the keys in the input's order). Nothing else was changed.
