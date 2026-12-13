# GitHub's recorded webhook examples

These are octokit/webhooks' public examples, not captured production requests.
Every JSON file is the scrub command's unedited output from its source URL below.

The examples retain octokit/webhooks' [MIT copyright and permission notice](LICENSE).
The notice is copied from the pinned source commit below.

## Source and reconstruction

The source is octokit/webhooks' `payload-examples/api.github.com` at commit `aa80c24a3f55354465b8b1438d33dd5602956d0d`.
The read that selected the pin was `gh api repos/octokit/webhooks/commits/main --jq .sha`, between 2026-12-07T12:05:32Z and 2026-12-07T12:05:45Z.
The example names came from `gh api 'repos/octokit/webhooks/contents/payload-examples/api.github.com/<event>?ref=aa80c24a3f55354465b8b1438d33dd5602956d0d' --jq '.[].name'` at 2026-12-07T12:05:45Z.
The four `workflow_job` source names are the pinned directory's `queued.payload.json`, `in_progress.payload.json`, `waiting.payload.json` and `completed.success.with-organization.payload.json`.

All 26 source URLs were fetched with `curl -fsSL` on 2026-12-11, between 07:44:24Z and 07:44:28Z, and put through `packages/envoy/scripts/scrub-github-fixture` under jq 1.7 (`/usr/bin/jq --version`: `jq-1.7`).
On 2026-12-11 the committed files were made again from those same downloaded bodies, each still matching its raw SHA256 below, by the scrub command whose SHA256 is `863d7ad374ea897d63f5633510579be74b54c9ede3f0bbb6227d85ec55cf9a10`, under jq 1.7.
On 2026-12-11, between 19:26:26Z and 19:26:30Z, all 26 source URLs were fetched again with `curl -fsSL`, each matching its raw SHA256 below, and the scrub command whose SHA256 is `dba0b2edd5290ab70cc540c3dd3a519a3ae6678a559c1f4a0771bd4889f6181b` wrote each committed file again byte for byte, under jq 1.7.
On 2026-12-12, between 00:43:44Z and 00:43:49Z, all 26 source URLs were fetched again with `curl -fsSL`, each matching its raw SHA256 below, and the scrub command whose SHA256 is `f2294c727bc01d5144e685ca6aed04fdea403a45f7b6220a1021b472accd52ff` wrote each committed file again byte for byte, under jq 1.7.
On 2026-12-12, between 03:21:36Z and 03:21:40Z, all 26 source URLs were fetched again with `curl -fsSL`, each matching its raw SHA256 below, and the scrub command whose SHA256 is `f7bc3aba5caa433880c1b2ed0f0e7d1f77d29daa3f095202f32e47042e8e405a` wrote each committed file again byte for byte, under jq 1.7.
On 2026-12-12, between 06:30:24Z and 06:30:28Z, all 26 source URLs were fetched again with `curl -fsSL`, each matching its raw SHA256 below, and the scrub command whose SHA256 is `9ee5e007166cb56ab68cdef2c248659fac37ddee6bb02de5a82ade644d1a7587`, running the generator's scan of the same commit on each body it would write, wrote each committed file again byte for byte, under jq 1.7.
On 2026-12-12, between 08:09:36Z and 08:09:41Z, all 26 source URLs were fetched again with `curl -fsSL`, each matching its raw SHA256 below, and the scrub command whose SHA256 is `e71aa3ae4f0f3b3cf1f6d55e352df74bd5004a2c7e7af5568da1eef923510145`, running the generator's scan of the same commit, which reads a host written in Unicode, wrote each committed file again byte for byte, under jq 1.7.
On 2026-12-12, between 13:12:24Z and 13:12:29Z, all 26 source URLs were fetched again with `curl -fsSL`, each matching its raw SHA256 below, and the scrub command whose SHA256 is `aad91e2f4e7f3cd58171dea2f7426e6f24dfc398a3ac5320f7e61a69ed776227`, which ends a URL's authority where the generator's scan does and keeps an email whole in a query key, wrote each committed file again byte for byte, under jq 1.7.
On 2026-12-12, between 13:59:37Z and 13:59:42Z, all 26 source URLs were fetched again with `curl -fsSL`, each matching its raw SHA256 below, and the scrub command whose SHA256 is `58a02b0bad80875f3d35d28a4253928b472764350d3399506bde14cac31f34d4`, whose header says that the generator's scan reads a URL's path, query and fragment as text, wrote each committed file again byte for byte, under jq 1.7.
Every invocation exited 0 with empty standard error.

