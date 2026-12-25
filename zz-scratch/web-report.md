# Web review fixes

Two behavioral test files changed in `/legion/scratch/tmp/ws-review-fixes`.
No product component, README, browser helper, corpus spec, build target, or shard assignment changed.
No build, test, type-check, lint, formatter, browser, database, or seeder command ran.
The parent must run the final remote checks.

## Changed files

### `packages/dispatch/web/src/__tests__/issue-page-cache.test.ts`

- Renamed `IssueCacheReaderWriterInventory` to `issue read forms and cache writes`.
- Renamed the `classified readers` case to describe the hook and recents coverage it actually exercises.
- Extended the existing page-and-shell case instead of adding a source inventory.
- Kept each page's pending issue read long enough to assert its loading line, margin shell, outgoing form, and absent shared cache entry.
- Released that read inside `act`.
- Opened both `/dashboard` and `/activity` in fresh caches on today's page and the new page.
- Waited for Dashboard's completed waiting count and Progress region.
- Waited for the new header's properties row.
- Supplied an `artifact.version` event and required its saved-version link within today's Activity region or the new page's History region.
- Kept the saved document outside the issue's inline artifact list, with `artifact_count: 2` and an attachments-list answer. This reaches SavedVersionLine on the new page: its history omits known document-version events, but retains a version whose artifact is not in the inline list.
- Checked outgoing forms and the absent shared entry again after those loaded surfaces rendered.
- Waited only for the issue-key query prefix. The fixture's live socket stays closed, so an all-query fetch count would include unanswered live subscriptions.
- Reused `answerIssuePageReads` for document, coverage, reference, and decision answers.
- Imported Dashboard eagerly so this test does not leave its lazy module arriving outside a row's `act` scope.
- Static simplification review reused the existing read fixture and kept all behavior assertions. No further abstraction or test deletion was needed.

### `packages/dispatch/e2e/backlink-count-first-drawing.e2e.ts`

- Kept the existing row, filename, title, project selection, and shard configuration.
- Kept the existing missing-count, `0`, and `1` states.
- Added 98 paragraph citations in one real comment, then asserted the pinned live oracle reaches `99`.
- Measured the real controls and count boxes at `99`, added one citation to reach `100`, then deleted that citation to return to `99`.
- Retained comparisons against every earlier measured state on both pages at 1440 px and 390 px.
- Updated the required slow-row directive and removed the obsolete helper comment describing only `0 → 1`.

`backlink-count-pages-helpers.ts` and `backlink-count-pages.e2e.ts` remain unchanged.
The CI row now contains the deliberate boundary, so the corpus row needs no duplicate fixture or additional seed cost.

## Evidence for the findings

### 1. Pending read omitted loaded readers: confirmed by source

At candidate `390e46037897eb7ee47e7c58d6bfed439caa4a1b`, the existing case's issue handler returned `new Promise<never>(() => undefined)`.
Its assertions stopped at `Loading issue…` and the margin shell.
Today's `IssuePage.tsx:470-472` returns before its Dashboard and Activity panels while the issue is pending.
The new page's `IssueOutlinePage.tsx:79-81` returns before its loaded slots.

The loaded consumers read through:

- `features/dashboard/DashboardTab.tsx:47`: `useIssueRead(issueKey, EVENT_FRESH)`.
- `features/dashboard/useWaitingItems.ts:236`: `useIssueRead(issueKey, EVENT_FRESH).data`.
- `features/issue-page/IssuePropertiesRow.tsx:59`: `useWaitingItems(issue.key)`.
- `features/activity/ActivityLine.tsx:63`: SavedVersionLine's `useIssueRead(issueKey)`.

The revised test drives the real components through their network boundary.
It adds no source-text or callsite assertions.
The runtime result and each mutation's rejection remain unobserved until the parent runs them.

### 2. Digit-boundary coverage: confirmed by source

The old CI helper measured only missing/`0`/`1` on the new page and `0`/`1` on today's page.
The old corpus row measured its large baseline and baseline plus one, without requiring different digit lengths.
Neither deliberately required `99 → 100`.

