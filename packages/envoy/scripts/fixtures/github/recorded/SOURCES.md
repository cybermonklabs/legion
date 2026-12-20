# GitHub's recorded webhook examples

Most of these are octokit/webhooks' public examples, not captured production requests.
The 11 under "Captures of the legion-envoy App's deliveries" are real deliveries of that App, each read from a public repository.
Every JSON file is the scrub command's unedited output from the source its entry names.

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
The 26 entries under "The typed mappers' examples" come from the same pinned commit, and their raw bodies are archived as dispatch://INFRA-7056/artifact/octokit-own-raw-bodies-infra7056-zip version 1.
On 2026-12-13, between 11:16:01Z and 11:16:32Z, the scrub command whose SHA256 is `59f7f3815f7342ecca2c486612b89ff862383b010e609c216b464d4935ce5134`, with the corpus generator of the same tree named by `WEBHOOK_CORPUS`, wrote the committed file of each of those 26 entries and of the 11 captures below, from the raw body that each entry's raw SHA256 names, under jq 1.7.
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

Each entry under "The typed mappers' examples", "The authority events' examples" and "Captures of the legion-envoy App's deliveries" is kept by its golden under `packages/contracts/fixtures/github-envelopes/recorded/`, which `TestGithubEnvelopeGoldens` (`packages/envoy/internal/contracts/golden_test.go`) holds to the envelopes it maps from the entry's payload.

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

## The typed mappers' examples

### check_run-requested_action.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_run/requested_action.payload.json
- Raw SHA256: `0feacd80e7bb2190ab1a3f1709467c9f148293f2bf01d788e90561276a8711cd`
- Committed SHA256: `05739d80473e843456f2e80bb5a654f3730b04feac22c1a654d080dc9cf40ea5`
- Redactions: 4 logins (`scrubbed-login-1` to `scrubbed-login-4`), 2 of them only in a mention, 8 numeric ids (`1000001` to `1000008`), 8 node ids; ids mapped inside 9 string fields (`annotations_url`, `avatar_url`, `html_url`, `url`); hosts in 115 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/check_run-requested_action.json` of `TestGithubEnvelopeGoldens`.

### check_suite-rerequested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_suite/rerequested.payload.json
- Raw SHA256: `ea073f821bb1b16dab364d0e34dd711e601763471fc8de1ace190d373a23fd16`
- Committed SHA256: `4db4776921fcc013d2a6ecb5731db44a67dde78e600bf3475b25eb2a510cf7de`
- Redactions: 3 logins (`scrubbed-login-1` to `scrubbed-login-3`), 8 numeric ids (`1000001` to `1000008`), 7 node ids; ids mapped inside 5 string fields (`avatar_url`, `check_runs_url`, `url`); hosts in 87 fields; 1 email address (`scrubbed-login-2@example.invalid`).
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/check_suite-rerequested.json` of `TestGithubEnvelopeGoldens`.

### issues-assigned.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/assigned.payload.json
- Raw SHA256: `89fb55eea684a7e5c8f1d2ca3deb535e8c9affb95918aa6986a060825eeb1997`
- Committed SHA256: `1cb8f5eb3a76aac2505f278b2bb44a0205eb6e5f1736f879da27a9c9e68423ba`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 5 numeric ids (`1000001` to `1000005`), 5 node ids; ids mapped inside 7 string fields (`avatar_url`); hosts in 137 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-assigned.json` of `TestGithubEnvelopeGoldens`.

### issues-deleted.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/deleted.payload.json
- Raw SHA256: `f383608c654cc127403148005c7e434c3f4d07dee8bb53c114083ab6f3ca8361`
- Committed SHA256: `77c040e76c7642a0bc9ba87950e2446a1850519ca386fcfce4ce042109f00ec1`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 6 numeric ids (`1000001` to `1000006`), 6 node ids; ids mapped inside 6 string fields (`avatar_url`); hosts in 126 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-deleted.json` of `TestGithubEnvelopeGoldens`.

### issues-demilestoned.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/demilestoned.payload.json
- Raw SHA256: `0346704dea941c884cd216abfaa1e2f42833b74595a40ae50cb23740a88d1dd2`
- Committed SHA256: `e373b82f83caf407b6ca9604bee20534fd51a0f8e90d3bfe59a7d34734b85180`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 5 numeric ids (`1000001` to `1000005`), 5 node ids; ids mapped inside 5 string fields (`avatar_url`); hosts in 117 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-demilestoned.json` of `TestGithubEnvelopeGoldens`.

### issues-labeled.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/labeled.payload.json
- Raw SHA256: `3dad29fe34322cf1950124aeabcd9fc9e54defe0a1a6866beba7bbce2af8d909`
- Committed SHA256: `02ab3668fb636189a7a4c635d66756223d621a2e9b8b0a5b41dbb83f9cecb78e`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 5 numeric ids (`1000001` to `1000005`), 5 node ids; ids mapped inside 6 string fields (`avatar_url`); hosts in 126 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-labeled.json` of `TestGithubEnvelopeGoldens`.

### issues-locked.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/locked.payload.json
- Raw SHA256: `8a800ae159c7dea2683cc6dec9664b74457c45fb192423824f36e07cc77f717e`
- Committed SHA256: `9311472d8ba52aa0e87cdec37b634942420b83a1c9503ac9ef1d268b9c2f256a`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 4 numeric ids (`1000001` to `1000004`), 4 node ids; ids mapped inside 4 string fields (`avatar_url`); hosts in 98 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-locked.json` of `TestGithubEnvelopeGoldens`.

### issues-milestoned.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/milestoned.payload.json
- Raw SHA256: `f52ee2b0b9fc813fa4c437efe75fc7a20a129a635c612ae4d99b6d38d41d464a`
- Committed SHA256: `e17d3d9140fda6d789a4e884a4e225da4fe71b857f27f318f1adf7f48d6aaf5c`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 5 numeric ids (`1000001` to `1000005`), 5 node ids; ids mapped inside 7 string fields (`avatar_url`); hosts in 144 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-milestoned.json` of `TestGithubEnvelopeGoldens`.

### issues-pinned.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/pinned.payload.json
- Raw SHA256: `a8452a0734d9b2fe3efa78795125fa5029a9d2bba6a1fe40241fc69f1181a24d`
- Committed SHA256: `8062859670ad0c475145efe4f59455b14a555658b830c4cbafb8a9e2526380b1`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 4 numeric ids (`1000001` to `1000004`), 4 node ids; ids mapped inside 4 string fields (`avatar_url`); hosts in 97 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-pinned.json` of `TestGithubEnvelopeGoldens`.

### issues-reopened.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/reopened.payload.json
- Raw SHA256: `dc00ef5a465081d01220dc646743d250deca05c2e4211cff8b16b584d56398dc`
- Committed SHA256: `38b5240b74d91f6ed33f15ad5553b1e057c4b279e6c90973d99e63d56f719cf2`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 6 numeric ids (`1000001` to `1000006`), 6 node ids; ids mapped inside 6 string fields (`avatar_url`); hosts in 126 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-reopened.json` of `TestGithubEnvelopeGoldens`.