For each entry, fetch its source URL to `raw.json`, then run from the repository root:

```sh
packages/envoy/scripts/scrub-github-fixture raw.json > scrubbed.json
```

The scrub runs the corpus generator's scan on each body it would write, so it needs Go, or a built generator that `WEBHOOK_CORPUS` names (`packages/envoy/scripts/README.md`).

The raw SHA256 is of the downloaded body, before parsing or scrubbing.
The committed SHA256 is of the complete scrubbed file, including its final newline.
Compare `raw.json` and `scrubbed.json` with that entry's raw and committed hashes, respectively.

## Redaction rules

- Each `login` and `username` becomes `scrubbed-login-<n>`, with a `[bot]` suffix kept.
  Occurrences of that login as a word in another string, in any letter case, take the same replacement, including before a clone URL's `.git`, but not in a URL's scheme or authority, as the `git@` user of a git address or in GitHub's fragment prefixes `#issuecomment-`, `#discussion_r` and `#pullrequestreview-`.
- Each mention, `@<login>` as the corpus generator's scan reads one, maps its login the same way, numbered after the `login` and `username` values and the emails' local parts: one login, in any letter case, takes one replacement in a login field, in a mention and in every other word of it.
  An email, a URL's userinfo, a git address's `git@`, an `@` glued to the word before it and an `@` before a dotted name are no mentions and keep their own rules; a mention whose login is made only of digits is refused.
- Each URL's and git address's host becomes `example.invalid`, with its scheme and port kept.
  Ids in the user, path and query follow the id rules below.
- A file name that the corpus generator's scan reads as a host stays only when it equals, whole and as written, a token of the scan's exemption list (`hostExemptions` in `packages/envoy/loadtest/cmd/webhook-corpus/scan.go`), which names the committed payloads and fields that hold it.
  No pattern or suffix is exempt; any other such name refuses the body.
- Each email becomes `<scrubbed login>@example.invalid`.
  Its local part reuses the login's number, ignoring a numeric noreply prefix and a `[bot]` suffix.
- Each distinct numeric `id` or `*_id` becomes `1000000 + <n>`; each distinct nonempty `node_id` or `*_node_id` becomes `SCRUBBED_NODE_ID_<n>`.
  The same input value takes the same replacement throughout one body.
- An id value also maps where it stands as a whole number in a string: a URL's path or query, an `org-<digits>@` user, and a workflow job's `GitHub Actions <n>` runner name whose number is that job's `runner_id`.
  A recognized URL id form whose number is in no id field takes the next `1000000 + <n>`.
  Issue, pull request, milestone and attempt numbers in their URLs, avatar versions, ports, diff hunk headers, the SPDX version of a license URL and SHA references stay.
  `scripts/README.md`, "scrub-github-fixture", gives the forms and the refusals.
- Every other JSON value stays as published, including every non-id value in a field a consumer reads.
  jq writes two-space indentation, the input key order and a final newline.
  The command refuses a body it cannot scrub whole rather than accepting a partial redaction.

Each entry counts distinct login, numeric-id and node-id replacements, says how many numeric ids appear only inside strings, and names the keys of the string fields whose ids were mapped.
Host and email counts are counts of fields containing those rewrites, not of distinct hosts or email addresses.
All entries use only these rules, with no manual redaction or non-id change to a field a consumer reads.

## Uses that retain these bytes

A `github/<event>/<action>` pair below is present in `packages/envoy/loadtest/cmd/webhook-corpus/mix/provisional-2026-12-07.json`.
`github/push/none` has the action `none`, the listener's label for an event with no action, and reads `push.json`.
`recordedName` and `loadPayload` read the matching file; the generator records its SHA256 before compacting and padding the delivery body.
A derived pair below is also present in that mix, with this file as its `From` in `derived.go`.

