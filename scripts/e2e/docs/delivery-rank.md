# Delivery rank proof

```sh
bazel test //scripts:delivery_rank_test
```

The suite runs three independent parts against real Dispatch, with test-owned PostgreSQL and NATS JetStream.
It builds the daemon test driver, Dispatch, Legion's command-line interface and the Bun bundles before the tests that use them.
It needs no agent, live GitHub App, deployed Dispatch, archived builds or installed Bun workspace at test time.

| Target under `//scripts` | Step | What it checks |
| --- | --- | --- |
| `delivery_rank_admission_test` | `c-one-order-admission` | With one full slot, a lower-priority issue above its rival on the board is first in `legion state` text and JSON, with no priority band. When the slot frees, the issue appears in `admission.active` and Dispatch reports it `in_progress`. |
| `delivery_rank_cross_project_test` | `c-dependencies-other-project` | One project's daemon holds its issue on a prerequisite in another project. When the other project's slot frees, its daemon admits the prerequisite ahead of its independent issue, which remains waiting. |
| `delivery_rank_clients_test` | `c-clients` | The actual Codex server's `dispatch` tool and a session's own `dispatch` command each send `next-issue`, project `delivery-rank`, and keys-only `delivery-rank`. All six sends exit zero, report no error, and return the order that Dispatch gives across projects. |

The fixtures place issues through Dispatch's board moves and read their rank, creation time and key back before checking the consumers.
The admission cases use a fake claim runtime, not a fake Dispatch or rank answer.
The client case takes `dist/envoy-channel.js` and `dist/dispatch.js` from `//packages/claude-envoy:built` and the session command from `//packages/envoy-client:dispatch_cli_bundle`.
The two clients have separate homes and state directories.
The Codex tool tests run separately in `//packages/claude-envoy:bun_test_codex`.

## Direct shell invocation

- The daemon of the reader release's merge (`47a8e01774cf45e16632cd7156c2213f4b5af4bb`), archived and its `legion` built, and run with the OMP stand-in; the steps read its line with its own `legion state`.