### issues-transferred.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/transferred.payload.json
- Raw SHA256: `ff2f6ad3a73a503de13904b194cc25cd6d82c80596c8a104c9e2db532f9f0e87`
- Committed SHA256: `a68bf15916eedae20cf72b2cc3686a71e5512a508ab09145ae54b245ad11d1b6`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 8 numeric ids (`1000001` to `1000008`), 8 node ids; ids mapped inside 9 string fields (`avatar_url`, `ssh_url`); hosts in 198 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-transferred.json` of `TestGithubEnvelopeGoldens`.

### issues-unassigned.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/unassigned.payload.json
- Raw SHA256: `ca11a61fed1f8f2dc7746b4c5258741b79e1e56b43d71770b1bfec1be49adc7f`
- Committed SHA256: `aeba65290453455baf0ecf388e8815c29320ffe785ab30ac335d96e184ff2526`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 5 numeric ids (`1000001` to `1000005`), 5 node ids; ids mapped inside 7 string fields (`avatar_url`); hosts in 137 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-unassigned.json` of `TestGithubEnvelopeGoldens`.

### issues-unlabeled.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/unlabeled.payload.json
- Raw SHA256: `4ad6f55fecb858ed8df3ad1cf63503922fc867f7069d89b6ba7a5bc6dc17aa7c`
- Committed SHA256: `8d86b9d59057fbf5e537b0360eef09ae0bc624c6b9ddee85d0f51dee44a9280f`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 4 numeric ids (`1000001` to `1000004`), 4 node ids; ids mapped inside 4 string fields (`avatar_url`); hosts in 99 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-unlabeled.json` of `TestGithubEnvelopeGoldens`.

### issues-unlocked.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/unlocked.payload.json
- Raw SHA256: `c286936423a105fd48b3d3128d3f83bd4ddb78cc7f2d2a7abeb203b8b56513be`
- Committed SHA256: `2187aee162454e455bf6ac8c4338e05783371bb5494b357dc56c1a5b3ec7d54a`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 4 numeric ids (`1000001` to `1000004`), 4 node ids; ids mapped inside 4 string fields (`avatar_url`); hosts in 98 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-unlocked.json` of `TestGithubEnvelopeGoldens`.

### issues-unpinned.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/unpinned.payload.json
- Raw SHA256: `7c987c72996eac75ec33e3d1ef5a3f22fc012e9c085f959cf081586527ebccaf`
- Committed SHA256: `aba0f97d04bf250ff7431a9683a9f5a9cde39667a3c1e01dfe45b5c739cafb14`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 4 numeric ids (`1000001` to `1000004`), 4 node ids; ids mapped inside 4 string fields (`avatar_url`); hosts in 97 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-unpinned.json` of `TestGithubEnvelopeGoldens`.

### pull_request-assigned.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/assigned.payload.json
- Raw SHA256: `98cf85253bed8baca1d94f27f7837597b80411fb69b5437cf245e5482887e129`
- Committed SHA256: `fd48e5c31ec9c65846b99a4e0a970564848451a24f1aab380743a3a92d33124d`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 6 numeric ids (`1000001` to `1000006`), 5 node ids; ids mapped inside 10 string fields (`avatar_url`); hosts in 265 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-assigned.json` of `TestGithubEnvelopeGoldens`.

### pull_request-converted_to_draft.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/converted_to_draft.payload.json
- Raw SHA256: `6f447cf7fdb05aba2e17b8c3a62f95bac1c34ce51158ecbfa9d08b9b9a7a1036`
- Committed SHA256: `7dcf4f20dec414dc4281af76ca0d8a1ed5fd3fb6317153bd29cba56814952152`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 5 numeric ids (`1000001` to `1000005`), 4 node ids; ids mapped inside 9 string fields (`avatar_url`); hosts in 253 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-converted_to_draft.json` of `TestGithubEnvelopeGoldens`.

### pull_request-locked.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/locked.payload.json
- Raw SHA256: `cfc03b1409de405ed51ad51b19584197c321e69cd824b9446f07058af9bfc76b`
- Committed SHA256: `4f2c46c5ea2a8e0570d9884c5056efe974ecfec3acbb7ecef1719da20eb0943b`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 6 numeric ids (`1000001` to `1000006`), 5 node ids; ids mapped inside 9 string fields (`avatar_url`); hosts in 253 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-locked.json` of `TestGithubEnvelopeGoldens`.

### pull_request-reopened.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/reopened.payload.json
- Raw SHA256: `2d48bbbfcc3673ad8acccc09479a21f945b75e9b42a3673e04ed051b31ce00ba`
- Committed SHA256: `14934a4b94934517168eea7cb99d4f37efc5c5f7e2667fa2e1a6a8877c166efd`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 6 numeric ids (`1000001` to `1000006`), 5 node ids; ids mapped inside 9 string fields (`avatar_url`); hosts in 253 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-reopened.json` of `TestGithubEnvelopeGoldens`.

### pull_request-review_request_removed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/review_request_removed.payload.json
- Raw SHA256: `7208bb8b9611cb7b7626fa8e7df4e34a9b7b22bcc81951c428440106fe64f037`
- Committed SHA256: `9a3f081cc798eddaea6ca8302281777643335681a761fd0797a27cd3662fefe3`
- Redactions: 3 logins (`scrubbed-login-1` to `scrubbed-login-3`), 7 numeric ids (`1000001` to `1000007`), 6 node ids; ids mapped inside 11 string fields (`avatar_url`); hosts in 273 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-review_request_removed.json` of `TestGithubEnvelopeGoldens`.

### pull_request-unassigned.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/unassigned.payload.json
- Raw SHA256: `e5445669ef0acf413d238584fe33537e5e35f6c633584befb0631733bda50ada`
- Committed SHA256: `79c2f28d575388e27b764adb059c767a0479a285e13c557eb5e477bbbef1fa71`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 6 numeric ids (`1000001` to `1000006`), 6 node ids; ids mapped inside 11 string fields (`avatar_url`); hosts in 280 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-unassigned.json` of `TestGithubEnvelopeGoldens`.

### pull_request-unlabeled.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/unlabeled.payload.json
- Raw SHA256: `276f20eee1dd8a6f626d7c1bcc80630e3229a70d0260d39087d830ce5b07bdb7`
- Committed SHA256: `e3de63ef30ec9b3df74a5b4a0edf9ed9a2f7181f5e7f0a017e6d1edea5264a8f`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 5 numeric ids (`1000001` to `1000005`), 5 node ids; ids mapped inside 8 string fields (`avatar_url`); hosts in 242 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-unlabeled.json` of `TestGithubEnvelopeGoldens`.

