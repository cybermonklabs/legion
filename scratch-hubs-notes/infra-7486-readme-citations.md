# Citations of packages/envoy/cmd/dispatch/README.md, and open PRs that edit it

Tree: /legion/workspaces/cybermonklabs/legion/infra-7486.hubs (main b53a7a8dc628). Read-only survey, 2026-12-19.
Tools used: ripgrep-style `grep` (no shell, so no `git grep`, no `gh`), `pr://` reads, unauthenticated GitHub REST.
`README` below means packages/envoy/cmd/dispatch/README.md. The `app` module owns it: `.dispatch/architecture/dispatch-app.md:6` claims `packages/envoy/cmd/dispatch`.

## 1. Counts

- Files that name the path `cmd/dispatch/README` anywhere in the tree: **245**. That is packages 218, docs 23, scripts 3, tools 1, and the README's own line 13 is one of them.
- More files that cite the README with no path: **21**. 15 of them name a heading, imply a section, or are a program or build input, and 6 are descriptive only. The 15 are:
  - packages/envoy/cmd/dispatch/restore_approvals_test.go
  - packages/envoy/cmd/dispatch/twobuild_staged_test.go
  - packages/envoy/cmd/dispatch/twobuild_documents_test.go
  - packages/envoy/cmd/dispatch/BUILD.bazel
  - packages/envoy/cmd/dispatch-readme-guard/BUILD.bazel
  - scripts/BUILD.bazel
  - packages/envoy-client/test/ci-results-stack.ts
  - packages/envoy/internal/dispatch/api/thread_pages_bound_seed_test.go
  - packages/envoy/internal/dispatch/api/thread_pages_bound_test.go
  - packages/envoy/internal/dispatch/pmdoc/elements.go
  - packages/envoy/internal/dispatch/graphcensus/orphans.go
  - packages/envoy/internal/dispatch/docs/graph_backfill_previous_release_test.go
  - packages/envoy/internal/dispatch/docs/graph_backfill_previous_release_link_test.go
  - packages/envoy/.changes/unreleased/INFRA-7879-Added-20261206-073830.yaml
  - packages/envoy/.changes/unreleased/INFRA-6299-Fixed-20261128-050556.yaml

  The 6 descriptive ones are listed in section 6.
- **Distinct citing files: 266. Without the README itself: 265.**
- The 218 in packages include 144 SQL migration headers: 143 in internal/dispatch/store/migrations and 1 in internal/cipher/store/migrations (0063).
- 26 cited headings exist as `#+ <text>` lines today, plus 1 implied (Backfilling the node and tuple store). 8 more cited labels exist only as bold paragraph or bullet labels, not as headings. 2 cited names exist in no form ("Pre-deploy census", and "Routes" as a section).

## 2. Programs and build files that read the README (they break if the file moves)