- The earlier Dispatch release: `DELIVERY_RANK_EARLIER_DISPATCH_COMMIT`, by default `18d523222b3c71b95ad8f762eb41b08d54f19fa0`, a main before the one board order.
  Select an ancestor of `HEAD` that carries the reader's per-project rank route, `project_rank_orders` and the window's stand-down on an unreadable setting.
  The table and stand-down merges are `c5465e6545e442bfd04d3bfad400a558108a42fe` and `e692215cd3652f767e79ae952250439b468c33af`.
  `build-dispatch-build.sh` also refuses a commit older than `legion-envoy-v30.11.0`.
  A migration `HEAD` adds after it, this change's own and `main`'s later ones such as `20261217064910_drop_search_items_bm25_counts`, is a version that release does not hold, and its migration runner leaves that row as it is (`pgmigrate.Reconcile`).
  A release refuses a database that records, for a version, a text the release neither holds nor names (`pgmigrate`'s documentation, `packages/envoy/internal/pgmigrate/doc.go`, "Recording versions and identities" and "Limits of identity checking and the versions command").
  `c-no-setting-new-project-earlier` starts the earlier process after the branch migrates the database.
  `packages/envoy/scripts/build-dispatch-build.sh --commit <it>` builds it, with its web app and `dispatch` command, the directory `c-no-setting-two-builds` hands the two-build test; it runs `bun install` in the archive.
  `DELIVERY_RANK_EARLIER_DISPATCH_BUILD` names a directory the script wrote for that commit, which it then leaves as it is, so a second run builds nothing.
  `c-scope-expiry` reuses this build, as the release that still answers `hidden_inputs`.

- The branch's Dispatch stamped with the checkout's `HEAD` (`-X main.buildCommit`), as the image build stamps it: the startup announcer makes the cutover only when every live server process serves its own stamped commit, and an unstamped build never agrees.

Every Dispatch process of a step shares one `DISPATCH_SIGNING_KEY`, as two processes of one database must, and the earlier release migrates the step's database first, as production's is.
Where a step needs the earlier process to serve once the fleet agrees on the branch, the proof holds it out of the registry: a trigger of the step's database refuses every write of its `server_processes` row, and the proof deletes the row, as the registry's prune loop deletes a row its process left; its heartbeat then fails for good while its routes answer.
Two steps need a hold inside a process without changing which release it serves:
`c-no-setting-commit-read` runs the stamped test build with `DISPATCH_TEST_HOOKS=1` and `DISPATCH_TEST_CUTOVER_HOLD_DIR` set to its scratch directory.
The announcer waits before committing the transaction that records the cutover, until the proof writes `release` in that directory.
`c-no-setting-window-in-flight` builds the earlier release from an archive whose `mergewindow/evaluator.go` holds the first pass whose every verdict is a pass or a hold after it judged and before it posts, writing the prepared verdicts to `<DELIVERY_RANK_WINDOW_HOLD>/arrived`; the hook lets the pass go after three minutes at most, so the step builds the branch's Dispatch before the hold, and fails if the held pass posted before the step let it go.
`c-no-setting-window-stand-down` holds the `merge-window` lease (duty's advisory lock) on a connection of the proof's own until the cutover, so the earlier process's first pass comes after it.

`c-no-setting-two-builds` runs the real two-build cutover test and three migration controls.
Before the normal roll and rollback, a separate database migrated by the earlier Dispatch is cloned with both delivery-rank migrations still pending.
While another session holds `projects` EXCLUSIVE, the branch's store migration runner (`Store.MigrateSet`) applies the actual forward files from the checkout.
The test checks that both versions were absent before the runner and recorded with their exact file identities afterward, and that the holder still owns the lock when the runner returns.
Its test-only per-store `RetryBudget` is one second; `Timeout` stays at production's value so the lock watch can name the relation.
The altered-migration control uses the same runner and appends an `ALTER TABLE projects`; only a typed `pgmigrate.LockTimeoutError` whose `Wait` names `projects` passes that control.

The step also reads both actual `.up.sql` files before the runner applies them: the statement forms `pgmigrate.TouchedTables` and `FirstLockTables` read in each file, and the catalog's foreign keys that reference `projects`.
It refuses any match on `projects` or on a table whose foreign key references `projects`, whatever rows the fixture holds.
The touch helper reads DO bodies; the first-lock helper resolves indexes and dropped tables' foreign keys but deliberately omits row-write foreign-key effects, which the separate catalog read covers.
One control adds a DO block that updates `projects` only if a project exists.
Another adds `INSERT INTO project_controllers (project_key) SELECT key FROM projects WHERE false`.
Both controls apply successfully through the runner while the empty fixture's `projects` lock is held, but the forward-file read must find their possible locks.
Thus execution on the empty fixture alone cannot pass the proof.

A place is an issue's position in the one board order across projects, and a smaller number is higher.
A step sets the places of its issues through Dispatch's own moves (`PATCH /api/v1/issues/{key}` with `rank`) and reads each issue's board rank, creation time and key back from Dispatch before it reads the daemon (`places` in `internal/daemon/delivery_rank_live_test.go`); no step writes a board rank with SQL.
Dispatch moves an issue only among the issues of its own project: a neighbour of another project is `400 RANK_INPUT`, and a later change builds moves between neighbours of two projects.
So a step that orders issues of two projects (`order`) moves each in turn to the end of its own project's board (`rank: {}`), and where that end would not rank below the issue placed before it, it first files a spacer at the end of that project, an issue that stays in triage with no `legion` label, so no daemon reads it.
Dispatch gives the first issue of every project the same board rank string, so `c-across-tie` makes its two issues of one string as the first issue of each of two new projects, the one it creates first in the project whose key sorts last.

A step that reads the merge window (`*-window`, `c-dependencies-stack`, `c-dependencies-dependant`, `c-rank-source-stack` and the five window-reading `c-rank-readers` steps) runs the window of its own Dispatch, built from the branch, over `acme/widgets`, the default repository of every project of the proof, and reads the window's verdict for each ready pull request from the `merge-window` check run that Dispatch's evaluator posts (`internal/daemon/delivery_rank_window_live_test.go`).
Its Dispatch's GitHub App reads a fake GitHub of the step's own, which holds the step's pull requests: each open, its head branch `legion/<issue>`, its title naming the issue and its body a standalone `Dispatch: <issue>` line (`statesClaim`), as a Legion pull request's do, approved at its head by an account that can write to the repository, and `MERGEABLE` into its base, as GitHub answers a merge that adds no conflict.
The merge bot's step needs that line: Dispatch's attribution links a pull request to its issue by its head branch `legion/<issue>`, but in a repository whose bot is on, the bot and its window take the issue only from an issue's link to the pull request or from that `Dispatch:` line, never from the branch or the title, so without the line the bot reads no issue for a pull request of the step.
The fake answers the App's installation and token mint, the reconcile's merge queue (empty), open pull request list and direct reads, the branch rules (required checks `ci-ok` and the exact `merge-window`), the pull request reads Dispatch's attribution makes, and the evaluator's reads, creates and patches of its own check runs; every other path answers 404.
The window's evaluator asks the conflict worker the branch builds (`cmd/merge-window`), which fetches the step's commits from a git origin of the step's own, a bare repository served as a `file://` origin with partial clones and fetches by SHA allowed, so two pull requests conflict when their commits edit one line.
The step writes the listener's CI record of each head (`ci-ok` passed) into the `envoy_ci_state` bucket on the proof's broker, which the window's reconcile reads.
The window's reconcile reads GitHub whole when the window starts and once in each five minutes after, a period it records, so the step starts its Dispatch with the window off, places its issues, puts its pull requests on the fake GitHub, and then starts its Dispatch again on the same database with `DISPATCH_MERGE_WINDOW_REPOS=acme/widgets` and `DISPATCH_MERGE_WINDOW_WORKER_URL`, whose first reconcile reads them all.
Dispatch's intake, reconcile, attribution, rank read and evaluator are the branch's own; nothing of Dispatch is stood in for.

The six `c-rank-readers` steps use public projects and non-P0 numeric levels.
The daemon's P0 exception remains enabled.
The command is this checkout's `bun packages/envoy-client/bin/dispatch.ts next-issue --project <KEY>`, with an isolated home and the fixture's Dispatch credential.
Its printed order must match the real across-project rank answer for its unblocked candidates.
For the cap step, the fake GitHub requires the exact `merge-window` check and reports an empty queue, and Dispatch reads a cap of one.
The evaluator and conflict worker are unchanged.

The edit step waits for each issue update in its owning daemon's `processed_events`.
For a member of A's line, it also waits for a current rank decision read after the edit began.
It then holds the existing merge-window lease until any earlier pass ends, clears only the completed-input cache, and wakes the evaluator.
It waits for a new completed judgement before comparing the check-run conclusions, titles and summaries.
Thus an old unchanged verdict cannot satisfy the edit check.

The bot step turns the merge bot on in print mode over `acme/widgets`, with a group size N of 2 (`DISPATCH_MERGE_BOT_MODES` and `DISPATCH_MERGE_BOT_GROUP_SIZES`), when it turns the window on.
Before the bot starts, the fixture records the planned owner's acceptance at each pull request's exact head through Dispatch's plan, step and commit routes, with the owning project's daemon credential.
It reads the bot's newest group from `GET /api/v2/merge-bot/groups` until that group takes two of its four pull requests and leaves the other two out beyond its size.
The bot's order over the window's admission list is the group's members, then the pull requests it left out.
The step requires that order to be the real across-project rank answer, which is the order `mergewindow.CompareRank` gives their ranks; where it is not, the step fails naming the first pair the bot puts otherwise, and prints both orders.
The step's data is `readersBotFixture` (`internal/daemon/delivery_rank_bot_fixture_test.go`), and Dispatch's order of its four pull requests is one that no simple rule over what the bot can read gives: no sort by pull request number, readiness, creation time, own place, issue key or the key's number, in either direction; no project first; no turn per project; no numeric level sort; and, after each write, no rule that moves an edited pull request first or last.
So a rule of the bot's own ahead of `mergewindow.CompareRank` in `mergebot.Order`, such as a numeric level first or a turn per project, fails the step.
The step reads each issue's key number from `rankBotKeyNumbers`, and fails where Dispatch keys an issue otherwise.
The step then writes the numeric levels of the two middle-ranked issues, one at a time, through the edit step's write (`setLevel`), and after each write requires the bot's order to be the new across-project answer, which the write leaves as it was.
An unchanged group writes no new row, so the step first waits for the bot to judge a window pass that began after the write: it holds the window's lease, reads the last bot judgement the window issued (`merge_window_judgements`), judges again as the edit step does, and waits until the bot's own marker (`merge_bot_judgements`) passes that judgement.

`c-clients` runs `packages/claude-envoy/tests/delivery-rank-clients.ts` once under bun, with the fixture's Dispatch credential.
The driver builds the Codex plugin's bundles from this checkout into a plugin root of its own (`buildBundles` of `packages/claude-envoy/scripts/build.ts`), and starts the plugin's real server (`bin/envoy-channel.ts --host codex`) over stdio as its `codex` process, so the `dispatch` tool runs the bundled `dist/dispatch.js`.
It also runs this checkout's `bun packages/envoy-client/bin/dispatch.ts` as one session, with a state directory of its own.
Every home, state and configuration directory of each process it starts is its own.
It prints one JSON report, and the step judges it.
The step then runs the Codex tool's own test with the package's command for one file (`packages/claude-envoy/README.md`, "Local checks"), whose `--timeout` and preloads that test needs.

The five `c-rank-source` steps read exact source chains, unfinished inputs, done boundaries and caller-relative stored stack lending through Dispatch's across-project route.
Every explanation array must be present and non-null, including an empty one.
The private-boundary step compares each unauthorized answer whole before and after Q exists, except for the top-level `read_at`, and checks the browser owner's positive answer.
The stack step waits for a completed evaluator pass, holds its lease, and changes V4's actual GitHub review to a later request for changes.
Its exact `stack_lending` entry is `{issue, pull_request, lender, lender_pull_request, stack, pass_at}`: L4, its `{repository, number}`, V4, its `{repository, number}`, the stack's `{repository, number, trunk}`, and the completed pass's time.
It compares `pass_at` with the completion timestamp stored by the window, and also bounds it by the latest completed check-run timestamp and the held-lease read time, not by when polling saw the verdicts.
It waits for the next five-minute reconcile period before restarting Dispatch, so the real reconcile reads that review even when the previous period was already served.
With the new review recorded and the evaluator still held, L4 must retain exactly the stored lending and its original pass time.
Only after a new completed evaluator pass may L4's separate `stack_lending` become empty; its `order` entry never inherits from the stack.
The two-repository step links L5's second pull request through the issue API, reads completed passes of `acme/widgets` and `acme/gadgets` through the same App and real conflict worker, and requires two exact entries for L5.
The hidden-stack-lending step runs four real stacks with a private project H: a private lower layer, a readable lower layer with only a private lender, L7 with both private and readable R7 lenders, and L6 with readable U1 (place 30) and U2 (place 20), where private H (place 1) is blocked by U1.
Named-A and unscoped-person credentials outside H see no private entry, retain R7's entry and choose U2 for L6; H's browser owner sees the positive private relations and chooses U1.
After the private lender leaves L7's stack through a real reconcile and completed evaluator pass, every member of R7's visible relation remains the same except its new pass's completion timestamp.
Every selected entry is compared field by field, including repository, both pull requests, stack number/trunk and the exact recorded completion time, within the observed bounds.
An empty visible lending list must be `[]`, never null or omitted.
A request for the private lower layer alone must match the missing-key unread response except for `read_at`, with neither `order` nor `stack_lending`.
L7's complete before/after answer is compared after removing only `read_at` and each `pass_at`, whose exact stored values are checked separately.

Each step's name starts with the id of the check it serves.
The steps of this change's checks, each a paragraph of its check block:

| step | driven by | read back as |
| :--- | :--- | :--- |
| `c-one-order-admission` | project A, cap 1, a holder in its one slot, new roots N1 (P1) and N2 (P3) with N2 placed above N1; the holder moved to `backlog` | `legion state --json` and `legion state` show N2 first in a current decision that says board rank alone, and no waiting reason names a priority band (`P0` to `P3` or "no priority"); N2 takes the freed slot, `legion state --json` lists it under `admission.active`, and Dispatch shows it `in_progress` |
| `c-one-order-window` | W1 of A (P1, place 40) and W2 of B (P3, place 30), their pull requests editing one line | W1's run is `failure` `Held by #2`, naming W2's pull request, and W2's is `success`, held by nothing |
| `c-returned-new-work` | returned R3 (P3), sent back from `accepting` by its architect's own `request_backward_move`, and new root N1 (P1) placed above it, with one slot freed | R3 takes the slot ahead of N1, `legion state --json` lists it under `admission.active`, and its implementer's start is delivered |
| `c-returned-oldest-first` | R90 returns first and R10, placed above it, returns after it, both by their architects' `request_backward_move`; one slot freed | R90 takes the slot ahead of R10, as above |
| `c-own-place-admission` | root T1 (place 10), its child C (place 90) set to todo in Dispatch, root T2 (place 50); one slot freed | T2 takes the slot ahead of C, and C stays in the line |
| `c-own-place-window` | child C2 at place 90 under a root at place 10, and unrelated U at place 50, their pull requests editing one line | C2's run is `failure` `Held by #2`, naming U's, and U's is `success` |
| `c-dependencies-chain` | new root D (place 10) blocked by B (place 90), B blocked by C (place 95), new root X (place 50); one slot freed, then C done, then B done | C takes the first slot while D and B stay held, B the second ahead of X, D the third |
| `c-dependencies-other-project` | D2 of project P (place 15), blocked by B2 of project Q (place 90), and X2 of Q (place 50), each project with its own daemon; Q's slot freed | P's daemon holds D2 on B2, and B2 takes Q's slot ahead of X2 |
| `c-dependencies-window` | L (place 90), blocked on by D (place 10), and unrelated K (place 50), the pull requests of L and K editing one line | K's run is `failure` `Held by #1`, naming L's, and L's is `success`, at D's rank |
| `c-dependencies-stack` | lower layer L3 (place 90), its upper layer V (place 10), whose pull request is based on L3's branch in GitHub stack 1 onto `main`, and K3 (place 50), whose pull request edits the line L3's edits | L3's run, a request for L3 alone, is `success`, and K3's is `failure` `Held by #1, #2`, naming both layers of the stack |
| `c-dependencies-dependant` | X (place 90), an unfinished prerequisite of Y (place 10), their pull requests editing one line | X's run and Y's are both `success`, neither held: X counts at Y's rank, and a hold compares effective ranks alone |
| `c-dependencies-holders` | holders H and G, P0 Z blocked by H and W waiting first, placed Z, W, H, G | `legion state` counts one holder below W, and Dispatch's decision puts G below W and H, which inherits Z's place, not below it; no holder counts as P0 |
| `c-dependencies-p0` | B, blocked on by P0 issue Q placed above it, and unblocked P0 Q2 | Q2 starts outside the cap; B stands first after Q in the line with no slot and no priority band, and takes the slot only when the holder's frees |
| `c-across-order` | a1 of A placed between b1 and b2 of B, each priority against the order; `POST /api/v1/delivery-rank` for a1, b1, b2 | b1, a1, b2, none inheriting |
| `c-across-tie` | b3 of B created before a2 of A, both of one board rank string, a2's key first | b3 before a2 |
| `c-across-inheritance` | b0 of B, above b1, blocked by a1 of A, which stands between b1 and b2 | a1, b1, b2, with a1 inheriting from b0 |
| `c-rank-readers-levels` | A1 (P3, place 10), A2 (P1, place 20), and B1 (P1, place 30), with A's slot occupied | next-issue A prints A1, A2, matching the across answer, and A1 takes the freed slot; B1's ready pull request conflicts with A1's and is held by A1 |
| `c-rank-readers-cap` | C1 of A (P3, place 40) and C2 of B (P1, place 60), with nonconflicting ready pull requests and one free queue place | C1 passes, and C2 fails with `Waiting for the queue cap`, naming cap 1 and no waiting pull request above it |
| `c-rank-readers-tie` | T (place 5) blocked by E1 (P1, place 80) and E2 (P3, place 70), both todo | both inherit T's effective rank, next-issue skips T and prints E2, E1, E2 takes A's freed slot, and their conflicting ready pull requests both pass |
| `c-rank-readers-edit` | all three fixtures together, A's slot held, and a queue cap of one; A1 becomes P1 and A2 P3, then both return to their original levels, and B1 and E1 become P3 and C1 and E2 become P1, one write at a time | after changed-input processing for each write, the across answer, A's real `legion state` line, next-issue and all window verdicts remain unchanged, the cap orders E2, E1, A1, C1, C2 with B1 held by A1, and no edit grants a slot |
| `c-rank-readers-chain` | H of A (place 5) blocked by M (place 90), which is blocked by N of B (place 95), and unrelated U of B (place 50), with two occupied slots in B freed one at a time | N inherits H's rank and takes the first freed slot ahead of U; removing M's link to N puts U above N and U takes the next slot; restoring the link restores N's inherited rank; marking M done then puts U above N again |
| `c-rank-readers-bot` | G2 of A (P1, place 20, pull request 1), E of B (P2, place 90, 2), the unfinished prerequisite of T of A (place 5), G3 of B (P2, place 30, 3) and G1 of A (P3, place 10, 4), filed in that order; the pull requests ready in that order and conflicting with nothing; the merge bot in print mode with a group size of 2; then G1 becomes P1 and G2 P3, one write at a time | all four pass; the across answer lists E, G1, G2, G3, with E inheriting T's rank; the bot's newest group takes 2 and 4, in that order, and leaves 1 and 3 out beyond its size, its order the across answer's, before and after each write |
| `c-clients` | A1 (P3, place 10), A2 (P2, place 20) and A3 (P1, place 30) of A, all todo; `dispatch next-issue --project A`, `dispatch delivery-rank --project A` with the three as new starts, and the keys-only `dispatch delivery-rank`, each through the Codex plugin's `dispatch` tool and through the session's own `dispatch` command; then `bun test --timeout=150000 --preload @legion/test-fixtures/row-deadline tests/codex-dispatch-tool.test.ts` in `packages/claude-envoy` | each of the six sends exits 0 and prints A1, A2, A3, the order of the answer across projects; the Codex tool's test exits 0 with no failure |
| `c-rank-source-chain` | H of A (place 5) blocked by M (place 90), M blocked by N of B (place 95), and unrelated U of B (place 50); M's link removed, restored, M moved to `done`, then back to `todo` | exact answers for H, M, N, U: N names ultimate source H and the two ordered links, M names H and one link, H/U name no source; inputs are M/H in key-byte order for N and H for M; removal clears N's explanation, done M stops the walk and appears alone on N's done boundary, and reopening restores the chain and inputs with no done boundary |
| `c-rank-source-private-boundary` | private H owned by browser person `smoke`, readable N of B and its readable dependant D, then Q of H created as the owner and moved to `done`, blocked by N; real named-B and unscoped-person credentials | H's owner sees exactly Q on N's done boundary; each unauthorized answer is byte-equivalent after removing only top-level `read_at`, no entry or bytes expose Q or H, and every source, chain, input and boundary remains exactly as before Q existed |
| `c-rank-source-stack` | L4 of A (place 90), lower PR 1, and ready V4 (place 10), upper PR 2 in stack 1 onto `main`, in `acme/widgets`; completed pass, then alice's later request for changes and a real reconcile while the evaluator lease is held, then a new completed pass | L4's separate stored lending is exactly `{issue, pull_request, lender, lender_pull_request, stack, pass_at}` with L4, PR 1, V4, PR 2, stack 1 on `main`, each reference naming `acme/widgets`, and `pass_at` equal to the stored completion timestamp within the posted-run and held-lease bounds; it survives the reconcile unchanged, including `pass_at`, until the evaluator completes again, then becomes exactly `[]`; L4's order entry never inherits from the stack |
| `c-rank-source-two-repositories` | L5 of A has lower PR 1 in both `acme/widgets` and `acme/gadgets`, each under its own ready upper PR 2 in stack 21 or 22; the second pull request is linked through the issue API | after both real passes complete, one request for L5 has exactly two non-null, fully checked entries, gadgets before widgets, each with its own repository, pull requests, lender, stack and exact recorded completion time within observed bounds; L5's order explanation remains unchanged |
| `c-rank-source-hidden-stack-lending` | private H; a private lower layer with a readable lender, a readable lower layer whose only lender is private, L7 with private and readable R7 lenders, and readable L6 with U1 (place 30) and U2 (place 20), where private H (place 1) is blocked by U1; actual completed window passes | named-A and unscoped-person callers outside H get no private entry or bytes, see `[]` when no lender is visible, retain R7 before and after the hidden lender leaves its stack, and choose U2 for L6; H's browser owner sees the positive private relations and chooses U1; every array and member is exact, including the recorded completion time |
| `c-across-scope` | a fresh order fixture, a1 of A placed between b1 and b2 of B, with no link from b0 to a1, and private project H, owned by the browser person `smoke` with access for H's daemon operator, whose issue h, placed above b1, is blocked by b2; a credential that names B alone, a person's credential with no project scope whose person no access list names, and H's owner at a browser | for each of the first two callers, h's key is answered as a key nothing holds is, across projects and on H's own route; the answer across projects for a1, b1, b2 lists b1, a1, b2, none inheriting, with no `hidden_inputs` member, and B's own route for b1, b2 lists b1, b2 with `hidden_inputs` false, as if h did not exist; no answer holds h's key, title or sequence or H's key; for H's owner, the answer across projects lists b2, inheriting from h, then b1, a1, and B's own route lists b2, b1 |
| `c-unread-window` | W3 of A and W4 of B, W4 placed above W3, their pull requests editing one line; then, for one evaluation, a cycle of `blocked_by` links through W4's issue and another issue of B, which Dispatch's routes refuse (`DEPENDENCY_CYCLE`) and the step writes in the isolated database alone, the one fixture of this step, and the window's notification to wake its evaluator; then the cycle taken away | W3's run is `failure` `Held by #2`; with W4's rank unread it is `failure` `Not judged: the delivery rank of the Dispatch issue of #2 (the delivery rank dependency closure contains a cycle)`, a title that holds no key of W4, and no run at W3's head after the first is a `success`; with the cycle gone it is `Held by #2` again |
| `c-no-setting-reader` | project A, cap 1, A's daemon of the reader release's merge (above) through a proxy, A's Legion setting; the branch's stamped Dispatch makes the cutover, then its unstamped build serves on the same database, and A's row of `project_rank_orders` is set to `priority_first` by SQL; a holder, N1 (P1, place 20), N2 (P3, place 10); the holder moved to `backlog` | that daemon's state and its own `legion state` (`--json` and text) show N2 first under board rank alone, with no band in any reason; N2 takes the slot and Dispatch shows it `in_progress`; the decision the proxy passed names `rank_order: board_rank_alone` and the one band `all` |
| `c-no-setting-project` | project A of the branch's Dispatch; `PATCH /api/v2/projects/{key}` and `PUT /api/v1/projects/{key}/gated-steps`, each naming `rank_order: priority_first` | neither answer, `GET /api/v1/projects`, `GET /api/v2/projects`, the project events of `GET /api/v1/events/log` now and at a cut (`as_of`, the as-of read of a project: the project reads keep no history), nor the `project.updated` envelope on NATS carries `rank_order`; A's row of `project_rank_orders` holds what it held before the writes |
| `c-no-setting-upgrade` | the earlier Dispatch alone, A's daemon of the reader release's merge, a holder, N1 (P1, place 20) and N2 (P3, place 10); then the branch's stamped build replaces it on the same database and port | before: N1 first in the P1 band (`legion state`: `rank: priority first`); after the cutover, with no change of A's line and the holder still in the slot, N2 first under board rank alone; one `project.updated` of the cutover's actor for A; N2 takes the freed slot |
| `c-no-setting-rolling` | as the upgrade, but a branch process serves beside the earlier one, the daemon's proxy on the earlier one; then the proxy moves to the branch and the earlier process stops | for 12 s while both serve, no default, row or event of the cutover, and the earlier process's project reads carry no `one_board_order`; after it stops, the cutover with one event for A, N2 first under board rank alone before any slot frees, and N2 takes the freed slot |
| `c-no-setting-no-legion-setting` | as the upgrade, for project U, cap 1, U's daemon of the reader release's merge and no Legion setting (no row of `legion_settings`, read before the cutover), the earlier release ranking U by priority first | after the cutover, with no change of U's line, `legion state` shows N2 first and says board rank alone before any slot frees; Dispatch recorded one `project.updated` of the cutover's actor for U; N2 takes the slot that frees |
| `c-no-setting-early-read` | as the upgrade; the proxy holds the earlier process's answer to a read the step causes (a retitle of N2, no rank input); the branch's build replaces the earlier process | the held answer is priority first at A's sequence below the cutover event's; the proof lets it go once the daemon applied that event (`processed_events`), while the daemon still waits for it; the daemon reads again (its decision is newer than the held one) and shows N2 first under board rank alone, the slot still held |
| `c-no-setting-commit-read` | as the rolling step, with the branch's cutover hold (below); the earlier process lapses (below); while the cutover holds after recording A's event, a retitle of N2 makes the daemon read from the earlier process | the earlier process's read waits on the cutover's lock of `project_rank_orders` (`pg_stat_activity`); after the commit it answers priority first at A's sequence below the cutover event's; the daemon applies the event, reads again from the branch and shows N2 first under board rank alone before any slot frees |
| `c-no-setting-lapse` | P and Q of the earlier Dispatch, Q's daemon of the reader release's merge through a proxy, P's daemon of the branch; D2 of P (place 15) blocked by B2 of Q (place 90), X2 of Q (place 50), a holder in Q's slot; a branch process beside; the earlier process lapses; the holder moved to `backlog`; then the proxy moves to the branch and the earlier process stops | before: Q's line X2, B2 under priority first; after the cutover the earlier process answers every read with no decision (HTTP 500), Q's daemon starts nothing; the earlier process leaves no registry row; B2 takes Q's slot ahead of X2 |
| `c-no-setting-new-project-earlier` | the cutover made by the branch, then an earlier process beside it (so the fleet disagrees from then on), which creates R; R's daemon of the reader release's merge through a proxy on the earlier process, a todo root N; then the proxy moves to the branch | the earlier process answers R's read with no decision and R's daemon starts nothing; R's row of `project_rank_orders` holds `one_board_order`, the column's default; once the branch answers, N takes the slot |
| `c-no-setting-new-project-of-this-change` | as above, with the branch's process creating T | the earlier process answers T's decision with no decision; T's row holds `one_board_order` |
| `c-no-setting-old-project` | S of the earlier Dispatch, its row of `project_rank_orders` deleted, as a project of a release before the setting's table has none; a branch process beside; the earlier process lapses | before: the earlier process answers S's decision (priority first); after the cutover, S's row holds `one_board_order` and the earlier process answers no decision |
| `c-no-setting-window-stand-down` | W5 of P (P1, place 60) and W6 of Q (P3, place 40), their pull requests editing one line, the merge window on in the earlier process and the proof holding the `merge-window` lease; a branch process beside; the earlier process lapses; after the cutover the proof gives the lease back; once the earlier process's pass has stood down and the proof can take the lease, the earlier process stops; once no process has served the current reconcile period, the branch process's window is turned on | the earlier process's first pass after the cutover logs its stand-down, posts nothing and gives the lease back; a complete read of the branch's window, begun after it turned on, records the base's review rules (`merge_window_repositories.reviews_read`); the branch's pass posts W5 `failure` `Held by #2` and W6 `success`, and no run at W5's head is a `success` |
| `c-no-setting-window-in-flight` | X (P1, place 40) and Y (P3, place 30) of A, their pull requests editing one line, the merge window on in the earlier release with the proof's window hold (below); a branch process beside; the earlier process lapses and the cutover commits while the pass is held; then the hold lets go; once the earlier process's next pass has stood down, the earlier process stops; once no process has served the current reconcile period, the branch's window is turned on | the held pass prepared X `success` and Y `Held by #1`, both the opposite of R1; after the cutover it posts only those, and its next pass stands down; a complete read of the branch's window, begun after it turned on, records the base's review rules (`merge_window_repositories.reviews_read`); once that read is recorded, the branch's window posts Y `success` and X `Held by #2` within 90 s, and no run the branch posts at X's head is a `success` |
| `c-no-setting-two-builds` | the real cutover test and three migration controls, with `DISPATCH_PREVIOUS_BUILD` at the earlier Dispatch's build; the step reads both pending forward migrations' SQL and catalog foreign keys before the branch's actual store runner applies them under another session's EXCLUSIVE lock on `projects`; a separate database runs A's reader-release daemon, the branch's stamped build, the migration's `.down.sql`, and the earlier release alone again | both pending versions are applied and recorded exactly while the holder still owns its lock; neither forward file can use `projects` above ACCESS SHARE through a direct non-read touch or a foreign-key table; an altered migration produces a typed projects lock timeout, and the two data-dependent controls pass execution but fail the file read; the existing two-build roll, project reads, cutover, schema comparison and rollback assertions pass; after rollback every row holds `board_rank_alone`, the earlier release answers A's decision `board_rank_alone`, and the daemon, never restarted (same boots and start time), reads it and says board rank alone |

The reader release's steps, on the one order:
`c-event-upgrade` (a pre-reader daemon's durable consumer is kept by the branch daemon, which adds the project subject);
`c-event-unrelated-during-read`, `c-event-legacy-during-read` and `c-event-ancestor-during-read` (while an answer is held: a retitle, which changes no rank input, leaves it current, and the daemon takes it and starts the issue it ranks first; a retitle written by the Dispatch that writes no rank revision (above) makes it stale by sequence, so the daemon keeps it with that change as its unread reason, starts the issue it ranks first and reads again; and a priority change of a foreign lender's grandparent, which advances that issue's revision for the release before the one board order, leaves it current, since the answer reads the lender but neither of its ancestors, and the daemon takes it and starts the issue it ranks first);
`c-unread-refusal`, `c-unread-move`, `c-unread-return`, `c-unread-link`, `c-unread-holder` and `c-unread-waiting` (a refused read keeps the decision read before it, which still orders the line, so the slot that frees goes to that decision's first issue and the next waits until Dispatch answers again; an answer held while a board move changes its inputs is kept as stale, the daemon starts the issue it ranks first, and the next read ranks the line the move left; work that comes back while an answer is held waits for the next read while the answer's first issue takes the free slot; an answer held while a new cross-project link makes an issue a lender is never taken as current, and the next read ranks the line by the lender; a holder's board move during a read makes the daemon read again before it counts the holders below the first waiter; and when a prerequisite finishes during a read, so one more issue waits for a slot, the daemon takes the answer in flight with no count of the holders below the first waiter, and counts them from the next read);
`c-compat-mixed`, `c-compat-first-read`, `c-compat-old-dispatch` and `c-compat-write` (a pre-reader daemon beside a branch daemon, the state before the first decision, a pre-reader Dispatch with no rank route, and a project PATCH naming `rank_order`, which writes nothing by it and answers no `rank_order`);
`c-scope-refused`, `c-scope-hidden` and `c-scope-expiry` (a credential of another project is refused; a private issue blocked by an issue of the credential's project lends it no rank, sets no `hidden_inputs` and leaks nothing; and the branch's daemon reads again, 55 to 75 s after it, a decision of the earlier Dispatch release (above) that sets `hidden_inputs`, as that release still does, and never reads again a decision without it);
and `c-release-read-mixed`, `c-release-read-omitted`, `c-release-read-stale`, `c-release-read-clear` and `c-release-read-no-list` (`legion rank-readers`).

The driver's deadline is 45 minutes.
The deadline includes the selected release builds and the two-build test.
A cold Go cache adds compilation work, and the earlier Dispatch build also installs dependencies and builds its web app and command.
The `c-rank-source-stack` and `c-rank-source-hidden-stack-lending` steps each wait for the next five-minute reconcile period.
The two `c-no-setting-window` steps each wait, once the earlier process stops, for a five-minute reconcile period that no process has served, so that the branch window's first complete read is not skipped.
The rank-source waits are configured limits, the window steps' wait ends when no process has served the period, and neither is a measurement of the current proof's duration.

Set `DELIVERY_RANK_STEPS` to a comma-separated list of check IDs or exact step names.
For example, `DELIVERY_RANK_STEPS=c-returned,c-dependencies-chain` selects both returned steps and the chain.
`DELIVERY_RANK_STEPS=c-across` selects the four answers across projects.
`DELIVERY_RANK_STEPS=c-rank-readers` selects the six public-project reader steps.
`DELIVERY_RANK_STEPS=c-clients` selects the step of the Codex tool and the session's own `dispatch` command.
`DELIVERY_RANK_STEPS=c-rank-source` selects the five explanation-source steps.
`DELIVERY_RANK_STEPS=c-one-order-window,c-own-place-window,c-dependencies-window,c-dependencies-stack,c-dependencies-dependant,c-unread-window` selects the six merge window steps.
`DELIVERY_RANK_STEPS=c-one-order-admission,c-own-place-admission,c-dependencies-other-project` selects the admission paragraphs of c-one-order and c-own-place and the prerequisite in another project.
`DELIVERY_RANK_STEPS=c-unread-link,c-scope-expiry` selects the link added during a read and the timed reread for hidden inputs.
`DELIVERY_RANK_STEPS=c-no-setting` selects the fourteen steps of no setting and the cutover; `DELIVERY_RANK_STEPS=c-no-setting-window` selects its two merge window steps, and `DELIVERY_RANK_STEPS=c-no-setting-new-project` both new-project steps.
`DELIVERY_RANK_EARLIER_DISPATCH_BUILD="$TMPDIR/dispatch-earlier" DELIVERY_RANK_STEPS=c-no-setting-two-builds` builds the earlier Dispatch into that directory once and reuses it on every later run.
The script stops at the first failure.
`DELIVERY_RANK_EVIDENCE_DIR` keeps the transcript, driver output, and NATS, daemon and Dispatch logs.
If unset, the script creates and prints a directory under `TMPDIR`.

Run each negative control by hand in a patched copy of the checkout under `TMPDIR`.
Use `git archive` for steps that need no repository history.
For steps that build earlier releases, use a worktree of a `--filter=blob:none` clone instead.
That copy must contain the required earlier commits and the helper's release-floor tag, with the earlier Dispatch commit an ancestor of its `HEAD`.
Apply only the change the control names with `git apply`.
Run `bash <copy>/scripts/e2e/delivery-rank.sh` with `DELIVERY_RANK_STEPS` set to the check or exact step.
Dispatch and the driver are built from that copy, with no fault switch in production code.

The three permanent migration-control tests can also run on their own from `packages/envoy`, with `DISPATCH_TEST_DATABASE_URL` naming the loopback PostgreSQL:
Outside Bazel, give the script a loopback PostgreSQL with pgvector and permission to create and drop databases.
It starts a NATS server with JetStream; set `LEGION_E2E_NATS_BIN` to use an existing binary.
The admission cases need Go, Git, Jujutsu and tmux.

```sh
DELIVERY_RANK_STEPS=c-one-order-admission,c-dependencies-other-project \
  LEGION_TEST_PG_DSN='<loopback PostgreSQL DSN>' bash scripts/e2e/delivery-rank.sh
```

To run `c-clients` outside Bazel, put Bun on `PATH` and provide absolute paths in `DELIVERY_RANK_CLIENT_DRIVER` and `DELIVERY_RANK_CLI` to the JavaScript outputs of `//packages/claude-envoy:delivery_rank_clients_bundle` and `//packages/envoy-client:dispatch_cli_bundle`.
Set `DELIVERY_RANK_CODEX_ROOT` to a directory with `dist/envoy-channel.js` and `dist/dispatch.js` extracted from `claude-envoy-built.tar` of `//packages/claude-envoy:built`.
The test never builds or downloads the clients.
If `DELIVERY_RANK_STEPS` is unset, the script runs all three live steps.
For a direct invocation, set `DELIVERY_RANK_EVIDENCE_DIR` to retain the transcript and logs at a named path; otherwise the script prints their temporary directory.
The Bazel targets save their logs under `TEST_UNDECLARED_OUTPUTS_DIR`.

## Manual rollback and release checks

```sh
DELIVERY_RANK_STEPS=c-no-setting-two-builds \
  LEGION_TEST_PG_DSN='<loopback PostgreSQL DSN>' bash scripts/e2e/delivery-rank.sh --rollback
```

`--rollback` selects the manual group instead of the live group.
Within either group, `DELIVERY_RANK_STEPS` selects comma-separated step names or prefixes ending at a hyphen boundary; an unset filter runs the selected group in full.
The manual group is not in the Bazel suite: it builds archived releases and needs a checkout with their history, Go, Git, Jujutsu, tmux, jq, tar, Python 3, libpq, and the Bun version pinned by each archived checkout.
The earlier Dispatch build installs its own Bun dependencies.
Each step owns its Dispatch and daemon databases; the archived daemon first boots on its own empty database.

| Steps | What the manual group exercises |
| --- | --- |
| `c-no-setting-reader` | Reader-release daemon on the one board order without relying on the stored setting. |
| `c-no-setting-upgrade`, `c-no-setting-rolling`, `c-no-setting-no-legion-setting`, `c-no-setting-early-read`, `c-no-setting-commit-read`, `c-no-setting-lapse` | The earlier Dispatch and reader daemon across a cutover, including a live older process, a project without a Legion setting, and rank reads held before or during the cutover commit. |
| `c-no-setting-new-project-earlier`, `c-no-setting-new-project-of-this-change`, `c-no-setting-old-project` | Rows of `project_rank_orders` and the earlier Dispatch's refusal to rank a project after the cutover. |
| `c-no-setting-window-stand-down`, `c-no-setting-window-in-flight` | The earlier Dispatch's merge window stops posting after the cutover; it may finish the verdicts computed before it. The current window reconciles and posts the new order. These cases can wait for the next five-minute reconcile period. |
| `c-no-setting-two-builds` | The pending forward migrations finish with another session holding the `projects` lock. The two-build cutover and the real down migration leave the earlier Dispatch serving board rank alone, with no reader restart. The step also runs the migration runner and forward-SQL controls. |
| `c-event-upgrade`, `c-event-legacy-during-read` | The daemon reuses a pre-reader durable; an event written by Dispatch without a rank revision invalidates a held decision by its sequence. |
| `c-compat-mixed`, `c-release-read-mixed`, `c-release-read-omitted`, `c-release-read-stale`, `c-release-read-clear`, `c-release-read-no-list` | The pre-reader and current daemons side by side, plus `legion rank-readers` verdicts against live stored admission blocks. |
| `c-scope-expiry` | The current daemon rereads an earlier server's `hidden_inputs` answer after 55–75 seconds and does not reread the comparison answer without hidden inputs. |

`--base-commit <rev>` implies `--rollback` and selects the pre-reader release for the mixed, durable-upgrade and release-read cases.
By default the driver takes the merge base with `origin/main`, or the newest first-parent ancestor of main without the reader if that merge base already has it.
The separate Dispatch before rank revisions is pinned to `7a913c8d36643612665aa5bfd7969b87892a30bb`, and the reader daemon to `47a8e01774cf45e16632cd7156c2213f4b5af4bb`.
`DELIVERY_RANK_EARLIER_DISPATCH_COMMIT` defaults to `18d523222b3c71b95ad8f762eb41b08d54f19fa0`.
It must be an ancestor with the per-project rank route, the `project_rank_orders` table and the merge window's stand-down rule, at or above the release tag `legion-envoy-v30.11.0`.
Use `DELIVERY_RANK_EARLIER_DISPATCH_BUILD` to reuse the matching output of `packages/envoy/scripts/build-dispatch-build.sh --commit <rev>`.

The manual driver has a 45-minute deadline including the archived builds.
To run a negative control, use a separate checkout of the exact revision, apply only the fault the control needs, then run the same step.
For the migration control, add `ALTER TABLE projects ADD COLUMN delivery_rank_lock_control boolean;` to a delivery-rank `.up.sql` file.
For the forward-file controls, use the conditional write or zero-row foreign-key write in `TestTheDeliveryRankForwardReadFindsAConditionalProjectsWrite` and `TestTheDeliveryRankForwardReadFindsAZeroRowForeignKeyWrite`.
The modified two-build step must fail at the typed projects lock timeout or at the forward-file check, respectively.