### pull_request-unlocked.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/unlocked.payload.json
- Raw SHA256: `6c2e567657e923b20519827fe4fabdcf41bb7da04c5308568913b73e1002a6b7`
- Committed SHA256: `b1af4ff263d4da0e82e3f8eaea31d4a12c5e6986f2ccd765294190f2847ebbf6`
- Redactions: 1 login (`scrubbed-login-1` to `scrubbed-login-1`), 5 numeric ids (`1000001` to `1000005`), 5 node ids; ids mapped inside 8 string fields (`avatar_url`); hosts in 241 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-unlocked.json` of `TestGithubEnvelopeGoldens`.

### pull_request_review-dismissed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request_review/dismissed.payload.json
- Raw SHA256: `9974c28fa68ade00d93c1a0f5d85d71d2493bb333b99221b905877899ded91d8`
- Committed SHA256: `129e8269f88dd03da0eca6f3706cf90c1947ac80c2562c76d2db9cccee375783`
- Redactions: 3 logins (`scrubbed-login-1` to `scrubbed-login-3`), 8 numeric ids (`1000001` to `1000008`), 7 node ids; ids mapped inside 13 string fields (`avatar_url`, `href`, `html_url`); hosts in 277 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request_review-dismissed.json` of `TestGithubEnvelopeGoldens`.

### pull_request_review_comment-deleted.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request_review_comment/deleted.payload.json
- Raw SHA256: `df6d4c3782435492cdd2f09cc48069303a680151908645195ea8af1de3304246`
- Committed SHA256: `d47a5dd5627e2f53b5a32473903036d4b5f56bf278fd1d1508ba0aa1e17ac40d`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 8 numeric ids (`1000001` to `1000008`), 6 node ids; ids mapped inside 15 string fields (`avatar_url`, `href`, `html_url`, `url`); hosts in 272 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request_review_comment-deleted.json` of `TestGithubEnvelopeGoldens`.

### pull_request_review_comment-edited.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request_review_comment/edited.payload.json
- Raw SHA256: `aabaf1cb6fe322c9125e53ed97bba5da037d74dc46c5b6d1a2dec992528a8293`
- Committed SHA256: `0dd780e3357b279a4d4e9cc11342cf1b4ed6083f073c95c62e8f967d32333ea9`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 8 numeric ids (`1000001` to `1000008`), 6 node ids; ids mapped inside 15 string fields (`avatar_url`, `href`, `html_url`, `url`); hosts in 272 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request_review_comment-edited.json` of `TestGithubEnvelopeGoldens`.

## The authority events' examples

These 12 entries are the recorded payloads of the GitHub authority events (`repository`, `installation`, `installation_repositories` and `github_app_authorization`), whose mappers are declared in `packages/envoy/internal/contracts/github_<event>.go`.
They come from the same pinned commit as the octokit examples above.
Nine source URLs were fetched with `curl -fsSL` on 2026-12-18, between 09:37:24Z and 09:37:26Z.
GitHub publishes no example of `repository` `archived`, `unarchived` or `deleted`, so each of those three raw bodies is the `privatized` example with its action set, `jq --arg a <action> '.action = $a' privatized.json`, as `main`'s own `packages/envoy/internal/contracts/testdata/github-events/repository.deleted.mutated.json` is; its entry gives that command, and its raw SHA256 is of jq 1.7's output.
On 2026-12-18, between 09:37:26Z and 09:37:35Z, the scrub command whose SHA256 is `59f7f3815f7342ecca2c486612b89ff862383b010e609c216b464d4935ce5134`, with the corpus generator of the same tree named by `WEBHOOK_CORPUS`, wrote each committed file from its raw body, under jq 1.7.
Every invocation exited 0 with empty standard error.
The eight raw bodies of the published examples are byte for byte the `.provider-example.json` files of `packages/envoy/internal/contracts/testdata/github-events/`.
The redaction counts are read from each committed file.

### github_app_authorization-revoked.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/github_app_authorization/revoked.payload.json
- Raw SHA256: `11fc2a3e51813eca5031978d66ef03b6b59c430ec5e18d4bd02a0cecc8c98aac`
- Committed SHA256: `df23fdaca60fa0d81a6515239a769270ed6cbc28b8b22308065bdbceb538ecfb`
- Redactions: 1 login (`scrubbed-login-1`), 1 numeric id (`1000001`), 1 node id; hosts in 12 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/github_app_authorization-revoked.json` of `TestGithubEnvelopeGoldens`.

### installation-deleted.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/installation/deleted.payload.json
- Raw SHA256: `f0abcca486a57a321aa1b740696003848fa8b7ccbc636226cc11e56d8ee84fa8`
- Committed SHA256: `3998f6747668c28783b726c38cdef2ea5b7340796501383ebd2145fa27eba72f`
- Redactions: 1 login (`scrubbed-login-1`), 5 numeric ids (`1000001` to `1000005`), 2 node ids; ids mapped inside 2 string fields (`access_tokens_url`, `html_url`); hosts in 27 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/installation-deleted.json` of `TestGithubEnvelopeGoldens`.

### installation-suspend.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/installation/suspend.payload.json
- Raw SHA256: `9d49aa312ba51a71783798606a81c3454aee5e9c3af283bc17b6264b44b315e7`
- Committed SHA256: `0fb1eddb271a388a48a48486adc4b0922374b3f7a55303cada9fee6ede390603`
- Redactions: 1 login (`scrubbed-login-1`), 3 numeric ids (`1000001` to `1000003`), 1 node id; ids mapped inside 5 string fields (`access_tokens_url`, `avatar_url`, `html_url`); hosts in 39 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/installation-suspend.json` of `TestGithubEnvelopeGoldens`.

### installation_repositories-removed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/installation_repositories/removed.payload.json
- Raw SHA256: `92a8731c5f773d030db373a2e7a860cef6fcda91faeacf651f300965102693ce`
- Committed SHA256: `4e21201f07fc682a624d92d541ecb03085b3990ecbaeb4a9f8d98a617320d4b9`
- Redactions: 1 login (`scrubbed-login-1`), 5 numeric ids (`1000001` to `1000005`), 2 node ids; ids mapped inside 2 string fields (`access_tokens_url`, `html_url`); hosts in 27 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/installation_repositories-removed.json` of `TestGithubEnvelopeGoldens`.

