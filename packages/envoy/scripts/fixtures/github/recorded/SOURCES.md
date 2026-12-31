# GitHub's recorded webhook examples

These are octokit/webhooks' public examples, not captured production requests.
Every JSON file is the scrub command's unedited output from its source URL below.

The sibling `status-example.json` and `repository-example.json` are reduced, anonymized excerpts
of the same source's [status](https://github.com/octokit/webhooks/blob/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/status/payload.json)
and [repository](https://github.com/octokit/webhooks/blob/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/repository/edited.payload.json)
examples. They retain the identity fields used in delivery digest tests.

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

The scrub runs the corpus generator's scan on each body it would write, so it needs Go, or a built generator that `WEBHOOK_CORPUS` names.

The raw SHA256 is of the downloaded body, before parsing or scrubbing.
The committed SHA256 is of the complete scrubbed file, including its final newline.
Compare `raw.json` and `scrubbed.json` with that entry's raw and committed hashes, respectively.

## Redaction rules

- Each `login` and `username` becomes `scrubbed-login-<n>`, with a `[bot]` suffix kept.
  Occurrences of that login as a word in another string, in any letter case, take the same replacement, including before a clone URL's `.git`, but not in a URL's scheme or authority, as the `git@` user of a git address or in GitHub's fragment prefixes `#issuecomment-`, `#discussion_r` and `#pullrequestreview-`.
- Each URL's and git address's host becomes `example.invalid`, with its scheme and port kept.
  Ids in the user, path and query follow the id rules below.
- Each email becomes `<scrubbed login>@example.invalid`.
  Its local part reuses the login's number, ignoring a numeric noreply prefix and a `[bot]` suffix.
- Each distinct numeric `id` or `*_id` becomes `1000000 + <n>`; each distinct nonempty `node_id` or `*_node_id` becomes `SCRUBBED_NODE_ID_<n>`.
  The same input value takes the same replacement throughout one body.
- An id value also maps where it stands as a whole number in a string: a URL's path or query, an `org-<digits>@` user, and a workflow job's `GitHub Actions <n>` runner name whose number is that job's `runner_id`.
  A recognized URL id form whose number is in no id field takes the next `1000000 + <n>`.
  Issue, pull request, milestone and attempt numbers in their URLs, avatar versions, ports, diff hunk headers, the SPDX version of a license URL and SHA references stay.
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

## Check suites and their runs, read from GitHub's REST API

These five files are not webhook examples: each holds three GitHub REST answers about one completed
GitHub Actions check suite, under the members `suite` (`GET /repos/{o}/{r}/check-suites/{id}`),
`latest` (`GET …/check-suites/{id}/check-runs?filter=latest&per_page=100`) and `all`
(`GET …/check-suites/{id}/check-runs?filter=all&per_page=100`), each listing on one page. They are
the suites dispatch://INFRA-3663/artifact/facts-suite-count-md reads, read again for the fixtures
of Dispatch's suite count (`internal/dispatch/cievents`, plan plan-ci-from-events W2-E2).

The 15 calls ran on 2026-12-20 between 01:11:03Z and 01:11:22Z, read-only under the `GITHUB_READ`
profile, all answered 200. Suite 136214116973 was re-run once more after the facts were read (its
third attempt's earliest run starts at 2026-12-18T23:40:12Z), so its newest attempt is the third, with
38 runs, where the facts read the second with 9.
The three answers of each suite were joined into one object with jq 1.7.1
(`jq -n --slurpfile s … --slurpfile l … --slurpfile a … '{suite: $s[0], latest: $l[0], all: $a[0]}'`),
and that object was put through `packages/envoy/scripts/scrub-github-fixture` (SHA256
`58a02b0bad80875f3d35d28a4253928b472764350d3399506bde14cac31f34d4`) under jq 1.7.1, whose output is
the committed file, so each id takes one value across the three answers. The scrub's scan reads
`github.run` in four suites' run names and `host-go.test.sh` and `test-lib.sh` in one commit
message as hosts; those three tokens are in the scan's exemption list (`hostExemptions`,
`loadtest/cmd/webhook-corpus/scan.go`). Each id is renumbered, so a test rewrites the suite's and
the runs' App, repository and head to its own, as the webhook examples' readers do.

- Raw SHA256 is of the joined object before the scrub; the answers' own SHA256s are named after it.
- Use: `internal/dispatch/cievents`'s suite count tests (`TestASuiteShortOfItsLatestRunsCountLeavesItsNamesTouched`).

### suite-full-rerun-136214116973.json

- Source: cybermonklabs/legion suite 136214116973 (workflow run 50402814049, CI), newest attempt 3, success, count 38; `latest` 38 runs, `all` 56.
- Raw SHA256: `21cf77f351a5805dfcad8dfe8cf2678fc00f5fb2b9fe06f054b9f71b4f44da43` (suite `11a162e5c30f06955bd1e2692a6429b985e416dbd9b684e500352c005c07b8ff`, latest `d0d9abca05d162ecdfaef6ac728a1f8ff5e4cfc5d09b795454624b39663f1518`, all `c3306547d341bf5e31f5c05360bbb4d238a825a728b7976b35ffabeb0fe0c9f6`)
- Committed SHA256: `4fa5bfbee51e43b703362e8bd4aecbe315d9292a2d76bd16fbccd376954f5dc6`
- Redactions: 2 logins, 62 numeric ids, 61 node ids; ids mapped inside 476 string fields (`annotations_url`, `avatar_url`, `check_runs_url`, `details_url`, `external_id`, `html_url`, `url`); hosts in 2043 fields; emails in 2 fields.

### suite-failed-rerun-136210303757.json

- Source: cybermonklabs/legion suite 136210303757 (workflow run 50401346092), newest attempt 2, failure, count 9; `latest` 9 runs, `all` 18.
- Raw SHA256: `6ef56d889d2e2d20774f1e6275de151902f9f80acbf4243d77a2dcdf8429f663` (suite `b3257f70fa9d89c1e2bf962cfb56e4d89a69b34f35c437b47538d38784d1e067`, latest `26923f4db8a2a522a10ad6b46b6e847422ddfcf01568a59d79bd0bbf1125d15b`, all `cb14809295087244fa998fc605b4515f7ccbd83569831cf18b40f4fc456ffedb`)
- Committed SHA256: `8574fb43b5855cb2d81e8855cfea2dda39be3c85e4b5359f37f767c195612d0b`
- Redactions: 2 logins, 23 numeric ids, 23 node ids; ids mapped inside 139 string fields (`annotations_url`, `avatar_url`, `check_runs_url`, `details_url`, `html_url`, `url`); hosts in 552 fields; emails in 3 fields.

### suite-partial-rerun-136193127280.json

- Source: cybermonklabs/legion suite 136193127280 (workflow run 50394833475), newest attempt 2 (a re-run of the failed job alone), success, count 20; `latest` 20 runs, `all` 40.
- Raw SHA256: `bbc851b1275a226f8fde21e8a691ee7fbb610e02ad065707bf790b3a268ad1db` (suite `655e7fec6048d7cc5a8aa82586c09b809195bb726385aef6502d43a88462b4dd`, latest `547911909c44d1f468bc627a9b21da12fa5ded829e699af0ca7496c1e7e640cc`, all `c38b474120e8ae68b0740ee64ce116cd6ba6b5bfc51a4156053c4486977a2e90`)
- Committed SHA256: `284e8515626ff1acc5de3c844786c3107f1af0e70d3b2eed165146744cea88d4`
- Redactions: 2 logins, 46 numeric ids, 45 node ids; ids mapped inside 304 string fields (`annotations_url`, `avatar_url`, `check_runs_url`, `details_url`, `html_url`, `url`); hosts in 1329 fields; emails in 2 fields.

### suite-cancelled-skipped-136221886086.json

- Source: cybermonklabs/legion suite 136221886086 (workflow run 50405779536, CI), attempt 1, cancelled, count 9 (6 cancelled and 3 skipped runs); `latest` 9 runs, `all` 9.
- Raw SHA256: `4fac07f5d221548da4f4b1b9bb147b2d1d37ed1157dc7a563637e88ab2ec2751` (suite `0acb24758c4a51cedba5e12abadcf03812f245d16aebf672f184c57c05ddcbff`, latest `649994a97fabb5f319bcec755ce8b0c6736a79d731dc5d27cd201eab3503da26`, all `dfcf9f4a2fbdaddec154b10ee9dc180319129efa9c9004e6cbb613a87ecb37bc`)
- Committed SHA256: `39c27ac165af9403d27a4f38f14130c1167ed4be53af2d77e1025f74aafad436`
- Redactions: 2 logins, 15 numeric ids, 14 node ids; ids mapped inside 94 string fields (`annotations_url`, `avatar_url`, `check_runs_url`, `details_url`, `html_url`, `url`); hosts in 447 fields; emails in 2 fields.

### suite-matrix-fixed-name-jj-135917780615.json

- Source: jj-vcs/jj suite 135917780615 (workflow run 50292960261, binaries.yml), attempt 1, success, count 8: one matrix job with a fixed `name:`, whose 8 legs GitHub names apart; `latest` 8 runs, `all` 8.
- Raw SHA256: `a75818346244879a39bd97efd2a14440d32267bbba2c6538757a9d9bf2dae46d` (suite `7ba855b5533aec6994f551e85302fa65e98a2bb15e6cc43b021a298ba68b8189`, latest `6df5febfd3aedc7410dd15feb45eaf582e37bbacf4818c7985d6657dff6082c6`, all `293c9a87f76eef5d36b5421025896c5f14dfd8f5bd6500ba159c55c22b8e3d79`)
- Committed SHA256: `92900da3721209d3651bf699f33bb5821fc326ec43edd6a4e7ef5064f73ee700`
- Redactions: 2 logins, 15 numeric ids, 13 node ids; ids mapped inside 84 string fields (`annotations_url`, `avatar_url`, `check_runs_url`, `details_url`, `html_url`, `url`); hosts in 405 fields; emails in 2 fields.

## CI deliveries assembled from cybermonklabs/legion's REST answers

These eight `legion-*.json` files are not webhook examples or captured deliveries: each is the
webhook body of one CI event that GitHub's lane copies, assembled from GitHub REST answers about
cybermonklabs/legion pull request 12955 at its head `0518b38bca6ac3c59cfc355dd687c4ada05e1055`, so a
test sizes the copy of Legion's own CI objects, not only of GitHub's short examples.

The reads ran on 2026-12-28 between 01:54:14Z and 02:33:48Z, read-only, all answered 200:
`GET /repos/cybermonklabs/legion`, `/orgs/cybermonklabs`, `…/pulls/12955`, `…/commits/0518b38b…`,
`…/check-runs/159234952281` (an Actions job's run), `…/check-runs/159191149851` (the merge-window
run, with an output), `…/check-suites/139174311603`, `…/actions/runs/51505636774` (attempt 2),
`…/actions/workflows/397779729`, `…/actions/jobs/159224946187` (that run's `gate` job), and
`…/commits/{sha}/statuses` for the head and the merge commit, both `[]`: Legion has no commit
statuses, so the status delivery's own members below are made up.

Each body holds the event's member and `repository`, `organization`, `sender` and `installation`, as
GitHub's webhook bodies do. `repository` is the repository answer less `organization`,
`network_count`, `subscribers_count`, `temp_clone_token`, `permissions` and `security_and_analysis`;
`organization` is the organization answer's `login`, `id`, `node_id`, `url`, `repos_url`,
`events_url`, `hooks_url`, `issues_url`, `members_url`, `public_members_url`, `avatar_url` and
`description`; `sender` is the pull request's `user`; `installation` has a made-up id. A listed pull
request is the pull request's `url`, `id`, `number`, and its `head` and `base` as `ref`, `sha` and
`repo` (`id`, `url`, `name`).

- `check_run` (action `completed`): a check run answer, its `check_suite` the suite answer's `id`,
  `node_id`, `head_branch`, `head_sha`, `status`, `conclusion`, `url`, `before`, `after`, `app`,
  `created_at` and `updated_at` with the listed pull request, and its `pull_requests` the listed pull
  request.
- `check_suite` (`completed`): the suite answer less `repository`, its `pull_requests` the listed
  pull request.
- `workflow_job` (`completed`): the job answer.
- `workflow_run` (`completed`): the run answer, its `pull_requests` the listed pull request, and
  `workflow` the workflow answer.
- `status` (state `failure`): id `41234567890`, the commit answer less `files` and `stats` as
  `commit` and its SHA as `sha`, `name` the repository's full name, context `ci/legion`, description
  `The CI run failed.`, `target_url` the run's `html_url`, `avatar_url` null, one branch (the pull
  request's head ref, unprotected), and `created_at` and `updated_at` the run's `updated_at`.
- `merge_group` (`checks_requested`): `head_sha` the head, `head_ref`
  `refs/heads/gh-readonly-queue/main/pr-12955-<base sha>`, `base_sha` and `base_ref` the base, and
  `head_commit` from the commit answer (`id`, `tree_id`, `message`, `timestamp`, and `author` and
  `committer` as `name` and `email`).
- `pull_request` (`enqueued`): `number` and `pull_request` the pull request answer.

Each git identity's `name` (a commit's author and committer) became `scrubbed-name-1`, since the
scrub keeps a person's name. Python's `json.dump` wrote each body with two-space indentation and a
final newline, and that body was put through `packages/envoy/scripts/scrub-github-fixture` (SHA256
`325213aeecfaa3fd8d3c9d362236b62b5d84735667324ed6224488d2cf3cd0e9`) under jq 1.7, whose output is the
committed file; the four files that hold a git identity were assembled and scrubbed again on
2026-12-28 between 06:12:45Z and 06:13:07Z. The scrub's scan reads `gate.sh` in the workflow job's
step name as a host; that token is in the scan's exemption list (`hostExemptions`).

- Raw SHA256 is of the assembled body before the scrub.
- Use: `internal/webhook`'s tests of the stored CI copy (`TestTheStoredCICopyHoldsTheFieldsDispatchReads`,
  `TestMeasureStoredCICopyExamples`) and `internal/dispatch/cievents`'s test that a copy and its whole
  body write the same record.

