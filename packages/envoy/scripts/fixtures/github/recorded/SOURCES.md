# GitHub's recorded webhook examples

These are octokit/webhooks' public examples, not captured production requests.
Every JSON file is the scrub command's unedited output from its source URL below.

## Source and reconstruction

The source is octokit/webhooks' `payload-examples/api.github.com` at commit `aa80c24a3f55354465b8b1438d33dd5602956d0d`.
The read that selected the pin was `gh api repos/octokit/webhooks/commits/main --jq .sha`, between 2026-12-07T12:05:32Z and 2026-12-07T12:05:45Z.
The example names came from `gh api 'repos/octokit/webhooks/contents/payload-examples/api.github.com/<event>?ref=aa80c24a3f55354465b8b1438d33dd5602956d0d' --jq '.[].name'` at 2026-12-07T12:05:45Z.
The four `workflow_job` source names are the pinned directory's `queued.payload.json`, `in_progress.payload.json`, `waiting.payload.json` and `completed.success.with-organization.payload.json`.

All 26 source URLs were fetched with `curl -fsSL` on 2026-12-11, between 07:44:24Z and 07:44:28Z, and put through `packages/envoy/scripts/scrub-github-fixture` under jq 1.7 (`/usr/bin/jq --version`: `jq-1.7`).
The scrub command's SHA256 is `8de8a3d919a22f54d595b5ab86b0b4daf755e2e0f2f0cadf70506ce5aab92a84`.
Every invocation exited 0 with empty standard error.

For each entry, fetch its source URL to `raw.json`, then run from the repository root:

```sh
packages/envoy/scripts/scrub-github-fixture raw.json > scrubbed.json
```

The raw SHA256 is of the downloaded body, before parsing or scrubbing.
The committed SHA256 is of the complete scrubbed file, including its final newline.
Compare `raw.json` and `scrubbed.json` with that entry's raw and committed hashes, respectively.

## Redaction rules

- Each `login` and `username` becomes `scrubbed-login-<n>`, with a `[bot]` suffix kept.
  Occurrences of that login as a word in another string, in any letter case, take the same replacement, including before a clone URL's `.git`.
- Each URL's and git address's host becomes `example.invalid`; its scheme, user, port, path and query stay.
- Each email becomes `<scrubbed login>@example.invalid`.
  Its local part reuses the login's number, ignoring a numeric noreply prefix and a `[bot]` suffix.
- Each distinct numeric `id` or `*_id` becomes `1000000 + <n>`; each distinct nonempty `node_id` or `*_node_id` becomes `SCRUBBED_NODE_ID_<n>`.
  The same input value takes the same replacement throughout one body.
- Every other JSON value stays as published, including mapper fields, display names and numbers inside URLs or text.
  jq writes two-space indentation, the input key order and a final newline.
  The command refuses a body it cannot scrub whole rather than accepting a partial redaction.

Each entry counts distinct login, numeric-id and node-id replacements.
Host and email counts are counts of fields containing those rewrites, not of distinct hosts or email addresses.
All entries use only these rules; none has a manual redaction or mapper-field change.

## Uses that retain these bytes

A `github/<event>/<action>` pair below is present in `packages/envoy/loadtest/cmd/webhook-corpus/mix/provisional-2026-12-07.json`.
`github/push/none` has the action `none`, the listener's label for an event with no action, and reads `push.json`.
`recordedName` and `loadPayload` read the matching file; the generator records its SHA256 before compacting and padding the delivery body.
A derived pair below is also present in that mix, with this file as its `From` in `derived.go`.

The CI encoded-size use is R20 of the processor's issue, dispatch://INFRA-8421/spec#b-ip-ci-lane, which names its test `TestTheCILaneMeasuresEachKind` in `packages/envoy/internal/intake/processor/cilane_test.go` and these files.
That test reads the four named `workflow_job` files and every `check_run-*.json` and `workflow_run-*.json` as separate rows, measuring the source bytes and SHA256 and the compact payload and Envelope sizes.
Those sizes are observed sizes of examples, not a bound on GitHub deliveries.
The processor and its CI measurement and state-table consumer tests are not in this checkout.
They belong to that later issue.

## Payloads