### repository-archived.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/repository/privatized.payload.json, with its action set to `archived`: `jq --arg a archived '.action = $a'`.
- Raw SHA256: `8119e6c68f02f06cf1776547b424d52c7df75773940c661367b3fe63cdad4705`
- Committed SHA256: `b1308599204b68c88a72aae1459138f33da16a7520ef720c52d52433733f41a8`
- Redactions: 1 login (`scrubbed-login-1`), 2 numeric ids (`1000001` to `1000002`), 2 node ids; ids mapped inside 2 string fields (`avatar_url`); hosts in 66 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/repository-archived.json` of `TestGithubEnvelopeGoldens`.

### repository-created.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/repository/created.payload.json
- Raw SHA256: `e1f8b0ea6444ca88bc833ae6314ba71fdd3f0333d9b30f0b4139a5517b6799a2`
- Committed SHA256: `f184f7b4e213d777fe856fd7e4191026ca6c9eb244f3b3c743f344fd5556561c`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 3 numeric ids (`1000001` to `1000003`), 3 node ids; ids mapped inside 3 string fields (`avatar_url`); hosts in 74 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/repository-created.json` of `TestGithubEnvelopeGoldens`.

### repository-deleted.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/repository/privatized.payload.json, with its action set to `deleted`: `jq --arg a deleted '.action = $a'`.
- Raw SHA256: `4a6fcf441ec8818a6ebe18e882d6a83784ccf00aba608c482e25e7c31c9d3ea9`
- Committed SHA256: `5b395ae74027d3476ed0c4f21f1234ba259ca90b8e1c9aca546ff8fd1d80359c`
- Redactions: 1 login (`scrubbed-login-1`), 2 numeric ids (`1000001` to `1000002`), 2 node ids; ids mapped inside 2 string fields (`avatar_url`); hosts in 66 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/repository-deleted.json` of `TestGithubEnvelopeGoldens`.

### repository-privatized.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/repository/privatized.payload.json
- Raw SHA256: `ac5edc9cac942f55df4c579b463d21c2ed5af600b7291afebe67f955cb109539`
- Committed SHA256: `c51d405f46d666a59c2b94946e22858a4ca25ff9ee296f8c86a22b6bad168d1a`
- Redactions: 1 login (`scrubbed-login-1`), 2 numeric ids (`1000001` to `1000002`), 2 node ids; ids mapped inside 2 string fields (`avatar_url`); hosts in 66 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/repository-privatized.json` of `TestGithubEnvelopeGoldens`.

### repository-publicized.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/repository/publicized.payload.json
- Raw SHA256: `b5506580d8ccc706bbd08439d4232231f6e7dd654b27de6ea2e856d2f2b82144`
- Committed SHA256: `5b3eb9a1813bdb6163299b2d46f6f0c01215de9cd58389b7a7d9164b768f7af5`
- Redactions: 1 login (`scrubbed-login-1`), 2 numeric ids (`1000001` to `1000002`), 2 node ids; ids mapped inside 2 string fields (`avatar_url`); hosts in 66 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/repository-publicized.json` of `TestGithubEnvelopeGoldens`.

### repository-renamed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/repository/renamed.payload.json
- Raw SHA256: `6ba2ed56cf24f20f4f120cc385fce45af4a2688c91e0faaeb03ae04a8dca605d`
- Committed SHA256: `3b69185f138c0ed61e6cdce5bc7cf7a6f6431430bd9234d64352ade86d9608ed`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 4 numeric ids (`1000001` to `1000004`), 4 node ids; ids mapped inside 3 string fields (`avatar_url`); hosts in 74 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/repository-renamed.json` of `TestGithubEnvelopeGoldens`.

### repository-transferred.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/repository/transferred.payload.json
- Raw SHA256: `ab45092b8db4eafc28bd3289bba301c31672660a8eebbdc37a6525dff7076d83`
- Committed SHA256: `2b6dea7335b497f15778bc99e35c5722fa9affb375b7ae154f7d1bf2a6d96b1a`
- Redactions: 3 logins (`scrubbed-login-1` to `scrubbed-login-3`), 4 numeric ids (`1000001` to `1000004`), 4 node ids; ids mapped inside 2 string fields (`avatar_url`); hosts in 78 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/repository-transferred.json` of `TestGithubEnvelopeGoldens`.

### repository-unarchived.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/repository/privatized.payload.json, with its action set to `unarchived`: `jq --arg a unarchived '.action = $a'`.
- Raw SHA256: `e259f7aac6a01a6a0c337ebec512d794ff8c16a708f8e4d4a440ff6a8e7a2c92`
- Committed SHA256: `fd5b82a007a35ffa3397e1208dc4f70442f93cda02b67f6dae7f090728a35bf4`
- Redactions: 1 login (`scrubbed-login-1`), 2 numeric ids (`1000001` to `1000002`), 2 node ids; ids mapped inside 2 string fields (`avatar_url`); hosts in 66 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/repository-unarchived.json` of `TestGithubEnvelopeGoldens`.

## Captures of the legion-envoy App's deliveries

Each body below is the request payload of one delivery of the GitHub App `legion-envoy`, read with `GET /app/hook/deliveries/<id>` through the broker profile `LEGION_ENVOY_APP_CAPTURE`, under a grant that a person approved on the broker.
Before each body read, a read of the repository by its id (`GET /repositories/<id>` with `GITHUB_READ --target theorem-labs`) answered `public`; no body of a private or internal repository was read.
Only the payload was kept, never the delivery's headers.
Each entry gives its grant, its delivery, the visibility read before its body read, and the archive that holds its raw body.
The scrub run is the one of 2026-12-13 above: each raw body was taken from the archive member its entry names, checked against its raw SHA256, and scrubbed.

### issues-closed.json

