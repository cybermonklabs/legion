# Full CI run 53266138518 on 9d785c11512d, job 164955941637
2027-01-02T07:37:53.7589003Z FAIL: //packages/dispatch:e2e_full_shard_1060 (Exit 1) (see /home/runner/.cache/bazel/_bazel_runner/7ea8abfdd9e2923c7b3e5db1a4a56447/execroot/_main/bazel-out/k8-fastbuild/testlogs/packages/dispatch/e2e_full_shard_1060/test.log)
2027-01-02T07:37:53.7632674Z INFO: From Testing //packages/dispatch:e2e_full_shard_1060:
2027-01-02T07:37:53.7659045Z ==================== Test output for //packages/dispatch:e2e_full_shard_1060:
2027-01-02T07:37:53.7660194Z test-path.sh: the parent of test-setup.sh, process 1 (exe), is neither linux-sandbox nor process-wrapper, so LEGION_ACTION_DEADLINE_MS counts from test-setup.sh's own start
2027-01-02T07:37:53.7666384Z DISPATCH_E2E_MODULE_TIMING_BEGIN {"version":3,"boundary":"playwright-1.64.1:awaited-loader-calls","invocationId":"25480679-af0a-422c-8dee-52be05e9f07f","runnerPid":328,"nodeVersion":"v24.22.3","argv":["/bazel_exec_root/bazel-out/k8-fastbuild/bin/packages/dispatch/e2e_ful
2027-01-02T07:37:53.7672609Z startup phase 1798875390.553 Playwright loaded its config
2027-01-02T07:37:53.7673585Z startup phase 1798875390.554 Chromium network shim ready
2027-01-02T07:37:53.7674407Z startup phase 1798875390.554 browser stacks begin
2027-01-02T07:37:53.7675133Z startup phase 1798875391.216 stack 0's Postgres files ready
2027-01-02T07:37:53.7675777Z e2e/harness-postgres.ts: waiting, with no bound of its own, until stack 0's Postgres takes connections (pg_ctl -w start)
2027-01-02T07:37:53.7676403Z startup phase 1798875391.267 stack 2's Postgres files ready
2027-01-02T07:37:53.7677021Z e2e/harness-postgres.ts: waiting, with no bound of its own, until stack 2's Postgres takes connections (pg_ctl -w start)
2027-01-02T07:37:53.7677636Z startup phase 1798875391.27 stack 3's Postgres files ready
2027-01-02T07:37:53.7678256Z e2e/harness-postgres.ts: waiting, with no bound of its own, until stack 3's Postgres takes connections (pg_ctl -w start)
2027-01-02T07:37:53.7679023Z startup phase 1798875391.275 stack 1's Postgres files ready
2027-01-02T07:37:53.7858426Z (node:2355) Warning: The 'NO_COLOR' env is ignored due to the 'FORCE_COLOR' env being set.
2027-01-02T07:37:53.7859451Z (Use `node --trace-warnings ...` to show where the warning was created)
2027-01-02T07:37:53.7860431Z Skipping host requirements validation logic because `PLAYWRIGHT_SKIP_VALIDATE_HOST_REQUIREMENTS` env variable is set.
2027-01-02T07:37:53.7862141Z   ✓  17 [webkit] › e2e/issue-page-q.e2e.ts:863:1 › a late Decisions foot after a reader act and a live focus loss keeps focus on the body and scrolls nothing @webkit (5.4s)
2027-01-02T07:37:53.7864168Z   ✓  18 [webkit] › e2e/issue-page-q.e2e.ts:999:1 › a late decision address after a reader act and a live focus loss keeps focus on the body and scrolls nothing @webkit (5.7s)
2027-01-02T07:37:53.7866009Z   ✓  19 [webkit] › e2e/issue-page-q.e2e.ts:1006:1 › a view's late first row after a reader act and a live focus loss keeps focus on the body and scrolls nothing @webkit (4.9s)
2027-01-02T07:37:53.7867875Z   ✘   8 [chromium] › e2e/issue-page-q.e2e.ts:699:1 › an address the view draws no row for draws the outline's line for it in the view's place, with the focus on that line @phone (37.0s)
2027-01-02T07:37:53.7869953Z   ✘  16 [iphone] › e2e/issue-page-q.e2e.ts:699:1 › an address the view draws no row for draws the outline's line for it in the view's place, with the focus on that line @phone (33.0s)
2027-01-02T07:37:53.7871459Z e2e/harness-pool.ts: the stacks' logs are in /tmp/bun-test.QpfLEx/b/s.dHdQNo/dispatch-e2e-run-2I16lC
2027-01-02T07:37:53.7872119Z 
2027-01-02T07:37:53.7872130Z 
2027-01-02T07:37:53.7873431Z   1) [chromium] › e2e/issue-page-q.e2e.ts:699:1 › an address the view draws no row for draws the outline's line for it in the view's place, with the focus on that line @phone 
2027-01-02T07:37:53.7874364Z 
2027-01-02T07:37:53.7874711Z     Error: the Plan view draws no step at 1440 px
2027-01-02T07:37:53.7875117Z 
2027-01-02T07:37:53.7875416Z     the Plan view draws no step at 1440 px
2027-01-02T07:37:53.7875768Z 
2027-01-02T07:37:53.7876094Z     expect(received).toBeGreaterThan(expected)
2027-01-02T07:37:53.7876476Z 
2027-01-02T07:37:53.7876700Z     Expected: > 0
2027-01-02T07:37:53.7928010Z     Received:   0
2027-01-02T07:37:53.7928312Z 
2027-01-02T07:37:53.7928504Z     Call Log:
2027-01-02T07:37:53.7929102Z     - Timeout 15000ms exceeded while waiting on the predicate
2027-01-02T07:37:53.7929824Z 
2027-01-02T07:37:53.7930103Z       807 |         message: `the Plan view draws no step ${at}`,
2027-01-02T07:37:53.7930504Z       808 |       })
2027-01-02T07:37:53.7930859Z     > 809 |       .toBeGreaterThan(0);
2027-01-02T07:37:53.7931309Z           |        ^
2027-01-02T07:37:53.7931693Z       810 |     await expectIssuePageDrawn(page);
2027-01-02T07:37:53.7932044Z       811 |
2027-01-02T07:37:53.7932644Z       812 |     const plan = presetPath(seeded.key, "plan");
2027-01-02T07:37:53.7933941Z         at /bazel_exec_root/_tmp/178ae816e83ae803f55db312fdec4c43/ws/packages/dispatch/e2e/issue-page-q.e2e.ts:809:8
2027-01-02T07:37:53.7935589Z         at phase (/bazel_exec_root/_tmp/178ae816e83ae803f55db312fdec4c43/ws/packages/dispatch/e2e/issue-page.ts:44:5)
2027-01-02T07:37:53.7937197Z         at /bazel_exec_root/_tmp/178ae816e83ae803f55db312fdec4c43/ws/packages/dispatch/e2e/issue-page-q.e2e.ts:705:3
2027-01-02T07:37:53.7937936Z 
2027-01-02T07:37:53.7938850Z     attachment #1: screenshot (image/png) ──────────────────────────────────────────────────────────
2027-01-02T07:37:53.7940587Z     ../../../../../../tmp/bun-test.QpfLEx/b/s.dHdQNo/test-results/issue-page-q.e2e.ts-an-add-c7d46-he-focus-on-that-line-phone-chromium/test-failed-1.png
2027-01-02T07:37:53.7942252Z     ─────────────────────────────────────────────────────────────────────────────────────────
2027-01-02T07:37:53.7942905Z 
2027-01-02T07:37:53.7944089Z     Error Context: ../../../../../../tmp/bun-test.QpfLEx/b/s.dHdQNo/test-results/issue-page-q.e2e.ts-an-add-c7d46-he-focus-on-that-line-phone-chromium/error-context.md
2027-01-02T07:37:53.7945113Z 
2027-01-02T07:37:53.7945905Z     attachment #3: trace (application/zip) ─────────────────────────────────────────────────────────
2027-01-02T07:37:53.7947480Z     ../../../../../../tmp/bun-test.QpfLEx/b/s.dHdQNo/test-results/issue-page-q.e2e.ts-an-add-c7d46-he-focus-on-that-line-phone-chromium/trace.zip
2027-01-02T07:37:53.7948533Z     Usage:
2027-01-02T07:37:53.7948813Z 
2027-01-02T07:37:53.7950191Z         npx playwright show-trace ../../../../../../tmp/bun-test.QpfLEx/b/s.dHdQNo/test-results/issue-page-q.e2e.ts-an-add-c7d46-he-focus-on-that-line-phone-chromium/trace.zip
2027-01-02T07:37:53.7951210Z 
2027-01-02T07:37:53.7951939Z     ─────────────────────────────────────────────────────────────────────────────────────────
2027-01-02T07:37:53.7952564Z 
2027-01-02T07:37:53.7953776Z   2) [iphone] › e2e/issue-page-q.e2e.ts:699:1 › an address the view draws no row for draws the outline's line for it in the view's place, with the focus on that line @phone 
2027-01-02T07:37:53.7954735Z 
2027-01-02T07:37:53.7955069Z     Error: the Plan view draws no step at 390 px
2027-01-02T07:37:53.7955449Z 
2027-01-02T07:37:53.7955740Z     the Plan view draws no step at 390 px
2027-01-02T07:37:53.7956103Z 
2027-01-02T07:37:53.7956391Z     expect(received).toBeGreaterThan(expected)
2027-01-02T07:37:53.7956776Z 
2027-01-02T07:37:53.7957007Z     Expected: > 0
2027-01-02T07:37:53.7957676Z     Received:   0
2027-01-02T07:37:53.7957935Z 
2027-01-02T07:37:53.7958140Z     Call Log:
2027-01-02T07:37:53.7958784Z     - Timeout 15000ms exceeded while waiting on the predicate
2027-01-02T07:37:53.7959219Z 
2027-01-02T07:37:53.7959781Z       807 |         message: `the Plan view draws no step ${at}`,
2027-01-02T07:37:53.7960434Z       808 |       })
2027-01-02T07:37:53.7960961Z     > 809 |       .toBeGreaterThan(0);
2027-01-02T07:37:53.7961524Z           |        ^
2027-01-02T07:37:53.7962142Z       810 |     await expectIssuePageDrawn(page);
2027-01-02T07:37:53.7962859Z       811 |
2027-01-02T07:37:53.7963468Z       812 |     const plan = presetPath(seeded.key, "plan");
2027-01-02T07:37:53.7964821Z         at /bazel_exec_root/_tmp/178ae816e83ae803f55db312fdec4c43/ws/packages/dispatch/e2e/issue-page-q.e2e.ts:809:8
2027-01-02T07:37:53.7966324Z         at phase (/bazel_exec_root/_tmp/178ae816e83ae803f55db312fdec4c43/ws/packages/dispatch/e2e/issue-page.ts:44:5)
2027-01-02T07:37:53.7967865Z         at /bazel_exec_root/_tmp/178ae816e83ae803f55db312fdec4c43/ws/packages/dispatch/e2e/issue-page-q.e2e.ts:705:3
2027-01-02T07:37:53.7968520Z 
2027-01-02T07:37:53.7969270Z     attachment #1: screenshot (image/png) ──────────────────────────────────────────────────────────
2027-01-02T07:37:53.7970399Z     ../../../../../../tmp/bun-test.QpfLEx/b/s.dHdQNo/test-results/issue-page-q.e2e.ts-an-add-c7d46-he-focus-on-that-line-phone-iphone/test-failed-1.png
2027-01-02T07:37:53.7971360Z     ─────────────────────────────────────────────────────────────────────────────────────────
2027-01-02T07:37:53.7971643Z 
2027-01-02T07:37:53.7972285Z     Error Context: ../../../../../../tmp/bun-test.QpfLEx/b/s.dHdQNo/test-results/issue-page-q.e2e.ts-an-add-c7d46-he-focus-on-that-line-phone-iphone/error-context.md
2027-01-02T07:37:53.7973294Z 
2027-01-02T07:37:53.7973991Z     attachment #3: trace (application/zip) ─────────────────────────────────────────────────────────
2027-01-02T07:37:53.7975432Z     ../../../../../../tmp/bun-test.QpfLEx/b/s.dHdQNo/test-results/issue-page-q.e2e.ts-an-add-c7d46-he-focus-on-that-line-phone-iphone/trace.zip
2027-01-02T07:37:53.7976332Z     Usage:
2027-01-02T07:37:53.7976471Z 
2027-01-02T07:37:53.7977254Z         npx playwright show-trace ../../../../../../tmp/bun-test.QpfLEx/b/s.dHdQNo/test-results/issue-page-q.e2e.ts-an-add-c7d46-he-focus-on-that-line-phone-iphone/trace.zip
2027-01-02T07:37:53.7977819Z 
2027-01-02T07:37:53.7978239Z     ─────────────────────────────────────────────────────────────────────────────────────────
2027-01-02T07:37:53.7978527Z 
2027-01-02T07:37:53.7978639Z   2 failed
2027-01-02T07:37:53.7979512Z     [chromium] › e2e/issue-page-q.e2e.ts:699:1 › an address the view draws no row for draws the outline's line for it in the view's place, with the focus on that line @phone 
2027-01-02T07:37:53.7980727Z     [iphone] › e2e/issue-page-q.e2e.ts:699:1 › an address the view draws no row for draws the outline's line for it in the view's place, with the focus on that line @phone 
2027-01-02T07:37:53.7981508Z   17 passed (1.4m)
2027-01-02T07:37:53.7982974Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"328.0","invocationId":"25480679-af0a-422c-8dee-52be05e9f07f","role":"runner","pid":328,"nodeVersion":"v24.22.3","workerIndex":null,"parallelIndex":null,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUNNE
2027-01-02T07:37:53.7984823Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1443.0","invocationId":"25480679-af0a-422c-8dee-52be05e9f07f","role":"worker","pid":1443,"nodeVersion":"v24.22.3","workerIndex":null,"parallelIndex":null,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUN
2027-01-02T07:37:53.7986617Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1443.1","invocationId":"25480679-af0a-422c-8dee-52be05e9f07f","role":"worker","pid":1443,"nodeVersion":"v24.22.3","workerIndex":4,"parallelIndex":0,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUNNER_NA
2027-01-02T07:37:53.7988423Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1461.0","invocationId":"25480679-af0a-422c-8dee-52be05e9f07f","role":"worker","pid":1461,"nodeVersion":"v24.22.3","workerIndex":null,"parallelIndex":null,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUN
2027-01-02T07:37:53.7990201Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1461.1","invocationId":"25480679-af0a-422c-8dee-52be05e9f07f","role":"worker","pid":1461,"nodeVersion":"v24.22.3","workerIndex":5,"parallelIndex":1,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUNNER_NA
2027-01-02T07:37:53.7991983Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1860.0","invocationId":"25480679-af0a-422c-8dee-52be05e9f07f","role":"worker","pid":1860,"nodeVersion":"v24.22.3","workerIndex":null,"parallelIndex":null,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUN
2027-01-02T07:37:53.7994054Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1860.1","invocationId":"25480679-af0a-422c-8dee-52be05e9f07f","role":"worker","pid":1860,"nodeVersion":"v24.22.3","workerIndex":6,"parallelIndex":0,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUNNER_NA
2027-01-02T07:37:53.7995850Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1873.0","invocationId":"25480679-af0a-422c-8dee-52be05e9f07f","role":"worker","pid":1873,"nodeVersion":"v24.22.3","workerIndex":null,"parallelIndex":null,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUN
2027-01-02T07:38:56.9102222Z   ✘  90 [iphone] › e2e/ask-card-quote.e2e.ts:2189:3 › a live project quote from a single block anchors at the editor boundary (both with empty paragraphs) @phone (18.1s)
2027-01-02T07:38:56.9103458Z   ✓  96 [webkit] › e2e/ask-card-quote.e2e.ts:827:3 › cached ask quote recovery reader stays beside the deferred quote @webkit (7.7s)
2027-01-02T07:38:56.9104483Z   ✓  95 [webkit] › e2e/ask-card-quote.e2e.ts:827:3 › cached ask quote recovery keeps body focused after another session removes a control @webkit (10.5s)
2027-01-02T07:38:56.9105528Z   ✓  97 [webkit] › e2e/ask-card-quote.e2e.ts:986:3 › cached ask quote recovery reader taps Retry and keeps the deferred quote landing @webkit (5.7s)
2027-01-02T07:38:56.9106312Z e2e/harness-pool.ts: the stacks' logs are in /tmp/bun-test.SCgC4S/b/s.gPMHeo/dispatch-e2e-run-SMwLxg
2027-01-02T07:38:56.9106686Z 
2027-01-02T07:38:56.9106706Z 
2027-01-02T07:38:56.9107339Z   1) [iphone] › e2e/ask-card-quote.e2e.ts:2189:3 › a live project quote from a single block anchors at the editor boundary (both with empty paragraphs) @phone 
2027-01-02T07:38:56.9107839Z 
2027-01-02T07:38:56.9108082Z     Error: expect(locator).toHaveAttribute(expected) failed
2027-01-02T07:38:56.9108338Z 
2027-01-02T07:38:56.9108920Z     Locator: getByTestId('margin-comment-cd553727-bb8c-479b-847e-4f65029e65e9').visible().getByRole('link', { name: 'Source document', exact: true })
2027-01-02T07:38:56.9109872Z     Expected: "/projects/DEMO/documents/single-quote-boundary-md#b-7277abca-a817-42c0-ba0c-aea8477d97fc"
2027-01-02T07:38:56.9110392Z     Timeout: 15000ms
2027-01-02T07:38:56.9110720Z     Error: element(s) not found
2027-01-02T07:38:56.9110905Z 
2027-01-02T07:38:56.9111036Z     Call log:
2027-01-02T07:38:56.9111962Z       - Expect "toHaveAttribute" getByTestId('margin-comment-cd553727-bb8c-479b-847e-4f65029e65e9').visible().getByRole('link', { name: 'Source document', exact: true }) with timeout 15000ms
2027-01-02T07:38:56.9113908Z       - waiting for getByTestId('margin-comment-cd553727-bb8c-479b-847e-4f65029e65e9').visible().getByRole('link', { name: 'Source document', exact: true })
2027-01-02T07:38:56.9114751Z 
2027-01-02T07:38:56.9114764Z 
2027-01-02T07:38:56.9115240Z       2333 |     await expect.poll(async () => (await mark.allTextContents()).join("")).toBe(selection.text);
2027-01-02T07:38:56.9115876Z       2334 |     const link = await postedSourceLink(page, stored.id);
2027-01-02T07:38:56.9116434Z     > 2335 |     await expect(link).toHaveAttribute("href", `${path}#b-${block}`);
2027-01-02T07:38:56.9116916Z            |                        ^
2027-01-02T07:38:56.9117288Z       2336 |     await pulses.forget();
2027-01-02T07:38:56.9117648Z       2337 |     await link.click();
2027-01-02T07:38:56.9118040Z       2338 |     await pulses.expectOn(block);
2027-01-02T07:38:56.9118784Z         at /bazel_exec_root/_tmp/802fe733227fdacd67cb9ff718fe5f27/ws/packages/dispatch/e2e/ask-card-quote.e2e.ts:2335:24
2027-01-02T07:38:56.9119211Z 
2027-01-02T07:38:56.9119683Z     attachment #1: screenshot (image/png) ──────────────────────────────────────────────────────────
2027-01-02T07:38:56.9120674Z     ../../../../../../tmp/bun-test.SCgC4S/b/s.gPMHeo/test-results/ask-card-quote.e2e.ts-a-li-a3818-with-empty-paragraphs-phone-iphone/test-failed-1.png
2027-01-02T07:38:56.9121669Z     ─────────────────────────────────────────────────────────────────────────────────────────
2027-01-02T07:38:56.9121954Z 
2027-01-02T07:38:56.9122743Z     Error Context: ../../../../../../tmp/bun-test.SCgC4S/b/s.gPMHeo/test-results/ask-card-quote.e2e.ts-a-li-a3818-with-empty-paragraphs-phone-iphone/error-context.md
2027-01-02T07:38:56.9123308Z 
2027-01-02T07:38:56.9123820Z     attachment #3: trace (application/zip) ─────────────────────────────────────────────────────────
2027-01-02T07:38:56.9124703Z     ../../../../../../tmp/bun-test.SCgC4S/b/s.gPMHeo/test-results/ask-card-quote.e2e.ts-a-li-a3818-with-empty-paragraphs-phone-iphone/trace.zip
2027-01-02T07:38:56.9125354Z     Usage:
2027-01-02T07:38:56.9125505Z 
2027-01-02T07:38:56.9126268Z         npx playwright show-trace ../../../../../../tmp/bun-test.SCgC4S/b/s.gPMHeo/test-results/ask-card-quote.e2e.ts-a-li-a3818-with-empty-paragraphs-phone-iphone/trace.zip
2027-01-02T07:38:56.9126852Z 
2027-01-02T07:38:56.9127276Z     ─────────────────────────────────────────────────────────────────────────────────────────
2027-01-02T07:38:56.9127557Z 
2027-01-02T07:38:56.9127673Z   1 failed
2027-01-02T07:38:56.9128512Z     [iphone] › e2e/ask-card-quote.e2e.ts:2189:3 › a live project quote from a single block anchors at the editor boundary (both with empty paragraphs) @phone 
2027-01-02T07:38:56.9129135Z   96 passed (2.4m)
2027-01-02T07:38:56.9130241Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"337.0","invocationId":"d49c9c06-bf81-4c4a-be9a-3320afcd82d5","role":"runner","pid":337,"nodeVersion":"v24.22.3","workerIndex":null,"parallelIndex":null,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUNNE
2027-01-02T07:38:56.9132107Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1003.0","invocationId":"d49c9c06-bf81-4c4a-be9a-3320afcd82d5","role":"worker","pid":1003,"nodeVersion":"v24.22.3","workerIndex":null,"parallelIndex":null,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUN
2027-01-02T07:38:56.9134022Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1003.1","invocationId":"d49c9c06-bf81-4c4a-be9a-3320afcd82d5","role":"worker","pid":1003,"nodeVersion":"v24.22.3","workerIndex":2,"parallelIndex":2,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUNNER_NA
2027-01-02T07:38:56.9135826Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1440.0","invocationId":"d49c9c06-bf81-4c4a-be9a-3320afcd82d5","role":"worker","pid":1440,"nodeVersion":"v24.22.3","workerIndex":null,"parallelIndex":null,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUN
2027-01-02T07:38:56.9137682Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1440.1","invocationId":"d49c9c06-bf81-4c4a-be9a-3320afcd82d5","role":"worker","pid":1440,"nodeVersion":"v24.22.3","workerIndex":4,"parallelIndex":3,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUNNER_NA
2027-01-02T07:38:56.9139514Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1474.0","invocationId":"d49c9c06-bf81-4c4a-be9a-3320afcd82d5","role":"worker","pid":1474,"nodeVersion":"v24.22.3","workerIndex":null,"parallelIndex":null,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUN
2027-01-02T07:38:56.9141322Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1474.1","invocationId":"d49c9c06-bf81-4c4a-be9a-3320afcd82d5","role":"worker","pid":1474,"nodeVersion":"v24.22.3","workerIndex":5,"parallelIndex":1,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUNNER_NA
2027-01-02T07:38:56.9143299Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1489.0","invocationId":"d49c9c06-bf81-4c4a-be9a-3320afcd82d5","role":"worker","pid":1489,"nodeVersion":"v24.22.3","workerIndex":null,"parallelIndex":null,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUN
2027-01-02T07:38:56.9145114Z DISPATCH_E2E_MODULE_TIMING_CONTEXT {"id":"1489.1","invocationId":"d49c9c06-bf81-4c4a-be9a-3320afcd82d5","role":"worker","pid":1489,"nodeVersion":"v24.22.3","workerIndex":6,"parallelIndex":0,"ci":{"GITHUB_RUN_ID":null,"GITHUB_RUN_ATTEMPT":null,"GITHUB_JOB":null,"RUNNER_NA

3351:2027-01-02T07:37:53.7589003Z FAIL: //packages/dispatch:e2e_full_shard_1060 (Exit 1) (see /home/runner/.cache/bazel/_bazel_runner/7ea8abfdd9e2923c7b3e5db1a4a56447/execroot/_main/bazel-out/k8-fastbuild/testlogs/packages/dispatch/e2e_full
19244:2027-01-02T07:38:56.8601046Z FAIL: //packages/dispatch:e2e_full_shard_1010 (Exit 1) (see /home/runner/.cache/bazel/_bazel_runner/7ea8abfdd9e2923c7b3e5db1a4a56447/execroot/_main/bazel-out/k8-fastbuild/testlogs/packages/dispatch/e2e_ful
39690:2027-01-02T07:41:56.9839797Z TIMEOUT: //packages/envoy/internal/dispatch/api/tests/rest:rest_test_shard_1 (Summary)
53125:2027-01-02T07:42:33.8824623Z FAIL: //packages/envoy/internal/dispatch/api/tests/routes:routes_test_shard_2 (Exit 1) (see /home/runner/.cache/bazel/_bazel_runner/7ea8abfdd9e2923c7b3e5db1a4a56447/execroot/_main/bazel-out/k8-fastbuild/te
75807:2027-01-02T07:42:36.5860932Z //packages/envoy/internal/dispatch/api/tests/rest:rest_test_shard_1     TIMEOUT in 300.3s
75809:2027-01-02T07:42:36.5861895Z //packages/dispatch:e2e_full_shard_1010                                  FAILED in 149.3s
75811:2027-01-02T07:42:36.5862819Z //packages/dispatch:e2e_full_shard_1060                                  FAILED in 88.1s
75813:2027-01-02T07:42:36.5863689Z //packages/envoy/internal/dispatch/api/tests/routes:routes_test_shard_2  FAILED in 289.9s
296:2027-01-02T07:28:08.6948840Z HEAD is now at fc89d94b fix(owner-proxy): read issue, event and record evidence through v2 (#22816)