The CI encoded-size use is R20 of the processor's issue, dispatch://INFRA-8421/spec#b-ip-ci-lane, which names its test `TestTheCILaneMeasuresEachKind` in `packages/envoy/internal/intake/processor/cilane_test.go` and these files.
That test reads the four named `workflow_job` files and every `check_run-*.json` and `workflow_run-*.json` as separate rows, measuring the source bytes and SHA256 and the compact payload and Envelope sizes.
Those sizes are observed sizes of examples, not a bound on GitHub deliveries.
The processor and its CI measurement test are provided by INFRA-8421's pull request.

## Payloads

### check_run-completed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_run/completed.payload.json
- Raw SHA256: `0c8bef19e50e4c66848fe3c109efdf1ccc70429ce9d866beb7c2898af0950aae`
- Committed SHA256: `140ae4d9ccf14a118dd1f25a3279c57f3f09d09f63bfbe68d822a92dd373164c`
- Redactions: 2 logins, 7 numeric ids, 6 node ids; ids mapped inside 8 string fields (`annotations_url`, `avatar_url`, `html_url`, `url`); hosts in 105 fields; no emails.
- Use: pair `github/check_run/completed`; the CI encoded-size measurement above.
  The corpus uses this example for its two minute templates (2 MiB and 25 MiB) and the CI-lane phase's 604,604,194 volume bytes, padding only `check_run.output.text` without changing the committed file.

### check_run-created.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_run/created.payload.json
- Raw SHA256: `8069451675364ecc525291405fb5480382a69472128f1937d626397f01143f6f`
- Committed SHA256: `ffa3d111998b280bd2497b78e3de9e85fe3fcd8b58c87f2f034c597227e51a4f`
- Redactions: 2 logins, 8 numeric ids, 7 node ids; ids mapped inside 10 string fields (`annotations_url`, `avatar_url`, `html_url`, `statuses_url`, `url`); hosts in 108 fields; no emails.
- Use: pair `github/check_run/created`; the CI encoded-size measurement above.

### check_run-rerequested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_run/rerequested.payload.json
- Raw SHA256: `ce4ff9104eaefff2d75e3e5c1ebed15853e306fa00dea5a71d4ef2bf22b7e12b`
- Committed SHA256: `d769f3210530c057500f1bb7ab0f434417d5ac89638c53d12bf6ef1bd7eb406f`
- Redactions: 2 logins, 7 numeric ids, 6 node ids; ids mapped inside 9 string fields (`annotations_url`, `avatar_url`, `html_url`, `url`); hosts in 106 fields; no emails.
- Use: the CI encoded-size measurement above, as its own `check_run`/`rerequested` sample.
  This pair is not in the provisional mix.

### check_suite-completed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_suite/completed.payload.json
- Raw SHA256: `d5b668706ebe781379d7357a477b226b389d151218e864536970a80d24274703`
- Committed SHA256: `f4b8033f62a550eb211c7dd143231b158cdb159719be0fbb21a4c0c0be682346`
- Redactions: 2 logins, 6 numeric ids, 5 node ids; ids mapped inside 5 string fields (`avatar_url`, `check_runs_url`, `url`); hosts in 85 fields; emails in 2 fields.
- Use: pair `github/check_suite/completed`.

### check_suite-requested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_suite/requested.payload.json
- Raw SHA256: `75686067cb3cbfe9d2d14a90e991b4dcbf9aba20b0641b5b85f2c2b88345c764`
- Committed SHA256: `04a55ba485e7125f06b70adddc377f2a4cd7f084a241b9b801fd17f8fc4248fb`
- Redactions: 2 logins, 6 numeric ids, 6 node ids; ids mapped inside 5 string fields (`avatar_url`, `check_runs_url`, `url`); hosts in 82 fields; emails in 2 fields.
- Use: pair `github/check_suite/requested`.

### issue_comment-created.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issue_comment/created.payload.json
- Raw SHA256: `d68665d981f7bcbdaf1d9475a192926a541fdfcb0f371e0cac21dee6cf61e992`
- Committed SHA256: `0b91fb8f6d485201742e326da258f0f8fd9fe65200bdcfabc35c2b30835528eb`
- Redactions: 1 login, 6 numeric ids, 6 node ids; ids mapped inside 10 string fields (`avatar_url`, `html_url`, `url`); hosts in 141 fields; no emails.
- Use: pair `github/issue_comment/created`.