### check_run-completed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_run/completed.payload.json
- Raw SHA256: `0c8bef19e50e4c66848fe3c109efdf1ccc70429ce9d866beb7c2898af0950aae`
- Committed SHA256: `dd68aeea7f2e020f5abaf7d02c201700a28384e9a263f55e31cfdf4c57fccfc3`
- Redactions: 2 logins, 7 numeric ids, 6 node ids; hosts in 105 fields; no emails.
- Use: pair `github/check_run/completed`; the CI encoded-size measurement above; the sender's own shape through `intaketest.GitHubFixture(t, ciFixture)` in `packages/envoy/internal/intake/processor/state_table_test.go`, where `ciFixture` is `recorded/check_run-completed.json` and `TestTheDeliveryStateTable` reads it for its CI-delivery row.
  The corpus uses this example for its two minute templates (2 MiB and 25 MiB) and the CI-lane phase's 604,604,194 volume bytes, padding only `check_run.output.text` without changing the committed file.

### check_run-created.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_run/created.payload.json
- Raw SHA256: `8069451675364ecc525291405fb5480382a69472128f1937d626397f01143f6f`
- Committed SHA256: `cb8df60321cb6196582f0a851b90bc9b3f4c9ec89738e7bc8df12c5855cbbd48`
- Redactions: 2 logins, 8 numeric ids, 7 node ids; hosts in 108 fields; no emails.
- Use: pair `github/check_run/created`; the CI encoded-size measurement above.

### check_run-rerequested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_run/rerequested.payload.json
- Raw SHA256: `ce4ff9104eaefff2d75e3e5c1ebed15853e306fa00dea5a71d4ef2bf22b7e12b`
- Committed SHA256: `93e05d2dcb8a951bce22e11d52eb3d199ad2aba0380d596293780275f04d6b4d`
- Redactions: 2 logins, 7 numeric ids, 6 node ids; hosts in 106 fields; no emails.
- Use: the CI encoded-size measurement above, as its own `check_run`/`rerequested` sample.
  This pair is not in the provisional mix.

### check_suite-completed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_suite/completed.payload.json
- Raw SHA256: `d5b668706ebe781379d7357a477b226b389d151218e864536970a80d24274703`
- Committed SHA256: `cea4524b277483ad5bd8a0ef04c9de1752b475e452072b8c600d3ab6bc348e9e`
- Redactions: 2 logins, 6 numeric ids, 5 node ids; hosts in 85 fields; emails in 2 fields.
- Use: pair `github/check_suite/completed`.

### check_suite-requested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/check_suite/requested.payload.json
- Raw SHA256: `75686067cb3cbfe9d2d14a90e991b4dcbf9aba20b0641b5b85f2c2b88345c764`
- Committed SHA256: `76fdb5518bbf30e0ae5b7703a44ca072c8943fc419dfbef88a7669aa4212a3c6`
- Redactions: 2 logins, 6 numeric ids, 6 node ids; hosts in 82 fields; emails in 2 fields.
- Use: pair `github/check_suite/requested`.

### issue_comment-created.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issue_comment/created.payload.json
- Raw SHA256: `d68665d981f7bcbdaf1d9475a192926a541fdfcb0f371e0cac21dee6cf61e992`
- Committed SHA256: `bccb4cde9aa7766675c0071793159915b2a304859a21db67482fa1c6bcb7bfa3`
- Redactions: 1 login, 6 numeric ids, 6 node ids; hosts in 141 fields; no emails.
- Use: pair `github/issue_comment/created`.

### issue_comment-deleted.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issue_comment/deleted.payload.json
- Raw SHA256: `8e5af43c377e1374572c3362cd214fb2931507c17404448a7cf0018ac5671d2c`
- Committed SHA256: `35775b9c586ffa847421a4b05f0d400df9759bed6e791507f58a41fa9a2ca739`
- Redactions: 1 login, 6 numeric ids, 6 node ids; hosts in 141 fields; no emails.
- Use: pair `github/issue_comment/deleted`.

### issue_comment-edited.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issue_comment/edited.payload.json
- Raw SHA256: `c7f2e99a18b8edbdcb139af989a0f1dbcc3c5b0e124d442a23a5b849f1861c18`
- Committed SHA256: `5614131e1d46340010af51820deffcd14c183844611d5243c10546d510035d2c`
- Redactions: 1 login, 6 numeric ids, 6 node ids; hosts in 141 fields; no emails.
- Use: pair `github/issue_comment/edited`.

### issues-edited.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/edited.payload.json
- Raw SHA256: `fc4f63367b3f9555f95a3680c82b8ab8fa554dbbac977be6d5425f6c00aafa2d`
- Committed SHA256: `8379dceaa6685f0c2ae4a001e703f39ae4a59c47e6dacbc5038cb3df0cbac6a0`
- Redactions: 1 login, 5 numeric ids, 5 node ids; hosts in 125 fields; no emails.
- Use: pair `github/issues/edited`; `From` for derived pair `github/issues/closed` in `derived.go`.