| Where | What it does |
|---|---|
| packages/envoy/cmd/dispatch-readme-guard/main.go:34 | `const readme = "packages/envoy/cmd/dispatch/README.md"`. The guard refuses a README edit in a change that adds a setting, route, test hook or mounted path (`readmeDiffers`, `git diff --quiet ... -- readme`, :204-216, :257). |
| packages/envoy/cmd/dispatch-readme-guard/main_test.go:334 | `os.ReadFile(filepath.Join("..", "dispatch", "README.md"))`. Also :90, :95, :297, :323, :340, :376, :393, :410. |
| packages/envoy/cmd/dispatch-readme-guard/BUILD.bazel:21 | test data `"//packages/envoy/cmd/dispatch:README.md",  # keep`. The `readme_guard` step_test is at :44-56 and its comment at :30-31. |
| packages/envoy/cmd/dispatch/BUILD.bazel:746-754 | `exports_files(["README.md"])`, visible to `//packages/envoy/cmd/dispatch-readme-guard`. |
| packages/envoy/cmd/dispatch/BUILD.bazel:772-778 | `filegroup reads_scripts_guides srcs=["README.md"]`, visible to `//scripts`. |
| scripts/BUILD.bazel:171 | data `//packages/envoy/cmd/dispatch:reads_scripts_guides`. |
| scripts/semantic-line-breaks.guides.test.ts:89-92, :353-354 | Test "the Envoy guide and the Dispatch server README keep the layout". It runs the layout checker over the README. |
| packages/envoy/cmd/dispatch/README.md:13 | Says to run `bun scripts/semantic-line-breaks.ts packages/envoy/cmd/dispatch/README.md`. |
| packages/dispatch/e2e/acceptance/writer-refusals.sh:3302-3381 | Reads the README with awk. It skips the section that starts at the regex `^## Database migrations[[:space:]]*$` and ends at the next `^##? [^#]` (:3323-3333), and skips `#+ Removed settings` headings and "`DISPATCH_X` ... are removed:" paragraphs. It **fails with "locate Database migrations heading" when that heading is missing** (END exit 4, :3372-3378). Its comments are at :197-198 and :3300. |
| packages/dispatch/e2e/acceptance/writer-refusals-text.tsv | 24 rows pinned to README line numbers: :19-21 (6517, 8162, 8186); :28-33 (7222, 7231, 7239, 7241, 7249, 7250); :47-54 (463, 473, 475, 476, 477, 6222, 6491, 6606); :64 (6069); :71 (6612); :79-81 (6831, 6835, 6842); :83 (6204); :86 (6024). |
| packages/dispatch/e2e/acceptance/decisions-inventory.txt:2108 | `packages/envoy/cmd/dispatch/README.md	no` (inventory row). |
| tools/moves/README.md:150-161 | The worked example of a `file_split` move is this README: destinations `packages/envoy/cmd/dispatch/readme`, splitter `split.go ... "^## "`, joiner `join.go "^@entry (.+)$"`. This is the legion-carry mechanism for carrying branch edits across a split. |

## 3. Cited headings, with counts and whether the heading exists today

"Exists" means a line `#+ <text>` exists in the README; the line number is the README line.

| Cited heading | Citations | Exists |
|---|---|---|
| Database migrations | 160 (139 in 133 store migration files, 21 elsewhere) | yes, `## ` :3828 |
| Two builds at once | 26 | yes, `### ` :2799 |
| Pre-deploy census | 8 | **NO**. :6412 "Migration guardrails" says the pre-deploy census was removed. |
| Running more than one process | 6 | yes, `## ` :2335 |
| Access log | 5 | yes, `## ` :7973 |
| Background loops | 5 | yes, `## ` :3158 |
| The Legion state intake | 5 (3 of them are anchor `#the-legion-state-intake`) | yes, `### ` :3740 |
| Search | 4 (1 of them is anchor `#search`) | yes, `## ` :7065 |
| Routes | 4 | **no heading**. Only the bullet `- **Routes.**` exists, at :2819 inside Two builds at once. The old route-list section is gone (INFRA-7391). |
| A large test database | 3 | yes, `## ` :2030 |
| Profiling | 3 | yes, `### ` :2225 |
| CI reconcile | 3 | yes, `## ` :1351 |
| Keyed writes | 2 | yes, `## ` :7805 |
| Backfilling the node and tuple store (implicit, "the README" + backfill) | 2 | yes, `### ` :6608 |
| Local Postgres | 1 | yes, :2006 |
| Tests | 1 | yes, :9024 |
| Identity | 1 | yes, :1863 |
| Element weights | 1 (+1 implicit) | yes, :8638 |
| Webhook redelivery | 1 | yes, :420 |
| Merge window | 1 | yes, :592 |
| The node and tuple store census | 1 | yes, :6460 |
| Giving a project to another owner | 1 | yes, :6349 |
| Expert press corpus | 1 | yes, :2122 |
| The `merge-window` check run | 1 | yes, :860 |
| Rewrite and Define | 1 | yes, :7689 |
| Checking a deploy | 1 | yes, :2295 |
| Restoring legacy approvals | 1 | yes, :9114 |
| Merge-group cancel | 1 | yes, :1159 |
| Running locally | 1 | yes, :2207 |

Cited labels that are bold paragraphs or bullets, not headings:

| Cited label | Citations | Where it is |
|---|---|---|
| A recorded version under another file | 4 | `**...**` :3960, inside Database migrations |
| The limit | 2 | `**The limit.**` :4055, inside Database migrations |
| Request bodies | 3 | `- **Request bodies.**` :2804, inside Two builds at once |
| What the fleet does not see | 1 | `- **...**` :3044, inside Two builds at once |
| "keyword search section" | 5 | `**Keyword search of the present.**` :7222, inside Search |
| The search indexes are built after the boot's migrations. | 1 | `**...**` :7206, inside Search |
| A search at a past time finds comments and documents by their words alone | 1 | `**...**` :7146, inside Search |
| "the paragraphs of the lock of priority_members" | about 10, inside Database migrations citations | prose near :4780 |

## 4. Citations by heading (file:line)

### Database migrations (160)

Outside the migrations directory (21):

- packages/envoy/AGENTS.md:25
- packages/envoy/CHANGELOG.md:4735
- packages/envoy/cmd/dispatch/AGENTS.md:18 `(README, "Database migrations")`
- packages/envoy/deploy/README.md:189 (`../cmd/dispatch/README.md`, with Running more than one process)
- packages/envoy/deploy/scripts/autodeploy.sh:527
- packages/envoy/infra/README.md:2801 (the same paragraph as :2797-2798)
- packages/envoy/internal/cipher/store/migrations/0063_oauth_refresh_tokens_redeemable.up.sql:49
- packages/envoy/internal/dispatch/graphcensus/priority_members_deploy_stops_test.go:22
- packages/envoy/internal/dispatch/graphcensus/priority_members_lock_order_test.go:21
- packages/envoy/internal/dispatch/graphstore/write-path-map.md:540 (with Background loops)
- packages/envoy/internal/dispatch/store/README.md:130, :135, :266
- packages/envoy/internal/dispatch/store/cursor_fill.go:66-67
- packages/envoy/internal/dispatch/store/priority_members_lock_twins_test.go:82-83
- packages/envoy/internal/pgmigrate/lock.go:1220
- packages/envoy/scripts/README.md:1999
- packages/envoy/scripts/build-dispatch-build.sh:63
- packages/dispatch/e2e/acceptance/writer-refusals.sh:197, :3300, and the awk program at :3323

In packages/envoy/internal/dispatch/store/migrations/ (139 citations in 133 files). Each line is `(cmd/dispatch/README.md, "Database migrations")`; ×2 marks two citations in one file:

0113:29, 0115:63, 0116:16, 0117:21, 0135:25, 0136:28, 0137:52, 0138:9, 0141:7, 0150:25, 0159:28, 0160:27, 0161:21,
20261101030537:22, 20261101030538:16, 20261101143201:19, 20261101144901:27,30 (×2), 20261101162254:22, 20261101180039:28, 20261102001033:28, 20261102110000:25, 20261102110200:19, 20261102122200:36, 20261102122300:25, 20261102122400:13, 20261103070013:26, 20261103170923:51, 20261104010400:29, 20261105070440:32, 20261105075455:35,
20261105112616:33, 20261105152945:41, 20261105204141:29, 20261105232931:31, 20261106215223:20, 20261107234701:27,39 (×2), 20261108015800:38, 20261109120000:74, 20261109221325:25, 20261110004829:18, 20261110030133:52, 20261110132532:36, 20261110155257:13, 20261110214252:29,33 (×2), 20261110224508:80, 20261111015507:25, 20261111060005:33, 20261111210103:43, 20261111212235:32, 20261112004945:32,
20261112024320:37, 20261114020013:23, 20261114081434:10, 20261114100038:39, 20261115051200:21, 20261115091510:35, 20261115100924:19, 20261115200014:63 (with "Two builds at once"), 20261116094741:26, 20261116112354:23, 20261116163813:22,26 (×2), 20261116235202:29, 20261117093000:34, 20261117100000:142, 20261117100003:56, 20261117100007:42, 20261117100008:17, 20261117190118:54, 20261118011345:29,
20261118020802:25, 20261119050001:20, 20261119050002:15, 20261119050003:31, 20261119050006:28, 20261120021308:64, 20261120023712:28, 20261120131444:18, 20261120204136:15, 20261121043859:37, 20261124122030:13, 20261124134448:42, 20261125002856:27, 20261125125702:57, 20261126005333:36, 20261127073000:39, 20261128154633:27, 20261128161114:9,
20261128191029:13, 20261129073059:29, 20261129073229:21, 20261129073547:13, 20261129073743:32, 20261129143843:18, 20261129192543:21, 20261129203708:16, 20261130021129:25, 20261130115613:23, 20261130131123:27, 20261130131132:24, 20261130181734:46, 20261201131239.up:32, 20261202010918:29, 20261204124950:20, 20261205141619:25, 20261206010000:21,
20261206010001:16, 20261206010100:37, 20261206010101:36, 20261206044103:51, 20261206090012:90, 20261206090013:41, 20261206090015:31, 20261206095642:27, 20261206095643:18, 20261206162945:14, 20261207062052:18, 20261207134734.up:30, 20261207200400:27, 20261207200415:21, 20261207200433:19, 20261208135834:26, 20261208152428:22, 20261209140658:28,
20261215043907:32,45 (×2), 20261216092429:21, 20261216202029:21, 20261217024204:25, 20261217042125:12, 20261217070053:20, 20261217070054:14, 20261218084107:15, 20261218084108:11, 20261219115016:53.