### issue_comment-deleted.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issue_comment/deleted.payload.json
- Raw SHA256: `8e5af43c377e1374572c3362cd214fb2931507c17404448a7cf0018ac5671d2c`
- Committed SHA256: `8148cb32879cd73bf2c4ac069f87aec5dcc58c6bfd9c7adb2c88c0976209973c`
- Redactions: 1 login, 6 numeric ids, 6 node ids; ids mapped inside 10 string fields (`avatar_url`, `html_url`, `url`); hosts in 141 fields; no emails.
- Use: pair `github/issue_comment/deleted`.

### issue_comment-edited.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issue_comment/edited.payload.json
- Raw SHA256: `c7f2e99a18b8edbdcb139af989a0f1dbcc3c5b0e124d442a23a5b849f1861c18`
- Committed SHA256: `398865cb3d0372720f8ff0d399bf6ce516d9c2697107196e33fb7aa7240e91cf`
- Redactions: 1 login, 6 numeric ids, 6 node ids; ids mapped inside 10 string fields (`avatar_url`, `html_url`, `url`); hosts in 141 fields; no emails.
- Use: pair `github/issue_comment/edited`.

### issues-edited.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/edited.payload.json
- Raw SHA256: `fc4f63367b3f9555f95a3680c82b8ab8fa554dbbac977be6d5425f6c00aafa2d`
- Committed SHA256: `f5ceabd6569bfcf6d457cfd09a0f7c12bdf16cb2b0d1a6ca001fd5e2584c4f57`
- Redactions: 1 login, 5 numeric ids, 5 node ids; ids mapped inside 6 string fields (`avatar_url`); hosts in 125 fields; no emails.
- Use: pair `github/issues/edited`; `From` for derived pair `github/issues/closed` in `derived.go`.

### issues-opened.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/opened.payload.json
- Raw SHA256: `1ea1371002b77529f6cf97deb68533261b5c71f081ac360fe275933289de5ece`
- Committed SHA256: `8c58a23d94a66674be76583f8c396cb5b679e8a2f6c55819528f131e7262ff71`
- Redactions: 1 login, 5 numeric ids, 5 node ids; ids mapped inside 6 string fields (`avatar_url`); hosts in 125 fields; no emails.
- Use: pair `github/issues/opened`.

### merge_group-checks_requested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/merge_group/checks_requested.payload.json
- Raw SHA256: `aad36521fd4aaa2398dd87a06ec1b4aca49b4be9d52ece82a91d104f50204874`
- Committed SHA256: `fd11ebcb2f8d4b07353486bacd7cd035cc661feca31189b21d2ae10cc9a514db`
- Redactions: 2 logins, 4 numeric ids, 3 node ids; ids mapped inside 4 string fields (`avatar_url`, `ssh_url`); hosts in 74 fields; emails in 2 fields.
- Use: pair `github/merge_group/checks_requested`; `From` for derived pair `github/merge_group/destroyed` in `derived.go`.

### pull_request-closed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/closed.payload.json
- Raw SHA256: `938c4ee2271312ff3ce6821bb485a46e414e6ba3c202ca2d8611dd8ebc3128f9`
- Committed SHA256: `dc9bc465e6636046d6711a31e7b2b11a3bf6b345617c108515546f66bdd1fd1c`
- Redactions: 2 logins, 6 numeric ids, 5 node ids; ids mapped inside 9 string fields (`avatar_url`); hosts in 253 fields; no emails.
- Use: pair `github/pull_request/closed`.

### pull_request-labeled.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/labeled.payload.json
- Raw SHA256: `3bcb80a38ae2356c619ce3799655ee6a0bbc62245b9371ff3e4263c92cc67556`
- Committed SHA256: `95d06f37f1ce1dadf6d7914fd1b678d8924cc4b157f06e42a09cc442f0b47723`
- Redactions: 2 logins, 7 numeric ids, 6 node ids; ids mapped inside 11 string fields (`avatar_url`); hosts in 281 fields; no emails.
- Use: pair `github/pull_request/labeled`.