### legion-check_run-completed.json

- Source: check run 159234952281 (`test-x86_64 (13)`, GitHub Actions) of suite 139174311603.
- Raw SHA256: `3c39378d7543ef50dbd8393667a62baf8b7acc9dfa815818c9dfd154e59b88dd`
- Committed SHA256: `45b3c53dcf4d106f01c593452e2e0c6974bc34c6ccae80011dee53a4a4fdd430`

### legion-check_run-completed-output.json

- Source: check run 159191149851 (`merge-window`, Legion's App), with an output title and summary.
- Raw SHA256: `1e489cc5e0347c6c4fecae1700f8c8287de72c562295240595fc884507194754`
- Committed SHA256: `ef472f327f7b33cce95f7e9b9bdc891d19fb2c198d216961f008f2d57cc8b7f7`

### legion-check_suite-completed.json

- Source: check suite 139174311603 (GitHub Actions).
- Raw SHA256: `3dae3d450da4a1973603b87067e317220f79f8845d5ac4da0587b90e5636d2ac`
- Committed SHA256: `3b12325e58ef1194e47cea719e1e57b27021eedfef69051f64b2e626c14c60f2`

### legion-workflow_job-completed.json

- Source: job 159224946187 (`gate`) of workflow run 51505636774.
- Raw SHA256: `9282f793c6883ffb706b26cecb5be795de4ab91cae5848e6142d8112b9de8bf9`
- Committed SHA256: `173629f02a99e4a6adf1393f62bcbe09db13a75ceb9e7ffd53577f082586938f`

### legion-workflow_run-completed.json

- Source: workflow run 51505636774 (`CI`), attempt 2.
- Raw SHA256: `4234ea16e9233acf0c1115e4467ccccad7488194bb66e8dd63e056e2cabc640a`
- Committed SHA256: `2f4da99c5a5dcd00ff9eda3b4850f01db40fd9eef2edfdbda9c7baec0a4a56bf`

### legion-status-failure.json

- Source: commit `0518b38bca6ac3c59cfc355dd687c4ada05e1055`; the status's own members are made up.
- Raw SHA256: `2b24f8cdf7343fe3feb0e2cb8f5fb956dbfde648ae5e1c33e7473c8a5adca42c`
- Committed SHA256: `31fe149317f22b55e4157a44f14d0304b7fa6063fc4423986c77a289d02c703d`

### legion-merge_group-checks_requested.json

- Source: commit `0518b38bca6ac3c59cfc355dd687c4ada05e1055` and pull request 12955's base.
- Raw SHA256: `5c8e32b242e4f1a9ab79263d322ba625935a5fe5de735b75ff385356ce832828`
- Committed SHA256: `890177693d9eedc3b3a020cdac7a8d6e48d84985a28e810b3f50f82f49a58e42`

### legion-pull_request-enqueued.json

- Source: pull request 12955.
- Raw SHA256: `12f90af974fe8b2ed73eab89bbc32ca35d9316f82c51a92f3f03c7f0eb311a3b`
- Committed SHA256: `169f38016d17717976c0ec4b37764e784f7fc0dcf3040bbaad8be001c976ca2b`

## The lists of a commit beside the single reads of its objects

`head-lists.json` is not a webhook example: it holds GitHub REST answers about one commit of a public repository, whose workflows had ended.
The members `runs`, `suites`, `checks` and `jobs` are lists:

- `GET /repos/{o}/{r}/actions/runs?head_sha=<sha>`
- `GET /repos/{o}/{r}/commits/<sha>/check-suites`
- `GET /repos/{o}/{r}/commits/<sha>/check-runs?filter=all`
- `GET /repos/{o}/{r}/actions/runs/<id>/jobs?filter=all`, of the run with two attempts

The member `alone` holds the single reads of the same objects by kind: 4 attempts of 3 workflow runs, 3 check suites, 6 check runs and 5 jobs.
Each of the three runs has a suite of its own, and one check run (`govet`) was made by a step of a workflow.

The 22 calls ran on 2026-12-30 between 20:24:35Z and 20:25:59Z, read-only, all answered 200.
They were joined into one object with jaq 3.1.1, which kept only the entries that the test needs and set each list's `total_count` to their number.
That join also cut `head_commit`, `actor`, `triggering_actor` and `steps`, and emptied `pull_requests`: they hold names of people, which the scrub leaves, and no reader of the answers takes them.
The object was then put through `packages/envoy/scripts/scrub-github-fixture` (SHA256 `325213aeecfaa3fd8d3c9d362236b62b5d84735667324ed6224488d2cf3cd0e9`), whose output is the committed file.

- Source: reviewdog/action-golangci-lint at commit `3fec17b014cc9e12bd2ec1b2bf3f9da09b207e81`; workflow runs 52313159509 (two attempts), 52313159557 and 52313159608.
- Raw SHA256: `d9cb47861b8426d0ca62ab935710e0aa6c795fce070a8626961242cd5525733c`, of the joined object before the scrub.
- Committed SHA256: `a8f70c866b81fbc2dc3998597ffbacde0df18a00e261bf63be4331246deae4c7`
- Redactions: 3 logins, 30 numeric ids, 21 node ids; ids mapped inside 220 string fields; hosts in 1587 fields.
- Use: `internal/dispatch/cievents`'s test of the recovery's lists (`TestOneListAnswersTheOwedObjectsOfAHead`).