### issues-opened.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/issues/opened.payload.json
- Raw SHA256: `1ea1371002b77529f6cf97deb68533261b5c71f081ac360fe275933289de5ece`
- Committed SHA256: `a69d8bbc1cd4bba1e7594f48d86d87064c16c4e5834e7d42c444be00499da0e6`
- Redactions: 1 login, 5 numeric ids, 5 node ids; hosts in 125 fields; no emails.
- Use: pair `github/issues/opened`.

### merge_group-checks_requested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/merge_group/checks_requested.payload.json
- Raw SHA256: `aad36521fd4aaa2398dd87a06ec1b4aca49b4be9d52ece82a91d104f50204874`
- Committed SHA256: `fb90a772fa0fa3c141229d6c7d851fa7b2971ab6d30b39006347a9bdb6a5eb8f`
- Redactions: 2 logins, 4 numeric ids, 3 node ids; hosts in 74 fields; emails in 2 fields.
- Use: pair `github/merge_group/checks_requested`; `From` for derived pair `github/merge_group/destroyed` in `derived.go`.

### pull_request-closed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/closed.payload.json
- Raw SHA256: `938c4ee2271312ff3ce6821bb485a46e414e6ba3c202ca2d8611dd8ebc3128f9`
- Committed SHA256: `6043a47a220304352fe58db8dd41cf85f72f99c9042102389dbd791c892f2c4a`
- Redactions: 2 logins, 6 numeric ids, 5 node ids; hosts in 253 fields; no emails.
- Use: pair `github/pull_request/closed`.

### pull_request-labeled.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/labeled.payload.json
- Raw SHA256: `3bcb80a38ae2356c619ce3799655ee6a0bbc62245b9371ff3e4263c92cc67556`
- Committed SHA256: `429985a0f794f926430df4073a85a8fc85794e3b87d2d30c5f543ba702ada2bc`
- Redactions: 2 logins, 7 numeric ids, 6 node ids; hosts in 281 fields; no emails.
- Use: pair `github/pull_request/labeled`.

### pull_request-opened.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/opened.payload.json
- Raw SHA256: `d34772e6b4b912586626b71101fd7e9f529943866c895dcb3381ec476003e834`
- Committed SHA256: `af46414b0a6482ed7a65ba3ea05f0f37f5ae9fac85e6a3332cc8c70704846bf9`
- Redactions: 2 logins, 6 numeric ids, 5 node ids; hosts in 253 fields; no emails.
- Use: pair `github/pull_request/opened`.

### pull_request-ready_for_review.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/ready_for_review.payload.json
- Raw SHA256: `5813ae8083eed1f8325fdffd56742e3815af2172d472204da9f67b57eb0b5407`
- Committed SHA256: `59fd936d9ed52e9e739896ee7caa9d6c1705fc995e8ebe6fcfd3bc06e0f737d2`
- Redactions: 2 logins, 5 numeric ids, 4 node ids; hosts in 253 fields; no emails.
- Use: pair `github/pull_request/ready_for_review`.

### pull_request-review_requested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/review_requested.payload.json
- Raw SHA256: `a84e09ebd653011dde1b024f41435db058461ac9da0785bead7673d847fb1313`
- Committed SHA256: `cfb129393794fc91fbd2d606487c58e6cc55b89442c095165267fe16d7885d33`
- Redactions: 3 logins, 7 numeric ids, 6 node ids; hosts in 273 fields; no emails.
- Use: pair `github/pull_request/review_requested`.

### pull_request-synchronize.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request/synchronize.payload.json
- Raw SHA256: `f44e3cd19cbaab487e59bfe89ce571661927247c229ccd051238c73f5c014792`
- Committed SHA256: `14ed33d5d4954218abe14c3aaef188a30f59c373457817756f9f70fd99b77648`
- Redactions: 2 logins, 6 numeric ids, 5 node ids; hosts in 253 fields; no emails.
- Use: pair `github/pull_request/synchronize`; `From` for derived pairs `github/pull_request/edited`, `github/pull_request/dequeued` and `github/pull_request/enqueued` in `derived.go`.

### pull_request_review-submitted.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request_review/submitted.payload.json
- Raw SHA256: `3a2b94e3a7a3a9842987f0de9e9475be270986ad94109eb0af59c97e95936658`
- Committed SHA256: `a5f2a5fd39e4e98ab630711a3bd86a674448e2744b575afacbc06d86ff3b7043`
- Redactions: 2 logins, 7 numeric ids, 6 node ids; hosts in 269 fields; no emails.
- Use: pair `github/pull_request_review/submitted`; `From` for derived pairs `github/pull_request_review/edited` and `github/pull_request_review/dismissed` in `derived.go`.