- Capture: Captured from the `legion-envoy` App's own webhook delivery record for `issues`, action `closed`, not taken from GitHub's examples: the delivery of an event that this issue's fixture run made in cybermonklabs/legion, the repository the person selected (dispatch://INFRA-6725/ask/28d87f1d-c111-424b-9ab8-e146405920fd#b-b5).
- Source: GitHub's `GET /app/hook/deliveries/3858955152287342612` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `3e2dfdb5-af51-439a-aa0f-6600a9bb73c7`.
- Approval: `sami@theorem.dev` at 2026-12-11T06:29:26Z (the broker decision records `2026-12-11T06:29:26.513568Z`), for 3600 s.
- Fixture: The fixture run `20261211T050417Z-ef79bcde` opened and closed the one fixture-only issue cybermonklabs/legion#8809 to produce this event; GitHub recorded the close at 2026-12-11T05:13:42Z. The payload's `issue.number` is `8809`. The run's record is dispatch://INFRA-7056/artifact/fixture-run-20261211t050417z-ef79bcde-zip.
- Delivery: id `3858955152287342612`, GUID `a22c4a50-f521-11f1-89e7-6146db62b488`, event `issues`, action `closed`, delivered_at `2026-12-11T05:13:43.939Z`, redelivery `false`, status `200`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before this body read, GitHub reported visibility `public` at read_at `2026-12-11T06:36:24Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-11T06:36:26Z`; found on listing page `1138` of a read from the head of the listing, which took only deliveries of that repository made at or after the run's start (2026-12-11T05:04:17Z) and kept a body only when its payload named the run's own issue or pull request, as `captured/issues-closed.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Raw SHA256: `8b24c2048654c905a1337c19a07f37e7901fce7cb342da766144755cbab6826c`
- Raw archive: dispatch://INFRA-7056/artifact/real-capture-raw-bodies-infra7056-zip version 1, member `raw/issues-closed.json`.
- Committed SHA256: `cc1fcfc53a52e8f948b8532c843ca58a69fd7478fa28cb9d25e1ccfaecb4a9d2`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 7 numeric ids (`1000001` to `1000007`), 7 node ids; ids mapped inside 3 string fields (`avatar_url`); hosts in 98 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/issues-closed.json` of `TestGithubEnvelopeGoldens`.

### merge_group-destroyed.json