### pull_request-opened.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/opened.payload.json
- Raw SHA256: `d34772e6b4b912586626b71101fd7e9f529943866c895dcb3381ec476003e834`
- Committed SHA256: `4b826293486ae9f12f6cd1649c6e33baf6f1aea4ea84cb90313ac487000f8571`
- Redactions: 2 logins, 6 numeric ids, 5 node ids; ids mapped inside 9 string fields (`avatar_url`); hosts in 253 fields; no emails.
- Use: pair `github/pull_request/opened`.

### pull_request-ready_for_review.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/ready_for_review.payload.json
- Raw SHA256: `5813ae8083eed1f8325fdffd56742e3815af2172d472204da9f67b57eb0b5407`
- Committed SHA256: `5aa7a33097856cc66d8fc6097e2efdc93a45bf744b6eda11370cfe1bad57ad5d`
- Redactions: 2 logins, 5 numeric ids, 4 node ids; ids mapped inside 9 string fields (`avatar_url`); hosts in 253 fields; no emails.
- Use: pair `github/pull_request/ready_for_review`.

### pull_request-review_requested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/review_requested.payload.json
- Raw SHA256: `a84e09ebd653011dde1b024f41435db058461ac9da0785bead7673d847fb1313`
- Committed SHA256: `1cdfccaf38358abc9cd760134f57c649b157bd7dc767dcfc8e3817407c88d86e`
- Redactions: 3 logins, 7 numeric ids, 6 node ids; ids mapped inside 11 string fields (`avatar_url`); hosts in 273 fields; no emails.
- Use: pair `github/pull_request/review_requested`.

### pull_request-synchronize.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/synchronize.payload.json
- Raw SHA256: `f44e3cd19cbaab487e59bfe89ce571661927247c229ccd051238c73f5c014792`
- Committed SHA256: `324b94b75a367b3f6d5324a2f4959584e4af5bd6fb1e33923967956f2356e7e7`
- Redactions: 2 logins, 6 numeric ids, 5 node ids; ids mapped inside 9 string fields (`avatar_url`); hosts in 253 fields; no emails.
- Use: pair `github/pull_request/synchronize`; `From` for derived pairs `github/pull_request/edited`, `github/pull_request/dequeued` and `github/pull_request/enqueued` in `derived.go`.

### pull_request_review-submitted.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request_review/submitted.payload.json
- Raw SHA256: `3a2b94e3a7a3a9842987f0de9e9475be270986ad94109eb0af59c97e95936658`
- Committed SHA256: `6e53f029c3ba3896d17c48f497ef082bef43d57a28a169ee04cb389c328f99db`
- Redactions: 2 logins, 7 numeric ids, 6 node ids; ids mapped inside 12 string fields (`avatar_url`, `href`, `html_url`); hosts in 269 fields; no emails.
- Use: pair `github/pull_request_review/submitted`; `From` for derived pairs `github/pull_request_review/edited` and `github/pull_request_review/dismissed` in `derived.go`.

### pull_request_review_comment-created.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request_review_comment/created.payload.json
- Raw SHA256: `3fc2e5b79685badc42ead3525f2f6335b5732cd1bed6cc6607679d5c7fbac39b`
- Committed SHA256: `5810e8d0aecfca26cc61b1d37ee5bc9c2c8f8d1a129ece059b9f577ca2ac2336`
- Redactions: 2 logins, 8 numeric ids, 6 node ids; ids mapped inside 15 string fields (`avatar_url`, `href`, `html_url`, `url`); hosts in 272 fields; no emails.
- Use: pair `github/pull_request_review_comment/created`.

### push.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/push/payload.json
- Raw SHA256: `909b4665b3d1ee7c6c0430f0d4d25167169954e57bfb0c80c9f70152b5fed288`
- Committed SHA256: `d8afb7569a1229a8cc36ad5869834f36881a4744c6568b3da60275b71a709f37`
- Redactions: 1 login, 2 numeric ids, 2 node ids; ids mapped inside 2 string fields (`avatar_url`); hosts in 67 fields; emails in 2 fields.
- Use: pair `github/push/none`.

