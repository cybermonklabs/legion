3 mutant: the hidden-project record is the run's conversation that began on an issue of a project the reader may not see; the Steps read treats the reader as one who sees every project and names that conversation.
4 mutant: the revocation keeps the reader's row on the access list; only the read after the revocation fails, the reads before it pass. Its Expect text equals that of 3, since the same assertion reads the same list; the red log of 4 fails at the post-revocation read alone.
5 mutant: shows the sentence [words: text, sentence 2] at the page. The Steps tab links a run whose session is not among the conversations the reader may open; the test fails where the unavailable run is drawn as a link to its own session.
6 mutant: shows the sentence [words: text, sentence 1] at the page. The Steps tab links each readable run to the session of the first readable run with the same agent name; the test fails where the second run links to the first run's conversation.
The row of T1b and T2b of IssueHistory.test.tsx is deleted: those tests are gone at this commit, and the two rows of StepsTab.test.tsx in bun_test_web_main_features_steps take their place.
"Finished opens the project only after its Plans request succeeds" (removed from ProjectPage.test.tsx by pull request 20344, with the tab Finished): no successor asserts it; the view Done of Issues takes its project from the list of projects, and ProjectPage.tsx waits on that list, not on the read of Done. The rows "a 403 of a read of Done shows Page not found, and nothing of the project" and "a 404 of a read of Done shows Page not found, and nothing of the project" assert that a refused read of Done shows nothing of the project.
"Finished pages keep keyboard focus and a fresh read enforces project access" (removed by pull request 20344): "every fact of a done issue can be read in its row and in what its cells open" stands for its facts (attempts, failures, fixes, plan and rating), and "a 403 of a read of Done shows Page not found, and nothing of the project", "a 404 of a read of Done shows Page not found, and nothing of the project" and "a project that went out of reach is never said to have no done issues" stand for its fresh read after the project went out of reach. No successor asserts that the heading takes the focus after Next page or Previous page.
"reopening Finished aborts the pending answer from the previous visit" (removed by pull request 20344): no successor asserts it. The reads of Done pass the query's AbortSignal to fetch (api/done-issues.ts), and no test of Done reads that signal.
"Finished opens a newly readable project missing from the warm directory" (removed by pull request 20344): "a project that became readable opens from a directory that lacks it" stands for it; both start with a list of projects that lacks the project and assert that the page opens it.
The e2e rows run in e2e_full_shard_1070, the shard of e2e/steps.e2e.ts: the Plan test follows the links of two runs with the same agent name and distinct sessions to each run's own conversation, and keeps a missing session as text with no request; the Finished address test opens Done in a real browser, reads the facts and keeps the hidden project out of the answer and the page.

## Scenario test for the readers' list (FAULTS-01)

# v-finished-records: new browser scenario and controls 7 to 9