### Two builds at once (26)

- packages/contracts/src/dispatch-api-constants.ts:823
- packages/contracts/src/dispatch-api-graph.ts:49-50
- packages/daemon/internal/dispatch/types.go:1110-1111 (lower case, unquoted)
- packages/dispatch/e2e/cross-build.multiprocess.e2e.ts:314
- packages/dispatch/e2e/witness/settle.ts:27, :69
- packages/dispatch/web/src/features/project/IssuesTable.test.tsx:91-92
- packages/dispatch/web/src/features/project/issues-table-model.ts:128-129
- packages/envoy-client/src/dispatch-http.ts:2985
- packages/envoy/ARCHITECTURE.md:21
- packages/envoy/.changes/unreleased/pr2461-Added-20261028-123934.yaml:5
- packages/envoy/cmd/dispatch/AGENTS.md:17 `(README, "Running more than one process" and "Two builds at once")`
- packages/envoy/cmd/dispatch/twobuild_staged_test.go:15 `(README.md, "Two builds at once")`
- packages/envoy/cmd/dispatch/twobuild_documents_test.go:1673 ("see "Two builds at once" in the README")
- packages/envoy/internal/dispatch/api/inbox_dismiss_handlers.go:215-216
- packages/envoy/internal/dispatch/api/inbox_dismiss_test.go:654
- packages/envoy/internal/dispatch/api/plans.go:63 (+ "Request bodies")
- packages/envoy/internal/dispatch/api/server.go:2805 (+ "Request bodies")
- packages/envoy/internal/dispatch/cireconcile/passes.go:80
- packages/envoy/internal/dispatch/docs/schema_admission.go:213
- packages/envoy/internal/dispatch/docs/schema_admission_test.go:758, :912
- packages/envoy/internal/dispatch/routes/github_link.go:310 (+ Routes)
- packages/envoy/internal/dispatch/store/README.md:130, :266
- packages/envoy/internal/dispatch/store/migrations/20261115200014_owner_lock_legacy_gate.up.sql:63-64

### Pre-deploy census (8): the heading is MISSING

All 8 are in packages/envoy/internal/dispatch/store/migrations/: 20261110132532:28, 20261114100038:26, 20261116112354:25, 20261117093000:23, 20261117190118:43, 20261125125703:19, 20261125131000:21, 20261130181700:88-89.

### Running more than one process (6)

- packages/daemon/internal/daemon/delivery_rank_fleet_live_test.go:59
- packages/envoy/cmd/dispatch/AGENTS.md:17
- packages/envoy/deploy/README.md:189
- packages/envoy/infra/README.md:1957-1958, :2797-2798, :2803-2804 ("the same README's")

### Access log (5)

- packages/dispatch/e2e/__tests__/production-look-fixture.ts:280
- packages/envoy/CHANGELOG.md:3524
- packages/envoy/deploy/README.md:85
- packages/envoy/infra/README.md:3458
- packages/envoy-client/test/ci-results-stack.ts:132-133 ("cmd/dispatch's README", no path)