### workflow_job-completed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_job/completed.success.with-organization.payload.json
- Raw SHA256: `f33321c9b60f3cdfea0a23889b9184da8e324bbfcd0f21718431c932a8726f25`
- Committed SHA256: `c10e3692cd3eac36bbfc4b922ba9781d1604ea439ad715f0547e14456edf3abd`
- Redactions: 2 logins, 8 numeric ids (1 only inside strings), 4 node ids; ids mapped inside 8 string fields (`avatar_url`, `check_run_url`, `html_url`, `run_url`, `runner_name`, `url`); hosts in 78 fields; no emails.
- Use: the CI encoded-size measurement above, as its required `workflow_job`/`completed` sample.
  This pair is not in the provisional mix.

### workflow_job-in_progress.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_job/in_progress.payload.json
- Raw SHA256: `66a2ea86df36db49d37e24fa919eb4eb0ae3346ef130b316843ea01a751f87fb`
- Committed SHA256: `a8bf2be1f2dbcb9c2c50e5c684b226656b3ee5cd3ef4ad67ecdea331e97a4ca8`
- Redactions: 2 logins, 9 numeric ids (1 only inside strings), 5 node ids; ids mapped inside 7 string fields (`avatar_url`, `check_run_url`, `html_url`, `run_url`, `runner_name`, `url`); hosts in 70 fields; no emails.
- Use: the CI encoded-size measurement above, as its required `workflow_job`/`in_progress` sample.
  This pair is not in the provisional mix.

### workflow_job-queued.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_job/queued.payload.json
- Raw SHA256: `7c926d30418a61e763caa44a6b39b947688b8de44c9f2bf87e4e1f78a2e60cc8`
- Committed SHA256: `f0c4587a761c05a43a6b138ded0561610e5ae3afee15d998f561f2baeb3da4d2`
- Redactions: 2 logins, 9 numeric ids (1 only inside strings), 5 node ids; ids mapped inside 7 string fields (`avatar_url`, `check_run_url`, `html_url`, `run_url`, `runner_name`, `url`); hosts in 70 fields; no emails.
- Use: the CI encoded-size measurement above, as its required `workflow_job`/`queued` sample.
  This pair is not in the provisional mix.

### workflow_job-waiting.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_job/waiting.payload.json
- Raw SHA256: `1648163eb50586408b741b497a58a689163f935bca38cc3ed57e62ac9fdd8c47`
- Committed SHA256: `38ffa28a0134b5455bb8e68769df811f745ea137cfe6e3c5f077b16830b05b63`
- Redactions: 1 login, 6 numeric ids (1 only inside strings), 5 node ids; ids mapped inside 6 string fields (`avatar_url`, `check_run_url`, `html_url`, `run_url`, `url`); hosts in 71 fields; no emails.
- Use: the CI encoded-size measurement above, as its required `workflow_job`/`waiting` sample.
  This pair is not in the provisional mix.

### workflow_run-completed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_run/completed.payload.json
- Raw SHA256: `57eccd50c2f8be579477d5c8c7e0197b9fc64978688e149c97352185b163506a`
- Committed SHA256: `0474894403db4f881f4574187084d295efc91cb77ad5ed1e0319bc4f3f621ace`
- Redactions: 4 logins, 6 numeric ids, 6 node ids; ids mapped inside 17 string fields (`artifacts_url`, `avatar_url`, `cancel_url`, `check_suite_url`, `html_url`, `jobs_url`, `logs_url`, `rerun_url`, `url`, `workflow_url`); hosts in 211 fields; emails in 2 fields.
- Use: pair `github/workflow_run/completed`; the CI encoded-size measurement above.

### workflow_run-requested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_run/requested.payload.json
- Raw SHA256: `7c138d81024bf83c6b15ef76fad884ec8d577e3e94be282d9a84b4c599b0871d`
- Committed SHA256: `8c2b273b029a3e8f3ba002e63fea9516e687a4c284f851b5c8ab45570cf9a9f4`
- Redactions: 4 logins, 6 numeric ids, 6 node ids; ids mapped inside 17 string fields (`artifacts_url`, `avatar_url`, `cancel_url`, `check_suite_url`, `html_url`, `jobs_url`, `logs_url`, `rerun_url`, `url`, `workflow_url`); hosts in 211 fields; emails in 2 fields.
- Use: pair `github/workflow_run/requested`; `From` for derived pair `github/workflow_run/in_progress` in `derived.go`; the CI encoded-size measurement above.