The revised CI helper explicitly requires `99 → 100 → 99`.
`countRects` still reads native bounding boxes after fonts load.
`expectRectsHeld` still rejects coordinate or size differences above 1 CSS pixel.
There are no class assertions or boxSignature unit tests.

[INFERENCE] The two reservation mutations should now fail the geometric assertions.
No baseline or mutation result is claimed.

### 3. Commit wording

No commit was created and no commit message was edited.
The parent owns the wording correction.

### 4. README seeder command: matches this candidate's implementation

The README command at `packages/dispatch/e2e/README.md:718-721` supplies:

- `ISSUE_SHAPE_DATABASE_URL`.
- `ISSUE_SHAPE_FILE`, a single JSON object without an issue key.
- `ISSUE_SHAPE_PROJECTS=SHAPEA,SHAPEB,SHAPEC,SHAPED,SHAPEE,SHAPEF,SHAPEG,SHAPEH,SHAPEI,SHAPEJ`.
- `go test ./internal/dispatch/cmd/seed-issue-shape -run '^TestSeedIssueShape$' -count=1 -timeout 0` from `packages/envoy`.

The candidate's implementation accepts those exact inputs:

1. `seed_test.go:28-35` defines all three environment names, including `projectsEnv = "ISSUE_SHAPE_PROJECTS"`.
2. `TestSeedIssueShape`, lines 40-55, calls `seedNamedDatabase` when the database URL and shape file are both set.
3. `seedNamedDatabase`, lines 78-90, reads `projectsEnv` through `seededProjects` and passes its result into `readShapes`.
4. `seed_options_test.go:11-28` splits a comma-separated list, validates project keys, and rejects duplicates.
5. `internal/contracts/generated.go:206` gives `^[A-Z][A-Z0-9]{1,9}$`, which admits all ten README keys.
6. `readShapes`, `seed_test.go:175-186`, accepts a single object without `key` and copies it through `asProjectCopies` when projects were supplied.
7. `asProjectCopies`, `seed_options_test.go:31-38`, sets each copy's issue key to `project + "-1"` and its source project to that project.
8. The README's aggregate counters satisfy the source checks: its minimum version count is `1171 + 81 + 37 + 1 = 1290`, below `1358`. Its `3021` current relations do not exceed `3863` relations, `4680` tuple rows cover those relations, and `953` document mentions fit its `970` citing documents.
9. `servedObjects`, `seed_test.go:341-353`, requires a file store only for explicitly served object-backed reads. The README uses aggregate counters and specifies no such reads.

This is source-level confirmation of the command's interface and fixture shape, not an observed database seed.
No README fault was found in that read-through.
The README remains unchanged.

## Checks and negative controls

Exact commands, reached targets, prerequisites, and expected failure criteria are in:

`/legion/scratch/tmp/i7290/review-fixes/web-checks.md`

Prepared patches:

- `web-dashboard-bare-query.patch`.
- `web-waiting-bare-query.patch`.
- `web-activity-bare-query.patch`.
- `web-pill-two-digits.patch`.
- `web-margin-three-characters.patch`.

Each patch passed `git apply --check` against this workspace.
The output for each was `OK`.
This only checks patch applicability.
No control was applied or run.

No requested execution check has a last-run output because execution was prohibited for this worker.
No pass, failure, timing, screenshot, or runtime seeder result is claimed.

## Limits and departures

- CodeGraph had no index in this workspace. Source reads supplied the evidence.
- `packages/dispatch/docs/testing.md` does not exist. Read root `docs/testing.md` and its applicable Dispatch unit/browser guides instead.
- The worker ran patch-applicability checks, but no product or test execution.
- A repository status/stat read timed out after 15 seconds and supplied no output. No conclusion relies on it.
- The first-drawing row's browser target is derived as `//packages/dispatch:e2e_full_shard_1045`, not verified by a Bazel query.
- The owning unit target is `//packages/dispatch:bun_test_web_main___tests__`. It contains other files, so the worker did not run it.
- The negative controls deliberately change product files only as unapplied scratch patches. Those files were not edited in the deliverable workspace.