### Background loops (5)

- packages/envoy/CHANGELOG.md:1640, :1668-1669, :1680
- packages/envoy/internal/dispatch/graphstore/write-path-map.md:540
- packages/envoy/internal/dispatch/store/README.md:256

### The Legion state intake (5)

- packages/dispatch/web/src/features/settings/LegionDaemonsSection.test.tsx:133 (unquoted)
- packages/envoy/.changes/unreleased/pr4432-legion-state-events.yaml:9-10
- docs/rollbacks/20261126163320_state_events.md:57, :84, :90 (link `../../packages/envoy/cmd/dispatch/README.md#the-legion-state-intake`)

### Search (4)

- packages/dispatch/web/src/features/search/search-filters.ts:29
- packages/envoy/infra/README.md:2359-2360
- packages/envoy/scripts/corpus-copy.sh:3-4
- packages/envoy/internal/dispatch/store/README.md:340 (link `../../../cmd/dispatch/README.md#search`)

"keyword search section" (5; the label `**Keyword search of the present.**` :7222, inside Search):

- packages/envoy/internal/dispatch/api/search.go:1400
- packages/envoy/internal/dispatch/api/search_bm25.go:387 (no path), :475, :628
- packages/envoy/internal/dispatch/api/search_bm25_condition_test.go:647

Path only, about the Search measurements: search_bm25.go:572, :634, :683. The bold paragraph is cited at search_bm25.go:281-282.

### Routes (4): no section heading today

- packages/envoy/CHANGELOG.md:2815-2816 (`"Routes"`: the old route-table section, now gone)
- packages/envoy/internal/dispatch/routes/github_link.go:310 (`"Two builds at once", Routes`: the bullet at :2819 exists)
- packages/envoy/.changes/unreleased/INFRA-6299-Fixed-20261128-050556.yaml:13 ("the README's Routes paragraph"; no path)
- docs/superpowers/plans/2026-09-10-dispatch-search.md:664 ("§ Routes", historical)

### The other existing headings

