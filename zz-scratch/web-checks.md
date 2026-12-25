# Web review checks

Run nothing in the shared issue pod.
The parent runs these commands after all writers stop, in one builds Job through `$LEGION_REMOTE_TEST`.
Use the integrated revision, not candidate `390e46037897eb7ee47e7c58d6bfed439caa4a1b` alone.

## Reached targets

- Unit file: `packages/dispatch/web/src/__tests__/issue-page-cache.test.ts`.
- Owning unit target: `//packages/dispatch:bun_test_web_main___tests__`.
  `web-test-shards.bzl:68-75` derives its suffix from `web/src/__tests__`.
- Browser row: `the new page's first drawing never shows a live number` in `packages/dispatch/e2e/backlink-count-first-drawing.e2e.ts`.
- Browser target: `//packages/dispatch:e2e_full_shard_1045`.
  The unchanged fallback in `BUILD.bazel:592-609` uses Starlark's string hash and the 83 real groups.
  The filename's hash is `1041732629`, so its group is `44` and its shard is `1045`.
  This is derived from source, not an executed Bazel query.
- `backlink-count-pages-helpers.ts` and `backlink-count-pages.e2e.ts` remain unchanged.
  No corpus seed is needed for the changed CI row.

## Focused checks inside the remote checkout

From `packages/dispatch`, after installing the checkout's dependencies and building its contracts:

```bash
bun run test:web web/src/__tests__/issue-page-cache.test.ts
bun run test:web:cold web/src/__tests__/issue-page-cache.test.ts
bun run test:web:late-reads web/src/__tests__/issue-page-cache.test.ts
```

For the loaded-reader controls alone:

```bash
bun run test:web web/src/__tests__/issue-page-cache.test.ts --test-name-pattern 'both pages keep their read form'
```

From the repository root, format/lint without writing:

```bash
bunx biome check --max-diagnostics=none packages/dispatch/web/src/__tests__/issue-page-cache.test.ts packages/dispatch/e2e/backlink-count-first-drawing.e2e.ts
```

From `packages/dispatch`, type-check:

```bash
bun run typecheck
```

From `packages/dispatch`, with the Job's isolated loopback database in `DATABASE_URL`, Chromium installed, contracts built, and this revision's test web dist built:

```bash
bunx playwright test --config e2e/playwright.config.ts --project=chromium --workers=1 --retries=0 e2e/backlink-count-first-drawing.e2e.ts
```

The row itself opens both page kinds at 1440×900 and 390×844.
Do not add `--project=iphone`: the unchanged row has no `@phone` tag because it covers both widths internally.
The harness may build Go only inside the builds Job.

For the owning CI target from the remote checkout's root:

```bash
bazel test --config=ci --nocache_test_results //packages/dispatch:e2e_full_shard_1045
```

The unit directory target is wider than this assignment's file.
The worker did not run it.
The parent may include it in its final integration batch:

```bash
bazel test --config=ci --nocache_test_results //packages/dispatch:bun_test_web_main___tests__
```

A remote target invocation, after the parent creates the integrated revision:

```bash
"$LEGION_REMOTE_TEST" --project infra --owner engineering --ref "$INTEGRATED_SHA" --browser --out /legion/scratch/tmp/i7290/review-fixes/web-final.log --bazel //packages/dispatch:e2e_full_shard_1045
```

## Negative controls

Each patch applies independently to the integrated checkout.
Do not apply them to the deliverable working copy.
The five patches passed `git apply --check` in this worker.
No patch was applied or executed by this worker.

For each reader patch, apply it in the remote checkout, run the focused loaded-reader command above, record the failure, then reverse that exact patch before the next control:

- `web-dashboard-bare-query.patch`: DashboardTab reads its issue with bare `issueQuery`.
- `web-waiting-bare-query.patch`: useWaitingItems reads with bare `issueQuery`, reaching Dashboard and the new header's IssuePropertiesRow.
- `web-activity-bare-query.patch`: SavedVersionLine reads with bare `issueQuery`, reached through ActivityLine.

Expected rejection is an issue GET without `referenced_by_count`, or a populated shared `['issue', key]` entry.
An unrelated rendering error is not proof of the control.
These controls leave now-unused imports because they are runtime mutations, not lint targets.

For each reservation patch, apply it in the remote checkout, rebuild the test web dist, and run the single browser row above.
Reverse the patch before the next control and rebuild again.

- `web-pill-two-digits.patch`: today's count box reserves only two digits. The deliberate `99 → 100 → 99` transition must fail geometry comparisons.
- `web-margin-three-characters.patch`: the margin reserves only three characters. The row's count transitions must fail geometry comparisons.

Expected rejection is `expectRectsHeld` reporting a control or count-box coordinate or size change greater than 1 CSS pixel.
The baseline row must pass before either rejection counts as evidence.
Restore the original component, rebuild its dist, and finish with the baseline browser row.

## Seeder read-through

The README's existing one-object shape and `ISSUE_SHAPE_PROJECTS=SHAPEA,...,SHAPEJ` command match this candidate's seeder.
No runtime seeder check was executed.
See `web-report.md` for the source evidence and limits.