New test: `packages/dispatch/e2e/finished-pages.e2e.ts`, one Playwright case on the real stack (the Go Dispatch server with test hooks, PostgreSQL, Chromium).
Its name's hash puts it in `//packages/dispatch:e2e_full_shard_1054` (no BUILD.bazel change).
Case name in the shard's test.xml: `[chromium] Finished pages hold only the shared project's records, and a grant removed before the next page leaves nothing of them` (the shard's junit reporter runs with PLAYWRIGHT_JUNIT_INCLUDE_PROJECT_IN_TEST_NAME=1, so every case name starts with its project).

Seed: a shared project (private, owner alice, one direct grant to the reader) with 51 done issues whose close times are spaced one minute apart, and a sealed project (private, owner alice, a grant to another person only) with one done issue.
Row 14 of the shared project names the sealed issue as its parent and as the child of the one task of its plan (a private reference).
The reader's live feed goes quiet (no frame reaches the page) just before the grant is removed, so the next page's read is the only way the page learns of the loss.

## Sentences the readers listed

- [words: run, sentence 1] (Finished tab, real browser, several pages of closed issues): lines 140-142 open the Finished address and land on Done with 51 issues; lines 149-151 and 156-158 check pages 1 and 2 of 3 at 25 rows, each page's answer against the server's close order and each drawn row against it.
- [words: run, sentences 6 and 7] (access removed before the next page; both answers and the drawn view): line 215 (the owner's removal answers 200), line 224 (the next page's answer holds no key or title of the shared project), lines 230-248 (the drawn view: no Done row, Page not found, no project name, title `Not found · Dispatch`, no key or title of the shared project, no link into it), lines 250-257 (the projects answer the page read after the loss omits the project), lines 258-269 (the reader's v1 and v2 Finished reads and the v2 issue read of the project answer 404 and no record).
- [words: text, sentence 5] (no private reference in the API or the page, the plan and link destinations included): line 167 (the plan dialog of row 14), line 178 (each Finished page's answer), line 183 (every `href` of the page), line 187 (the page's text), line 202 (the reader's v1 and v2 Finished reads of the shared project); line 194 is the positive control: the owner's read of the same page names the sealed issue, so the reference is present and the reader's absence is redaction.
- [words: negative_control, sentence 1], the hidden-project record: lines 112-125 read the sealed project's Finished records as the reader (v1 and v2 Finished reads and the v2 issue read the Done view sends); each answer must hold no record of it. Control 7 makes a record of that project reach those answers.
- [words: negative_control, sentence 1] with [words: text, sentence 4], visible data kept after the loss: line 230-232 (no Done row after the server refuses the next page) and lines 236-239 (no project name). Control 8 keeps the stale page drawn.

## Controls

- 7 (hidden-project record): a person's grant admits every signed-in person, not only the person it names. The sealed project's grant to another person then admits the reader; red at line 121-124 (`the sealed project's records in the reader's v1 Finished read of it`), Received names the sealed issue's key and title.
- 8 (visible data kept after the loss): the Done view keeps drawing the last page it showed when the next page answers no rows. Red at line 230-232 (`Finished rows in the denied view: 0`), Received 25.
- 9 (private reference): the plan facts redact no task reference. Red at line 178-181 (`the sealed issue in the second Finished page's answer`), Received the sealed issue's key. This is an extra control for [words: text, sentence 5]; the list named no fault for it.
- Baseline without a patch: pass in 5.9 s. Each control's case is the treatment's case; each failure is the case's only message, read with check_proofs.xml_cases.

- Build cluster, Bazel (e2e_full_shard_1054, throwaway refs since deleted): without a patch the shard PASSED (the case in 3.4 s); with 7, 8 and 9 the shard FAILED and the new case was the only failing case, each at its Expect line as the program's xml_cases reads test.xml.

## Map changes

- Four new rows: the treatment and controls 7, 8 and 9 on `//packages/dispatch:e2e_full_shard_1054`.
- The two rows of `//packages/dispatch:e2e_full_shard_1070` take the `[chromium] ` prefix. The shard's junit reporter names every case with its Playwright project, and xml_cases matches the exact name: a build-cluster run of that shard at check-cases e8f2f3f342d3 lists both cases as `[chromium] <title>` (pass) and never as the bare title.

## Finds

None: the product did what each listed sentence says.

## How it was run

- Build cluster (`scripts/remote-test`, `--bazel //packages/dispatch:e2e_full_shard_1054`), probe refs on check-cases e8f2f3f342d3: base a45f9da7da5c (shard PASSED, the case passes in 3.4 s); with 7.patch 40cbe867179f, 8.patch 8fe4f1ae0bc0, 9.patch 7e33ff1dc2bb (shard FAILED, exit 3; the new case is the only failing case, at its own line above). The test.xml files are logs/remote-*.test.xml; the runner logs are logs/remote-*.log.
- Locally in this pod with the shard's junit environment: the same four verdicts (logs/base.xml, logs/p7.xml, logs/p8.xml, logs/p9.xml).
- `bazel query --output=build //packages/dispatch:e2e_full_shard_1054` lists `e2e/finished-pages.e2e.ts` among the shard's specs; `bazel run //:gazelle` changed no BUILD.bazel.