- A large test database: packages/envoy/scripts/excerpt-writes.sh:58; packages/envoy/internal/dispatch/api/thread_pages_bound_seed_test.go:149 ("cmd/dispatch's README"); api/thread_pages_bound_test.go:151-152 ("cmd/dispatch's\n// README")
- Profiling: packages/envoy/.changes/unreleased/pr2445-Fixed-20261028-150000.yaml:23; pr4185-Changed-20261116-111721.yaml:6; packages/envoy/infra/README.md:2093
- CI reconcile: packages/envoy-client/docs/ci-results.md:149; packages/envoy/internal/dispatch/cireconcile/heads.go:165; cireconcile/pass.go:1299
- Keyed writes: packages/envoy-client/README.md:1034; packages/envoy/internal/dispatch/api/server.go:1337
- Backfilling the node and tuple store (implicit, no path): packages/envoy/internal/dispatch/docs/graph_backfill_previous_release_link_test.go:20; graph_backfill_previous_release_test.go:34
- Local Postgres: packages/dispatch/README.md:380
- Tests: packages/envoy/README.md:193
- Identity: packages/envoy/CHANGELOG.md:5099-5100 (unquoted)
- Element weights: packages/envoy/CHANGELOG.md:5879. Implicit: packages/envoy/internal/dispatch/pmdoc/elements.go:258 ("cmd/dispatch's README restates").
- Webhook redelivery: packages/envoy/deploy/README.md:342
- Merge window: packages/envoy/internal/dispatch/delivery/window_live_test.go:29
- The node and tuple store census: packages/envoy/internal/dispatch/graphcensus/projects.go:376
- Giving a project to another owner: store/migrations/20261116015736_project_access.up.sql:11-12
- Expert press corpus: packages/envoy/scripts/database-skips.sh:70
- The `merge-window` check run: docs/site/src/content/docs/dispatch/envoy.md:40
- Rewrite and Define: docs/site/src/content/docs/dispatch/running-dispatch.md:463
- Checking a deploy: scripts/e2e/lib/dispatch-keyed-comment.ts:1-2
- Restoring legacy approvals: packages/envoy/cmd/dispatch/restore_approvals_test.go:4 (`README.md, "..."`)
- Merge-group cancel: packages/envoy/.changes/unreleased/INFRA-7879-Added-20261206-073830.yaml:15-16 (the server README's, no path)
- Running locally: docs/superpowers/plans/2026-09-10-dispatch-tree-server.md:939

### Cited labels that are not headings

- A recorded version under another file: packages/dispatch/e2e/harness-listeners.ts:154; packages/envoy/.changes/unreleased/btree-gin-extension-Added-20261124-002702.yaml:51; packages/envoy/cmd/dispatch/twobuild_migrations_test.go:6; packages/envoy/internal/dispatch/store/README.md:82
- The limit: packages/daemon/internal/daemon/delivery_rank_fleet_live_test.go:45; scripts/e2e/docs/delivery-rank.md:45
- Request bodies: packages/envoy/internal/dispatch/api/comment_body.go:10; api/plans.go:63; api/server.go:2805
- What the fleet does not see: packages/envoy/internal/dispatch/store/ownerlock_fleet_mark_test.go:179
- A search at a past time finds comments and documents by their words alone: packages/dispatch/e2e/acceptance/document-delete.sh:1022-1023
- "the paragraphs of the lock of priority_members" (inside Database migrations): graphcensus/priority_members_deploy_stops_test.go:138; priority_members_lock_order_test.go:21; store/priority_members_lock_twins_test.go:82; migrations 20261206010000:21, 20261206010001:16, 20261206010100:37, 20261206010101:36, 20261206095642:27, 20261206095643:18
- "README's cost of the pass" (no path, no heading): packages/envoy/internal/dispatch/graphcensus/orphans.go:29

## 5. Citations by path only, with no heading

- packages/envoy/AGENTS.md:6; packages/envoy/cmd/dispatch/AGENTS.md:5; packages/envoy/CHANGELOG.md:5119
- packages/envoy/.changes/unreleased/pr2832-Fixed-20261105-230343.yaml:2 (the "0127/0128 entries"); pr4003-Fixed-20261114-031045.yaml:2 ("the census's section")
- packages/envoy/cmd/dispatch/define_side_question_kill_test.go:46; twobuild_harness_test.go:7
- packages/envoy/infra/README.md:2135 ("the fix's bullet")
- packages/envoy/internal/dispatch/auth/app.go:4 ("setup checklist"); delivery/window_live_test.go:177; delivery/window_reconcile.go:933; docs/closed_settlement_bound_test.go:347; refs/issues.go:298
- Migrations: 0120:12, 0158:11, 20261101143203:33, 20261111210103:40, :58, 20261111212235:26, 20261126005333:28, 20261201131239.down:9, 20261207134734.down:9, 20261209152803.down:7
- docs/kubernetes/the-daemons-own-dispatch-credential-dispatch_token_broker.md:25; docs/kubernetes/the-dispatch-identity-the-broker-can-issue.md:194
- docs/plans/2026-10-14-dispatch-gcp-plan.md:301, :1090; docs/plans/2026-10-14-dispatch-google-signin.md:180 (line ref `:600-608`), :195-196 (route table `:781-782`)
- docs/solutions/best-practices/an-authorization-check-in-front-of-the-handler-reads-with-the-handlers-own-parser-pr2541.md:59
- docs/solutions/daemon/a-state-that-switches-off-a-background-duty-...-pr2233.md:45
- docs/solutions/database-issues/a-keyed-dispatch-writes-context-never-ends-when-its-client-leaves-pr2397.md:34
- docs/solutions/envoy/a-branch-that-holds-a-migration-number-re-reads-the-bases-highest-at-every-push-pr2546.md:55 (line refs `:1245`, `:1261`)
- docs/solutions/envoy/a-hand-kept-count-merges-with-no-conflict-...-pr2233.md:29
- docs/solutions/envoy/a-merge-that-only-renumbers-migrations-is-proven-in-both-directions-pr2391.md:36
- docs/solutions/envoy/a-migration-number-is-checked-against-mains-highest-...-INFRA-367.md:10
- docs/solutions/envoy/two-pull-requests-take-the-same-migration-number.md:11
- docs/solutions/legion/a-branch-whose-edits-meet-mains-mass-re-layout-...-pr2394.md:36
- docs/solutions/legion/when-main-re-lays-out-a-file-your-branch-edits-...-pr2387.md:41
- docs/solutions/testing/one-fixture-row-per-filter-and-a-seed-is-a-fixture-pr2589.md:66 (line ref `:516-523`)
- docs/solutions/testing/the-envoy-guides-layout-checker-runs-only-when-you-run-it-pr2580.md:22-23
- docs/superpowers/plans/2026-09-10-dispatch-project-documents.md:120, :153, :580; 2026-09-10-dispatch-search.md:19, :642, :664, :717; 2026-09-10-dispatch-threads.md:82
- The programs in section 2.

## 6. Descriptive citations with no path and no heading (6 files, counted in the 266)

- packages/envoy/cmd/dispatch/legion_observations_process_test.go:38 ("The server README ... its guard")
- packages/envoy/.changes/unreleased/INFRA-7391-Added-20261203-163426.yaml:9
- packages/envoy/.changes/unreleased/pr4214-argv-bearer-on-stdin.yaml:2 ("Dispatch server guide")
- packages/envoy/.changes/unreleased/pull-request-heads-event-driven-Changed-20261129-205536.yaml:23
- packages/contracts/.changes/unreleased/INFRA-7391-Changed-20261203-163428.yaml:3 ("the server README's route list", now gone)
- scripts/e2e/docs/hnsw-freeze-seed.md:21 ("The server README's approximately 14 GB")

Left out as other READMEs:

- packages/dispatch/scripts/expert-path/expert-path-timing.ts:61 ("See the Dispatch README"). This is ambiguous and probably packages/dispatch/README.md.
- packages/envoy/cmd/dispatch/multiprocess_test.go:5179, :5270 ("the component's README" = infra).
- internal/dispatch/envoy/account_token_test.go:156 and client_test.go:1593 ("the README section" "Dispatch's identity at the Envoy listener" = deploy/README.md).

## 7. Earlier split work you need to know about

- **#7072** "docs(dispatch): split server guide conflict hotspots (INFRA-6759)". State MERGED, but into base `legion/INFRA-7391`, not main. Its README diff was `+53 -5735`. It added `packages/envoy/cmd/dispatch/README/database-migrations.md` (+2301) and `docs/site/src/content/docs/dispatch/server/*.md`. Its review (pr://7072, lines 124-129) required each old heading to stay as an index entry in the README "so citations land". The review also counted at least 116 open non-draft PRs touching the README on 2026-12-04, and #7055 counted 131.
- **#7055** (open, approved, BLOCKED, large-pr; head `legion/INFRA-7393` @ `b3fcbbb481dd566b685226c59c813128d871cba7`, 636 files). It adds `docs/site/src/content/docs/dispatch/server/*.md` (access-log.md, background-loops.md, ci-reconcile.md, identity.md, keyed-writes.md, large-test-database.md, local-postgres.md, ...). The file list shows the README as `+0 -0 [modified]`. Its reviews list citations it left stale: envoy-client/docs/ci-results.md:147-148; graphcensus/orphans.go:26; docs/graph_backfill_previous_release*_test.go; api/thread_pages_bound_test.go:151; three merge_bot migrations citing "Database migrations".
- #10759 has a bot comment that maps "README section 'Reads at a past time' -> docs/site/src/content/docs/dispatch/server/reads-at-a-past-time.md" for #7055.

## 8. Open pull requests that edit the README

**Coverage is partial.** Open PRs at query time: **940** (GitHub search `repo:cybermonklabs/legion is:pr is:open`, total_count 940). Without a shell or `gh`, the `pr://` listing returns only the newest 100 and does not page. This scan checked every open PR with the **priority** label (18; the label listing returned 18, under its limit of 100) and two PRs found from their bodies (#10275, #7055). The method was `grep cmd/dispatch/README` over `pr://<N>/diff`, the full file list. **The other ~920 open PRs were not checked.**

PRs whose files include packages/envoy/cmd/dispatch/README.md. Head SHAs come from unauthenticated `GET /repos/cybermonklabs/legion/git/ref/heads/<branch>`, read at about 2026-12-19T13:55Z.

| PR | Head branch | Head SHA | Draft | Labels | README diff | Title |
|---|---|---|---|---|---|---|
| #10857 | legion/INFRA-7290 | ba9fccd6b4767b79379d7d9fddd7da5a66b95ea8 | yes | priority | +8 -2 | feat(dispatch): the issue read answers a backlink count kept in the background |
| #10759 | legion/route-form-prep | ff4859d9533c6acce489df0fdb6ad0ab44ec7101 | no | priority | +1 -1 | refactor(dispatch): compose the API from a module list, with each route's policy on its declaration |
| #10757 | legion/INFRA-8857.smoke | bd9881a889a34d59870be263df4902a1c42441dc | yes | priority | +13 -3 | build(envoy): the listener and held-port images build with Bazel from declared inputs, and the release ships them |
| #10713 | legion/INFRA-8857.host-ids | bc472d0d08551486c29f922b9fb154218d6cb3d3 | yes | priority | +12 -2 | test: three no-sandbox and Docker tests declare the host identities and image they read |
| #10694 | legion/INFRA-8483 | 202551c6f8d01c9c3d5dba3810c646cb3c230f49 | yes | priority | +1 -1 | refactor(dispatch): the version reads move to store/migrationversions (INFRA-8483) |
| #10656 | legion/INFRA-8857.ci-images | e592b9c365487d1841a856dc07e4fca2edb4b94c | yes | priority | +12 -2 | ci: the browser and pgvector-textsearch images build with no network from checksum-bound locks |
| #10634 | legion/INFRA-8857.image-rules | d341200a995b1dde7cb8e15cb9e0f631f28fca5e | yes | priority | +12 -2 | build(bazel): image rules from signed Debian snapshots, and a weekly verified relock |
| #10623 | legion/INFRA-7347 | 51168918edd7d1425e71e7c231830f626fbafd17 | no | priority | +16 -4 | feat(dispatch): filtered subscriber reads, both-forms name readers and Envoy's public expiry reader (INFRA-7347) |
| #10622 | legion/INFRA-8857 | 5d5a2d0d91dc76998f2ebe3a1de2ff87f3c78121 | yes | priority | +12 -2 | ci: a test keys on the host identities and the test Docker it reads |
| #10607 | legion/INFRA-8857.go-work | 0e93dbd8a9849da03a8dbb1d08136e5934b06698 | yes | priority | +12 -2 | ci: every setup-go step reads Go from the root go.work |
| #10581 | legion/INFRA-7284 | 3229d167eeb24b7cfed5db773fe025d58e088b54 | no | priority | +11 -0 | perf(dispatch): an issue's Referenced by list reads one page at a time, with a count read beside it |
| #10275 | INFRA-6469/batch-ci-fixes-9b | c19ed2ca5e35e1d5c17a80010e71ee8c4094fc1c | no | (none) | +12 -2 | ci: land approved INFRA-6469 fixes in one change (batches 6 to 9) |
| #7055 | legion/INFRA-7393 | b3fcbbb481dd566b685226c59c813128d871cba7 | no | large-pr | +0 -0 (as listed) | docs(envoy): each Dispatch migration's note is in its migration, the runner's rules are pgmigrate's documentation, and the lists the code holds are in the code (INFRA-7393) |

[INFERENCE] The INFRA-8857 PRs #10607, #10622, #10634, #10656 and #10713 are stacked on #10275 (their bodies say so: pr://10713:17, pr://10656:17). Each shows the same `+12 -2`, which is most likely #10275's README edit carried in the stack. #10757 shows `+13 -3`.

Priority PRs with no README file in their diff: #10806, #10744, #10718, #10700, #10092, #10075, #9647. This rests on a grep that found no match; a failed fetch would also show no match.

To finish the scan, run from a shell: `gh pr list --repo cybermonklabs/legion --state open --limit 1000 --json number,headRefName,headRefOid,changedFiles,files,isDraft,labels,title`. Then, for each PR with changedFiles>100, run `gh api --paginate repos/cybermonklabs/legion/pulls/<n>/files --jq '.[].filename'`.