### pull_request_review_comment-created.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/pull_request_review_comment/created.payload.json
- Raw SHA256: `3fc2e5b79685badc42ead3525f2f6335b5732cd1bed6cc6607679d5c7fbac39b`
- Committed SHA256: `286f7b40926815c99907903119d3529572efe09a529096b61c73b880c6655f36`
- Redactions: 2 logins, 8 numeric ids, 6 node ids; hosts in 272 fields; no emails.
- Use: pair `github/pull_request_review_comment/created`.

### push.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/push/payload.json
- Raw SHA256: `909b4665b3d1ee7c6c0430f0d4d25167169954e57bfb0c80c9f70152b5fed288`
- Committed SHA256: `ec077a8be81c2f7bb1fd2d5587400f4dd21c4a4d4ee293dc4d4b25a950fe866b`
- Redactions: 1 login, 2 numeric ids, 2 node ids; hosts in 67 fields; emails in 2 fields.
- Use: pair `github/push/none`.

### workflow_job-completed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_job/completed.success.with-organization.payload.json
- Raw SHA256: `f33321c9b60f3cdfea0a23889b9184da8e324bbfcd0f21718431c932a8726f25`
- Committed SHA256: `9c6894e10074826f1fe05364b98c623448ae2cb6f1ad0af4a498f8d91f042e10`
- Redactions: 2 logins, 7 numeric ids, 4 node ids; hosts in 78 fields; no emails.
- Use: the CI encoded-size measurement above, as its required `workflow_job`/`completed` sample.
  This pair is not in the provisional mix.

### workflow_job-in_progress.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_job/in_progress.payload.json
- Raw SHA256: `66a2ea86df36db49d37e24fa919eb4eb0ae3346ef130b316843ea01a751f87fb`
- Committed SHA256: `deeefa8215d7a6a8ef2235ae8c5ebe2c58e823037a8204fb6745d874a42f5a2c`
- Redactions: 2 logins, 8 numeric ids, 5 node ids; hosts in 70 fields; no emails.
- Use: the CI encoded-size measurement above, as its required `workflow_job`/`in_progress` sample.
  This pair is not in the provisional mix.

### workflow_job-queued.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_job/queued.payload.json
- Raw SHA256: `7c926d30418a61e763caa44a6b39b947688b8de44c9f2bf87e4e1f78a2e60cc8`
- Committed SHA256: `0724f1d4faac7198060ce3d96aa53ff18cde314f6b2cc8772f6b10ee905172b9`
- Redactions: 2 logins, 8 numeric ids, 5 node ids; hosts in 70 fields; no emails.
- Use: the CI encoded-size measurement above, as its required `workflow_job`/`queued` sample.
  This pair is not in the provisional mix.

### workflow_job-waiting.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_job/waiting.payload.json
- Raw SHA256: `1648163eb50586408b741b497a58a689163f935bca38cc3ed57e62ac9fdd8c47`
- Committed SHA256: `49131ee25bb2e5eb8d775c7fe186e8aa621cec34d816b700b3fd0da4fd375579`
- Redactions: 1 login, 5 numeric ids, 5 node ids; hosts in 71 fields; no emails.
- Use: the CI encoded-size measurement above, as its required `workflow_job`/`waiting` sample.
  This pair is not in the provisional mix.

### workflow_run-completed.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_run/completed.payload.json
- Raw SHA256: `57eccd50c2f8be579477d5c8c7e0197b9fc64978688e149c97352185b163506a`
- Committed SHA256: `bbd6d20724c33a29f95bfd91c333de6b97fe77671bedf503791198bb963bfb89`
- Redactions: 4 logins, 6 numeric ids, 6 node ids; hosts in 211 fields; emails in 2 fields.
- Use: pair `github/workflow_run/completed`; the CI encoded-size measurement above.

### workflow_run-requested.json

- Source: https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/workflow_run/requested.payload.json
- Raw SHA256: `7c138d81024bf83c6b15ef76fad884ec8d577e3e94be282d9a84b4c599b0871d`
- Committed SHA256: `d6a958e70c751a44f2b7b583a9d7544536f3c23bf18659ea8b21b637371e5de3`
- Redactions: 4 logins, 6 numeric ids, 6 node ids; hosts in 211 fields; emails in 2 fields.
- Use: pair `github/workflow_run/requested`; `From` for derived pair `github/workflow_run/in_progress` in `derived.go`; the CI encoded-size measurement above.