- Capture: Captured from the `legion-envoy` App's own webhook delivery record for `merge_group`, action `destroyed`, not taken from GitHub's examples: the real merge-queue delivery for pull request cybermonklabs/legion#8461.
- Source: GitHub's `GET /app/hook/deliveries/3858730211140960270` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `d2061e53-5b8a-47e6-9cd1-11fc5f9f0cd4`.
- Why #8461: 99 of the repository's last 100 merges (2026-12-09T15:02Z through 2026-12-10T19:41Z) had no merge-queue event, so no day's deliveries could be relied on for a queue pair. Pull request #8461 alone went through the queue: added at 2026-12-09T23:57:45Z and removed by hand at 2026-12-10T00:07:55Z. No test event and no test pull request was made for this capture.
- Approval: `sami@theorem.dev` at 2026-12-10T23:03:08Z (the broker decision records `2026-12-10T23:03:08.603682Z`), for 3600 s, of a request that named only #8461's three queue pairs near 2026-12-10T00:10Z.
- Seek: GitHub's listing cursors read `v1_<delivery id>` (the first page's `Link` header named `v1_3858907392225837072`). The listing `GET /app/hook/deliveries?per_page=100` was started, as approved, at the cursor `v1_3858730539041810616`, whose page ran from delivered_at `2026-12-10T00:10:30.136Z` back to `2026-12-10T00:10:24.672Z`, and read 132 pages back to `2026-12-09T23:57:46.752Z` between 2026-12-10T23:11:50Z and 2026-12-10T23:12:56Z. This body is that historical #8461 window's delivery, not one from a read of the listing's head.
- Delivery: id `3858730211140960270`, GUID `c07b3d12-f42d-11f1-8152-8c961b7fc405`, event `merge_group`, action `destroyed`, delivered_at `2026-12-10T00:07:57.53Z`. The payload's `merge_group.head_ref` names `pr-8461`, and its `reason` is `dequeued`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before this body read, GitHub reported visibility `public` at read_at `2026-12-10T23:12:08Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-10T23:12:11Z`; found on page `33` of the listing counted from that cursor, as `captured/merge_group-destroyed.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Raw SHA256: `a1df290de750d94a63eefdd2bf27188d7a02b03b597678d5093b4a4d3d411b14`
- Raw archive: dispatch://INFRA-7056/artifact/real-capture-raw-bodies-infra7056-zip version 1, member `raw/merge_group-destroyed.json`.
- Committed SHA256: `0c49bda2dcca75db9d858733d0fcf8ea05e6b808c27deee2b390e7e97a01f08c`
- Redactions: 4 logins (`scrubbed-login-1` to `scrubbed-login-4`), 5 numeric ids (`1000001` to `1000005`), 6 node ids; ids mapped inside 3 string fields (`avatar_url`); hosts in 81 fields; 2 email addresses (`scrubbed-login-3@example.invalid`, `scrubbed-login-4@example.invalid`).
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/merge_group-destroyed.json` of `TestGithubEnvelopeGoldens`.

### pull_request-auto_merge_disabled.json

- Capture: Captured from the `legion-envoy` App's own webhook delivery record for `pull_request`, action `auto_merge_disabled`, not taken from GitHub's examples: the delivery of an event that this issue's corrective fixture run made in cybermonklabs/legion, the repository the person selected (dispatch://INFRA-6725/ask/28d87f1d-c111-424b-9ab8-e146405920fd#b-b5). It replaces the first run's capture of the same action (plan v83 and v84), whose bytes stay as history in dispatch://INFRA-7056/artifact/fixture-run-20261211t050417z-ef79bcde-zip.
- Source: GitHub's `GET /app/hook/deliveries/3858989282072985622` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `673d1847-bc2c-471a-a1c3-f8565c86d11a`.
- Approval: `sami@theorem.dev` at 2026-12-11T15:14:52Z (the broker decision records `2026-12-11T15:14:52.136603Z`), for 3600 s.
- Fixture: The corrective fixture run `20261211T080425Z-9551a9c8` (plan v83's "Corrective fixture run") disabled auto-merge on its own fixture pull request cybermonklabs/legion#8893 in its one ordered request (enable, disable, close) to produce this event; GitHub's timeline recorded it at 2026-12-11T09:38:34Z. The payload's `pull_request.number` is `8893` and its head is `9cb64d4a91cf3b47e010266bba955b621e608ed8`. The run's record is dispatch://INFRA-7056/artifact/corrective-fixture-run-20261211t080425z-9551a9c8-zip.
- Delivery: id `3858989282072985622`, GUID `a2b9a088-f546-11f1-92df-853fbefc3308`, event `pull_request`, action `auto_merge_disabled`, delivered_at `2026-12-11T09:38:36.854Z`, redelivery `false`, status `200`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before this body read, GitHub reported visibility `public` at read_at `2026-12-11T15:50:21Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-11T15:50:22Z`; found on listing page `4907` of a read from the head of the listing, which took only deliveries of that repository made at or after the run's start and kept a body only when its payload named the run's own pull requests, as `captured/pull_request-auto_merge_disabled.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Raw SHA256: `0beb73b4c59792815794553067f4e75918eee77d82a31c5fe1678c25968b5247`
- Raw archive: dispatch://INFRA-7056/artifact/corrective-fixture-run-20261211t080425z-9551a9c8-zip version 3, member `capture/out/raw/pull_request-auto_merge_disabled.json`.
- Committed SHA256: `ecad437b4a1e91707553b1ef308cc0ce176018e6660d1ecf4983cb4238c9ad63`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 6 numeric ids (`1000001` to `1000006`), 7 node ids; ids mapped inside 7 string fields (`avatar_url`); hosts in 244 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-auto_merge_disabled.json` of `TestGithubEnvelopeGoldens`.

### pull_request-auto_merge_enabled.json

- Capture: Captured from the `legion-envoy` App's own webhook delivery record for `pull_request`, action `auto_merge_enabled`, not taken from GitHub's examples: the delivery of an event that this issue's corrective fixture run made in cybermonklabs/legion, the repository the person selected (dispatch://INFRA-6725/ask/28d87f1d-c111-424b-9ab8-e146405920fd#b-b5). It replaces the first run's capture of the same action (plan v83 and v84), whose bytes stay as history in dispatch://INFRA-7056/artifact/fixture-run-20261211t050417z-ef79bcde-zip.
- Source: GitHub's `GET /app/hook/deliveries/3858989280680476688` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `673d1847-bc2c-471a-a1c3-f8565c86d11a`.
- Approval: `sami@theorem.dev` at 2026-12-11T15:14:52Z (the broker decision records `2026-12-11T15:14:52.136603Z`), for 3600 s.
- Fixture: The corrective fixture run `20261211T080425Z-9551a9c8` (plan v83's "Corrective fixture run") enabled auto-merge on its own fixture pull request cybermonklabs/legion#8893 in its one ordered request (enable, disable, close) to produce this event; GitHub's timeline recorded it at 2026-12-11T09:38:34Z. The payload's `pull_request.number` is `8893` and its head is `9cb64d4a91cf3b47e010266bba955b621e608ed8`. The run's record is dispatch://INFRA-7056/artifact/corrective-fixture-run-20261211t080425z-9551a9c8-zip.
- Delivery: id `3858989280680476688`, GUID `a2366ede-f546-11f1-884d-87cdc817a445`, event `pull_request`, action `auto_merge_enabled`, delivered_at `2026-12-11T09:38:36.158Z`, redelivery `false`, status `200`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before this body read, GitHub reported visibility `public` at read_at `2026-12-11T15:50:23Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-11T15:50:23Z`; found on listing page `4907` of a read from the head of the listing, which took only deliveries of that repository made at or after the run's start and kept a body only when its payload named the run's own pull requests, as `captured/pull_request-auto_merge_enabled.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Raw SHA256: `e7a5cc2f03fe7edbdd85cf8331894a98721204d75af6df949c439c658f380f0e`
- Raw archive: dispatch://INFRA-7056/artifact/corrective-fixture-run-20261211t080425z-9551a9c8-zip version 3, member `capture/out/raw/pull_request-auto_merge_enabled.json`.
- Committed SHA256: `6679eed01439e9b7ac16457716d45ad1a1301c85ea428301fdcecbf83f014a3e`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 6 numeric ids (`1000001` to `1000006`), 7 node ids; ids mapped inside 7 string fields (`avatar_url`); hosts in 244 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-auto_merge_enabled.json` of `TestGithubEnvelopeGoldens`.

### pull_request-demilestoned.json

- Capture: Captured from the `legion-envoy` App's own webhook delivery record for `pull_request`, action `demilestoned`, not taken from GitHub's examples: the delivery of an event that this issue's corrective fixture run made in cybermonklabs/legion, the repository the person selected (dispatch://INFRA-6725/ask/28d87f1d-c111-424b-9ab8-e146405920fd#b-b5). It replaces the first run's capture of the same action (plan v83 and v84), whose bytes stay as history in dispatch://INFRA-7056/artifact/fixture-run-20261211t050417z-ef79bcde-zip.
- Source: GitHub's `GET /app/hook/deliveries/3858980300707078148` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `673d1847-bc2c-471a-a1c3-f8565c86d11a`.
- Approval: `sami@theorem.dev` at 2026-12-11T15:14:52Z (the broker decision records `2026-12-11T15:14:52.136603Z`), for 3600 s.
- Fixture: The corrective fixture run `20261211T080425Z-9551a9c8` (plan v83's "Corrective fixture run") removed its own milestone 2 (`Webhook delivery fixture 20261211T080425Z-9551a9c8`) from its own draft fixture pull request cybermonklabs/legion#8891 to produce this event; GitHub's timeline recorded it at 2026-12-11T08:28:52Z. The payload's `pull_request.number` is `8891` and its head is `58cde867ef91ae6234f7e27d5e9682cd2081d354`. The run's record is dispatch://INFRA-7056/artifact/corrective-fixture-run-20261211t080425z-9551a9c8-zip.
- Delivery: id `3858980300707078148`, GUID `e60c8ca6-f53c-11f1-9e16-33d56a82ca95`, event `pull_request`, action `demilestoned`, delivered_at `2026-12-11T08:28:54.558Z`, redelivery `false`, status `200`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before this body read, GitHub reported visibility `public` at read_at `2026-12-11T15:58:44Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-11T15:58:46Z`; found on listing page `6080` of a read from the head of the listing, which took only deliveries of that repository made at or after the run's start and kept a body only when its payload named the run's own pull requests, as `captured/pull_request-demilestoned.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Raw SHA256: `599b7be150a8e5ddfd1acaae696ed806bb477f25971153d85d7ace0f9785e414`
- Raw archive: dispatch://INFRA-7056/artifact/corrective-fixture-run-20261211t080425z-9551a9c8-zip version 3, member `capture/out/raw/pull_request-demilestoned.json`.
- Committed SHA256: `70f7e9eda790b964bf4fdfa3b1e9cc96996dc4ba14e14ff79bff897ca4914bdf`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 7 numeric ids (`1000001` to `1000007`), 8 node ids; ids mapped inside 7 string fields (`avatar_url`); hosts in 259 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-demilestoned.json` of `TestGithubEnvelopeGoldens`.

### pull_request-dequeued.json

- Capture: Captured from the `legion-envoy` App's own webhook delivery record for `pull_request`, action `dequeued`, not taken from GitHub's examples: the real merge-queue delivery for pull request cybermonklabs/legion#8461.
- Source: GitHub's `GET /app/hook/deliveries/3858730212516691976` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `d2061e53-5b8a-47e6-9cd1-11fc5f9f0cd4`.
- Why #8461: 99 of the repository's last 100 merges (2026-12-09T15:02Z through 2026-12-10T19:41Z) had no merge-queue event, so no day's deliveries could be relied on for a queue pair. Pull request #8461 alone went through the queue: added at 2026-12-09T23:57:45Z and removed by hand at 2026-12-10T00:07:55Z. No test event and no test pull request was made for this capture.
- Approval: `sami@theorem.dev` at 2026-12-10T23:03:08Z (the broker decision records `2026-12-10T23:03:08.603682Z`), for 3600 s, of a request that named only #8461's three queue pairs near 2026-12-10T00:10Z.
- Seek: GitHub's listing cursors read `v1_<delivery id>` (the first page's `Link` header named `v1_3858907392225837072`). The listing `GET /app/hook/deliveries?per_page=100` was started, as approved, at the cursor `v1_3858730539041810616`, whose page ran from delivered_at `2026-12-10T00:10:30.136Z` back to `2026-12-10T00:10:24.672Z`, and read 132 pages back to `2026-12-09T23:57:46.752Z` between 2026-12-10T23:11:50Z and 2026-12-10T23:12:56Z. This body is that historical #8461 window's delivery, not one from a read of the listing's head.
- Delivery: id `3858730212516691976`, GUID `c084cef4-f42d-11f1-9a9a-7228fb61185e`, event `pull_request`, action `dequeued`, delivered_at `2026-12-10T00:07:58.145Z`. The payload's `number` is `8461`, and its `reason` is `MANUAL`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before this body read, GitHub reported visibility `public` at read_at `2026-12-10T23:12:05Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-10T23:12:08Z`; found on page `33` of the listing counted from that cursor, as `captured/pull_request-dequeued.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Raw SHA256: `5d8c04ded22a4f0fc31b5a297b637f962fb02759a113d5f8f0cb95b9b3e0f423`
- Raw archive: dispatch://INFRA-7056/artifact/real-capture-raw-bodies-infra7056-zip version 1, member `raw/pull_request-dequeued.json`.
- Committed SHA256: `f7ff628c5337e1e8bc49625132a8500760fa4b0ca21549cb79af670511206d2b`
- Redactions: 3 logins (`scrubbed-login-1` to `scrubbed-login-3`), 7 numeric ids (`1000001` to `1000007`), 8 node ids; ids mapped inside 9 string fields (`avatar_url`); hosts in 244 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-dequeued.json` of `TestGithubEnvelopeGoldens`.

### pull_request-edited.json

- Capture: Captured from the `legion-envoy` App's own webhook delivery record for `pull_request`, action `edited`, not taken from GitHub's examples.
- Source: GitHub's `GET /app/hook/deliveries/3858896564227424268` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `bef5ebb8-29b7-475e-b06c-bb6257735b4c`.
- Approval: `sami@theorem.dev` at 2026-12-10T21:39:54Z (the broker decision records `2026-12-10T21:39:54.88028Z`).
- Delivery: id `3858896564227424268`, GUID `1c4c4c76-f4e2-11f1-943c-b48cff5f97ad`, event `pull_request`, action `edited`, delivered_at `2026-12-10T21:39:01.734Z`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before the body read, GitHub reported visibility `public` at read_at `2026-12-10T21:40:00Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-10T21:40:07Z`; found on listing page `9` (source `listing`), as `captured/pull_request-edited.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Raw SHA256: `acb24b59b37025fdb86060c18bcc2a8541f7ca778f77cb96f47e594f053e7029`
- Raw archive: dispatch://INFRA-7056/artifact/real-capture-raw-bodies-infra7056-zip version 1, member `raw/pull_request-edited.json`.
- Committed SHA256: `8cd6a99eaa7ebf0f182a818df7cf88e53f0305d635e38ce9634907988fafbd48`
- Redactions: 4 logins (`scrubbed-login-1` to `scrubbed-login-4`), 1 of them only in a mention, 20 numeric ids (`1000001` to `1000020`), 21 node ids; ids mapped inside 7 string fields (`avatar_url`); hosts in 260 fields; 1 email address (`scrubbed-login-3@example.invalid`).
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-edited.json` of `TestGithubEnvelopeGoldens`.

### pull_request-enqueued.json

- Capture: Captured from the `legion-envoy` App's own webhook delivery record for `pull_request`, action `enqueued`, not taken from GitHub's examples: the real merge-queue delivery for pull request cybermonklabs/legion#8461.
- Source: GitHub's `GET /app/hook/deliveries/3858728900804739092` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `d2061e53-5b8a-47e6-9cd1-11fc5f9f0cd4`.
- Why #8461: 99 of the repository's last 100 merges (2026-12-09T15:02Z through 2026-12-10T19:41Z) had no merge-queue event, so no day's deliveries could be relied on for a queue pair. Pull request #8461 alone went through the queue: added at 2026-12-09T23:57:45Z and removed by hand at 2026-12-10T00:07:55Z. No test event and no test pull request was made for this capture.
- Approval: `sami@theorem.dev` at 2026-12-10T23:03:08Z (the broker decision records `2026-12-10T23:03:08.603682Z`), for 3600 s, of a request that named only #8461's three queue pairs near 2026-12-10T00:10Z.
- Seek: GitHub's listing cursors read `v1_<delivery id>` (the first page's `Link` header named `v1_3858907392225837072`). The listing `GET /app/hook/deliveries?per_page=100` was started, as approved, at the cursor `v1_3858730539041810616`, whose page ran from delivered_at `2026-12-10T00:10:30.136Z` back to `2026-12-10T00:10:24.672Z`, and read 132 pages back to `2026-12-09T23:57:46.752Z` between 2026-12-10T23:11:50Z and 2026-12-10T23:12:56Z. This body is that historical #8461 window's delivery, not one from a read of the listing's head.
- Delivery: id `3858728900804739092`, GUID `547730ea-f42c-11f1-84e8-7f4ea45dad41`, event `pull_request`, action `enqueued`, delivered_at `2026-12-09T23:57:47.345Z`. The payload's `number` is `8461`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before this body read, GitHub reported visibility `public` at read_at `2026-12-10T23:12:54Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-10T23:12:56Z`; found on page `132` of the listing counted from that cursor, as `captured/pull_request-enqueued.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Raw SHA256: `0bc341f3867e1185437ea9345c402c51c3bf833b9380751f277bf6849b5c044a`
- Raw archive: dispatch://INFRA-7056/artifact/real-capture-raw-bodies-infra7056-zip version 1, member `raw/pull_request-enqueued.json`.
- Committed SHA256: `d42360035c3e0acb6380fa122efca08ddd6d9e26b443f9432f1aa662d8445c8f`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 6 numeric ids (`1000001` to `1000006`), 7 node ids; ids mapped inside 7 string fields (`avatar_url`); hosts in 244 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-enqueued.json` of `TestGithubEnvelopeGoldens`.

### pull_request-milestoned.json

- Capture: Captured from the `legion-envoy` App's own webhook delivery record for `pull_request`, action `milestoned`, not taken from GitHub's examples: the delivery of an event that this issue's corrective fixture run made in cybermonklabs/legion, the repository the person selected (dispatch://INFRA-6725/ask/28d87f1d-c111-424b-9ab8-e146405920fd#b-b5). It replaces the first run's capture of the same action (plan v83 and v84), whose bytes stay as history in dispatch://INFRA-7056/artifact/fixture-run-20261211t050417z-ef79bcde-zip.
- Source: GitHub's `GET /app/hook/deliveries/3858980296659566598` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `673d1847-bc2c-471a-a1c3-f8565c86d11a`.
- Approval: `sami@theorem.dev` at 2026-12-11T15:14:52Z (the broker decision records `2026-12-11T15:14:52.136603Z`), for 3600 s.
- Fixture: The corrective fixture run `20261211T080425Z-9551a9c8` (plan v83's "Corrective fixture run") set its own milestone 2 (`Webhook delivery fixture 20261211T080425Z-9551a9c8`) on its own draft fixture pull request cybermonklabs/legion#8891 to produce this event; GitHub's timeline recorded it at 2026-12-11T08:28:51Z. The payload's `pull_request.number` is `8891` and its head is `58cde867ef91ae6234f7e27d5e9682cd2081d354`. The run's record is dispatch://INFRA-7056/artifact/corrective-fixture-run-20261211t080425z-9551a9c8-zip.
- Delivery: id `3858980296659566598`, GUID `e5064de2-f53c-11f1-9005-c92504f53463`, event `pull_request`, action `milestoned`, delivered_at `2026-12-11T08:28:52.682Z`, redelivery `false`, status `200`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before this body read, GitHub reported visibility `public` at read_at `2026-12-11T15:58:47Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-11T15:58:48Z`; found on listing page `6081` of a read from the head of the listing, which took only deliveries of that repository made at or after the run's start and kept a body only when its payload named the run's own pull requests, as `captured/pull_request-milestoned.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Raw SHA256: `96cda5127f12f7c2de5316b554cb799bb558b4ad3992a7853dd9dd61e446b455`
- Raw archive: dispatch://INFRA-7056/artifact/corrective-fixture-run-20261211t080425z-9551a9c8-zip version 3, member `capture/out/raw/pull_request-milestoned.json`.
- Committed SHA256: `c43b2af34268be276d89ee192986e09a30e528b2158e5c29e8707dc1931d589f`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 7 numeric ids (`1000001` to `1000007`), 8 node ids; ids mapped inside 7 string fields (`avatar_url`); hosts in 274 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request-milestoned.json` of `TestGithubEnvelopeGoldens`.

### pull_request_review-edited.json

- Capture: Captured from the `legion-envoy` App's own webhook delivery record for `pull_request_review`, action `edited`, not taken from GitHub's examples.
- Source: GitHub's `GET /app/hook/deliveries/3858884815373819914` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `bef5ebb8-29b7-475e-b06c-bb6257735b4c`.
- Approval: `sami@theorem.dev` at 2026-12-10T21:39:54Z (the broker decision records `2026-12-10T21:39:54.88028Z`).
- Delivery: id `3858884815373819914`, GUID `5f2d0ccc-f4d5-11f1-94e6-66c1b7687124`, event `pull_request_review`, action `edited`, delivered_at `2026-12-10T20:07:50.706Z`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before the body read, GitHub reported visibility `public` at read_at `2026-12-10T21:40:00Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-10T21:48:03Z`; found on listing page `1230` (source `listing`), as `captured/pull_request_review-edited.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Raw SHA256: `4e16378de38c2311e8b840c1b59f8357d95fcd1a1777d96d728d98810aeb468a`
- Raw archive: dispatch://INFRA-7056/artifact/real-capture-raw-bodies-infra7056-zip version 1, member `raw/pull_request_review-edited.json`.
- Committed SHA256: `deca519533452595d167f6c853a97376e9302ec7ad7ad54d63ab5d5a6f1de37e`
- Redactions: 3 logins (`scrubbed-login-1` to `scrubbed-login-3`), 8 numeric ids (`1000001` to `1000008`), 9 node ids; ids mapped inside 9 string fields (`avatar_url`, `href`, `html_url`); hosts in 263 fields; no email addresses.
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/pull_request_review-edited.json` of `TestGithubEnvelopeGoldens`.

### workflow_run-in_progress.json

- Capture: Captured from the `legion-envoy` App's own webhook delivery record for `workflow_run`, action `in_progress`, not taken from GitHub's examples.
- Source: GitHub's `GET /app/hook/deliveries/3858896643944357900` for the App `legion-envoy`, read through the broker profile `LEGION_ENVOY_APP_CAPTURE` under grant request `bef5ebb8-29b7-475e-b06c-bb6257735b4c`.
- Approval: `sami@theorem.dev` at 2026-12-10T21:39:54Z (the broker decision records `2026-12-10T21:39:54.88028Z`).
- Delivery: id `3858896643944357900`, GUID `3252b816-f4e2-11f1-93bc-c096977db554`, event `workflow_run`, action `in_progress`, delivered_at `2026-12-10T21:39:38.828Z`.
- Repository: id `1146927990`, full_name `cybermonklabs/legion`. Before the body read, GitHub reported visibility `public` at read_at `2026-12-10T21:40:00Z`, read_by `GITHUB_READ --target theorem-labs, GET /repositories/<id>`.
- Body read: `2026-12-10T21:40:01Z`; found on listing page `2` (source `listing`), as `captured/workflow_run-in_progress.json` records.
- Retained body: only the delivery's request payload was kept, never its headers.
- Raw SHA256: `c84f2bc3238e2f1c202a2c59f500bfd02b56e249d35959e493d93f060590bcdb`
- Raw archive: dispatch://INFRA-7056/artifact/real-capture-raw-bodies-infra7056-zip version 1, member `raw/workflow_run-in_progress.json`.
- Committed SHA256: `b94d5b938736ac279643b517df235fe6b447913c3785a02a55ca26a52a805634`
- Redactions: 2 logins (`scrubbed-login-1` to `scrubbed-login-2`), 9 numeric ids (`1000001` to `1000009`), 9 node ids; ids mapped inside 15 string fields (`artifacts_url`, `avatar_url`, `cancel_url`, `check_suite_url`, `html_url`, `jobs_url`, `logs_url`, `rerun_url`, `url`, `workflow_url`); hosts in 219 fields; 1 email address (`scrubbed-login-1@example.invalid`).
- Use: the golden `packages/contracts/fixtures/github-envelopes/recorded/workflow_run-in_progress.json` of `TestGithubEnvelopeGoldens`.
