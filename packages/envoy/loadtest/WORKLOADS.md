# Workloads and checks

The load harness's list, ask, search and continuation workloads, the checks that read their results, and the corpora they need.
[README.md](README.md) starts the stack and lists the other commands.

## The ten-times corpus and the list seed (`--corpus dispatch-seed`)

[INFRA-7293](dispatch://INFRA-7293)'s read limits are measured at ten times production's rows,
with the lists at the sizes its page tests bound, so `stack.sh seed --corpus dispatch-seed`
writes, on the database the seed builds, in this order (`common.sh` `seed_writes`):

1. Dispatch starts on the new database, which the build migrates: `envoy-dispatch migrate` before
   it starts, on a build with the migrate step, or its own boot on an older build; then it stops.
2. `cmd/dispatch-seed --scale 1 --no-migrate`, run with `go run` from the tree the Dispatch build was
   made from (`bin/envoy-dispatch.json`'s `dispatch_src`: the checkout, or the export of
   `LOADTEST_DISPATCH_COMMIT`, run as it was built, with `GOWORK=off GOTOOLCHAIN=local`), with no
   server on the database, since a server's loops would write beside the data set it builds
   (`cmd/dispatch-seed`'s `Seed`): ten times production's row counts (10 projects `SEED1` to `SEED10`,
   20,000 issues, 370,000 comments, 1,250,000 events, 80,000 asks, 2,000 sessions;
   [A large test database](../../../docs/site/src/content/docs/dispatch/server/large-test-database.md) gives about 80 minutes and 14 GB). So
   the template holds exactly the selected build's migrations, at the base commit and at the head
   alike, and the seed command is that commit's own. Its output goes to
   `$LOADTEST_ROOT/logs/dispatch-seed-corpus.log` and to stderr, so a Job's log keeps it too.

3. Dispatch starts again on the corpus.
   `LOADTEST_CORPUS_BOOT_SECONDS` sets the `/healthz` wait, from 1 to 86,400 s, default 10,800 s.
   A build with the migrate step runs its release passes in `envoy-dispatch migrate` before this wait; the migrate command has no time limit.
   Then `loadgen seed` and `loadgen seed-refs` write their own projects `LGA` to `LGD`, so `seed.json` supplies the default event mix's targets.
   With `--polls`, `loadgen seed-polls` follows them, as in a seed of no corpus.

4. `loadgen seed-lists` (log `$LOADTEST_ROOT/logs/seed-lists.log`): the list seed
   (`internal/dispatch/store/storetest/listseed`, the one body the page tests seed) by SQL, over a
   direct connection, at c-limits' sizes, `listseed.TestSizes`: 22,890 roster sessions
   (`ses-list-NNNNN`) with their events and 2,000 asks; `person-0` with 10,000 issue marks, 1,000 of
   each other kind and 10,000 direct threads to 10 sessions; `person-1` with 10,000 threads to
   10,000 sessions; `person-2` to `person-6` with a little of each; and, in project `LS`, the
   issue `LS-1` with 10,000 comments and 10,000 events and the document `big-document.md` with
   10,000 comments, at the fixed keys and ids the INFRA-7293 mix names (below). The list seed
   writes only its own rows and settles only its own owners' event counters, so the corpus beneath
   it keeps its own. It stores the roster in `route_roster` as Dispatch stores a listener's answer,
   then makes it stale (`expires_at = sent_at`), so each step's Dispatch asks its listener (the
   roster front, below) for its own. Then it mints one personal agent token for each of
   `person-0` to `person-6` through `POST /api/v1/me/agent-tokens`, sent as that person in the
   identity header, so each token is a row of the template and of every clone, and keeps their
   plaintexts in `$LOADTEST_ROOT/tokens.json`, mode 600, which a route of the `token` identity reads
   (Route mix, below). `-tokens-out` writes them elsewhere.
   Then Dispatch stops and starts again, with step 3's wait.
   This settles the list seed's decisions-step work in the template rather than leaving it to each step's reset.

5. `loadgen seed-finish`, the seed's last write, as above: the outbox, the block index, the
   reference keys, `vacuum analyze` and the commit recorder `public.loadtest_event_commits`.

6. Dispatch stops, `seed.meta.json` records `corpus: "dispatch-seed"`, and the database becomes
   the template.

`stack.sh seed` says how long the two long starts took: `the first boot on the corpus reported /healthz ok after N s` and `the boot after the list seed reported /healthz ok after N s`.
A wait of the stack that runs past half an hour says every half hour how long it has waited, the newest line of its log and the statement that has run longest on the seed's database.

**The corpus can be kept and used again.**
Keep a corpus dump to reuse the seed and its first boot.

- `LOADTEST_CORPUS_DUMP_OUT=<path>` dumps the database that step 2 filled to that path before step 3's boot (`pg_dump -Fd`, one job a CPU).
  `<path>.json` beside it names the Dispatch commit whose tree made it, its highest migration and `after_first_boot: false`.
  Once step 3's boot reports `/healthz`, Dispatch stops, a dump with `after_first_boot: true` takes the first one's place, and Dispatch starts again for the rest of the seed.
  The replacement includes that build's completed release passes.
  A run that fails before the second dump keeps the first.

- `LOADTEST_CORPUS_DUMP_IN=<path>` restores such a dump into the new database in place of steps 1 and 2 (`pg_restore -j`, log `$LOADTEST_ROOT/logs/corpus-restore.log`).
  Step 3 migrates the restored database to the selected build's schema and runs its release passes.
  Restore jobs build their indexes with `max_parallel_maintenance_workers = 0`: a `pg_textsearch` index build fails when it can launch no parallel worker, and one job for each CPU can take every worker slot.
  `seed.meta.json`'s `corpus_dump_in` is the restored dump's record, or `null` for a seed that restored none.

Either is refused without `--corpus dispatch-seed`, and so are the two together.
The input directory must hold `toc.dat`, and its `<path>.json` must parse as JSON.
For an output, the parent directory must exist and be writable, and `<path>`, `<path>.json`, `<path>.booted` and `<path>.booted.json` must not exist.
Neither path may end in `/`.
These checks run before Dispatch stops or the old seed is dropped.
Saving a dump when a seed already stands requires `--force`; a no-op seed does not make a dump.

`stack.sh seed` asks the loadgen at `$BIN` for `seed-lists -h` and the build record for its
tree before it drops anything, and refuses a tree without migration `20261224144057`, whose
`task_run_starts` the list seed writes, naming it, so a loadgen or a build that cannot
finish the corpus seed is refused with the old seed in place. Each step's reset clones the
template, so `reset`, `run-step.sh` and `loadgen run` work on it unchanged. Its database is about
15 GB, held twice while a step runs (the template and the step's clone), so `LOADTEST_ROOT` needs
about 40 GB.

## The issue list's corpus (`--corpus issue-lists`)

[INFRA-7548](dispatch://INFRA-7548)'s issue list is measured over production's projects, issue
trees and priorities at their sizes of 2026-12-03, so `stack.sh seed --corpus issue-lists`
writes, on the database the seed builds, in this order (`common.sh` `seed_writes`):

1. Dispatch starts on the new database, which the build migrates: `envoy-dispatch migrate` before
   it starts, on a build with the migrate step, or its own boot on an older build.
2. `loadgen seed-issue-lists` (log `$LOADTEST_ROOT/logs/seed-issue-lists.log`), while that
   Dispatch serves the database: the issue list's corpus
   (`internal/dispatch/store/storetest/issuelistseed`, the one body the issue list's tests seed,
   at its `Production` profile) by SQL, over a direct connection, in one transaction. It is
   17,502 issues in 25 projects, `P01` to `P25`, from 7,558 issues down to none, 5,012 of them open
   in production's shares of the open statuses and the rest done; subtrees of 869 and 525 issues
   and a tree 6 levels deep; twelve priorities, the largest list of 3,865 issues, and 11,106
   issues that advance one; and each issue's fields and events in production's shares. It writes
   its rows by `COPY` and set-based SQL, through none of Dispatch's writers, and writes no column
   that a trigger keeps, so each such value is the one the build's own trigger
   keeps. It keeps the corpus in `$LOADTEST_ROOT/issue-list-corpus.json` (`-corpus-out` writes it
   elsewhere), whose keys the `{il_*}` placeholders read (Route mix, below), and prints the counts
   it reads back by SQL: each project's issues and open issues, the events, the issues below the
   largest subtree's root, the deepest level, and each priority's list.
   With `LOADTEST_ISSUE_LIST_PROFILE` set, `stack.sh` runs it with `-profile` at that value:
   `tenfold` is `issuelistseed.Tenfold`, production's shape at ten times the data,
   163,710 issues with `P01` at 75,580, subtrees of 8,690 and 5,250 issues,
   and the priorities' lists scaled by 163,710 over 17,502,
   which the issue list's Job's `v2-explain`, `v2-tenfold` and `v1-tenfold` modes seed (The issue list's checks in a Job, below);
   `tenth` is `issuelistseed.Tenth`, a tenth of production's size, 1,750 issues, to try the harness.
   `Tenfold` also holds the Board's open asks and read marks (`issuelistseed.WriteBoard`):
   an open ask on each issue whose number is 7 in 85, about 1,926,
   and for each of `person-0` to `person-11` a read mark on each issue whose number is 3 in 20,
   at the issue's `last_seq` for half of them and one below it for the rest,
   so `open_asks=true` and `unread=true` read real rows; `Production` holds neither.
   At `tenfold` it then writes the restricted reader (`writeRestrictedReader`), `person-10`, whom
   c-v2-tenfold's mix reads its three-reader forms as a third time:
   a people row of a restricted member, and that person on the access list of one small project,
   the last of the corpus's projects that holds an issue (it lists them largest first).
   Dispatch admits a restricted member to a project only by its owner or its access list
   (`store.PersonSeesProjectSQL`), so the reader sees that project alone.
   In the same transaction it reads what the reader sees as Dispatch resolves a request in its
   identity header (`access.VisibleProjectsSQL`, which `access.Resolve` runs), refuses the seed
   unless that is the one project, and prints the project and its issues.
   Then it makes one project private (`writePrivateProject`): of the projects but `P01` and the
   restricted reader's, the one of fewest issues under one of whose issues an issue of `P01` hangs
   that, through that issue or one above it, both advances the largest priority and, with no
   priority of its own, resolves priority 0, so a reader who may not read the project reads that
   issue with neither (in the grouped layout an issue of `P01` hangs under another project's only
   where the swap of a group's halves moved one of the two, which never reaches the projects at the
   end of every group's list).
   `person-7` alone stands on its list, and `person-0` stays its owner, as of every project of the
   corpus, since the stack's writes go through `person-0`'s identity header.
   A personal token that lists no project, as every token the harness mints, sees the public
   projects alone (`access.VisibleProjectsSQL`), so each of the people's tokens sees every project
   but that one, while `person-0` and `person-7` in the identity header see every project.
   In the same transaction it reads what each of those readers sees, refuses the seed unless each
   sees that, naming what it sees, then keeps the project's key in the corpus as `private_project`
   and prints the project and its issues.
   `TestTheRestrictedReaderSeesItsOneProjectAlone` and
   `TestThePrivateProjectHidesItselfFromTheTokensAlone` hold the two writes and their refusals.
3. `loadgen seed` and `loadgen seed-refs`, as above, in their own projects `LGA` to `LGD`.
4. `loadgen seed-tokens` (log `$LOADTEST_ROOT/logs/seed-tokens.log`): the token half of
   `seed-lists` alone, one personal agent token for each of `person-0` to `person-6`, minted
   through `POST /api/v1/me/agent-tokens` as that person and kept in `$LOADTEST_ROOT/tokens.json`,
   mode 600 (`-tokens-out` writes them elsewhere), which a route of the `token` identity and
   `run-step.sh --probe` read. It writes no list seed.
5. `loadgen seed-finish`, the seed's last write, as above.
6. Dispatch stops, `seed.meta.json` records `corpus: "issue-lists"`, and the database becomes the
   template.

`stack.sh seed` asks the loadgen at `$BIN` for `seed-issue-lists -h` and `seed-tokens -h` before
it drops anything, so a loadgen that cannot finish the corpus seed is refused with the old seed in
place, and a seed drops the old `issue-list-corpus.json` with the old template. The corpus is
written under the selected Dispatch build (`LOADTEST_DISPATCH_COMMIT`), at the base commit and at
the head alike, so the template holds exactly that build's migrations.
`seed.meta.json` records the corpus and not its profile,
so a template of one profile is taken as it stands by a seed that asks for the other:
reseed with `stack.sh seed --force --corpus issue-lists` when `LOADTEST_ISSUE_LIST_PROFILE` changes.
`issue-list-corpus.json` names the profile it holds (`profile`).

## The issue list's corpus at a count of issues (`--corpus issue-list-scale`)

The continuation cost run times the continued `/api/v2` lists over a seed at
ten times production's 17,844 issues of 2026-12-03, whose largest list must hold exactly the
corpus's issues, so its last page lies in a known chunk. `stack.sh seed --corpus issue-list-scale`
writes, on the database the seed builds, in this order (`common.sh` `seed_writes`):

1. Dispatch starts on the new database, which the build migrates: `envoy-dispatch migrate` before
   it starts, on a build with the migrate step, or its own boot on an older build.
2. `loadgen seed-issue-lists --issues "$LOADTEST_ISSUE_LIST_ISSUES"`: the issue list's corpus at
   `issuelistseed.ProductionAt(n)`, production's 25 projects `P01` to `P25` with each project's
   issues, open issues, trees and priority lists scaled from 17,502 to n, the projects' sizes
   summing to n (at n = 178,440, `P01` holds 77,057), as `--corpus issue-lists` writes
   `Production`. From `Tenfold`'s 163,710 issues on, its two large subtrees are `Tenfold`'s, 8,690
   and 5,250 issues below their roots, and it writes `Tenfold`'s open asks and read marks.
3. `loadgen seed-tokens`, the people's tokens.
4. `loadgen seed-finish`.
5. Dispatch stops, `seed.meta.json` records `corpus: "issue-list-scale"`, and the database becomes
   the template.

No `loadgen seed` and no `seed-refs` run, so the template holds the profile's issues alone: the
caller `person-0` reads exactly n issues in `GET /api/v2/issues`. `LOADTEST_ISSUE_LIST_ISSUES` is
required, a positive whole number, and `stack.sh seed` refuses it unset or otherwise before it drops
anything, as it refuses a loadgen whose `seed-issue-lists` takes no `-plan-only`. Before that too, and
where the kept seed is of this corpus, it refuses `--min-events`, `--polls` and `--asks-census`, whose
rows this corpus does not hold, and `LOADTEST_ISSUE_LIST_PROFILE`, which names a size of
`--corpus issue-lists`. A kept seed of another number of issues than `LOADTEST_ISSUE_LIST_ISSUES` is
refused, not kept. `ProductionAt`
refuses an n whose `P01` would hold more than 147,763 issues, the most whose ranks keep their
numbers' order (n up to about 342,000); `loadgen seed-issue-lists -plan-only` asks it before the drop.

## Finishing the seed's one-time fills

Dispatch no longer runs ten one-time fills of earlier
releases, so on a seed they never reached, the build under test leaves the seed's rows out of
searches, issue lists and priorities, and a replay measures reads that find almost nothing.
When the build under test holds a migration of one of these fills and the seed lacks it, the replay commands refuse the seed, as they refuse the 2026-10-26 dump for a current build.
They do not check that the fills of a later dump finished: read that yourself, with the query below, before you take the dump.

To obtain the default replay's dump and bundle when a current build refuses its manifest, first prepare a separate local stack with a Dispatch build from before the ten creating migrations.
Run its `replay-get` with the default manifest and the replay issue configured; that old build can restore the migration-114 seed and download the bundle.
Keep that bundle for the seed comparison, and upgrade a disposable restored copy with a release that still runs the fills as follows.

To finish them:

- On a database that `legion-envoy-v45.3.0` or a later release that still runs the fills has
  migrated, keep that release running.
- On an older database, the 2026-10-26 dump among them, run `legion-envoy-v45.3.0`, which migrates it
  first. On that dump, its migration `20261111210103_projects_default_assignee_not_null` needs the
  manual SQL in [Repairing an old dump's default assignee](#repairing-an-old-dumps-default-assignee).
- Stop that release once the query under Migrations in
  `docs/site/src/content/docs/dispatch/running-dispatch.md` answers 0, and only then start the build
  under test: a current build drops the fills' tables, and no release can finish a fill after that.

On the local stack, an already restored `dispatch_replay_seed` can be upgraded in place for direct `stack.sh replay-prepare` and `stack.sh reset --replay` use.
`run-step.sh --replay` always runs `replay-get` first, so it still needs the new dump and manifest described below; finishing the restored database does not change the default manifest.
For a dump not yet restored, restore it into a separate database and finish the fills there.

Before running `stack.sh replay-prepare` on a database upgraded in place, or checking or dumping a separate copy, move an old replay ID map to the names the current `loadgen` reads.
`replay-prepare` reuses a finished template, so a move made after it does not reach that template.
The following does nothing when the tables already have their public names:

```sql
do $$
begin
  if to_regclass('loadtest.replay_ids') is not null
     and to_regclass('public.loadtest_replay_ids') is null then
    alter table loadtest.replay_ids set schema public;
    alter table public.replay_ids rename to loadtest_replay_ids;
    alter table loadtest.replay_anchors set schema public;
    alter table public.replay_anchors rename to loadtest_replay_anchors;
  end if;
end;
$$;
```

Compare the upgraded copy with the unchanged replay bundle using `loadgen replay-check-seed`, passing the bundle directory with `-bundle` and the database name with `-db`.
Take a new dump (`pg_dump -Fc`) only after that check passes.
Update the existing manifest's `seed` to describe the new dump: `dump_sha256`, `bytes`, `compression`, `migration` and `parts`, and record the new check result under `seed.check`.
That check must have `passed: true`, `version_size_mismatches: 0` and `anchors_outside_logged_block: 0`; a missing or failed check is refused.
Upload the new seed parts and give the updated manifest with `--manifest`.

## Repairing an old dump's default assignee

When finishing an old dump on a release that still runs the fills, migration `20261111210103_projects_default_assignee_not_null` can refuse projects with no default assignee.
The replay driver does not repair those projects or restart a failed pod.
On a disposable restored copy, after migration `0116_project_default_assignee` has added the column, choose the intended assignee, or use the first signed-in person for the replay fixture:

```sql
update projects set default_assignee = (select lower(email) from people order by email limit 1) where default_assignee is null;
```

The `people` table must hold that person.
Restart the release that still runs the fills and follow **Finishing the seed's one-time fills** above before making the usable dump.

## Route mix

The request generator sends GET requests at `--requests` per second, picked from a route-mix file.
One route per line. Blank lines and lines that start with `#` are skipped.

```text
<weight> <caller> <identity: person|person:<login>|agent|token> GET <path template> [trees | identity|gzip [trees] [cycle-priority|cycle-advances] [whole]] [group=<n>|readers=<n>]
<weight> <caller> <identity: person|person:<login>|agent|token> GET-IF <path template without dynamic paging placeholders> [trees] [group=<n>]
22 browser person GET /api/v1/issues/{key}
0.5 v1-advances person GET /api/v1/issues?advances={il_largest_priority} gzip trees
```

- The weights are relative and must be more than 0, but for a line of `readers=<n>`, whose weight is 0.
- `person` sends a login drawn from `--readers` in `X-Dispatch-User` (by default `person-0` through
  `person-6`), and `person:<login>` sends that one person on every request, a login of the stack's people (`person-<n>`). `agent` sends the stack's bearer
  token. `token` sends `Authorization: Bearer` one of `person-0` to `person-6`'s own agent tokens,
  the credential the command lines read with, and no identity header: `loadgen run` reads them
  from `$LOADTEST_ROOT/tokens.json` (`-tokens` names another file), which `loadgen seed-tokens`
  writes, alone or under `loadgen seed-lists`, and refuses, before any connection, a mix with a
  `token` route when the file is missing or lacks one of the seven. The person a `person` or
  `token` route reads as is drawn afresh for each request; a mix with no `token` route and no
  `person:<login>` route draws the schedule it drew before those identities existed.
- A line that names an encoding after its template is one form of the issue list's load
  (`issuelist.go`; The INFRA-7548 mix, below). `identity` sends no `Accept-Encoding`, as the
  scripts' urllib and curl send none, and `gzip` sends `Accept-Encoding: gzip`, as the web app
  does; `trees` after the encoding sends `Dispatch-Trees: 1`, the web app's ask for display trees.
  Each request of a form carries `loadgen-issue-list/<caller>` as the tag of its User-Agent, by
  which the access-log report joins Dispatch's lines to the forms (The access-log report, below), and rides
  a client of its own that adds no `Accept-Encoding`, decodes nothing and times out at 140 s,
  above the 130 s bound of Dispatch's streamed listing, so a stream that reaches its bound is
  ended and logged by Dispatch, never by the client. Its body is read to its last byte and dropped
  as it arrives, but for a `changed_after` line's page, which the line's cursor reads, and a
  paging line's page, which its pager reads; a body that ends before its last byte counts in the
  route's `early_ends` in `summary.json`, apart from `transport_errors`, and as a failure.
- `cycle-priority` or `cycle-advances` after the encoding selects the next filter value
  within that form's scheduled rate, with a separate pager for each value (The INFRA-7548 mix, below).
  Cycled requests append `/<value>/<offset>/<last-observed-total>/<limit>` to that tag.
  The value is a label, never a priority id; `-1` means no total has been observed yet.
  `loadgen issue-list-forms` lists scheduled forms with their nested value paths;
  `-concrete-values` lists those paths separately, with no additional scheduled rate.
- `whole` after the encoding, on a line of `GET /api/v1/issues` alone, has the load client judge each body as it reads it to its last byte (`wholeread.go`):
  the body closes, holds each key once, and is a list, whose issues it counts,
  or a page, which holds as many issues as its `total`, `limit` and `offset` leave it, and which counts its `total`.
  The route's `whole` in `summary.json` holds `counts`, the reads by the count they answered, and `wrong`, the reads by what was wrong with a body that closed;
  a read that was refused or ended early is in neither.
  The rows of a mix that holds such a line are taken in turn, each due again one over its weight after it was due last, and not drawn at random,
  so a row read once in tens of seconds keeps its interval.
  Such a mix has no group, and such a line no value cycle and no paging placeholder.
- `readers=<n>` as a line's last word, on a line that names `whole`, makes it no scheduled request:
  n readers send it, each one request after another without a pause,
  from 5 minutes before the window's end (or from its start, where that is later) until the window ends,
  and each takes 1 MB of the body a second.
  The body under way at the window's end is read to its end.
  A reader waits a second after a read that was refused or ended early.
- `group=<n>` as a line's last word puts the line in group n, a whole number from 1 written with
  no sign or leading zero; a mix's groups are numbered from 1 with none skipped, and a line with
  no marker runs throughout. Under `--group-warmup` the groups run one after another, each for its
  warm-up and its judged minutes: the generator sends at `--requests` times the share of the mix's
  weight that runs at that moment, the lines with no group and the running group's, so each line
  keeps its own rate, and draws among those lines alone. A request in a warm-up is sent and not
  counted, and a group's value cycles restart at its judged start, as the other lines' do at the
  window's start. `loadgen issue-list-forms` gives each line's `group`. A marker of no number, of 0,
  with a sign or a leading zero, or anywhere but the line's last word is refused by its line.
- `GET-IF` sends its reader's retained ETag as `If-None-Match` (Conditional reads, above).
- A route's name in `summary.json` and `TABLES.md` is `<caller> <method> <path template>`.
- A line whose one word after the template is `trees` sends `Dispatch-Trees: 1`, with either method.
  The option does not change the route's name, so different headers on the same template need different caller labels.
- Placeholders:
  - `{key}`: the key of a random issue among the issues in use.
  - `{project}`: a random seeded project key.
  - `{artifact_id}`: the spec artifact id of that issue. Under a loop seed it is one of the
    proposal's part documents instead, drawn exactly as `{part_artifact_id}` is, so a route that
    uses it lands only on a proposal that holds a part document.
  - `{key_ref}`: `dispatch://<key>`, URL-escaped for a query string.
  - `{event_head}`: the event log's newest id when the run began, which `loadgen run` reads from
    Postgres once, before the warm-up, and only for a mix that uses it: a recent id, from which a
    tail of the log pages (`GET /api/v1/events/log?after={event_head}&limit=1000`).

  - `{roster_middle}` and `{roster_end}`: time-only `after` positions for `GET /api/v2/agents`, written as `<RFC3339 time>,` and computed at each request.
    They are 45 s and 90 s before the request: half and all of the heartbeat cycle over which the roster front spreads its sessions.
    The latter selects a terminal band that can be empty, not an exact final page.

  - Only the loop's own seed fills six more, the first four from the proposal the request landed
    on (The spec loop's route mix, below): `{part_artifact_id}` and `{part_slug}`, the
    artifact id and the slug of one of the proposal's part documents;
    `{review_page_artifact_id}` and `{review_index_artifact_id}`, one of its review pages and its
    review index; `{search_term}`, a proposal name, which is the target of a requirement query;
    and `{status_term}`, one of the six words a thread's status ends under (`live`, `met`,
    `rejected`, `parked`, `withdrawn`, `other`).
  - Thirty-six more are the issue list's (`{il_*}`). Thirty-four are its corpus, which `loadgen run` reads from
    `$LOADTEST_ROOT/issue-list-corpus.json` (`-issue-list-corpus` names another file), which
    `loadgen seed-issue-lists` writes, and only for a mix that uses one: `{il_big_project}`, the
    largest project (7,558 issues); `{il_project_2243}`, `{il_project_108}`,
    `{il_project_12_to_49}` and `{il_one_issue_project}`, the projects of 2,243, 108, 12 to 49
    issues and one issue; `{il_subtree_869}`, the root of the 869-issue subtree, and
    `{il_subtree_869_project}`, its project; `{il_restricted_project}`, the one project the
    restricted reader sees, the last of the corpus's projects that holds an issue (The issue list's
    corpus, above);
    `{il_largest_subtree}`, the root of the largest subtree (869 issues, 8,690 in `Tenfold`),
    and `{il_largest_subtree_project}`, its project; `{il_parent_20}`, an issue with 20 children;
    `{il_leaf}`, an issue with none; `{il_largest_priority}`, the priority of the largest list,
    `{il_priority_2}` to `{il_priority_12}`, those of the lists after it by their size,
    and `{il_open_priority}`, the one whose open list holds 100 to 600 issues;
    `{il_big_last_offset_50}` and `{il_big_last_offset_250}`, the offset of the largest project's last page of 50 and of 250; `{il_keys_100}`,
    the corpus's 100 keys as 100 `key=` pairs; `{il_after_every_update}`, a moment after every
    issue's update;
    `{il_updated_from}` and `{il_updated_to}`, the window of the newest tenth of the issues' updates,
    and `{il_closed_from}` and `{il_closed_to}`, that of the newest tenth of their closes,
    each moment in RFC 3339; and `{il_changed_after}`, the line's own cursor. Each value is
    URL-escaped for a query. The other two are a paging line's own next page: `{il_page_offset}`,
    its `offset=`, and `{il_page_cursor}`, its `changed_after=`. Before any connection, `loadgen
    run` refuses a placeholder the corpus holds no value of, naming it, its route and the file; a
    line that uses more than one of `{il_changed_after}`, `{il_page_offset}` and `{il_page_cursor}`;
    a paging placeholder on a line that names no encoding, whose answers no pager would read; and
    a `pinned=true` line that reads as anyone but the person who pins the corpus's issues (its
    `pinned_by`), whom it names.
  - `{il_changed_after}` pages as a caller that follows the issues' changes does: each line's
    first request sends the corpus's cursor (its `changed_after`, the event at 90% of the
    corpus's event log), and each later one the `changed_through` of the newest answer of its own
    line, in the line's next slot of the open loop and never sooner. After a refusal, a 4xx other
    than 408 and 429 (as a base build answers the filter, `400 QUERY_KEY_UNKNOWN`), the line sends
    the corpus's cursor again; after any other failure, the same cursor. The route's `cursor` in
    `summary.json` counts the `pages` it read on from, the `refusals` and the `faults`.
  - `{il_page_offset}` and `{il_page_cursor}` page through the form's whole answer, as the
    deployed readers page the `/api/v2` issue list, a page a request in the line's own slots, and
    then from its first page again (`issuelist.go`, `formPager`).
    `{il_page_offset}` reads offset 0, then each answer's `offset` plus its items,
    until a page holds fewer items than its `limit` or the next offset reaches its `total`.
    `{il_page_cursor}` reads the corpus's cursor, then each answer's `changed_through`,
    until a page says `changed_complete: true`.
    After a refusal, a 4xx other than 408 and 429, the line reads its first page again;
    after any other failure, the same page.
    An answer moves the pager only from the page its own request read,
    so an answer of a page the pager has moved on from moves it nowhere.
    The route's `cursor` in `summary.json` counts the `pages` it read on from,
    its `last_pages`, after each of which it started again, the `refusals` and the `faults`.
  - `{ask_id}`, `{comment_id}` and `{doc_id}`: a random ask, comment thread root or unlinked
    project document, respectively. `{largest_ask_id}`, `{largest_comment_id}` and
    `{largest_asks_key}` name the largest ask, comment thread and issue ask list, respectively.
    `{ref_target}` draws an ordinary inbound-reference address and `{largest_ref_1}` through
    `{largest_ref_20}` name the twenty largest, in falling order. The renderer URL-escapes them
    for the `to=` query. These placeholders read `seed-ask-ids.json` beside `seed.json`, written
    by `loadgen seed-asks`. A stack seeded without `--asks-census` or a loop seed does not fill them.
    A mix that reads `{doc_id}` subscribers is refused when that file holds no document topics.

`loadgen run` refuses the file, with its line number, before any request when a line has:

- a field count other than 5 to 8 besides a final group marker,
- a weight that is not a positive number, or 0 on a line of `readers=<n>`,
- an identity other than `person`, `person:<login>`, `agent` or `token`, or a login that is not
  `person-<n>`,
- a method other than `GET` or `GET-IF` (writes belong to the event generator),
- `GET-IF` with an explicit issue-list form or a dynamic paging placeholder,
- a path template that does not start with `/`, or has a `{` or `}` without its pair,
- an unknown placeholder,
- a first word after the template other than `trees`, `identity` or `gzip`, any word after a leading
  `trees`, or a word after the encoding other than `trees`, a value cycle or `whole`,
- `whole` on another route than `GET /api/v1/issues`, or with a value cycle or a paging placeholder,
- `readers=<n>` on a line that names no `whole`, or with an n that is no whole number from 1,
- the same route as an earlier line.

It also refuses a file with no routes, and one that holds both a line that names `whole` and a group.

The default file, `routes-2026-10-26-1719Z.txt`, is built into the binary. It has 18 routes. Its
source is the request-source capture of 2026-10-26 17:19Z: 60 s of Dispatch's requests,
attributed to their callers. The capture gives the caller
groups: 39% one dashboard tab, 34% `dispatch read` calls, 17% Legion pods, 10% unattributed. The
split inside each group is INFERENCE from the capture's prose. These are the 18 routes of the root
report.

A request that the generator cannot start because 25,000 requests are in flight is dropped and
counted. 25,000 is more than 600 req/s × the 30 s client timeout.

### The spec loop's route mix

`routes-spec-loop-2026-11-03.txt` is the Verified Linux spec loop's own mix, the reads its driver
makes over a driver day (decision D1 of [INFRA-988](dispatch://INFRA-988)'s plan). Every row's
caller is `loop`, as the default file names its callers `browser`, `cli`, `pod` and `other`, and
every row is an `agent`. Each row's weight is that read's share of the loop's reads; the seven add
up to 99, because the loop's remaining 1% is reads of no one shape.

| Weight | Route | What the driver is doing |
| --- | --- | --- |
| 13.7 | `GET /api/v1/issues/{key}/comments` | A requirement query by its owner |
| 13.7 | `GET /api/v1/search?q={search_term}&project={project}` | A requirement query by its target |
| 13.6 | `GET /api/v1/search?q={status_term}&project={project}` | A requirement query by its status |
| 24 | `GET /api/v1/artifacts/{review_page_artifact_id}/text` | A review page |
| 10 | `GET /api/v1/artifacts/{review_index_artifact_id}/text` | The index that lists a proposal's pages |
| 21 | `GET /api/v1/issues/{key}/comments?artifact={part_artifact_id}` | The requirement file of one part document |
| 3 | `GET /api/v1/issues/{key}/artifacts/{part_slug}/text` | The part document itself, by its file name |

Which proposal a request lands on is drawn in proportion to that proposal's requirement ids, as
each write's is. A route that uses one of the six placeholders is refused, naming the placeholder
and its route, when the step has no `-loop-seed`, and again when no proposal of the loop seed
holds the record that placeholder needs: a read of an empty id is no read. `{artifact_id}`, which
a plain `seed.json` run fills from its issue, is held to the same rule under a loop seed: it
needs a part document.

### The sensitivity mix

`routes-spec-loop-sensitivity-2026-11-07.txt` is that same mix with its two meaning-search reads
served by the cheapest existing route that returns the same threads.
It measures one thing, for [INFRA-988](dispatch://INFRA-988)'s report, and is no part of the spec
loop's own load: what the loop costs when the requirement queries by target and by status are
served by a route that exists.
Those two queries have no route of their own in Dispatch, so the loop's own mix stands them in
with `GET /api/v1/search`, and one meaning search was measured on a 500,000-comment deployment at
about 230 ms of database CPU and 0.75 GB of shared-buffer touches, two HNSW walks over a 10 GB
index, which at 98.5 requests/s offers 6 to 7.5 of an 8-vCPU instance from those two rows alone.

The stand-in is the proposal's own comment listing, which the driver already reads.
The 13.7 of the by-target query and the 13.6 of the by-status query are added to that listing's
21, giving one row of 48.3: `routes.go` refuses two rows with one caller and one path, so the two
queries are folded into the row rather than carried beside it, and a reader of a step's route
table sees one 48.3 row where the mix means three reads.
Every other row and the total of 99 are the spec loop's.

Its limit, which any report of a run on it states: the listing answers a different question.
It returns the thread of a proposal the caller already names, where the loop's two queries ask
which threads match a target or a status.
No existing route answers those, which is what a run on this mix is for.

### The INFRA-7293 mix

`routes-INFRA-7293.txt` drives every route of [INFRA-7293](dispatch://INFRA-7293)'s read limits
(R3), each line's weight its rate a second, so a step run with `--requests 297.4`, the sum of the
weights, drives each route at the larger of ten times its mean over production's baseline day and
1 a second (decision D3). A route's lines add up to its rate; `TestTheListsMixNamesEveryRouteOfThisIssueAtItsRate`
holds the file to the plan's table, the identities it names and the list seed's keys.

| Route | Rate a second | Lines |
| --- | ---: | --- |
| `GET /api/v1/issues/{key}/comments` | 184.0 | unpaged, `artifact={artifact_id}` (the issue's spec) and `order=activity&limit=20`, 61 each on `{key}`; the big issue `LS-1` at 1 a second over the same three |
| `GET /api/v1/issues/{key}/events` | 44.5 | `after=0&limit=200` and `order=desc&limit=1`, 21.75 each on `{key}` and 0.5 each on `LS-1` |
| `GET /api/v1/whoami` | 33.3 | the shared token and a personal token, half each |
| `GET /api/v1/agents` | 12.6 | a person: the roster of 22,890 sessions the front answers |
| `GET /auth/whoami` | 10.4 | a person |
| `GET /api/v1/events/log` | 2.0 | `after={event_head}&limit=1000` |
| `GET /api/v1/me/agents/state`, `GET /api/v1/me/state` | 1.6, 1.0 | a person, `person-0` to `person-6` |
| `GET /api/v1/artifacts/{id}/comments` | 1.0 | the big document and the list seed's small one, half each |
| `GET /api/v2/agents` | 1.0 | `limit=200` at the head of the list and after `{roster_middle}` and `{roster_end}`, a third each; a build that does not page by position answers those two 400 |
| `GET /api/v2/me/marks` | 1.0 | no kind, `kind=agent` and `kind=issue` |
| `GET /api/v2/issues/{key}/comments` | 1.0 | `LS-1` at `offset=0`, `offset=5000` and `offset=9950` |
| `GET /api/v2/artifacts/{id}/comments`, `GET /api/v2/issues/{key}/events`, `GET /api/v2/events` | 1.0 each | the big document at `offset=0` and `offset=5000`; `LS-1`; `limit=200` |
| `GET /api/v2/me` | 1.0 | a person, the shared token and a personal token, a third each |

The four comment lists, the two issue event lists, `GET /api/v1/events/log` and `GET /api/v2/events` ask for display trees at half their rate.
The lines that ask use caller labels `pod-trees` or `cli-trees`; the other half sends no trees header.

The table of the plan names each route's shapes and not their shares, so the split is this
file's: even over the shapes of `{key}`, and the big issue and the big document at 1 a second of
their route, the floor D3 gives a read of its own. The comment filter is the spec's id
(`{artifact_id}`), since the list filters on the anchor's artifact id, and a document's comment
list reads unlinked documents, since `GET /api/v1/artifacts/{id}/comments` refuses one linked to
an issue, which every spec of the stack's own seed is. The big issue, its anchor document and the
two documents are named by the ids the list seed gives them (`listseed.BigIssue`,
`listseed.ID("anchor-document", 1)`, `listseed.ID("document", 1)` and `("document", 2)`).

### The INFRA-7548 mix

`routes-INFRA-7548.txt` drives each form of [INFRA-7548](dispatch://INFRA-7548)'s issue list, one
line a form and each line's weight its rate a second, so a step run with `--requests 10.98`, the
sum of the weights, drives each form at its rate over the issue list's corpus (The issue list's
corpus, above). Each line names its encoding, so each is a form (Route mix, above), and its caller
is the form's name. `TestTheIssueListMixNamesEveryFormAtItsRate` holds the file to the plan's
table of forms and rates, and every other committed mix but the other `routes-INFRA-7548-*` files
(below) to holding no form and no `{il_*}` placeholder.

| Lines | Rate a second | Forms |
| --- | ---: | --- |
| `GET /api/v1/issues`, below 2 KB | 1.47408 | a poll of the big project since a moment after every update, a page of 50; a leaf's children; the one-issue project |
| `GET /api/v1/issues`, 2 KB to 100 KB | 2.24598 | a page of 50 of the big project; a project of 12 to 49 issues; an issue's 20 children; `pinned=true` as `person:person-0` |
| `GET /api/v1/issues`, 100 KB to 1 MB | 1.10556 | a page of 250 of the big project; the 108-issue project; one priority's open list; the big project's `in_progress` issues |
| `GET /api/v1/issues`, 1 MB to 5 MB | 0.05976 | the 2,243-issue project; the big project's open issues |
| `GET /api/v1/issues`, 5 MB or more | 0.09462 | the big project; every open issue |
| `GET /api/v1/issues?advances={id}` | 1.0 | the largest priority's list, whole and open, half each |
| `GET /api/v2/issues`, `GET /api/v2/projects/{key}/issues` | 1.0 each | a page of 200 of the big project; a page of 50 at offset 1,000 |
| `ancestor=` | 1.0 | the 869-issue subtree, half on each `/api/v2` route |
| `changed_after=` | 1.0 | each line's own cursor, half on each `/api/v2` route, one in four with `status=in_progress` |
| `key=` | 1.0 | the corpus's 100 keys, half on each `/api/v2` route |

`GET /api/v1/issues` is ten times its 43,016 requests of the 24 hours from 2026-11-30T04:00Z,
4.98 a second, split over the answer-size classes in production's shares of requests of the 24
hours from 2026-12-02T02:00Z (below 2 KB 29.6%, 2 KB to 100 KB 45.1%, 100 KB to 1 MB 22.2%, 1 MB
to 5 MB 1.2%, 5 MB or more 1.9%), and evenly over each class's forms, each form in the class its
answer falls in on the seeded corpus as the base run `load-base-1` measured it (the gzipped
`?advances={il_open_priority}&open=true`, 87,461 bytes, is a form of 2 KB to 100 KB); the web app's
priority page is 1 a second beside it. The scripts' and curl's forms are read with a person's own token in
`identity`, and the web app's as a signed-in person in `gzip` with `trees`. The pinned listing
reads as `person-0`, who pins the corpus's issues (its `pinned_by`, which `loadgen run` holds the
line to), so its answer is that person's pins and falls in its class. Which class a form's answer
falls in depends on the corpus, and the access-log report refuses a run whose shares of the
classes are off production's (The access-log report, below), after which the forms' weights are
set again.

`routes-INFRA-7548-v2-tenfold.txt` is R7's mix of the `/api/v2` list at ten times the data,
over the corpus `seed-issue-lists -profile tenfold` writes:
each form c-v2-tenfold names, one line a form at 1 a second while it runs, `--requests 102` in all, the lines' rates summed.
`GET /api/v2/issues` and `GET /api/v2/projects/{il_big_project}/issues` are each read with no filter
and with each of `status`, `parent`, `label`, `priority`, `advances` with and without `own`, `open`,
`moved`, `pinned` (as `person:person-0`), `route_status`, the `updated` and `closed` windows,
`ancestor`, `changed_after` and `key`, and `GET /api/v2/issues` with `ref` and `project`
(`project={il_big_project}`, `v2-in-project`) too, which the project's route does not take.
Each form uses `limit=250`, `identity`, and a person's own token.
The seed makes one project private (The issue list's corpus, above), and a personal token that lists no project, as every token the harness mints, sees the public projects alone,
so each of those forms reads as the reader who sees every project but the private one;
the pinned forms read as `person-0`, who owns every project, the private one included, so as a reader who sees every project.
The `changed_after`, `priority`, `advances` and `advances` with `own` forms run twice more, as c-v2-tenfold asks,
each reader's forms named apart, so the report gives each reader's rows apart:
as `person:person-7`, alone on the private project's list, who sees every project
(`v2-listed-priority` and the rest on both routes);
and as the restricted reader, `person:person-10`, who sees one small project alone
(`v2-restricted-priority` and the rest on `GET /api/v2/issues`,
and `v2-project-restricted-priority` and the rest on `GET /api/v2/projects/{il_restricted_project}/issues`, the project the reader sees,
since the project's route answers `404 PROJECT_NOT_FOUND` to a reader who may not see the project).
The `priority` and `advances` forms also run as the walk reader, `person:person-11`,
whom the seed lists on the largest project alone.
`issuelist.go`'s `v2Reader` names each reader in one place.
The Board's filters, `q=Cursor`, which about a fifth of the seed's titles hold, `q` of a key that no other key or title holds (`q=P01-75580`, the largest project's last), a `q` no issue matches (`q=Zqxv`), `roots=true`, `open_asks=true`, `unread=true`, `claim=takeable` and `claim=unclaimed`,
run on both routes as each of the three readers: the token reader and `person:person-7` on the largest project's route,
and `person:person-10` on its own project's route (`v2-q`, `v2-listed-q`, `v2-project-restricted-q` and the rest).
The `claim=takeable` forms' totals are read with the `route_status` forms, between the two reads of the listener's roster.
The plain forms are 1 a second too: ten times their baseline means
(297 and 3 requests in the 24 hours from 2026-11-30T04:00Z) are below 1 a second.
The plain, `ancestor=`, `changed_after=` and `key=` forms, each reader's among them, 12 lines, carry no group marker and run throughout the window;
every other form is in one of three groups of 30 (`group=1` to `group=3`, Route mix, above), each reader's form in the group of the form it repeats:
group 1 the `priority` forms, the Board's `q=Cursor`, `roots` and `open_asks` forms, and `status` and `parent` on both routes;
group 2 the `advances` forms, the Board's `q` of a key, `unread` and `claim=takeable` forms, and `label` and `open` on both routes;
group 3 the `advances` with `own` forms, the Board's `q` of no match and `claim=unclaimed` forms, `moved`, `pinned`, `route_status`, the `updated` and `closed` windows on both routes, `ref` and `project`.
So a chain walk of `priority=` or `advances=` and a text match of `q` run in each group, and 42 forms run at a time.
Each form pages through its own value set's whole answer in order within the window, then starts again:
by offset (`offset={il_page_offset}`), as the deployed readers page it,
and the six `changed_after` forms by `changed_through` (`changed_after={il_page_cursor}`) to `changed_complete` (Route mix, above).
The `priority` forms cycle through their original value set and four added sets: `none`,
every level with `none`, the four levels without `none`, and `3`.
Four of each eight turns go to the original value set; each added set gets one.
The `advances` forms without `own` alternate their original id and `none`.
The `advances` forms with `own` keep their original id and ordered pager.
Each value set has an independent pager.
The added sets use offset strides, including their first and last pages; later passes shift the stride's start.
The report gives each value set's count, p50, p95 and p99, pages read, last-page offset,
and p95 for the first and last quarters of offsets.
Each route and filter, and each form that runs throughout, must meet the read limits over the three groups' judged minutes together and over the window's last 5 minutes,
and each form of a group over its group's judged minutes and their last 5 minutes; no line of a group's warm-up counts.
Each value set must meet them over its form's judged minutes;
its last 5 minutes are a reading, since a value set takes a share of its form's requests and its p95 there rests on its slowest two or three.
The issue list's Job's `v2-explain` mode explains each form at its first page and at its last,
and its `v2-tenfold` mode runs the mix for c-v2-tenfold (The issue list's checks in a Job, below).
`TestTheV2TenfoldMixNamesEveryFormAtOneASecond` holds the file to those forms, their readers and their pagers,
`TestTheV2TenfoldMixRunsTheThroughoutFormsAndThreeGroupsOfTheRest` to its groups,
and both mixes are held to the checks every issue-list mix keeps (`checkIssueListMix`):
each form named once, each placeholder one the corpus fills, and the rates summed to the header's `--requests`.

`routes-INFRA-7548-v2-tenfold.counts.sql` is the count by SQL of the issues each form of the mix keeps
and its reader may read, which each of its pages, and the first page past its end, must answer as its `total`:
one statement for each form, each with the form's own filter written in SQL
as `internal/dispatch/api` defines the `/api/v2` filters
(the priority an issue resolves to, the `advances` relations it states or inherits, and the rest),
over the projects its reader may read: the public projects for a token,
every project for `person-0` and `person-7`, the one project `person-10` owns or is listed on,
and the largest project, the one project `person-11` is listed on;
`priority=` climbs the whole stored chain, whatever its reader may read, so every reader of an issue reads the priority the chain resolves to,
and every other chain a statement reads ends at the first issue its reader may not read,
so `advances=`, `own=true` and `ancestor=` take nothing from above a hidden issue;
a null row for each `changed_after` form, whose `total` is null;
and five checks of the readers: the one private project is the corpus's `private_project`,
each token's person is a full member on no private project's list,
`person-0` and `person-7` see every project, `person-10` is a restricted member who reads one project,
and `person-11` is a restricted member who reads the largest project alone.
`v2-tenfold` runs it with psql, its variables from the corpus as the load client renders its placeholders,
and `route_status=no_holder`'s from the listener's roster: the sessions a route reaches and the roles whose holder it reaches.
`TestTheV2TenfoldCountsHoldOneStatementForEachForm` holds the file to the mix and each statement to its reader,
and `TestTheV2TenfoldCountsCountWhatTheFormsKeep`, which takes a database (`DISPATCH_TEST_DATABASE_URL`),
runs it on Production's corpus beside the walk reader, the restricted reader and the private project as the seed writes them,
with each check's control (`person-1` on the private project's list, `person-7` off it, a second private project,
`person-10` on a second list, `person-11` on the private project's list) making that check 1;
checks thirteen forms' counts against counts made another way:
the plain list's and the project's, and so the every priority level forms' of the token reader on both routes and of `person-7` on the list,
`status=`'s from the event log, `ancestor=`'s on both routes by a walk up each issue's chain,
and `open=`, `person-7`'s `advances=`, `pinned=` and `key=` against the corpus's own counts;
that the walk reader's `priority=none` counts the same on both routes,
and that on each route its four levels and its `priority=none` add up to the largest project's issues;
`route_status=no_holder`'s over three rosters: none, the corpus's role held, and that role held with every session it routes to reached;
that the token reader's `advances=` counts fewer issues on both routes than the same filter with whole chains, the cut,
and that its `priority=` counts the same as the same filter with whole chains, its statement with the readable filter put back in its climb counting fewer;
and the first page of every form but the `changed_after` and `route_status` forms against the total of a Dispatch built from the tree,
each read as its own reader. The Job's run proves the rest against the server's totals.

`routes-INFRA-7548-v1-tenfold.txt` is the mix of c-v1-tenfold, the `/api/v1` list at ten times the data,
over the corpus `seed-issue-lists -profile tenfold` writes:
one line a form, `--requests 8.77` in all, each line naming `whole`, so its rows are taken in turn (Route mix, above).

| Lines | Rate a second, each | Forms |
| --- | ---: | --- |
| pages | 0.2 | a page of 50 and one of 250 with no filter, of the largest project, of it with `status=done` and with `status=todo`, and its last page; a page of 50 with each other filter, and in `order=rank` alone and with `status=todo`, `label=`, `parent=` and `priority=` |
| whole lists of at most 5,000 issues | 0.2 | `parent=`, `pinned=true`, `route_status=unknown` and `no_holder`, the smallest project, the largest project's `status=todo` |
| whole lists of more | 0.025 | `label=`, `updated_since=`, `closed_since=`, `closed_before=`, `open=true`, `status=done`, `moved=true`, `priority=` a value, in either order, and `none`, `advances=none`, `any` and `any` with `own=true`, the largest project |
| the list of all issues | 0.01 | in each order |
| the lists of one priority | 0.07 and 0.09 | `advances=` each of the corpus's twelve priorities, 1 a second in all |
| `v1-slow-readers` | 0 | the largest project's list, `readers=4` |

The value of a filter is the one that most issues match:
`label=api`, `priority=3`, the parent of the most children, the priority of the largest list, and for a time filter a moment that no issue lies outside of.
`route_status=unknown` keeps nothing while the listener answers.
The lines read in turn as a person's own token, which sees every project but the seed's private one, and as `person-7`, who sees every project; the pinned forms read as `person-0`.
The list holds no access rule, so each reader reads the same issues, but while a project is private the server decides for each reader which parents and priority sources it hides.
`TestTheV1TenfoldMixReadsEveryFilterPagedAndWhole` holds the file to the query keys the route declares:
each filter in a page and in a whole list, so a filter the route takes and the mix lacks fails.
`limit`, `offset` and `after` place a page and `as_of` reads a past cut, so they are no filters.
`TestTheV1TenfoldMixReadsEachListAsOftenAsItsSizeAsks` holds the rates to the report's rule of the load.

`routes-INFRA-7548-v1-tenfold.counts.sql` counts by SQL the issues each form lists, one row a form,
over the issues, their parent chains and the priorities' tuples, and reads none of the tables that Dispatch derives from them.
Its `check:` rows are 0 where each value the mix writes out is the one most issues match, which holds for `Tenfold`'s corpus.
`TestTheV1TenfoldCountsCountWhatTheFormsList` runs it over `Tenth`'s corpus
and holds each form's count to the list a Dispatch built from the tree answers the load client.

## Server time by read (`route-cost`)

After `run-step.sh` stops Dispatch, reduce its access log:

```bash
packages/envoy/loadtest/stack.sh loadgen route-cost --step "$LOADTEST_ROOT/runs/<name>" \
  --out "$LOADTEST_ROOT/runs/<name>/route-cost.json"
```

`--step` is required; `--out` defaults to `<step>/route-cost.json`.
The command writes the JSON report and prints it.
It reports seven rows, each named by its method and templated `route`, not by an issue's concrete path: `GET /api/v1/issues/{key}/events`, `GET /api/v1/inbox`, `GET /api/v1/references?to=`, `GET /api/v1/search` (the search path the default route mix sends), `GET /api/v1/issues/{key}/comments`, and the warm conditional reads `GET-IF /api/v1/issues/{key}/events` and `GET-IF /api/v1/issues/{key}/comments`.
The access line logs no query string, so the comment-list row holds the mix's comment reads with and without `?artifact=spec`.
For the same reason the driver tags each references request's `user_agent` with `loadgen-route-cost/references-to` or `loadgen-route-cost/references-from`.
Scheduled requests append the tag after their sequence number.
The references-to row holds only the first, and an untagged references line is refused rather than guessed to be a backlinks read.
The report skips only the exact preflight user agent `loadgen-preflight/1` before classifying references direction.
A GET-IF row holds the reads of a GET-IF route that sent a retained ETag.
Their user-agent tag is `dispatch-loadgen-conditional`.
The plain GET row of the same route holds neither those reads nor the route's unvalidated ones.

The measured window is `[window_start, window_end)` in the step's `meta.json`.
A request starts at its access line's `time` minus `elapsed_ms`.
Only starts in that window count, including requests that finish after the window.
Each row gives `count`, `not_modified` (its 304s), `other_non_2xx` (every other status outside 200–299), `p95_ms`, `statuses` (each status's count), `ended_after_window` and `outside_window`.
The p95 is over every status, 304s and failures included.
A GET-IF row also gives `unvalidated`: its route's reads that carried no ETag, `in_window` and `outside_window`.
None of them is in `count` or the p95.
The p95 uses `pct` in `sample.go`: sort elapsed milliseconds and select index `floor(0.95 × (count − 1))`.
These are server elapsed times, not the client's request latencies in `TABLES.md`.

The command exits nonzero, naming what, for a missing `meta.json` or `dispatch.log`, an absent or invalid window, a row with no request that started in the window, a references line with no direction tag, or a cut or unparseable line of a row.
A row with no request in the window is a missing measurement, never a pass: a GET-IF row whose window holds only unvalidated reads is missing, and no cold or combined p95 stands in for it.
It adds no latency gate.

### Conditional reads (`GET-IF`)

A route-mix line whose method is `GET-IF` is a conditional read (Route mix, below).
Its name is `<caller> GET-IF <path template>`, so it stays apart from the plain `GET` route of the same template in `summary.json` and `TABLES.md`, and a route-mix file may hold both.
For each reader and rendered URL, a GET-IF route sends the ETag of its previous answer as `If-None-Match`.
The reader is the person a person's route reads as, a person's own agent token, or the shared agent bearer.
The user-agent tag is `dispatch-loadgen-conditional`.
With no ETag, as on the first read of a reader and URL, it sends no `If-None-Match` and uses `dispatch-loadgen-conditional-unvalidated`, which `route-cost` counts apart.
A 2xx replaces the retained ETag with its own, or drops it when it carries none; a 304 keeps the ETag it confirmed, or takes the one it names; a transport error or any other status changes nothing.
A GET-IF route's 304 is an answer, not a failure: `summary.json` counts it under the route's `tolerated`.
A plain `GET` route never sends `If-None-Match`.
`GET-IF` refuses explicit issue-list forms and dynamic paging placeholders (`{il_changed_after}`, `{il_page_offset}`, `{il_page_cursor}`).
A 304 has no page body to advance those cursors.
Use separate ordinary `GET` rows for forms, encoding, cycles and dynamic paging.

Scheduled route reads use this user-agent grammar:

```text
loadgen/1 <step> <sequence> [<tag>]
```

The sequence is a positive decimal integer.
Plain reads have no tag.
References reads append `loadgen-route-cost/references-to` or `loadgen-route-cost/references-from`.
Conditional reads append `dispatch-loadgen-conditional` or `dispatch-loadgen-conditional-unvalidated`.
Issue-list forms append `loadgen-issue-list/<form>` (Route mix, below).
`server-latency --window` joins the sequence without losing the tag.
`route-cost` reads that suffix and also accepts the captured unsequenced forms.
Those forms are `Go-http-client/1.1` followed by a references tag, or a conditional tag alone.
Unmeasured conditional priming uses the conditional tag alone and has no scheduled sequence.

`routes-conditional.txt` is the default mix plus two lines, `2 browser person GET-IF /api/v1/issues/{key}/events?after=0&limit=200` and `3 pod agent GET-IF /api/v1/issues/{key}/comments`.
Pass it with `--route-mix` to every step of both sides of a comparison.

So that the window's GET-IF reads carry validators, `loadgen run` primes them before the step's sessions register and before the load's clock starts, so nothing of the priming is measured.
It simulates the step's grouped request picker and identity draws on separate route, cycle, pager and cursor state, then reads each selected conditional key twice through its route, at most eight reads at once: first with no ETag, then with the ETag the first read retained.
No read is tried a third time.
`conditional-prime.json` records each pass's start, end, statuses, transport errors and validated reads, each key's two statuses, and how many keys hold no ETag for the load.
Its reader labels name a person, `agent`, or `token:<login>`, never a token value.
When a key holds no ETag, its first read after priming goes out unvalidated: in the window it counts in `unvalidated.in_window`, not in the warm row.
Priming changes neither the route mix nor the seed, the rates or the arrival schedule, and both sides of a comparison run the same priming.
A step whose route mix has no GET-IF route, and a replay step, prime nothing.

For a before/after comparison, use the same driver, route mix and seed against both Dispatch checkouts, repeat five matched pairs, and report each pair's counts and p95 plus each side's median p95.
Keep the commits and each step's set-aside status beside those measurements.

## `seed-asks`

`loadgen seed-asks --census FILE` writes to the local stack. Use `stack.sh seed --asks-census FILE`
to run it after `seed-refs` and keep its data in the reset template. Pass `--seed FILE` only when
the issue list is not at `$LOADTEST_ROOT/seed.json`.

The dated `asks-census-2026-12-03.json` holds production counts and sizes, not production
identifiers or text. Each population's observed percentiles apply to the number of members in
the stack, not to production's member count: the plan keeps the observed share of zero-count
members, pins the nearest ranks and the maximum, and interpolates the counts in between.
The plan comes from a fixed generator seed. `--plan-only` prints seeded and census member counts,
population totals and the number of Dispatch requests without connecting to the stack.
The production source is a census of the production database;
the largest response sizes are from the baseline day's measurements.
`comment_body_bytes` is the aggregate of ask-reply and thread bodies. The seed uses the two
separate distributions to choose body lengths; their interpolation does not also reproduce the
aggregate distribution exactly. It writes one byte where the census counted a legacy empty
comment the API can no longer create.
The seed dismisses zero-reply threads after creating their roots, in batches of up to 500
per reader.
A create takes a question of at most 1,000 UTF-16 units, and production still serves longer ones that were
written before that cap. `seed-asks` cannot store those yet: it refuses a census whose plan holds one before it
writes anything, and the committed census is such a census. `stack.sh seed` asks
`--plan-only --require-references` first, which refuses it too, so the old seed stays. The plan
refuses a census whose longest question and its option exceed the 32,000 units Dispatch ever took
for an ask's wording.

The committed census's `references` field contains `ordinary` (the same distribution shape) and
`largest` (exactly twenty `{"edges":[{"kind":"comment","count":123}]}` rows), sorted by total inbound
edge count, greatest first. Use the source kind from the API's `edges[].node.kind`, not the relation
name in `edges[].kind`. An unmeasured census can set `references` to `null`; the writer and
`--plan-only --require-references` refuse it. With `references` set to `null`, a plain
`--plan-only` reports the measured portion and says its request total does not include references.
If a combination of source kinds needs edges to different target types, the planner reports it
instead of substituting a different kind.

The write produces `seed-ask-ids.json` and `seed-readers.txt` beside `seed.json`. The first holds
the route targets, each project document's follow topic, the largest reader's login, and each
member's expected counts and answer sizes. The second has one login per line for
`loadgen run --readers`. After resetting the stack, run `loadgen seed-asks --verify` before driving
the mix. Verification reads every largest case and up to 200 ordinary members per population,
checks exact counts, and rejects answers below 90% of the seeded text lengths or below the
production byte minimum for a largest object.

## The read-limits run

Run on an otherwise idle Linux load-test worker, with a `LOADTEST_ROOT` of its own. Use the
same harness for both Dispatch commits but a fresh root for each. GNU `dd` must support
`iflag=nocache`; a failed cache eviction refuses the step.

```bash
packages/envoy/loadtest/read-limits.sh "$DISPATCH_COMMIT" --subscribers-commit "${SUBSCRIBERS_MERGE_COMMIT:-}"
```

Run the command above from the repository root.
`--dry-run` with a commit prints the step and its commands without starting a stack.
`--subscribers-commit` leaves the four subscriber routes report-only if omitted,
empty, or not an ancestor of the tested commit. It does not change their load.
`--duration WINDOW` (a whole number of `s`, `m` or `h`; default `30m`) sets the step's window.
`read-limits-verdict` gives no verdict for a window under 30 minutes, and `server-latency.md` still
judges each route: the negative control for these limits runs `--duration 5m`
against a server that adds 400 ms to each node load of the references read.

1. The wrapper builds Dispatch at the given commit and the listener and load generator from the
   harness checkout. It starts the stack and seeds the dated ask census and references.
2. The judged step resets to that seed. `run-step.sh --preflight COMMAND` runs after reset, passing
   the step directory as its last argument. The wrapper verifies the seed through its read routes
   and runs `loadgen run --preflight-mix judged|reported --route-mix FILE --readers FILE`. This
   sends each rendered mix line once with its own kind of caller. It refuses, before any connection,
   a mix with a `token` line or a placeholder that the seed's files do not fill. Every answer must be HTTP 200,
   except for a reported subscriber route answering `503 ENVOY_UNAVAILABLE` or
   `503 ENVOY_REFILLING`. The check and any such refusals are in the step's `preflight.log`.
3. `loadgen run --listener-census FILE` prepares the listener population for a local read-only
   step with no request warmup. `stack.sh loadgen` passes `LOADTEST_LISTENER_CENSUS` as the default
   file. The listener's production census supplies the ranges of live and unresponsive sessions,
   listed, ended and stopped interest rows, and topics. The wrapper takes the midpoint of the
   live range for `--sessions`; the registrar spreads heartbeats over the live sessions and
   replaces inbox-only sessions at the observed rate for at least 20 minutes before the window.
   It registers unresponsive cohorts once, early enough to pass the live window but not become
   gone, and only creates stopped rows if the census calls for them. The run logs and checks both
   lists at the window boundaries and fails if any count falls outside its range. The live sessions
   share the census's remaining topics, which follow the seeded documents the mix can read and the
   seeded issues in turn. Before that setup, a run whose mix reads issue or document subscribers
   reads those of one followed issue or document of each kind, and stops if the answer does not
   name the session that follows it; a `503 ENVOY_UNAVAILABLE` or `503 ENVOY_REFILLING` that
   outlasts the retries is only logged.
4. `run-step.sh --before-generators COMMAND` passes a command to `loadgen run` that runs after
   listener setup but before the timed requests. Here it calls `stack.sh cold-restart` to stop
   Dispatch and Postgres, evict the Postgres data files from the page cache, and restart both
   without resetting the listener or NATS. It waits for Dispatch's health check. The wrapper
   enables `LOADTEST_PG_STAT_STATEMENTS=1`: setup checks that the native installation supplies the extension, start
   preloads it, preflight creates it in the reset database, and `stack.sh pg-statements reset`
   clears its counters just before the window. The wrapper saves `stack.sh pg-statements table`
   as `pg-statements.csv` after the window.
5. The judged window is `1x:30m`, with no excluded request warmup, at **113.5208 reads/s**.
   **102.5208** is ten times the baseline of the 8 routes that it gives 1,000 requests or more in
   30 minutes. Each of the other 11 routes, the three absent from the baseline among them, gets
   **1 read/s**, so that its p99 is a percentile of 1,800 requests and not its slowest few.
   `routes-read-limits.txt` names the pinned baseline, the daily shares and the largest objects'
   shares. `--readers FILE` selects the seeded person logins, rather than the seven default
   people. The file's `# route=` lines give the required access-log patterns;
   `read-limits.sh --list-routes FILE` prints those patterns, and `read-limits.sh --rate FILE`
   the generator's rate.
6. Under `$LOADTEST_ROOT/read-limits-<commit>-<timestamp>/`, `loadgen server-latency --log FILE
   --window FILE --routes FILE --subscribers judged|reported --out FILE` writes
   `server-latency.md`, matching the access log to `window-requests.txt`. When the reducer writes
   a report, including on exit 1, the wrapper runs `loadgen read-limits-verdict --summary FILE
   --latency FILE --mix FILE --readers FILE --routes-v1 FILE --routes-v2 FILE --subscribers
   judged|reported`. `verdict.md` records delivery and latency, with the two route indexes taken
   from the tested binary. It names each route driven at 1 read/s with its rate at ten times its
   baseline, and gives the run's count of requests that waited 100 ms or more for a pooled
   connection and the longest wait.

## Delivered read load and limits (`read-limits-verdict`)

```bash
"$LOADTEST_ROOT/bin/envoy-dispatch" routes > "$STEP_DIR/routes-v1.json"
"$LOADTEST_ROOT/bin/envoy-dispatch" routes --version 2 > "$STEP_DIR/routes-v2.json"
packages/envoy/loadtest/stack.sh loadgen read-limits-verdict --summary "$STEP_DIR/summary.json" \
  --latency "$STEP_DIR/server-latency.md" --mix "$PWD/packages/envoy/loadtest/routes-read-limits.txt" \
  --readers "$LOADTEST_ROOT/seed-readers.txt" --routes-v1 "$STEP_DIR/routes-v1.json" \
  --routes-v2 "$STEP_DIR/routes-v2.json" --subscribers judged
```

Use the route indexes from the tested Dispatch build. Add a `# requests_per_day=<decimal>`
comment before each judged mix row, with that row's share of the baseline day's requests. A
route, the server pattern its rows map to, is driven at ten times its baseline: each row at
`requests_per_day / 8640` requests per second, its weight its `requests_per_day`. A route that
ten times its baseline gives fewer than 1,000 requests in 30 minutes (fewer than 4,800 requests a
day), a route with no baseline request among them, is driven at one request per second instead:
its rows' weights sum to 8640, split in proportion to their `requests_per_day` (equally where the
route's baseline is 0) and written to six decimal places. The verdict refuses a mix whose weights
are otherwise. Sum the routes' rates for `loadgen run --requests`; `read-limits.sh --rate FILE`
prints that sum. If a route has several forms or callers, divide its baseline count among their
rows; keep separate caller labels for plain and `trees` lines of the same template.

The verdict checks that the run used the mix's rate, the seed's readers file and a
30-minute window on the single schedule segment `1x:30m`. It checks sent, scheduled and
dropped counts for each mix row, and matches the answered requests to the server request
lines. A transport failure without an HTTP answer can account for a missing line, but
still counts against the route's error limit. That limit reads the driver's own count of
failed requests, each once, so a 503 with no request line counts too. The verdict maps each
row to its server pattern with Go's HTTP mux, then reports the combined count and percentiles
per pattern, with the scheduled rate beside the mix rate. The `Mix:` line gives how many routes
are driven at one request per second, and the Mix/s cell of each such route gives its rate at
ten times its baseline beside it, as `1.000000 (floor; 0.420139 at ten times)`. Under the table
the verdict gives the report's pool-wait line.

Exit 0 is a pass. Exit 1 means a judged route had no lines or exceeded a limit; 429 and
transport failures count alongside 5xx. Exit 2 means the load cannot be judged: for example,
the driver set the run aside, the counts did not reconcile, a judged route answered a
4xx other than 429, or `server-latency` found a malformed request line or a listed route with none. An answered request with no request line leaves its route unjudged, unless
the driver's failures alone exceed the error limit, and gives exit 2 where no route fails.
With `--subscribers reported`, the four subscriber routes are shown as report-only and their
latency and status do not decide the verdict.

## The references census

Use the same Dispatch reader for both commands. Pass its bearer in a token file, not on the
command line. The census makes one request at a time and starts at most two per second by
default; `--rate` changes the start rate and applies to retries too. It does not follow redirects.

```bash
"$LOADTEST_ROOT/bin/loadgen" refs-census ordinary --dispatch "$DISPATCH_URL" --token-file "$DISPATCH_TOKEN_FILE" \
  --draws refs-draws.tsv --n 2000 --out ordinary.json
"$LOADTEST_ROOT/bin/loadgen" refs-census largest --dispatch "$DISPATCH_URL" --token-file "$DISPATCH_TOKEN_FILE" \
  --candidates refs-candidates.tsv --out largest.json
```

- `refs-draws.tsv` has no header. Each line is `<kind><TAB><live row count><TAB><dispatch:// address>`.
  Repeat the total for the kind on each of its lines, in order by the MD5 of the database row's
  ID. Include every kind with live rows that the route addresses: issues, artifacts, document
  blocks, asks and their parts, comments and their blocks, messages and their blocks, and
  components. The command gives each kind its share of the sample, rounding up the kinds with
  the largest fractional remainders until the quotas sum to `--n`. `400` and `404` reads take
  the next draw of that kind; neither counts as an unreferenced node.
- `refs-candidates.tsv` starts with `# unlisted_upper_bound<TAB><bound>`. Each remaining line is
  `<upper bound><TAB><dispatch:// address>`. Bounds must apply to the route's full inbound edge
  counts. The command reads in descending bound order until the twentieth verified total is at
  least the next unread candidate's bound. It then checks that the twentieth total also covers
  the unlisted bound. It skips `404` targets, which are missing or not visible to this reader.
  A `400` or insufficient bounds leave the ranking unproven.
- Both commands count the unpaged `GET /api/v1/references?to=...` answer as sent, and retry a
  target up to three times on 5xx or transport failure. An exhausted retry or a short draw list
  leaves the census incomplete; use a fresh output path for each run.

`ordinary.json` contains the sample count, count with no edges, nearest-rank percentiles and
sample maximum. `ordinary.json.report.json` holds the identity from `GET /api/v1/whoami`, the
share with no edges, and the number of attempts by target kind and HTTP status (`transport`
when no answer could be read). It also records attempts on an incomplete ordinary run.
`largest.json` contains the twenty rows, each counting `edges[].node.kind`, sorted by total
edges. `largest.json.addresses.json` lists the corresponding addresses in the same order.

Copy `ordinary.json` and `largest.json` into the seed census's `references.ordinary` and
`references.largest` fields, respectively. Keep `references.ordinary.max` as the ordinary draw's
own maximum. `references.largest` holds the twenty largest verified nodes. Never commit the
inputs or sidecar files: they contain addresses or the reader's identity.

## The listener census

```bash
"$LOADTEST_ROOT/bin/loadgen" listener-census --listener "$ENVOY_URL" --token-file "$ENVOY_TOKEN_FILE" \
  --reads 12 --every 5m --out listener-census.json
```

The command reads both listener lists immediately and starts each later read five minutes
after the previous one by default. It sends the token only as a bearer header. The JSON records
the first read's UTC date, how many reads completed, and each count's minimum and maximum:
live and unresponsive sessions; interest rows for listed sessions, ended sessions and stopped
sessions; and topics across all interest rows, including stopped rows. It records no session IDs,
machine IDs or topic names.

`ends_per_minute` counts newly unlisted rows that are not marked stopped, divided by the minutes
between the first and last reads. A row already unlisted in the preceding read does not count again.
A single read reports a rate of zero.

To build just the binary used above, with `LOADTEST_ROOT` set to an absolute path, run from
the repository root:

```bash
mkdir -p "$LOADTEST_ROOT/bin"
(cd packages/envoy && go build -o "$LOADTEST_ROOT/bin/loadgen" ./loadtest/)
```

## Server latency (`server-latency`)

Set `STEP_DIR` to the judged step's directory under `LOADTEST_ROOT`.

```bash
packages/envoy/loadtest/stack.sh loadgen server-latency --log "$STEP_DIR/dispatch.log" \
  --window "$STEP_DIR/window-requests.txt" --routes "$STEP_DIR/routes.txt" --subscribers judged \
  --out "$STEP_DIR/server-latency.md"
```

`loadgen server-latency` is the one reducer of Dispatch's request lines: its table, its limits and
`--routes` are under The polls run, below (The server's time per route). With `--window` it reads
the request lines of the sent requests in the window alone, joined by the sequence number in
`loadgen/1 <step> <n> [<tag>]`, not by the time on the line.
The optional tag names the references direction, the conditional mode (Conditional reads, below) or
the issue list's form (`loadgen-issue-list/<form>`).
Give it the log for that step, including lines written after the window closed.
A second line of one request, or a line of another step, stops it with no report.
The read limits count a 429 as an error, so with `--window` alone the
table has a 429 column, a route passes at p95 ≤ 300 ms, p99 ≤ 1,000 ms and at most one 5xx or
429 per 1,000 requests, and Dispatch's `unmatched` lines are not judged. Set
`--subscribers reported` to report the v1 and v2 issue and artifact subscriber routes without
judging them. The report gives one line for the whole run: how many requests waited 100 ms or
more for a pooled connection (`db_wait_ms`) and the longest wait. A request line with no
`db_wait_ms` leaves no count, and the report names it. The report ends with a JSON data block that
the read-limits verdict reads, the pool waits among it. A sent request with no line takes the
run's verdict away, and the report is still written, so the read-limits verdict can check the
driver's transport counts. A window file that lists no request takes the verdict away too.
It exits 0 when every judged route passes, and 1 when a route fails or the run takes no verdict.

## The probe

`run-step.sh --probe` runs `loadgen probe` after the step's reset and before its `loadgen run`, on
the clone the step is about to measure, so a run that could not drive and time its workload ends
before it measures rather than after a window of refusals:

```bash
packages/envoy/loadtest/stack.sh loadgen probe [-event-mix <preset or kind=w,...>] [-seed <seed.json>] [-tokens <tokens.json>]
```

- One write of each kind the event mix weighs (default `production-2026-10-26`: `comment`,
  `anchored`, `reply`, `edit`, `upload`), each with a marker of the probe's own nonce, on the
  first issue of `seed.json`, as a session, through the step's own writer (`events.go`). A write
  answered other than 2xx fails the probe, and so does a write answered 2xx whose marker has no row
  of its kind's primary event in `public.loadtest_event_commits` (Delivery latency, above): the
  step's delivery join could not time it.
- After the edit and the upload, the spec is put back to the seed's `Revision token r0` with one
  more edit, since the step's writer starts every spec there.
- One `GET /api/v1/whoami` with each identity a route can have: `person-0`'s identity header,
  the stack's shared token, and `person-0`'s own agent token from `tokens.json`. A read answered
  other than 2xx fails the probe.

It prints `probe: PASS: ...`, or `probe: FAIL: <what>` for each failure and exits 1; `run-step.sh`
then stops Dispatch and refuses the step, its not-run record holding the probe's lines (Run one
step, above). The probe needs `tokens.json`, which `stack.sh seed --corpus dispatch-seed` and
`stack.sh seed --corpus issue-lists` mint (`loadgen seed-lists` after its list seed, and
`loadgen seed-tokens` alone).
Against another stack it needs an explicit `-tokens` (The guard, below).

## The access-log report

`loadgen accesslog` reads Dispatch's own access lines (`dispatch: request`,
`internal/dispatch/accesslog`), one JSON object each in a step's `dispatch.log` and in production's
`jsonPayload`, or the text form that an older build wrote and that production's log keeps as
`textPayload`, and reports each route:

```bash
packages/envoy/loadtest/stack.sh loadgen accesslog -log <dispatch.log> [-from <RFC 3339>] [-to <RFC 3339>] \
  [-mix <route-mix file>] [-summary <summary.json>] [-samples <samples.json>] [-issue-list] \
  [-expect-head] [-v2-forms [-visibility <readings.jsonl>] [-group-warmup <duration>]] [-judge]
packages/envoy/loadtest/stack.sh loadgen accesslog -v1-forms -log <dispatch.log> -from <RFC 3339> -to <RFC 3339> \
  -mix <route-mix file> -summary <summary.json> -counts <counts.tsv> [-samples <samples.json>]
```

- `-from` and `-to` bound the lines by their `time`, both bounds included: a step's window is its
  `meta.json`'s `window_start` and `window_end`.
- Without `-mix`, one row for each route of the log, by `<method> <route pattern>`. With it, one
  row for each Dispatch route the mix's lines read, in the mix's order: a line is the route whose
  pattern has its path's segments, each literal segment equal and each wildcard standing for the
  line's own value (`/api/v2/issues/LS-1/comments` is `/api/v2/issues/{key}/comments`), the most
  literal pattern winning, as Go's mux takes the most specific. A route of the mix that the log
  never served is a row of its own, served nothing.
- `offered` is what the generator sent on the route in the window, from `-summary`'s
  `requests.routes.<route name>.count`, summed over every mix line the route serves.
  It leaves out the scheduled requests dropped at the in-flight cap.
  It prints `-` without a summary, without a mix, or when any mix line of the route lacks a count; an explicit 0 is known.
  `completed` is the route's lines.
  `p50 ms`, `p95 ms` and `p99 ms` use nearest rank over each line's judged time: `first_byte_ms` for a stream that sent bytes before reading its last row, otherwise `elapsed_ms`.
  Whole-read forms use `elapsed_ms` even when the line carries `first_byte_ms`.
  `≥ 1 s` counts judged times of at least 1,000 ms.
  `5xx` includes status 500 or higher and `aborted=true`, an answer cut before its last byte whatever its status.
  `4xx` counts refusals other than 499; `499` counts clients that left.
- `-judge` adds each route's verdict on the read limits: p95 at most 300 ms, p99 at most 1,000 ms, at most one 5xx in 1,000 requests and at least 95% of offered requests completed.
  A route with no completed request fails.
  A 4xx other than 499 also fails: a refusal, including an overload's 429, does not measure the read.
  For the route report, `-summary` requires `-mix` and a count in the summary for every line of that mix.
  Without `-summary` it judges all but the share completed.
  The route report refuses a window with no request line, and a refusal gives no route a verdict.
  The separate issue-list report below keeps its existing rules; it still reads a missing offered count as 0.
  It exits 1 with the number of failed routes, or prints `PASS: every one of N routes meets the read limits`.
- A request line it cannot read (a field every line carries missing, a number that does not
  read, an `aborted` that is not a boolean, as `server-latency` reads it) refuses the log, naming
  the line; other lines of the log are passed over.
- With a `-mix` that names a form of the issue list (a line with an encoding,
  `routes-INFRA-7548.txt`), or with `-issue-list`, as over production's log, which no form names,
  it gives the issue list's report of [INFRA-7548](dispatch://INFRA-7548)
  (`accesslog_issuelist.go`) in place of the routes' rows. A line whose User-Agent is
  `loadgen-issue-list/<form>`, alone or as the tag of a numbered request's, for a form of the mix is that form's, and its filters and its list
  of one priority are its template's, at the base, whose lines name neither, and at the head
  alike; any other line's are its own `query_keys` and `advances_form`. A mix line that reads no
  route of the issue list is refused. The report gives, in this order:
  1. the run's lines of `GET /api/v1/issues` in each size class of their answer's `bytes` (below
     2 KB, 2 KB to 100 KB, 100 KB to 1 MB, 1 MB to 5 MB, and 5 MB or more, in bytes of 1,000),
     the run's share of each beside production's share of the route's requests over the 24 hours
     from 2026-12-02T02:00Z (29.6%, 45.1%, 22.2%, 1.2% and 1.9%), and its tolerance, the smaller
     of 1 point and a fifth of production's share. Production's shares were read over every line
     of the route, its `?advances=` lines among them, since its log could not tell them apart
     then. So a line that no form names, as each of production's is, is in its class whatever its
     `advances_form`; and of a run's lines, those of the web app's priority page, the forms whose
     template's advances value is `{il_largest_priority}`, which the mix drives at 1 a second beside
     the classes' forms, are in no class (they count in the list of one priority), so the classes
     hold the forms the mix sets at production's shares of 4.98 a second. A form of one priority
     with another id (`?advances={il_open_priority}&open=true`) is in its class and in the list of
     one priority both;
  2. the issue list's routes and filters: `GET /api/v1/issues`; the list of one priority,
     `GET /api/v1/issues?advances={id}`, whose advances filter names one priority id (a form by
     its template, any other line by `advances_form=one`); `GET /api/v2/issues`;
     `GET /api/v2/projects/{key}/issues`; and each new filter of the `/api/v2` issue list,
     `ancestor=`, `changed_after=` and `key=`, over its lines of both `/api/v2` routes (a form by
     its template, any other line by `query_keys`);
  3. each size class's row, judged on the read limits under `-judge`,
     a class of streamed answers to its first byte;
     its offered count is each form's offered count spread over the classes of that form's
     lines in proportion, since a request's class is known only from its answer;
  4. each form of the mix, by its User-Agent;
  5. the streams' cost: the most streamed answers that held a connection of Dispatch's shared
     pool at one time, beside its 51 connections, each line's hold running from its request's
     start (its `time` less `elapsed_ms`) plus `stream_hold_start_ms`, for `stream_hold_ms`; the
     longest `stream_hold_ms`; and, with `-samples`, the stack's Postgres cores over the window,
     their mean and their highest mean over a whole minute, from the step's `samples.json`.

  The request-line fields these rows read are Dispatch's access-log fields (`internal/dispatch/accesslog/accesslog.go`).
  `query_keys` names the parameters that an issue-list request uses, each once and sorted, and no value.
  A name that the lists do not take is left out, and no other route's line has the field.
  `advances_form` is `one`, `keyword` or `several` on an issue-list line whose `advances` filter names something.
  A streamed answer's line names `stream_fetches`, the blocks it fetched; `stream_hold_start_ms` and `stream_hold_ms`, when it took a pooled connection and how long it held it; and `first_byte_ms`, its first flush that carried a byte, where a fetch after that flush returned a row.
  An early end names `aborted=true` and, on a streamed answer, `stream_end`: `database`, `timeout` or `write`.
  On every route, a final write that fails after a flush also names `aborted=true`, and the judge counts it as a 5xx.

  Each row has a route's figures, and beside them the p50, p95 and p99 of its lines'
  `first_byte_ms`, `elapsed_ms` and `db_ms`, and how many of its lines were judged to their
  first byte and how many to their last.
- Under `-judge`, the issue list's report judges its routes, the list of one priority, the
  filters and the size classes on the read limits,
  each line to its `first_byte_ms` where it carries one,
  so a class of streamed answers is judged to its first byte, as its route is.
  The list of one priority, `advances=<id>` alone or with `open`, is judged to its last byte though it streams,
  in its own row and in each other row its lines are in.
  The route's line is mostly small answers,
  so only a class's own line shows that the large answers, the streamed unpaged listing among
  them, meet the limits.
  It reports the forms, which fail only when unmeasured;
  every row with no line fails as unmeasured.
  With `-expect-head` the run is the head's,
  and a form whose answers streamed (`stream_fetches`) fails on any `499`, since no client
  of the run closes a request; without it, the run is the base's, whose `499` answers are counted
  and not judged. A run whose share of a size class is off production's by more than its tolerance
  fails on its shares alone, and its report gives the shares and no latency, since it measured
  another load than production's: the forms' weights are then set again. It exits 1 naming
  `N of M rows of the issue list fail the read limits`, and prints `PASS: every one of N rows of
  the issue list meets the read limits (...)` otherwise. `-samples`, `-expect-head` and `-v2-forms`
  are refused without the issue list's report.
- With `-v2-forms`, for a `-mix` of `/api/v2` forms alone (`routes-INFRA-7548-v2-tenfold.txt`,
  c-v2-tenfold), the report is the `/api/v2` forms': it holds `GET /api/v2/issues`,
  `GET /api/v2/projects/{key}/issues`, the filters `ancestor=`, `changed_after=` and `key=`, and
  each form of the mix, with no size class, no share and no list of one priority, and under
  `-judge` it judges each form on the read limits as it judges a route: p95 at most 300 ms and
  p99 at most 1,000 ms of its judged time, at most one 5xx in 1,000, no 4xx, and at least 95% of
  what it was offered served. Each row is given over the whole window and, beside it on its line,
  over the window's last 5 minutes alone (to `-to`, or to the log's last line), when the window's
  writes have dirtied the pages of `issues`, and is judged over both, but for the served share over
  the last 5 minutes, whose offers `summary.json` does not count; a row with no line in the last 5
  minutes fails there as unmeasured. With `-summary`, each form's row also gives what its answers
  did to its pager over the whole window (`requests.routes.<route name>.cursor`): the pages it read
  on from, the last pages, after each of which it read its answer from its first page again, and
  its faults; under `-judge` a form whose pager reached no last page in the window, `last_pages` 0
  or no cursor at all, fails, judged over the whole window alone, since `summary.json` counts no
  last span, and its faults are counted and not judged, the 5xx limit judging those. With
  `-visibility`, the readings of the all-visible share of `issues` that the Job takes right after
  the start state's updates, at the window's start and at its end (one JSON line each: `reading`,
  `at`, `relpages`, `relallvisible`, `autovacuum_count` and `tries`, the tries its analyze of
  `issues` took), the report also gives each reading's share of the heap pages of `issues` that
  are all-visible and the autovacuum runs on `issues` between them, and under `-judge` it judges
  the visibility recovery of `issues` as a verdict of its own: at least 50% of its heap pages not
  all-visible at the reading after the updates, at least one autovacuum of `issues` from that
  reading to the window's start, and at least 90% of its heap pages all-visible at the window's
  start. Where the first reading is `start state skipped` (the Job's
  `ISSUE_LIST_V2_START_STATE=skip`, which the base side alone may take), the report says the start
  state was skipped and judges no recovery. It refuses readings without one of the moments, with
  another, or with both a reading after the updates and a skipped start state. Under `-judge` it
  refuses too a window-start reading whose analyze took more than one try, since an autovacuum
  held `issues` at each try but the last and the reading waited for it, and that autovacuum may
  have ended in the window and would count as before it; a window-start reading that gives no
  `tries`; and under `-expect-head` a skipped start state, since the head's run judges the
  recovery from its updates. It exits 1 naming each verdict that fails, joined by `; `: `N of M
  rows of the /api/v2 issue list fail the read limits over` the whole window, the window's last 5
  minutes, or each; `N forms of the /api/v2 issue list reached no last page of their answer in the
  window: <forms>`; and `the visibility of issues did not recover before the window: <the
  readings>`. It prints `PASS: every one of N rows of the /api/v2 issue list meets the read limits
  over the whole window, and over the window's last 5 minutes, ..., judged alone (...)` where the
  rows pass, and a `PASS:` or `FAIL:` line of each other verdict it judges. A mix with a line of
  `GET /api/v1/issues`, and no mix, are refused.
  With a `-mix` whose rows run in groups (Route mix, above), `-from` and `-to` are the measured
  window, from group 1's judged start to the last group's judged end, and `-group-warmup` each
  group's warm-up, as `loadgen run -group-warmup` ran them: each group's judged minutes are the
  window less the later groups' warm-ups, over the groups, each after its warm-up, and no line of a
  warm-up counts on any row. Each route and filter, and each form with no group, is judged over the
  groups' judged minutes together and over the window's last 5 minutes, and its pager over those
  minutes; each form of a group over its group's judged minutes and their last 5 minutes, in a
  table of its own, `Group <n>'s forms, <from> to <to>`, beside `Group <n>'s value sets` and its
  coverage, after `The forms that run throughout`. A failed span is named as `the groups' judged
  minutes together`, `group <n>'s judged minutes, <from> to <to>` or `group <n>'s last 5 minutes,
  <from> to <to>`, an unpaged form as reaching no last page `in the time each is judged`, and the
  rows' `PASS:` line reads `over the time each is judged and over that time's last 5 minutes`.
  Without `-from` or `-to` the window takes the log's first or last line, as every report does;
  a window that leaves no judged minutes once the later groups' warm-ups are out of it is refused, and so is `-group-warmup` without such a mix.
  `TestTheV2FormsJudgeHoldsEachFormToTheReadLimits`,
  `TestTheV2FormsJudgeJudgesTheWindowsLastFiveMinutesAlone`,
  `TestTheV2FormsJudgeJudgesEachGroupsFormsOverTheirGroupsSpan`,
  `TestTheV2FormsJudgeFailsAFormWhosePagerReachedNoLastPage`,
  `TestTheV2FormsReportGivesTheAllVisibleShareAfterTheUpdatesAndAtTheWindowsStartAndEnd`,
  `TestTheV2FormsJudgeFailsAStartStateWhoseVisibilityDidNotRecover`,
  `TestTheV2FormsReportJudgesNoRecoveryOfASkippedStartState` and
  `TestTheV2FormsJudgeRefusesReadingsItCannotJudge` hold it to its rule.

- With `-v1-forms`, for a `-mix` whose every line names `whole` (`routes-INFRA-7548-v1-tenfold.txt`, c-v1-tenfold),
  the report is of the reads of `GET /api/v1/issues` that started in the window, each to its end, past `-to` too,
  and a read that started before `-from` is in no row.
  `-counts` is each form's count by SQL, a form, a tab and the count a line.
  A line is judged to its `first_byte_ms` where it carries one, and else to its `elapsed_ms`.
  A line carries one where the server read a row after that byte, so where a whole list took more than one block;
  that judgement rests on c-stream's pass at the same head.
  A line of status 499 counts as an early end, since no client of the run closes a request.
  It gives the route over the window and over its last 5 minutes;
  each form's count by SQL, offered and completed reads, server time, `db_ms`, time to the last byte where it streamed, largest body, 5xx and early ends, whole reads and longest gap between two reads;
  `db_wait_ms` of the route's other reads in the last 5 minutes, of those before them, and of the slow readers' own;
  the most streamed lists under way, and holding a connection, at one time, and the longest hold, for the route's other reads, the readers' own and both;
  and one `PASS:` or `FAIL:` line for each rule:
  1. the route over the window has p95 at most 300 ms, p99 at most 1 s and at most 1 answer in 1,000 that is a 5xx or ends early;
  2. the route over the window's last 5 minutes has the same;
  3. no read of a whole list of more than 5,000 issues answers 5xx or ends early;
  4. each form of fewer than 100 reads has a median of at most 300 ms, and each of its reads ends whole with its first byte within 1 s;
  5. each form of 100 reads or more is within the route's limits, and none of its reads was cut short where the server's line calls it whole;
  6. each body that closed holds each key once and as many issues as SQL counts;
  7. each read of the slow readers ends whole with its first byte within 1 s;
  8. the load ran as asked: the route at 4.98 requests a second or more, the lists of one priority at 1 in all,
     and each form at least once every 10 s, a whole list of more than 5,000 issues once a minute, the list of all issues once every 2 minutes in each order.

  The slow readers' reads are in rule 7 alone and in no figure of the route.
  A `NOTE:` line names each form of fewer than 100 reads whose p95 is over 300 ms, whose cause the run's record gives,
  and each form that fails rule 5 on its p95 or p99 where the route meets both,
  which c-v1-tenfold passes only on the architect's answer that the form is left; the command fails on it all the same.
  It exits 1 naming `N of 8 rules of the /api/v1 issue list fail`.
  `TestTheV1FormsJudgeHoldsEachRuleApart` spoils one thing at a time and holds the report to the rules that then fail.

`testdata/accesslog/production.txt` holds one production line of each shape (200, 304, 499, the
agents list's 503 with `roster_wait_ms`, a session's write with `credential=`, a search with
`search_key`, an aborted download), read with `gcloud logging read '<filter>'
--project=<project> --bucket=<the requests log bucket> --view=<its view>
--location=global --format='value(textPayload)' --freshness=4d --limit=2`, the filter
`resource.labels.container_name="envoy-dispatch" AND textPayload:"msg=\"dispatch: request\""`
and a condition for each shape (`textPayload:"status=499"`, `textPayload:"credential="`, ...),
on 2026-12-03. These lines are slog text. A JSON line is in `jsonPayload`: select it with
`jsonPayload.message="dispatch: request"` and `jsonPayload.status=499`, and read it with
`--format=json | jq -c '.[].jsonPayload'`. Each host, caller, address, peer and credential is a placeholder
(`<name>.<tailnet>.ts.net`, `person@example.com`, `192.0.2.1`), and each issue key and id one of
the stack's. `TestTheAccessLogReaderReadsEveryShapeOfLine` reads every file of that directory.

`testdata/accesslog/issue-list-production.txt` holds production's lines of the issue list, read
the same way on 2026-12-03: six of `GET /api/v1/issues`, at least one in each size class, and one
of `GET /api/v2/issues`. `issue-list-new-shapes-json.txt` holds a line of each shape the request
line gained for the issue list (a stream with `first_byte_ms`, an early end of each cause, a stream
its client closed, a line with `query_keys`), as `TestTheRequestLineShapesForTheJudge` prints them,
and `issue-list-new-shapes.txt` the same lines in the text form of an older build:

```bash
cd packages/envoy && go test -tags testhooks -count=1 -v -run '^TestTheRequestLineShapesForTheJudge$' ./internal/dispatch/accesslog/ | grep '"message":"dispatch: request"' > loadtest/testdata/accesslog/issue-list-new-shapes-json.txt
```

`issue-list-advances-forms.txt` holds the lines of `advances=<id>`, `advances=any`,
`advances=none` and two ids, which `TestTheRequestLineNamesTheAdvancesFormAndNoID`
(`internal/dispatch/api/tests/issues`) writes where `ISSUE_LIST_CAPTURE_DIR` names that directory.

## The lists run in a Job

Run the lists load on the build cluster, not in an issue pod.
`job/lists-job.yaml` runs `job/lists-run.sh`, which:

1. Clones the harness at `LISTS_HARNESS_COMMIT` and fetches `LOADTEST_DISPATCH_COMMIT` for the server and corpus seed.

2. Sets up PostgreSQL 18, starts the stack and seeds `--corpus dispatch-seed`.
   Dispatch's `GOMAXPROCS` equals the container's CPU limit.
   `LISTS_CORPUS_DUMP_OUT=1` saves the corpus at `$LISTS_BUCKET/$LISTS_RUN/corpus-dump`; `LISTS_CORPUS_DUMP_IN` restores a saved dump instead.
   Set only one of them.
   The runner supplies its dump path to the corpus seed alone, not to later step preparation, and ignores inherited `LOADTEST_CORPUS_DUMP_IN` and `LOADTEST_CORPUS_DUMP_OUT`.
   `LISTS_CORPUS_BOOT_SECONDS` sets each long start's health wait, from 1 to 86,400 s, default 10,800 s.

3. Starts the roster front, checks its 22,890-session answer and points Dispatch's `ENVOY_URL` at it.

4. Runs `run-step.sh lists --probe` with `routes-INFRA-7293.txt`: 297.4 requests/s, 20.6 writes/s, 1,000 registered sessions, a 5-minute warm-up and a 30-minute window.
   The normal quiet-box gate stays in force unless the run sets `LOADTEST_MAX_BUSY_BEFORE` or `LOADTEST_QUIET_WAIT` (Environment, above).

5. Reads the stored roster from `route_roster` to check its size and that its answer was sent since the window began, then judges the window's access log with the step's `summary.json`.
   Wire bytes do not prove roster size because the client accepts gzip.

Read `$LISTS_BUCKET/$LISTS_RUN/report.md` for the per-route verdict, latency percentiles, offered and completed counts, refusals, lock waits and WAL fsyncs.
The Job also prints this report to its log.
A Dispatch that takes no `after` on `GET /api/v2/agents` refuses the mix's middle and terminal reads with 400; those refusals fail the route and are not latency measurements.

The runner uploads `run.txt`, setup and seed logs, `seed.meta.json`, `TABLES.md`, `summary.json`, `meta.json`, `run.log`, `dispatch.log.gz` and `report.md` as they become available.
Disk and database samples are in `disk.txt`, `pg_test_fsync.txt`, `notify-lock.tsv` and `wal-io.tsv`.
It exits 0 when every route passes, 3 when a route fails, and 4 for a harness or collection failure.
The manifest ends the Job on 3 or 4 rather than retrying.
A step set aside exits 4; its report judges the access log for the record, not as a valid load result.
On a harness failure, the runner stops the stack and uploads the logs collected so far as `logs.tgz`, including the step's logs.
It separately uploads any completed corpus dump that this runner made and has not already copied.

Before archiving logs, the runner stops the stack so the archives include the listener's final buffered output.
`stack-logs.tgz` holds `root/logs` and `root/pg/log`; `pg-log.tgz` holds the PostgreSQL log.
`collection.txt` records the route verdict's exit status, stop time, script and archive SHA-256 digests, and archive members.
A collection failure exits 4 even when the routes passed.

From `packages/envoy`, run `bash loadtest/job/lists-run.test.sh` to test the quiet-box gate, verdict handling and stopped-log collection without a cluster.
`--parts` lists the cases; a case name runs it alone.

The manifest requests 12 CPUs, 32 GiB memory and 10 GiB ephemeral storage, with equal limits and `theorem.dev/cpu-qos: "guaranteed"`.
It uses an on-demand node without gVisor, a 150 GiB scratch claim and a 4 GiB memory-backed `/dev/shm` for PostgreSQL's parallel work.
The Job and pod deadlines are 24 hours.
These sizes are estimates; allow room for the database template and its clone, source trees, Go caches, corpus dumps and logs.

Fill all ten placeholders before submitting.
The harness commit can differ from the Dispatch commit, so use the same harness to compare a server base and head.
Supply the deployment's image by digest and its output bucket:

```bash
cd packages/envoy/loadtest/job
head=<the pushed head, 40 hex> dispatch=<the head's merge base with main, 40 hex> run=base-1
image=<the worker image the issue pod runs, by digest> bucket=gs://<build bucket>/out/infra-7293
dump_in= dump_out=
boot=10800
id=${OMP_SESSION_ID:-${DISPATCH_SESSION_ID:-$PI_SESSION_ID}} title='INFRA-7293 c-limits'
t=$(<lists-job.yaml)
t=${t//'${OMP_SESSION_ID}'/"$id"}; t=${t//'${OMP_SESSION_TITLE}'/"${title//"'"/"''"}"}
t=${t//'${LISTS_HARNESS_COMMIT}'/"$head"}; t=${t//'${LISTS_DISPATCH_COMMIT}'/"$dispatch"}; t=${t//'${LISTS_RUN}'/"$run"}
t=${t//'${LISTS_IMAGE}'/"$image"}; t=${t//'${LISTS_BUCKET}'/"$bucket"}
t=${t//'${LISTS_CORPUS_DUMP_IN}'/"$dump_in"}; t=${t//'${LISTS_CORPUS_DUMP_OUT}'/"$dump_out"}
t=${t//'${LISTS_CORPUS_BOOT_SECONDS}'/"$boot"}
printf '%s\n' "$t" >"$TMPDIR/lists-$run.yaml"
KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create --dry-run=server -f "$TMPDIR/lists-$run.yaml" -o jsonpath='{.spec.managedBy}'
KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create -f "$TMPDIR/lists-$run.yaml"
```

Create only after the dry run prints `kueue.x-k8s.io/multikueue`, and follow the Job as the
deployment's heavy-work page says.

## The issue list's checks in a Job

[INFRA-7548](dispatch://INFRA-7548)'s heavy checks run in a Kubernetes Job on the build cluster,
never in an issue pod: `job/issue-list-job.yaml` clones the public repository at
`ISSUE_LIST_COMMIT`, the branch's pushed head, and runs that tree's `job/issue-list-run.sh` in one
mode, which the script's header describes in full:

- `load`, c-limits, at the base and at the head (`ISSUE_LIST_SIDE`: `base` or `head`, the commit
  Dispatch is built at): `stack.sh setup` with `LOADTEST_DISPATCH_COMMIT` at that commit,
  `LOADTEST_PG_BINDIR` at the image's PostgreSQL 18 and Dispatch's `GOMAXPROCS` at the
  container's CPU limit, `start`, and `seed --corpus issue-lists`.
  Before the load, on a clone of
  the template that Dispatch serves, it sends one request of each form of `routes-INFRA-7548.txt`,
  one at a time, as `loadgen issue-list-forms -mix <file> [-issue-list-corpus <path>]` prints it:
  one JSON line a form, with its rate, its path rendered over the seeded corpus by the load client's
  own code (the corpus's values, the `changed_after` line's seed cursor), its identity
  (`person:<login>` for a line of one person), its encoding, its trees header and whether it is a
  form of the priority page; the step's `--requests` is the sum of those rates, which the mix's
  header must name. It reads the statements each form sent from the stack Postgres's own log (for
  that phase alone `log_min_duration_statement = 0` and `log_parameter_max_length = -1`, with a `jsonlog` destination), the bytes the
  log gained between its files' sizes before the request and 2 s after the answer: the reads
  (`select`, `with` with no `insert`, `update` or `delete` in it, `declare` or `fetch`, after
  leading whitespace and comments) that name `issues` or fetch, less each whose text, without its
  parameters, a request-free window of 10 s before the forms read (Dispatch's own loops), each text
  with its parameters once. It runs each under `EXPLAIN (ANALYZE, BUFFERS)` with its parameters,
  once on a custom plan and once on a generic one, at the `work_mem` the read's transaction set
  where the log holds its `set_config` of `work_mem` (a plain `/api/v2` read's), in a transaction it rolls back (`explain.md`; a
  refused form records 0 listing statements). Then `run-step.sh issue-lists --probe` with
  the mix at `--requests 10.98`, 1,000 sessions, writes at 20.6 a second (ten times production's
  ~177,700 a day), a 5-minute warm-up, a 30-minute window and `LOADTEST_MAX_BUSY_BEFORE=1`; then
  `loadgen accesslog -judge` over the window with the step's `summary.json` and `samples.json`,
  and `-expect-head` on the head side, into `report.md`, which names both commits, the runtime
  (`go version` of Dispatch's server and of `loadgen`, and `uname -sr`), the PostgreSQL version and
  its extensions, and the container's CPU and memory at the step's start and end. It also writes to
  the bucket the request lines `TestTheAccessLogJudgeGroupsByFormAndSizeClass`
  reads from `testdata/accesslog/`, each host, address and peer made a placeholder: at the base
  the first 20 lines of the priority page's forms, `issue-list-base-advances.txt`; at the head, of
  the forms' lines, the first 5 with each of `first_byte_ms`, `stream_end`, `status=499` and
  `query_keys`, `issue-list-stack.txt`. The base side alone fetches the base commit.
  Its Job runs on the compute class `build-nosandbox` with its scratch on a disk-backed emptyDir of
  the node's local SSD, since each event write's commit holds PostgreSQL's NOTIFY commit lock
  through its WAL flush, so the disk's flush time sets every writer's, and production's Cloud SQL
  runs on SSD persistent disk. After `stack.sh setup`, `disk.txt` names the data directory's device
  and `pg_test_fsync.txt` holds `pg_test_fsync` on it; a device other than an md array fails the
  run. Through the step, `notify-lock.tsv` samples each second every backend that holds or waits for
  that lock with its wait event, and `wal-io.tsv` the WAL rows of `pg_stat_io` every 15 s
  (`stack.sh` sets `track_wal_io_timing = on`); `report.md`'s last section counts both over the
  window beside the disk.
- `heap-only`, c-heap-only, at the base and at the head (`ISSUE_LIST_SIDE`, as for `load`):
  `load`'s setup, seed and step, with the same mix, sessions, writes and warm-up,
  a 10-minute window (`ISSUE_LIST_DURATION` overrides it),
  no `EXPLAIN` of the forms and no judge,
  and `LOADTEST_STATS_SNAPSHOT=1`,
  with which `run-step.sh` runs `vacuum (analyze)` after its reset and the probe and writes `stats-before.json`,
  and writes `stats-after.json` once the load is over and Dispatch has stopped:
  `pg_stat_user_tables` (with `autovacuum_count`, `autoanalyze_count`, `total_autovacuum_time` and
  `total_autoanalyze_time`) and `pg_relation_size` of `issues` and of `issue_last_event`,
  `pg_stat_user_indexes` of each of their indexes with its `pg_get_indexdef`, `pg_stat_wal` and `pg_current_wal_lsn()`,
  with nulls for a table the build has not, as the base has no `issue_last_event`.
  Where the image's PostgreSQL has `pg_walinspect`, the step creates it in the database before the first snapshot,
  holds the WAL from the first snapshot to the second with a physical replication slot,
  so that no checkpoint recycles it, and writes `stats-wal.json`,
  the two snapshots' LSNs and `pg_get_wal_stats`' counts between them by resource manager and by record type, workload and background writes alike, then drops the slot
  (`step.tgz` carries the three files).

  - Then the kinds phase, which tells the kinds of write apart:
    `stack.sh start-dispatch` starts Dispatch again, which the step stopped, on the step's database as the load left it,
    with no clone of the seeded template, whose rows a new boot would state again
    (at 37796d38 a reset's boot updated each of the corpus's 17,502 issues for its task progress, about 1,000 WAL records a second for over a minute),
    and with no load each kind of write runs alone, `ISSUE_LIST_KIND_WRITES` times (default 200), one kind after another,
    through Dispatch's HTTP API with `person-0`'s identity header, as the mix's writes by a person send it,
    on issues of the corpus's largest project:
    `append`, a comment on an issue (an event append and its update of `issues`);
    `create`, an issue;
    `status`, an open issue's status back and forth between `todo` and `backlog`;
    and `rank`, an issue's rank after and then before another's, the move the web app's board sends.
    Without `pg_walinspect` it first turns autovacuum off on `issues` and on `issue_last_event` (where the build has it),
    so that no autovacuum or analyze writes in the whole records the report gives for each kind.
    Then the quiet gate: it takes a reading every 10 s
    and goes on once no row of `issues`, of `issue_last_event` (where the build has it) or of `events`
    is inserted, updated or deleted over a 30 s span (`n_tup_ins`, `n_tup_upd` and `n_tup_del` of `pg_stat_user_tables`),
    for at most 10 minutes, past which the run fails (exit 4), naming the counts that moved.
    It waits on those rows and not on the cluster's WAL rate, which Dispatch's background work after the load keeps above 100 records a second;
    the gate's last span and the quiet window report that rate beside the rows.
    Then it reads `pg_stat_wal` (`wal_records`, `wal_fpi`, `wal_bytes`), `pg_current_wal_lsn()`,
    the autovacuum and autoanalyze runs of `issues` and of `issue_last_event`,
    the rows each of them inserted, updated, HOT-updated and deleted (`n_tup_ins`, `n_tup_upd`, `n_tup_hot_upd`, `n_tup_del` of `pg_stat_user_tables`)
    and the rows inserted, updated and deleted in `events`,
    around a quiet window of 60 s with no request (Dispatch's own loops),
    and around each kind, just before its first write and 12 s after its last,
    once every backend has reported its counts (within 10 s of going idle),
    and then every 5 s until two readings in a row hold the same row counts,
    for at most 60 s, past which the run fails (exit 4), naming the counts that moved;
    c-heap-only reads the counts at least 10 s after the kind's driver stops and again, and takes them only where the two readings are equal.
    Each kind reports its exact LSN range and its operation count.
    A kind's records, full-page images and bytes for each operation are raw,
    and corrected: less the quiet window's rate over the kind's span, divided by its operations;
    each kind reports the quiet window's WAL records a second beside them.
    With `pg_walinspect`, a physical replication slot keeps the phase's WAL until it has been read:
    `pg_get_wal_stats` reads the records of the quiet window and of each kind by resource manager and by record type,
    and `pg_get_wal_block_info` by relation and record type.
    That function gives a row for each block a record holds, so a relation's records of a type are their distinct `start_lsn`:
    a record on two blocks of a relation counts once, a record on two relations counts on each,
    and a record with no block (a commit) is on none, which the record-type counts alone hold.
    A relation is its tablespace, database and relfilenode, resolved (`pg_filenode_relation`) in the measured database
    while it still has the relation, and only for that database or the shared catalogs;
    a relation of another database, or one the database no longer has, keeps those three numbers and no name.
    The autovacuum and autoanalyze counts and time of `issues` and of `issue_last_event` are read before each kind
    and after it, once its requests have stopped and the flush pause has passed.
    No resource manager, record type or relation names the operation or the process that wrote a record:
    each range holds any background write in it too, of any database.
    A write not answered 2xx fails the run, naming its kind.

  From the snapshots, the step's `dispatch.log` and the kinds phase it writes `heap-only.json` and, as tables, `heap-only.md`:
  the run, the side, the commits, the PostgreSQL version, the container's CPUs and kernel,
  the write requests (`POST`, `PUT`, `PATCH` and `DELETE`) and the read requests
  of the access log's request lines between the two snapshots,
  the mixed window's exact LSN range, its WAL bytes (the LSN difference) and records, each per write request too, its full-page images,
  and all its records by resource manager and by record type, workload and background writes alike (null without `pg_walinspect`),
  for each table its updates, its heap-only (HOT) updates and their share, its measured autovacuum and autoanalyze runs and their time,
  and its heap's, its indexes' and each index's size at both snapshots and each index's definition,
  and `kinds`, the kinds phase's object (`kinds.json`: the quiet gate, whether `pg_walinspect` read the phase,
  the tables it turned autovacuum off on, the quiet window, and each kind's request, issues, operations, answers, span, LSN range and WAL,
  with the records by resource manager, by record type and by relation and record type (`by_relation`, null without `pg_walinspect`),
  the measured autovacuum and autoanalyze counts and time of `issues` and of `issue_last_event`,
  the rows inserted, updated and HOT-updated in `issues` (`issues_inserts`, `issues_updates`, `issues_hot_updates`)
  and in `issue_last_event` (`issue_last_event_rows`, null for a build without it) and inserted in `events` (`events_inserts`),
  the row counts of the kind's last two readings with the seconds since its driver stopped (`row_readings`),
  and for the append phase the updates and HOT updates of `issues` per append in its range).
  It passes once both files are in the bucket; `heap-only-judge`, below, gives the check's verdict.
- `v2-explain`, R7's measurement of the `/api/v2` list at ten times the data,
  before c-v2-tenfold's run, at the base or at the head (`ISSUE_LIST_SIDE`, as for `load`):
  `load`'s setup, with `routes-INFRA-7548-v2-tenfold.txt`, every `/api/v2` form that c-v2-tenfold names
  (The INFRA-7548 mix, below),
  and `seed --corpus issue-lists` with `LOADTEST_ISSUE_LIST_PROFILE=tenfold`,
  which `stack.sh` hands `loadgen seed-issue-lists` as `-profile tenfold`
  (`issuelistseed.Tenfold`: 163,710 issues, the largest project of 75,580, its walk reader `person-11`,
  a restricted member on that project's access list alone, with the restricted reader
  and the private project, The issue list's corpus, above);
  and after it `routes-INFRA-7548-v2-priority-gate.txt`, the query-plan gate's priority forms:
  `GET /api/v2/issues` and the largest project's route, each with `priority=none`,
  with every priority level (`priority=0`, `1`, `2`, `3` and `none`), with the four levels without `none`
  (`priority=0`, `1`, `2` and `3`), with `priority=3` and with `advances=none`,
  as the v2 mix's three readers (`person-10` on its own project's route) and as the walk reader,
  whom the seeded template must hold as the corpus names it (`walk-reader.txt`),
  and each with the Board's filters, `q=Cursor`, `q` of a key that no other key or title holds (`P01-75580`),
  a `q` no issue matches (`Zqxv`), `roots=true`, `open_asks=true`,
  `unread=true`, `claim=takeable` and `claim=unclaimed`, as the v2 mix's three readers,
  under names of their own (`v2-board-q`, `v2-project-restricted-board-unread` and the rest);
  a form both mixes name is the same line in each and is read once.
  Then `load`'s `EXPLAIN` of the forms of both mixes, each form at its first page and at its last:
  the last page is a form of its own, `<form>-last`, with its own User-Agent,
  at `offset=` the last multiple of the page's limit below the first page's `total`,
  or, where the `total` is null (`changed_after`), at `changed_after=` the first page's `changed_through`
  while it says `changed_complete: false`; a form whose first page is its last has no last page.
  It writes `explain-v2.md` and `explain-v2.json`:
  for each form and page its path, status, bytes and server time
  (`elapsed_ms`, `db_ms` and `db_calls` of its line in Dispatch's log);
  for each of its statements, on the custom plan and on the generic one,
  the execution and planning time, the shared hit and read buffers and the rows;
  each top-level term's share of the execution time:
  each CTE, `InitPlan` and `SubPlan` that hangs off the main plan's tree, and the main plan,
  each the actual total time of its node times its loops, as a percentage of the execution time;
  each hash node of the plan (`Hash`, `HashAggregate` and a hashed `SubPlan`, its `InitPlan`s and `SubPlan`s included)
  with its buckets and batches, now and as planned, its peak memory and disk use in kB, its rows and loops,
  as `EXPLAIN ANALYZE` gives them (it gives no memory of a hashed `SubPlan`), from which `work_mem` is sized,
  in a table of its own, the largest peak memory first;
  the file of each statement's whole JSON plan (`plan_file`), in `explain.tgz`;
  and each read of the gate's forms, its server time by reader beside the gate's bound,
  300 ms of server time at rest.
  After the pass's requests, with the statement log off, each page of a gate form is read again on the same server
  as its reader: one warm-up read, reported and not judged, then three reads one at a time,
  each with the User-Agent `loadgen-issue-list/<form>~<n>` (`0` the warm-up),
  and the gate judges the median of the three reads' server times;
  a median over 235 ms is named apart, since under the ten-times load a read's p95 ran 1.22 to 1.28 times its median at rest.
  A node's time holds the time of every node below it,
  and PostgreSQL runs a CTE's plan where its `CTE Scan` first reads it,
  so a CTE's time is also inside the time of the term that scans it:
  each share is of the whole execution, and the shares do not add up to 100.
  No step: it passes once both files are in the bucket, every statement ran under `EXPLAIN`,
  and every read of the gate's forms answered 200 on each of its three reads with their median within the bound,
  each form's first page read;
  such a read over the bound or not answered 200 fails the run (exit 3).
  The base side builds the base commit's Dispatch with this tree's harness, seed and `loadgen`, as `load`'s does.
- `v2-tenfold`, c-v2-tenfold, R7's run of the `/api/v2` list at ten times the data,
  at the base or at the head (`ISSUE_LIST_SIDE`, as for `load`):
  `v2-explain`'s setup and seed with `routes-INFRA-7548-v2-tenfold.txt` over `Tenfold`'s corpus, no `EXPLAIN`,
  and `load`'s step, its sessions and writes, the mix's rates summing to 102 requests a second, each form at 1 a second while it runs (the plain forms too, as the mix's header says):
  the plain, `ancestor=`, `changed_after=` and `key=` forms throughout, and every other form in one of three groups of 30 (The INFRA-7548 mix, above),
  one group after another, each for 35 minutes, its first 5 a warm-up (`run-step.sh --group-warmup`, `ISSUE_LIST_WARMUP`; the step's 5-minute warm-up is group 1's) and its last 30 its judged minutes,
  so 42 requests a second at a time and 105 minutes of load;
  the window, from group 1's judged start to group 3's judged end, is 100 minutes (`ISSUE_LIST_DURATION`), and the step records no request of a warm-up;
  each form paging through its own value set's whole answer at `limit=250` in order,
  by offset and the `changed_after` forms by `changed_through` (The INFRA-7548 mix, above),
  every form with a person's token, as the reader who sees every project but the private one,
  but the pinned forms, as `person-0`, who owns every project,
  the `changed_after`, `priority` and `advances` forms twice more, as `person-7`, who sees every project,
  and as the restricted reader, `person-10`, who sees one small project alone,
  and the `priority` and `advances` forms as the walk reader, `person-11`,
  who sees the largest project alone.
  The priority and advances value cycles share each form's rate rather than adding requests;
  their independent pagers and offset strides are described under The INFRA-7548 mix.
  The step's `--before-window` script, `job/v2-tenfold-start-state.sh`, makes the start state of `issues`
  after the step's reset and before its probe and warm-up (the script's header, `v2-start-state`):
  updates that change no value, read right after them (the reading `after the updates`),
  before any autovacuum, and each build's own settings of `issues` back.
  With `ISSUE_LIST_V2_START_STATE=skip` the script makes no update and refuses nothing:
  it takes the reading alone at that moment, named `start state skipped`, and `report.md` and `v2-tenfold.json` say the start state was skipped.
  The base side alone may skip it: the render and the Job refuse `skip` at `ISSUE_LIST_SIDE=head`, whose run judges the start state and its recovery.
  Beside the step, a reader in the background takes two readings, at the window's start and at its end,
  as common.sh's `wait_for_window` gives them (Acting at a moment of the window, above):
  the share of the heap pages of `issues` that are all-visible, `relallvisible` over `relpages` of `pg_class`,
  each read just after an `analyze (skip_locked)` of `issues`, asked again every 2 s while an autovacuum holds the table
  (so that a reading never cancels an autovacuum), with its `autovacuum_count` of `pg_stat_user_tables`
  and the tries its analyze took (`tries`)
  (`visibility/readings.jsonl`, after the start state's reading).
  Then `loadgen accesslog -judge -v2-forms -visibility <those readings> -group-warmup 5m` over the window with the step's `summary.json` and `samples.json`,
  and `-expect-head` on the head side (The access-log report, above):
  for each `/api/v2` route, filter and form, its offered and completed counts,
  the p50, p95 and p99 of its server time and of its `db_ms`, and its 5xx count,
  over the time it is judged and over that time's last 5 minutes alone, each judged on the read limits over both:
  each route, filter and throughout form over the three groups' judged minutes together and the window's last 5 minutes,
  and each form of a group over its group's 30 judged minutes and their last 5 minutes, in a table of the group's own,
  no line of a warm-up counting on any row;
  each form's pages, last pages and pager faults over the time it is judged from `summary.json`,
  and each cycled value set's counts, pages, last-page offset and offset-quarter p95,
  each value set judged on the read limits over its form's judged minutes alone, its last 5 minutes a reading;
  an incomplete original-value pass or an added value set that missed its first or last page fails;
  and the three readings with the autovacuum runs on `issues` between them,
  the visibility recovery judged as a verdict of its own beside the read limits:
  at least 50% of the heap pages of `issues` not all-visible at the reading after the updates,
  at least one autovacuum of `issues` from that reading to the window's start,
  and at least 90% of its heap pages all-visible at the window's start.
  The judge refuses the readings, giving no verdict, where the window-start reading's analyze took more than one try,
  so that it waited for an autovacuum, or where that reading gives no tries.
  No manual vacuum follows the reading after the updates, and a skipped start state's recovery is not judged.
  Then the totals after the window:
  `stack.sh start-dispatch` starts Dispatch again, which the step stopped, on the step's database as the window's writes left it,
  with no write, so the totals read the rows the window's writes left and no total moves while it is read;
  NATS and the listener keep running, with the sessions the window's load registered.
  It reads the listener's roster, the sessions it lists live or unresponsive and the roles they hold,
  as Dispatch judges a route by them,
  and psql runs `routes-INFRA-7548-v2-tenfold.counts.sql`, its variables from the corpus and from that roster,
  which counts each form as its own reader and whose `route_status=no_holder` count takes the roster;
  the run fails on its checks of the readers (a private project other than the seed's,
  a token's person who is not a full member or is on a private project's list,
  `person-0` or `person-7` not seeing every project, `person-10` not a restricted member who reads one project,
  `person-11` not a restricted member who reads the largest project alone),
  and on a roster that moved between its read before the `route_status` forms' pages, which are read first, and its read after them.
  Each form and each value set is read one request at a time as the load client sends it, as its own reader:
  by offset at up to 20 pages spread evenly over the pages of its count, the first and the last among them,
  and a `changed_after` form along its whole chain from the corpus's cursor;
  and then the first page past its end, by offset at the first multiple of the limit at or past its count,
  and of a `changed_after` form from its chain's last `changed_through`;
  each page's `total` must equal its form's count, null for `changed_after`, and a form that did not read the page past its end fails,
  which `loadgen issue-list-totals -forms <the forms> -pages <the pages read> -json <totals.json>` judges,
  printing the totals' table (`TestTheV2TotalsCompareEachPagesTotalWithItsFormsCount` holds it to that rule).
  It writes `report.md`: the issues of the seeded template every reset clones, read by `select count(*)`,
  with the corpus's and the stack's own seed's among them (164,710 at `Tenfold`: the corpus's 163,710 and the seed's 1,000),
  the judge's report and then the totals' table;
  and `v2-tenfold.json`: the run, the commits, the corpus, the database's issues (`database_issues`), the window, the all-visible readings,
  the judge's command, rows and verdict (each row over the time it is judged and that time's last 5 minutes), its rows by group (`judge.groups`: each group's number, judged span, forms and value sets),
  and each form's count, pages, each page's verdict, and totals,
  beside `totals-pages.jsonl`, `totals-counts.tsv` and the totals' `totals-dispatch.log`.
  It passes only when every row meets the read limits over its own two spans, each form's own value set completed its ordered pass,
  each added value set read its first and last pages, the visibility of `issues` recovered
  (where the start state made its updates) and every page's `total` is its value set's count;
  the last line of a failed run names each verdict that failed, from the judge's error.
  Its three load negative controls run the same Job at `ISSUE_LIST_SIDE=base`,
  whose `load_setup` builds the base commit's Dispatch with the head's harness, as `load`'s base side does.
  With `ISSUE_LIST_BASE_COMMIT=aefc0ed54a9338aef5fd6de168e4e93dbca59c5d`, the head of #6938 when R7 was written,
  whose page statement gathers, sorts and counts the whole filtered list in one statement,
  and `ISSUE_LIST_V2_START_STATE=skip`, since that build's step refused the start state,
  the run must fail `GET /api/v2/issues`'s plain form on the read limits.
  With `ISSUE_LIST_BASE_COMMIT` a scratch commit of the head with `job/v2-tenfold-count-cap.patch` applied
  (`git apply`, pushed and never merged), whose `total` counts at most 1,000 issues,
  the totals must differ on each form whose count is above 1,000.
  With `ISSUE_LIST_BASE_COMMIT` a scratch commit of the head without the migration that sets
  the autovacuum settings of `issues` (pushed and never merged), no autovacuum completes before the window
  and at least 50% of its pages remain not all-visible, so the judge fails its visibility recovery and the run fails on it;
  `report.md` gives its three readings, its autovacuum counts and the plain list's latency percentiles beside the head's.
  This control need not fail latency; the head keeps every latency limit.
  Its Job, `disk.txt`, `pg_test_fsync.txt`, the two samplers and the report's last section are
  `load`'s.
- `v1-tenfold`, c-v1-tenfold, the `/api/v1` list at ten times the data, in three parts.
  `ISSUE_LIST_V1_PART=1`, `2` or `3` runs one part alone, so that three Jobs can run beside each other; without it one Job runs the three in turn.
  Part 1 is the load, at the base or at the head (`ISSUE_LIST_SIDE`, as for `load`):
  `v2-tenfold`'s seed, whose template `loadgen seed-finish` vacuums and analyzes, so every clone has its statistics,
  Dispatch's shared pool set to 51 connections (`DISPATCH_POOL_SIZE_SHARED`),
  and `load`'s step with `routes-INFRA-7548-v1-tenfold.txt` (The INFRA-7548 mix, above), its sessions, writes, warm-up and 30-minute window.
  After the step, psql runs `routes-INFRA-7548-v1-tenfold.counts.sql` on the seeded template and on the step's database,
  with the listener's roster as `v2-tenfold` reads it.
  The run fails (exit 4) where the two differ, since the step's writes change no list's count,
  or where a `check:` row is not 0.
  Then `loadgen accesslog -v1-forms` judges the window (The access-log report, above) into `report.md`.
  Its negative control is `ISSUE_LIST_SIDE=base`, which runs part 1 alone:
  at a build whose lists of all issues and of the largest project end as 500, rules 3 and 4 fail and name them.
  That build's own statements can take the processors that the generator needs.
  So this side's step is judged even where it was set aside, and `report.md` says so before its rows; where every rule then holds, the run fails (exit 4).
  Part 2 runs `TestEachV1ListEndsWholeWithNoStatistics` (`cmd/dispatch`) over a server built at the head and writes `no-statistics.md`.
  Part 3 runs `TestNoV1ListTakesMoreDatabaseTimeThanTheBase` over servers built at the head and at `ISSUE_LIST_BASE_COMMIT` and writes `pairs.md`.
  Each of its servers reaches PostgreSQL through a latency proxy of its own (`loadgen proxy -rtt 1ms`), and `pairs.md` gives the round trips of each list beside its times.
  Both use the Job's own PostgreSQL 18, as `check-stream` starts it, and seed their own corpora.
  A part that fails does not keep the later ones from running, and the last line names each that failed.
  `ISSUE_LIST_PROFILE=tenth`, given to `render`, seeds part 1 at a tenth of production's size, to try the harness: the `check:` rows of the values `Tenfold` holds are then not judged.
  The rule of the load fails at that size: the mix sends each list as often as its full size asks, and the judge wants a list of up to 5,000 issues every 10 s.
- `check-stream`, c-stream: the `internal/dispatch/api/tests/issues` test binary built at `ISSUE_LIST_COMMIT`,
  run against the Job's own PostgreSQL 18
  (an `initdb` of its own, with pgvector,
  collating under `en_US.UTF-8` with the libc provider as CI's Postgres does,
  from a locale `localedef` compiles into the work directory, which `LOCPATH` names to `initdb` and the server,
  since the image has none and the priority-list harness tests read the order the database sorts in;
  started with the settings of CI's Postgres services:
  `bash .github/scripts/postgres-service-settings.sh --command` given to `pg_ctl -o`,
  which `testpg.txt` records beside each setting the server read from its command line
  and the database's `datcollate`, `datctype` and `datlocprovider`)
  with `DISPATCH_ISSUE_LIST_SCALE_TESTS=1`, without which the five scale
  tests skip: the eleven stream tests in one run, the heap test in a run of
  its own, and the four priority-list harness tests in a third.
  Then the stream's block on the
  7,558-issue listing: for each fixed block of 250, 500 and 1,000 rows, the same binary runs the
  first-row test and the heap test again, each in a run of its own, with
  `DISPATCH_ISSUE_STREAM_TEST_BLOCK` at that block, which those two tests give their server through
  `setIssueStreamBlockSize`; beside them, the tree's default (up to `defaultIssueStreamBlockCap` keys
  in the first fetch; a list of more has a first block of `defaultIssueStreamBlockSize` rows and up to
  `defaultIssueStreamBlockCap` in each next one) is read from the
  head's own runs. Its report names the fixed block the plan's rule takes, the smallest whose
  `db_ms` is within 5% of the largest block's.

- `v1-same`, c-v1-same: both source revisions are exported into isolated evidence build trees.
  `job/v1-evidence-build.sh` injects identical clock-input wiring in `routes.mountOn`,
  immediately before it calls `mount`, after `api.NewDeps` has built the listener client.
  It uses `clocktest.WithNow(clock.Real(), fixedNow)` at the UTC instant `v1CompareNow`.
  Only `Now()` is fixed: listener time, duration timers, context/connection deadlines and PostgreSQL limits stay real.
  These are evidence builds, not untouched release binaries; the deployed server gains no clock setting.

  `DISPATCH_HEAD_SERVER` and `DISPATCH_BASE_SERVER` name these binaries.
  `DISPATCH_LATER_SERVER` names a third head build at the fixed instant plus 1 ns.
  Before the full corpora, `TestTheV1RawByteComparisonRejectsAOneNanosecondClockChange` runs on AccessTree.
  Its real HTTP responses must give a known omitted gone holder null `last_seen` and exact fixed `takeable_at`.
  It checks the title-mutation control, rejects the one-sided timestamp change and restores equal clock inputs.
  These clock requirements apply only to the issue-list proof.
  `TestTheSharedV1ReadsAnswerTheBaseBytes` keeps its ordinary local head build, writes and real-time cut;
  its only proof input is `DISPATCH_BASE_SERVER`, naming an ordinary base build with `-tags testhooks`.

  The full comparison retains trees/no-trees, identity/gzip, present/cut, filters, roster partitions and refused rows.
  Decoded bodies are compared without rewriting any byte.
  `ISSUE_LIST_V1_CORPUS` chooses `production` (default) or `access-tree`.
  `ISSUE_LIST_V1_SCALE=1` adds 7,558- and 75,580-issue corpora.
  Logs separate projects, named cases and raw-identical bodies; Production has 25 projects.
  `v1-evidence.tgz` records source SHAs, exports, the complete overlay, changed paths, build commands and executable digests.
  `v1-same.txt` gives clock inputs and digests; `v1-small.test.log` and `v1-same.test.log` hold results.
  The Job stops if the small proof fails; full tests use a 3 h 20 min timeout unless `ISSUE_LIST_TEST_TIMEOUT` is set.
  A failed comparison exits 3; startup without a selected-test verdict exits 4.
  A nonzero test process exit never passes, even when the selected tests reported passes.
  CI sets no evidence paths, so these opt-in proofs skip there.
  `ISSUE_LIST_CAPTURE_DIR` has `TestTheV2IssueFiltersAnswerOnABuiltServer` record its `changed_after` pages for the client's `testdata/changedafter` fixtures.

- Reproduce the v1 byte comparison on the build route, from the repository root, with `base` and `head` at the source SHAs
  and `DISPATCH_TEST_DATABASE_URL` at an isolated test database.
  `base` must be `legion-envoy-v51.5.9` or later, because an earlier release reads tables that `head`'s migrations drop:

  ```sh
  b=$(mktemp -d) && h=$(mktemp -d) && e=$(mktemp -d)
  git archive "$base" packages/envoy | tar -x -C "$b"
  git archive "$head" packages/envoy | tar -x -C "$h"
  now=$(sed -nE 's/^const v1CompareNow = "([^"]+)"$/\1/p' packages/envoy/cmd/dispatch/issue_list_v1_compare_test.go)
  bash packages/envoy/loadtest/job/v1-evidence-build.sh "$b" "$base" "$now" "$e/base" "$b/envoy-dispatch"
  bash packages/envoy/loadtest/job/v1-evidence-build.sh "$h" "$head" "$now" "$e/head" "$h/envoy-dispatch" "$h/envoy-dispatch-plus-1ns"
  export DISPATCH_HEAD_SERVER="$h/envoy-dispatch" DISPATCH_BASE_SERVER="$b/envoy-dispatch"
  export DISPATCH_LATER_SERVER="$h/envoy-dispatch-plus-1ns"
  GOWORK=off go -C packages/envoy test -tags testhooks -count=1 -v -run '^TestTheV1RawByteComparisonRejectsAOneNanosecondClockChange$' ./cmd/dispatch/ &&
    ISSUE_LIST_V1_CORPUS=production ISSUE_LIST_V1_SCALE=1 GOWORK=off go -C packages/envoy test -tags testhooks -count=1 -v -timeout 3h20m \
      -run '^(TestEveryChangedV1IssueListFormAnswersTheBaseBytes|TestTheV1CompareMatrixCoversEveryIssueListQueryKey)$' ./cmd/dispatch/
  ```

- `lint-counts`, c-quality's counts: golangci-lint at the quality adapter's pin, with the base's
  `.golangci.yml`, over `./internal/dispatch/...` and `./cmd/dispatch/...` at the base and at the
  head, each count by linter, and each head finding that the base has fewer of; with
  `ISSUE_LIST_QUALITY_REPORT=1`, `tools/quality`'s report of the two commits too.
- `scale-tests`, the issue list's scale tests: the test binaries of
  `internal/dispatch/api/tests/issues`, `internal/dispatch/store/storetest/issuelistseed` and `loadtest`, built at
  `ISSUE_LIST_COMMIT`, each run once against the Job's own PostgreSQL 18, as `check-stream`'s, with
  `DISPATCH_ISSUE_LIST_SCALE_TESTS=1`: the tests that `internal/dispatch/api/tests/issues` names under its
  `test_membership/issue_list_scale/`, which read Production's corpus, and the seed's and the load client's tests of
  Production's and `Scale(7558)`'s corpora. Each has a smaller sibling, on AccessTree's corpus
  or, for the load client's, on Tenth's, Production's shape at a tenth of its size.
  `scale-tests.md` gives each verdict, and the run passes only when each test passes.
- `render MODE` is the submitter's: it prints the Job of that mode and touches no cluster. `help`
  prints the script's header.
- `heap-only-judge RUN RUN RUN RUN` is the submitter's too, after four `heap-only` runs:
  two at the base, then two at the head, four different runs, each a run's name under `ISSUE_LIST_BUCKET`,
  whose `heap-only.json` it reads with `gcloud storage cat`.
  It prints the four runs' tables and c-heap-only's verdict term by term, for each head run on its own:
  (a) its HOT share of `issues` updates at least the lower base share less 0.02 percentage point
  (six base runs spanned 0.0115 point, and the widest of their 225 pairings needs 0.0084);
  (b) the heap of `issues` and each index of `issues` that the base has at its first snapshot
  at most the larger base value plus the larger of the two base runs' difference of it and one 8 KiB page (8,192 bytes),
  its line giving the base values, which allowance it took and each head run's value
  (a head run that lacks such an index fails (c), and (b) does not judge that index in it);
  (c) its indexes of `issues` the base's and `issues_list_order`, `issues_project_list_order`, `issues_claimed` and `issues_cross_parents`, which R7's pages need, and no other,
  and each index of `issues` that the base lacks reported at both snapshots, not judged on its size,
  and failed when its definition names a column the append writes
  (`last_seq`, `last_event_at`, `last_event_at_seq` or `updated_at`, which `QueueAppendWithLogins` in `internal/dispatch/events/broker.go` writes);
  and (d) for each kind of the kinds phase (`append`, `create`, `status` and `rank`), per write over the kind's range,
  as `pg_stat_user_tables` counts rows at least 10 s after the kind's driver stops and again, the two readings equal:
  (1) the inserts plus updates of `issues`, for every kind,
  and (2) its updates that are not heap-only, for the append and the create,
  each at most the higher base value plus the larger of the two base runs' difference and 0.5,
  since an index of `issues` takes an entry only for an insert or an update that is not heap-only,
  so a wrong head adds about one to each write it affects
  (a status write's updates of `issues` are not heap-only at both sides, so (1) holds them,
  and a rank write's second update is heap-only only where its page has room, so (2) judges neither);
  and (3) the inserts plus updates of `issue_last_event` at most the inserts of `events` in the range,
  since each event upserts at most one row of it (none for a run without `issue_last_event`).
  With (c), (1) and (2) bound every index entry of `issues`. The terms are row counts and need no `pg_walinspect`.
  No term judges WAL: the tables give, unjudged, the mixed window's WAL records per write request,
  its exact LSN range and every resource manager's and record type's records, workload and background writes alike,
  each kind's records by resource manager (Heap2 among them, which also holds on-access pruning and multi-insert),
  by record type and by relation and record type, raw and per operation,
  WAL that a write adds without adding rows (rows of other tables, a lock-only upsert) among them,
  or, without `pg_walinspect`, each kind's whole records,
  and the measured autovacuum and autoanalyze counts and time of `issues` and `issue_last_event`,
  without attributing any record to an operation or a process.
  Its last line is `heap-only-judge: pass` (exit 0) or `heap-only-judge: fail: <the terms that fail>` (exit 1).
  It refuses (exit 2) four runs it cannot read, one run given twice,
  a run with no write request or no update of `issues` to judge,
  a run without the kinds phase's object (any run before the phase),
  a run without the row counts of a kind (any run before those readings),
  a kind whose counts were not read at least 10 s after its driver stopped and again with the two readings equal,
  a head run whose snapshots hold no definition of an index the base lacks,
  a run with no size at its first snapshot of the heap of `issues`,
  a base run with none of an index of `issues` the base has, and a head run with none of such an index it has,
  which (b) would otherwise read as 0,
  a run whose `side` is not its place's (two base, then two head),
  and runs whose builds do not hold apart: the two base runs must name one `dispatch_commit`, and the two head runs another one.
  It touches no cluster.
  `heaponly_test.go` runs it with a `gcloud` that reads each run from a directory,
  over `testdata/heaponly/heap-only-base.json` and `heap-only-head.json`, made-up runs in `heap_only_summary`'s shape:
  a base without `issue_last_event`, and a head with it and two indexes of `issues` in the list's order,
  whose kinds phase holds more Heap2 and XLOG records over its append and its create than the base's,
  with each phase's row counts, its two readings after the kind and a few of the relations its records hold blocks of.
  Its fixture cases show that each term can fail, as c-heap-only's negative control names them:
  one more update of `issues` per write fails (1), one more update of `issues` that is not heap-only per create fails (2),
  two writes of `issue_last_event` per event fail (3), and a third added index of `issues` fails (c),
  as does a head without an index of the base.

Every mode prints its last line as `issue-list-run: <mode> pass` and exits 0, or as
`issue-list-run: <mode> fail: <why>` and exits 3 when the check ran and failed (a route over the
read limits, which the base `load` run's `GET /api/v1/issues` line must be: c-limits' negative
control; a rule of `v1-tenfold`'s load; a form over the read limits, a form whose pager reached no last page, a visibility of
`issues` that did not recover before the window or a page whose `total` is not its form's count by
SQL, which `v2-tenfold`'s controls must give; a read of the query-plan gate's forms
over its bound in `v2-explain`; a test that failed; a new lint finding)
or 4 when the harness could not run it, which it reads from the text its tools print as well as
from their status. The manifest's `podFailurePolicy` ends the Job on 3 and 4, and a reclaimed pod
runs again from the start. Each result goes to `$ISSUE_LIST_BUCKET/$ISSUE_LIST_RUN/` as it is
made, with the pod's own Google identity, and every log the run wrote goes there as `logs.tgz` at
its end (the archives already there, `out/explain` among them, left out). The script is the
container's PID 1, which ignores a signal it has no handler for, so it traps `TERM` and `INT` and
exits 143: a Spot reclaim's SIGTERM then copies `logs.tgz` once the command running returns.

The manifest is agent-infra's `build-warm` template.
`v1-same`, `lint-counts` and `scale-tests` run under gVisor.
`check-stream` runs natively because the priority-list CPU bound reads scheduler accounting
for both the test process and PostgreSQL, which gVisor does not expose.
Its CPU request equals its limit, and its pod carries `theorem.dev/cpu-qos: "guaranteed"`.
`load` is a timed comparison of the base and the head, whose latency must not move with the pods beside it,
and `heap-only`, `v2-explain`, `v2-tenfold` and `v1-tenfold` run in the same shape, as c-heap-only asks and as R7 and R8 measure,
so their render sets the container's CPU request equal to its limit,
gives the pod template the label `theorem.dev/cpu-qos: "guaranteed"`, so the CPU-burst policy keeps that request,
and deletes `runtimeClassName`, so Postgres and Dispatch are timed without gVisor's syscall cost
(the deployment's heavy-work page on timed runs).
It holds a `${NAME}` placeholder for
each value a run sets, which `issue-list-run.sh render <mode>` fills with mikefarah's yq v4
(`envsubst`), from the environment and the mode's row of its table of modes (`render_mode`: the
compute class, the deadline, the CPU and the memory, each number a placeholder beside the figures
it was estimated from, or beside the run that measured it);
the render refuses an unset name, a value of the wrong form, and a Job
that still holds a `${NAME}`.
`ISSUE_LIST_V2_START_STATE` is `v2-tenfold`'s alone, `skip` or empty: the render and the Job refuse any other value, any value for another mode, and `skip` at `ISSUE_LIST_SIDE=head`.
`ISSUE_LIST_V1_PART` is `v1-tenfold`'s alone, `1`, `2`, `3` or empty, and `1` at `ISSUE_LIST_SIDE=base`: the render and the Job refuse any other.
`load` runs on the on-demand class with 32 GiB, a 4-hour deadline and a CPU request and limit of 16,
so Dispatch's `GOMAXPROCS` (`ISSUE_LIST_CPUS`) is the same in every `load` run of a base and a head;
`heap-only` likewise with a 2-hour deadline, which holds two runs of at most about 51 minutes with the kinds phase, its quiet gate's 10 minutes at most and each kind's row counts' minute at most to settle among them (`render_mode`'s row),
`v2-explain` likewise with a 4.5-hour deadline, which holds two runs of a base side, about 90 minutes each, whose EXPLAINs run to their statement timeout, where a head's run took 33 to 41 minutes (`render_mode`'s row),
`v2-tenfold` likewise with a 7-hour-20-minute deadline, which holds two runs of about 3 h 35 min: `v2-explain-1`'s measured seed, the step's 105 minutes of load, the judge and the totals, each with the page past its end (`render_mode`'s row).
`v1-tenfold` likewise with `v2-tenfold`'s deadline, which holds two runs of its three parts in turn: about 63, 11 and 30 minutes, each measured in a Job of its own.
The other modes run on Spot.
`check-stream` uses the native Spot class with a 6-hour deadline; `v1-same` has a 6.5-hour deadline; `scale-tests` has a 4-hour deadline, which no run has measured yet.
Each holds one full rerun after a reclaim at the first run's end: twice its measured run plus 30 minutes (`render_mode`'s row).
Every mode mounts a 2 GiB memory-backed `/dev/shm`, where the stack's Postgres keeps the dynamic shared memory of its parallel queries:
a container's own is 64 MB, which the `/api/v2` forms filled at `v2-tenfold`'s rate, failing each statement that met it with SQLSTATE 53100.
Each run's `run.txt`, `cgroup-start.txt` and `cgroup-end.txt` give its size as `dev_shm_bytes`, beside the CPU and memory.
The image and the bucket are the deployment's, named at render and never in the repository, which is public:

```bash
cd packages/envoy/loadtest/job
export ISSUE_LIST_IMAGE=<the worker image the issue pod runs, by digest>
export ISSUE_LIST_BUCKET=gs://<build bucket>/out/infra-7548
export ISSUE_LIST_COMMIT=<the pushed head, 40 hex> ISSUE_LIST_BASE_COMMIT=<the base, 40 hex>
ISSUE_LIST_SIDE=base ISSUE_LIST_RUN=load-base-1 bash issue-list-run.sh render load >"$TMPDIR/infra-7548-load-base-1.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=load-head-1 bash issue-list-run.sh render load >"$TMPDIR/infra-7548-load-head-1.yaml"
ISSUE_LIST_SIDE=base ISSUE_LIST_RUN=heap-only-base-1 bash issue-list-run.sh render heap-only >"$TMPDIR/infra-7548-heap-only-base-1.yaml"
ISSUE_LIST_SIDE=base ISSUE_LIST_RUN=heap-only-base-2 bash issue-list-run.sh render heap-only >"$TMPDIR/infra-7548-heap-only-base-2.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=heap-only-head-1 bash issue-list-run.sh render heap-only >"$TMPDIR/infra-7548-heap-only-head-1.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=heap-only-head-2 bash issue-list-run.sh render heap-only >"$TMPDIR/infra-7548-heap-only-head-2.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=v2-explain-head-1 bash issue-list-run.sh render v2-explain >"$TMPDIR/infra-7548-v2-explain-head-1.yaml"
ISSUE_LIST_SIDE=base ISSUE_LIST_RUN=v2-explain-base-1 bash issue-list-run.sh render v2-explain >"$TMPDIR/infra-7548-v2-explain-base-1.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_RUN=v2-tenfold-head-1 bash issue-list-run.sh render v2-tenfold >"$TMPDIR/infra-7548-v2-tenfold-head-1.yaml"
ISSUE_LIST_SIDE=base ISSUE_LIST_BASE_COMMIT=aefc0ed54a9338aef5fd6de168e4e93dbca59c5d ISSUE_LIST_V2_START_STATE=skip ISSUE_LIST_RUN=v2-tenfold-base-1 bash issue-list-run.sh render v2-tenfold >"$TMPDIR/infra-7548-v2-tenfold-base-1.yaml"
ISSUE_LIST_SIDE=base ISSUE_LIST_BASE_COMMIT=<the count-cap scratch commit, 40 hex> ISSUE_LIST_RUN=v2-tenfold-cap-1 bash issue-list-run.sh render v2-tenfold >"$TMPDIR/infra-7548-v2-tenfold-cap-1.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_V1_PART=1 ISSUE_LIST_RUN=v1-tenfold-load-1 bash issue-list-run.sh render v1-tenfold >"$TMPDIR/infra-7548-v1-tenfold-load-1.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_V1_PART=2 ISSUE_LIST_RUN=v1-tenfold-statistics-1 bash issue-list-run.sh render v1-tenfold >"$TMPDIR/infra-7548-v1-tenfold-statistics-1.yaml"
ISSUE_LIST_SIDE=head ISSUE_LIST_V1_PART=3 ISSUE_LIST_RUN=v1-tenfold-pairs-1 bash issue-list-run.sh render v1-tenfold >"$TMPDIR/infra-7548-v1-tenfold-pairs-1.yaml"
ISSUE_LIST_SIDE=base ISSUE_LIST_V1_PART=1 ISSUE_LIST_RUN=v1-tenfold-base-1 bash issue-list-run.sh render v1-tenfold >"$TMPDIR/infra-7548-v1-tenfold-base-1.yaml"
ISSUE_LIST_RUN=check-stream-1 bash issue-list-run.sh render check-stream >"$TMPDIR/infra-7548-check-stream-1.yaml"
ISSUE_LIST_RUN=v1-same-1 bash issue-list-run.sh render v1-same >"$TMPDIR/infra-7548-v1-same-1.yaml"
ISSUE_LIST_QUALITY_REPORT=1 ISSUE_LIST_RUN=lint-counts-1 bash issue-list-run.sh render lint-counts >"$TMPDIR/infra-7548-lint-counts-1.yaml"
ISSUE_LIST_RUN=scale-tests-1 bash issue-list-run.sh render scale-tests >"$TMPDIR/infra-7548-scale-tests-1.yaml"
KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create --dry-run=server -f "$TMPDIR/infra-7548-<run>.yaml" -o jsonpath='{.spec.managedBy}'
KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create -f "$TMPDIR/infra-7548-<run>.yaml"
```

The render names the session `OMP_SESSION_ID`, `DISPATCH_SESSION_ID` or `PI_SESSION_ID` holds, a
36-character id, and `OMP_SESSION_TITLE` its title (default `INFRA-7548 issue list <mode> <run>`).
Create only after the dry run prints `kueue.x-k8s.io/multikueue`, and follow the Job as the
deployment's heavy-work page says: the worker deletes the pod and its log seconds after the Job
ends, so the bucket and Cloud Logging keep what it said.

Once the four `heap-only` runs have passed, c-heap-only's verdict is, with `ISSUE_LIST_BUCKET` as above:

```bash
bash issue-list-run.sh heap-only-judge heap-only-base-1 heap-only-base-2 heap-only-head-1 heap-only-head-2
```

## The continuation cost run in a Job

The continuation cost run is a Kubernetes Job, never a run in an
issue pod: `job/continuation-job.yaml` clones the public repository at `CONTINUATION_COMMIT`, the
branch's pushed head, and runs that tree's `job/continuation-run.sh` in one mode:

- `cost`, on the seed: `stack.sh setup` with `LOADTEST_DISPATCH_COMMIT` at the head, the
  image's PostgreSQL 18 and `LOADTEST_PG_LOCALE=en_US.UTF-8` with the libc provider,
  `start`, PostgreSQL's data directory on the data volume `/pgdata` (`pg_disk`); the data
  directory's device, its storage class, the node's block devices, the machine's CPU and
  `pg_test_fsync` on that device (`disk.txt`, `pg_test_fsync.txt`, `disk_reading`), a device other than the data volume's ending the run with 4
  (`disk_on_data_volume`); and `seed --corpus issue-list-scale` at
  `CONTINUATION_ISSUES=178440` (The issue list's corpus at a count of issues, above); then
  a second index with the definition of `issues_rank_list_order` built on the seeded template
  concurrently after a checkpoint, without dropping the serving index; its size and the build's
  milliseconds and WAL bytes in `rank-index-build.tsv`, then the second index removed;
  `person-2` made a restricted member on `P01`'s access list alone in that template
  (`limited_caller`), so the filtered groups have a caller who may read fewer issues than it may
  not (`limited-caller.log`); then
  `TestTheV2IssueContinuationReadsTheWholeListOnceOnABuiltServer` of `cmd/dispatch`, with its parts 2 and 3, against the
  Job's own PostgreSQL 18, its captured fixtures in `continuation-fixtures.tgz` (the test runs
  here where the issue pod cannot compile it); then `stack.sh reset` and
  `loadgen continuation-cost`, below; then the run's updates of `issues` and how many of them were
  heap-only, the growth of `pg_stat_user_tables`' counters from right before `continuation-cost` to
  its end, each reading taken once two readings 11 s apart agree, in `issues-updates.tsv`; and
  the stack's PostgreSQL log, whose checkpoints the judge names, in `pg-log.tar.gz`.
- `negative-control`: the same without the built-server test, after `git apply` of
  `job/continuation-negative-control.patch` onto the cloned head before anything is built, so
  `loadgen` and `envoy-dispatch` (built from the patched checkout) both carry it. The patch changes
  `continuation.KeyRowsStatement` alone: a later page reads its key rows from chunk 0 to the chunk
  of its own last place and answers its own chunks from them. A patch that `git apply --check`
  refuses ends the mode with 4 before any build; the run writes the head it cloned and the clone's
  `git diff` after the apply (`negative-control.txt`, `negative-control.diff`) to the bucket. Its
  expected end is `fail` (3): the growth verdict of the largest list fails (`summary.json`'s
  `judge.growth`), naming its last page (place 178,250, chunk 713) reading 714 key rows where the
  second page (place 250, chunk 1) reads 2. Any other verdict, a pass or a failure of other groups
  alone, ends the mode with 4, since the control then did not show the growth it is there to show, and
  so does a `summary.json` with `wrong_pages`: the patch leaves every page its own issues.
- `copy`, on the copy of production's data, in namespace
  `dispatch-scratch` of cluster `dispatch`: the same builds and `stack.sh start`, for the stack's
  listener (its own Postgres stays unused), then `envoy-dispatch` started on
  `CONTINUATION_DATABASE_URL`, which the manifest takes from the copy's Secret. Before boot or
  any copy write, in a read-only transaction, the run refuses a session whose role (`current_user`)
  is no superuser by that name alone: the supported cluster copy uses its Postgres pod's `POSTGRES_USER` superuser.
  For a superuser it names each need the server does not meet (`copy_preflight`): PostgreSQL 18, for
  its completed-checkpoint count, and a primary whose sessions can write. A refusal ends the run
  without a verdict; no phase is skipped and no grant is made.
  Dispatch's boot runs the head's migrations there, with the stack's listener as `ENVOY_URL`,
  so `route_status=no_holder` reads its roster; no seed.
  The copy's database credentials reach `psql` through a private libpq service file and environment, not its command line.
  No `psql` or libpq diagnostic of a call that holds those credentials reaches a log, since one
  can quote any field of the URL: a failed call prints its status or cause and the functions that
  called it. Beside that, before `psql` runs and with status 65 and a line of its own, a URL is
  refused whose part between `://` and its first `/` holds a second `@`, or a `?` or `#` before its
  `@`; whose host, address or database holds `@`, whose user holds `:` or `/`, or whose port holds
  anything but digits and commas; or that does not parse, or whose values a libpq service file
  cannot hold.
  These forms are not every way a malformed URL can put a credential into another field, so the
  withheld diagnostics are the guarantee.
  The shared stack's ephemeral listener bearer has a separate launch path; this is no claim that
  every stack command line is secret-free.
  The concurrent build of a second equivalent index leaves the serving `issues_rank_list_order`
  intact (`rank_index_build`, `rank-index-build.tsv`); the caller the copy's instructions name (`CONTINUATION_COPY_CALLER`) gets a personal agent
  token through `POST /api/v1/me/agent-tokens` sent as that person, and so does
  `continuation-limited`, a login the run then makes a restricted member on the access list of the
  copy's largest project alone (`copy_limited_caller`, `limited-caller.log`), the limited caller.
  The same `loadgen continuation-cost` runs on the same database with `-project` that largest
  project and the limited caller's filtered groups. The copy's PostgreSQL log is not on the Job's machine, so `continuation-cost` reads
  the checkpoints with `-checkpoint-poll` (below), and the run's updates of `issues` go to
  `issues-updates.tsv` as `cost`'s do. Only the data's source, the preflight's expectations, the
  limited caller and the checkpoints' source differ from `cost`.
- `bed JOB [NAMESPACE]` is the submitter's, run in its own pod once the Job's pod has a node, with
  `KUBECONFIG` naming the cluster that runs the pod (the worker `job-where` names for a Job of
  `builds`, cluster `dispatch` for the copy's Job in `dispatch-scratch`): it records what the Job
  cannot read from inside its pod, which holds no Kubernetes credential, in `bed.json` and
  `bed.txt` in the run's output prefix: the node and its instance type, machine family, zone and
  compute class; each claim the pod mounts with its volume, its storage class and that class's
  type, and the zonal disk behind it with its own type, size, IOPS and throughput (`gcloud compute
  disks list`), since `build-scratch`'s type is `dynamic`; `kubectl get storageclass`; and
  the copy's check `c-copy` as Dispatch gives its results (`continuation-run.sh`, `bed`), with whether
  a pass of it stands (its `pass_stands.answer`), the check's first branch. A pod with no node yet
  ends it with 2, and a read that fails, or a reading that names no check `c-copy` or gives it no
  `pass_stands.answer`, with 1, each copying nothing.
- `render MODE` is the submitter's: it prints the Job of that mode and touches no cluster. `help`
  prints the script's header.

`cost` and `negative-control` measure in production's collation, libc `en_US.UTF-8`:
`setup_stack` exports `LOADTEST_PG_LOCALE=en_US.UTF-8` (the stack's settings, above, say what
`setup` does with it). The run reads `datcollate`, `datctype` and `datlocprovider` of `template1`
before the seed, of `dispatch_seed` before the rank index build and of the reset's `dispatch`
before timing, each into `collation-<database>.tsv` in the run's output prefix, and a database in
another locale or provider ends the run with 4.
`copy` reads the copy as it stands.

`loadgen continuation-cost -url <Dispatch on loopback> -pg-file <file> -token-file <file> -caller
<login> -project <key> -log <Dispatch's access log> -out <dir> [-expect-total <n>]
[-quiet-wait <duration>] [-node <name>] [-title-word <word>]
[-limited-token-file <file> -limited-caller <login>]` refuses a Dispatch that is not on this machine's loopback,
since each first page it sends writes a continuation. `-node`, the node the Job's pod runs on
(`CONTINUATION_NODE`, the downward API's `spec.nodeName`, which `run.txt` names too), goes into
`summary.json` (`node`) and `report.md`. As the caller, one request at a time, at `limit=250`:

1. The preflight, before any timing: the projects the caller sees and their issues, by SQL under the
   caller's access (`access.VisibleProjectsSQL`), and the caller's first page of
   `GET /api/v2/issues?limit=250` and of `GET /api/v2/projects/{key}/issues?limit=250`, the
   project's list being `-project`'s. It stops unless each
   first page's `total` equals its SQL count, and, with `-expect-total`, unless the largest list's
   equals it (the seed's 178,440 with `-project P01`). It then reads `issue_list_times` beside
   `issues`: its rows, the count of issues and its size with its index and TOAST
   (`summary.json`'s `issue_list_times`), which the run reads again after the measurements. It
   reads the compression of `issue_continuation_keys.keys`
   (`issue_continuation_keys_compression`) and stops unless it is `lz4`, since another one would
   time another write. It plans the filtered groups of step 5, choosing their values from the
   database, and, with a limited caller, counts the issues that caller may and may not read (the
   largest list's `total` as each caller reads it; `limited_caller`), stopping unless it may read
   fewer than it may not. It then counts the keys of every filtered group, the limited caller's
   two among them (`counted_before_timing`). With `-expect-total`, the seed's run, it stops where
   one holds no more keys than its limit, whose first pages would make no continuation, but for
   `route_status=no_holder` on the one project's list, which holds 233 keys of the seed; on a copy
   of production's data it names those groups (`groups_too_small`) and goes on. It stops on either
   where `unread=true` or `claim=unclaimed` keeps the whole list, or where `q=` keeps fewer than
   one in ten of its list's issues, since a rare word would time a short list. `-title-word` sets
   that word (`Cursor` by default), and `CONTINUATION_TITLE_WORD` sets it for a Job.
2. The quiet gate, before the first timed request: the run waits until the database Dispatch serves
   is quiet, that is until 30 reads in a row, 1 s apart, see no backend of that database but the
   run's own `active` in `pg_stat_activity`; a read that sees one starts the count again. After the
   reset Dispatch's own loops can still be catching up on the seed, and a phase timed beside them
   measures them too. `seed-finish` waits for the outbox and the block-index backfill alone, and
   `loadgen box-busy` reads the whole node's `/proc/stat`, which the Job's node shares with other
   pods, so the gate reads the database itself, on the counters' connection and with their role,
   the database's owner, which sees the state and the statement of each backend of its own role
   (Dispatch's, which connects as the same role on the stack and on the copy). 30 reads over 29 s
   see a loop that issues a statement of a few hundred milliseconds every few seconds
   (`quietFirstReads`). Each statement is read as its first 80
   characters, cut before its first quote or dollar quote, so no literal is read, and Dispatch
   sends its values as parameters, which the text names `$1` and the like
   (`continuationActiveStatement`). The run says it waits at its first read and at most once a
   minute after. All the run's waits together are bounded by `-quiet-wait`, default 45 minutes
   (`defaultQuietWait`); a database still busy when they reach it ends the run with no verdict, a
   harness failure (`continuation-run.sh` ends with 4), naming the statements still active, so no
   phase is timed on a busy database. `summary.json` (`quiet_waits`, `quiet_wait_bound_s`) and
   `report.md` name each wait: the phase it came before, when it started, how long it took, its
   reads, and the last active statements it saw with when.
3. For the largest list and then the project's list, one list at a time, its timed phases, then the
   largest list's rank group (below), then the list's dirty group (step 4), and only then the next
   list's timed phases. The timed phases: 200 first pages with `continuation=true`
   (User-Agent `loadgen-continuation/first-<list>`), the 200 second pages their links name
   (`second-<list>`), a walk of a new continuation to its last page (`walk-<list>`), and that last
   page's link 200 times (`last-<list>`), each later page inside its continuation's 15 minutes,
   which the client refuses to cross. Each timed phase after the first starts only once the gate
   passes again with 5 quiet reads in a row, so a loop that wakes mid-run is waited for. A phase
   must start at least 5 minutes before the continuation it reads expires (200 requests within the
   read limits take about 200 s at most); where the database goes quiet later than that, the run
   makes the continuations again outside the nine groups, 200 first pages (`fresh-first-<list>`)
   for the second pages or a new walk for the last pages, and waits for a quiet database again, so
   no phase times an expired list; `summary.json` names each such phase under its list's
   `renewed`. Each later page is sent to its link's target as it is; no token is read, printed or
   logged (the User-Agent names the form). `pg_stat_wal`'s `wal_bytes` is read before the first
   pages, once the database is quiet, and after them, the second read once the server's backends
   have flushed (11 s), and `pg_total_relation_size` of both tables after each 50 requests
   (`sizes.tsv`). Right after the wait before each list's first pages and before their first
   request, the run reads `relpages` and `relallvisible` of `public.issues` in `pg_class` as they
   stand and keeps them under the phase's name (`first-issues`, `first-project`) in
   `summary.json`'s `issues_visibility`, with one line of `report.md` a phase. The timed phases run
   with autovacuum on and the dirty groups with it off on `issues` alone, all at the head's
   migrations and with no manual VACUUM of any table: the measurement windows, whose tries vacuum the
   continuation tables, wait until every list's timed phases and dirty groups have run (step 6). The
   migration
   `20261221144802_issues_autovacuum` sets `autovacuum_vacuum_scale_factor = 0` and
   `autovacuum_vacuum_threshold = 100` on `issues` alone, which the run never changes (it turns
   autovacuum off on `issues` only for the span of a dirty group), and an autovacuum of `issues`
   that runs is another backend, which the gate waits for. Dispatch's boot on the reset's copy of
   the seed updates only the issues whose task progress has drifted, of which the seed holds none,
   so the first phases read the heap as the seed's vacuum left it; these readings say how much of the heap an index-only scan of `issues` finds all-visible when each list's first
   pages start.
   After the largest list's timed phases, and before its dirty group, 200 more of its first pages
   with `continuation=true` and `sort=rank` (`first-issues-rank`), once the gate passes again, after
   a reading of `relpages` and `relallvisible` of `issues` under that name: each keeps the list in
   the one board order, and the judge holds them like the other first-page groups.
   `pg_stat_wal`, read before its first request and after its last, gives the WAL it wrote
   (`summary.json`'s `first_page_group_wal`, and a table of `report.md`), as it does for each dirty
   group below.
4. After each list's timed phases (and the largest list's rank group), one more first-page group for
   that list, `first-issues-dirty10` and `first-project-dirty10`: 200 first pages at `limit=250`,
   one request at a time, judged like the other first-page groups, on a heap a tenth of whose
   pages are dirtied and with no vacuum, the state production's writes leave between two
   autovacuums. Before it the run turns autovacuum
   off on `issues` alone (`alter table public.issues set (autovacuum_enabled = false)`); dirties a
   tenth of the heap's pages with committed updates that set the event append's columns
   (`last_seq`, `last_event_at`, `last_event_at_seq`, `updated_at`) to themselves on one row of
   each page whose block number, the first part of the row's `ctid`, is a multiple of 10
   (`continuationDirtyStatement`); runs `analyze public.issues`; reads `relpages` and
   `relallvisible` and keeps them in `issues_visibility` under the group's name with the rows
   updated; and ends the run with no verdict, a harness failure naming the shares, unless the
   update dirtied 9% to 12% of the pages and at least 9% are then not all-visible. Then it waits through the gate (5 quiet reads in a row),
   sends the group between two readings of `pg_stat_wal`, and puts autovacuum back as the
   migration set it (`alter table public.issues reset (autovacuum_enabled)`), also when the group
   or a statement of it failed. After the last
   group, the project's, the run measures one autovacuum of `issues` from that state: before the
   reset it sets `log_autovacuum_min_duration = 0` on `issues`; once autovacuum is back it reads
   `autovacuum_count` of `issues` in `pg_stat_user_tables` every 5 s, for at most 10 minutes,
   until it rises; `summary.json` (`issues_autovacuum`) and `report.md` hold the time the
   autovacuum started (`last_autovacuum`), how long the wait took from the reset, both counts and
   `relpages` and `relallvisible` after it; the PostgreSQL log line of that autovacuum, which holds
   its elapsed time, is in the Job's logs. Then it resets `log_autovacuum_min_duration`. A wait that
   reaches 10 minutes is recorded (`timed_out`), not a failure. The judge's verdict covers both
   groups.
5. Then the filtered groups, still before any window that vacuums: 50 first pages with
   `continuation=true` each, one request at a time, every group after the gate (5 quiet reads in a
   row) and a reading of `relpages` and `relallvisible` of `issues` (`summary.json`'s
   `filtered_groups[].issues_pages_at_start`). Step 1 plans them (`planFilteredGroups` in
   `continuation_filters.go`; `summary.json`'s `filters`), and each keeps its own limit, 250 but
   where the text names another.
   For each list and each of `sort=status` and `sort=rank` (`filtered-<list>-<sort>-<filter>`),
   each filter: `open=true`; `label=` of the label most issues hold; `priority=` of the level most
   issues resolve to (the route's own totals of 0 to 3); `priority=none`; every level and `none`
   together, which keeps every issue; every level without `none`; `advances=` of the priority whose
   list holds the most issues (the route's totals of each priority in `priority_nodes`), alone and
   with `own=true`; `advances=none&advances=any`, which keeps every issue; `advances=any`;
   `updated_from` of the times that keep nine in ten, one in two and one in ten issues
   (`percentile_disc` 0.1, 0.5 and 0.9 of `updated_at`; `updated`, `updated50`, `updated10`), each
   alone and with that `label=` (`-label`); `closed_from` of the first close, which keeps every
   closed issue, and of the times that keep one in two and one in ten of all issues (`closed`,
   `closed50`, `closed10`), each alone and with that `label=`; `updated_to` of the time that keeps
   one in two issues and `closed_to` of the time that keeps one in two closed ones;
   `route_status=no_holder`; and the Board's filters, `q=` of the run's word, `open_asks=true`, `unread=true`,
   `claim=takeable`, `claim=unclaimed` and `roots=true`.
   Then both lists with no filter in `sort=-status` and `sort=-rank`; `ancestor=` of the root of
   the largest subtree on the largest list and on its root's project's list
   (`filtered-root-project-<sort>-ancestor`), in `sort=status` and `sort=rank`; `key=` of 250
   issues at `limit=50`; and, on the largest list, the filters that a list without
   `continuation=true` reads by walking the parent chain, `route_status=no_holder` with that `priority=` and with that
   `advances=` at `limit=50`, `pinned=true` with each at `limit=5`, since the seed pins 40 issues for
   its caller, and that `ancestor=` with each at `limit=250`. With
   `-limited-token-file` and `-limited-caller`, the last groups send `priority=` of that level and
   `priority=none` on the largest list as that caller (`filtered-limited-<filter>`).
   A first page that does not answer within the client's 2 minutes counts against its group, which
   stops at its second, so a form that never answers costs the run 4 minutes. Each group names its
   caller, its limit, the keys its list holds (the largest `total` its first pages answered) and
   each `total` they answered (`totals`), the keys counted before the timing
   (`keys_before_timing`), and its first pages sent, unanswered, that made a continuation, and that
   made none though the count or their own `total` is above its limit (`unlinked`).
   Right after each group of a time window, and of a filter that a list without
   `continuation=true` reads by walking the parent chain, the run sends its request once without
   `continuation=true` (`total-<form>`) and keeps that `total` (`total_without_continuation`): the
   plain list reads a window from `issues`, and priorities and advances beside `route_status` or
   `pinned=true` from the parent chain, where a continued list reads `issue_list_times` and the stored membership
   (`readPlainTotal`).
   Then, for each `updated_from` and `closed_from`, alone or with the label, whose `sort=status`
   group on the largest list holds at least half of its issues, one more filtered group of that window,
   `filtered-issues-status-<window>-dirty10`: autovacuum off on `issues`, a tenth of its heap's
   pages dirtied and its pages read again as a dirty group's are, the gate, 50 first pages, and
   autovacuum back as the migration set it, also where the group failed (`windowDirtyGroups`).
6. Once every list's timed phases and dirty groups and the filtered groups have run and the wait
   for an autovacuum of `issues` has ended, and outside every timed sample, the reads of the
   server's own executions,
   for the largest list and then the project's list: for one second page and one last page of a new
   continuation of that list (`measure-walk-<list>`, then `measure-second-<list>` and
   `measure-last-<list>`). Before opening any window, the fresh walk must match the preflight
   total and timed walk's page count, include every key and reach distinct second and last targets
   where the list exceeds two pages. Each try first runs
   `vacuum (analyze) issue_continuations, issue_continuation_keys` on the run's own database
   connection (outside any transaction block, as the tables' owner) so autovacuum and autoanalyze
   have nothing pending on the two tables during the window, and then opens the window when the
   `boundary` of the maintenance lease's `duty_passes` row (`suggestion-outcomes/60000000000`)
   moves: a settled reading (two reads of `pg_stat_user_tables` and `pg_statio_user_tables` 11 s
   apart that agree, each after `pg_stat_clear_snapshot()`, read after that vacuum ended so its
   counts sit outside the window), the one request, and a settled reading after it. A failure of
   the vacuum ends the run as a harness failure naming it. Each read also reads that `boundary` and
   whether the lease's advisory lock is held in `pg_locks`. A window in which the `boundary` moved
   again, the lease was held at a read, a phase's last two readings disagree, `n_tup_del` of either
   table moved, or a vacuum or an analyze of either table ended (each counts the blocks it read) is
   measured again, at most three times, and the run fails after the third. A page's reads of a
   table are its rows (`seq_tup_read`
   plus `idx_tup_fetch`) and its bytes (the blocks hit and read of the heap, its indexes, its TOAST
   table and the TOAST index, 8,192 bytes each); every reading is in `table-counters.tsv`. After
   the largest list's dirty group, before any window, the run reads the largest continuation's size
   with its header and every column of its key rows, its keys alone, its key rows and its largest
   key row.
7. The judge, in the same process, over the access log. With
   `-pg-log-dir`, the stack's PostgreSQL log directory, the run then names on each group every
   checkpoint that ran while its requests did, from the log's `checkpoint starting` and
   `checkpoint complete` lines (`summary.json`'s `judge.groups[].checkpoints`, and a list under the
   verdict's table); the checkpoints judge nothing, so a group's p95 and p99 count every page.
   With `-checkpoint-poll`, for a database whose log is not on this machine, the run instead reads
   `checkpoint_time` of `pg_control_checkpoint()` and `num_done` of `pg_stat_checkpointer`
   (PostgreSQL 18) every 2 s on a connection of its own, from its start to the judge
   (`checkpointPoll`): pg_control takes a checkpoint's start time only once it completes, so each
   new value is a checkpoint that started then and completed between the previous read's start and
   this read's end, not at an exact time. Where `num_done` rose by more than the new values account
   for, a checkpoint completed between two reads unseen, and the span from the anchor to this read
   is marked. The checkpointer counts a checkpoint only after it writes pg_control and recycles
   WAL, so `num_done` can trail pg_control for several reads; it reports that count before it
   sleeps in its main loop (`wait_event` `CheckpointerMain` in `pg_stat_activity`), so a read that
   finds it asleep counts every checkpoint it shows. The anchor is the newest checkpoint shown at
   the last such read whose count the shown and already marked checkpoints account for;
   checkpoints run one at a time, so any later one started after the anchor completed. Each read
   takes pg_control, then whether the checkpointer sleeps, then `num_done`, then pg_control again,
   and repeats the last three while the two pg_control values differ, so no checkpoint completed
   while the count was read; the counts are compared from the poll's start. Seeing the
   checkpointer's `wait_event` takes a superuser or `pg_read_all_stats`; any other login's poll
   never settles.
   Sampled annotations state possible overlap, not exact intervals.
   At the judge the poll waits until the anchor started after the last group, or at most three
   `checkpoint_timeout` periods; an idle period alone proves no completion, and a poll that ends
   unsettled marks possible overlap from the anchor on, or from its start where no read succeeded.
   Connects and reads each have a deadline, and every exit cancels and joins the poll before its connection closes.
   `summary.json` keeps the bounds and whether the poll settled; a deadline before the anchor
   started after the last group records `judge.checkpoints_unsettled`.
   `-pg-log-dir` and `-checkpoint-poll` are not given together.

It writes `summary.json` and `report.md` as each phase ends, after each wait for a quiet database,
after each reading of the pages of `issues` and after the wait for its autovacuum, prints the
judge's verdict, and exits non-zero on a failed one.
TERM and INT cancel the cost run and restore autovacuum settings through fresh connections with
bounded deadlines, because cancelling a query can close its original connection.
It ignores SIGPIPE, so the end of the reader of its output does not end it before it puts them back.
SIGKILL or a database outage can prevent restoration; the run must use a disposable database.

Table-size samples use one request counter across the full and limited callers, their filtered
requests among them. It starts after the preflight, the choice of the filters' values and the
counts before the timing, the limited caller's among them.
The judge requires both the second- and last-page window for each of the largest and project lists,
each settled (its last two readings before and after its request agree) and each with a row read of
both tables, which every later page reads; partial, unsettled or unmoved counter evidence is a
harness failure, not a pass.

It groups the run's lines by their form: each of the nine groups (`first-`, `second-`
and `last-` of `issues` and `project`, `first-issues-dirty10`, `first-project-dirty10` and `first-issues-rank`)
passes only with exactly 200 answers, each of status 200,
p95 at most 300 ms and p99 at most 1 s of `elapsed_ms`; the growth verdict of each
list passes when its last page reads at most two key rows and at most one chunk row's bytes (the
largest key row's, as the whole 8,192-byte blocks it fills) more of `issue_continuation_keys` than
its second page, and the verdict names each page's rows and bytes of both tables. It
also fails a list's timed first pages (`first-issues`, `first-project`),
`first-issues-rank` or a dirty group where fewer than its 200 first pages made a continuation
(answered 200 with a `rel="next"` link; `summary.json`'s `lists[].continuations_made`, counted
before any renewal, and `first_page_group_wal[].continuations_made`): a renewal makes the second
pages' continuations again, so their group's 200 lines alone do not show that every timed first
page made one (`requireContinuations`). It fails a
group with a page of status 200 that does not answer the total known before the timing, or as many
issues as its place gives, `min(limit, total - place)`, naming the first such page and their number
(`summary.json`'s `wrong_pages`, `requirePages`). It fails a filtered group, whatever its list's size, whose access
lines do not account for the first pages it sent (`summary.json`'s `filtered_groups[].sent` and
`unanswered`), naming both counts: each answered first page has exactly one line, and a first page
the client gave up on at its two minutes has one or none, since the server writes a line when its
handler ends. It fails a filtered group whose first pages answered more than one `total`, naming
each, and for each first page that made no continuation of a list that holds more keys than the
group's limit, by the count before the timing or by the page's own `total`. It holds each such
group, and each with a first page that did not answer, to the same p95 and p99, and fails it for
each first page that did not answer; a group counted at one page or fewer, whose first pages all
answered as few, is shown and held to its total, its count of access lines and answers of 200, not
to the times (`addFilteredGroups`). It fails a group whose request without `continuation=true`, where
the run sent one, answered another `total`, or none, and the
whole verdict where a reading of `issue_list_times` holds other than one row for each issue
(`requireIssueListTimes`). Every percentile is by nearest rank,
as `loadgen accesslog`'s.

A list with no whole walk has no last page to time, so the run ends there, with a failed verdict: where
a walk's keys or pages are not the list's, where a page of it answers another status than 200, where a
page of status 200 holds no `items` with a total or an issue with no key, and where no first page of a
group links on. So it ends at each page that no group times: one of a walk, one that plans or counts a
group, or one whose reads are measured, before its counters are read again. Such a page is held to the
issues that its place leaves of its list's total (`continuationPageCheck.hold`); where only the server
knows a filter's total, of the total that it answers. The verdict says which, and names each group that
read wrong pages before it (`wrongListError`).

`testdata/continuation/table-counters.tsv` and `pg-stat-wal.tsv`, which the tests of the reading and
of the judge read, are PostgreSQL's own output for the server's statements, captured in a database of
their own on the pod's server, from `packages/envoy`:

```bash
db="pgcap_$(date +%s)" && createdb -h 127.0.0.1 -p 5433 -U legion_test "$db" &&
  psql -h 127.0.0.1 -p 5433 -U legion_test -d "$db" -v ON_ERROR_STOP=1 -v out=loadtest/testdata/continuation \
    -f loadtest/testdata/continuation/capture-counters.sql &&
  dropdb -h 127.0.0.1 -p 5433 -U legion_test "$db"
```

Every mode prints its last line as `continuation-run: <mode> pass` and exits 0, or as
`continuation-run: <mode> fail: <why>` and exits 3 when the check ran and failed, or 4 when the
harness could not run it; the manifest's `podFailurePolicy` ends the Job on 3 and 4, and a
reclaimed pod runs again from the start. Each result goes to
`$CONTINUATION_BUCKET/$CONTINUATION_RUN/` as it is made, `cost/` within a minute of each write, and
every log as `logs.tgz` at the end. The manifest is agent-infra's `build-warm` template, as
`job/issue-list-job.yaml` is; `cost`, `negative-control` and `copy` are timed (a CPU request equal to its limit of
16 with `theorem.dev/cpu-qos: "guaranteed"`, no `runtimeClassName`, 32 GiB, an 8-hour deadline for
`cost`, a 5-hour one for `negative-control` and a 6-hour one for `copy`).
`cost` and `negative-control` run on `build-timing-c4d-highcpu-32`, whose one machine is a C4D of 32
CPUs and which waits for one rather than take another family, with PostgreSQL's data
directory and WAL on a 200Gi `build-scratch` claim mounted at `/pgdata`: network-attached SSD,
Hyperdisk Balanced on C4D, since a first page extends `issue_continuation_keys` and flushes the WAL
inside its key statement, so the disk's sync time is the page's own cost, and the builds namespace
admits no claim of `pd-ssd`'s class; through
`loadgen continuation-cost` they read `pg_stat_io`'s WAL rows every 15 s into `wal-io.tsv`
(`wal_io_start`; `stack.sh` turns `track_wal_io_timing` on). `copy` runs on the on-demand class. Fill the placeholders (the image and the bucket are the deployment's, named at render
and never in the repository, which is public), dry-run each Job on the MultiKueue manager, create
it there, then read its outputs:

```bash
cd packages/envoy/loadtest/job
export CONTINUATION_IMAGE=<the worker image the issue pod runs, by digest>
export CONTINUATION_BUCKET=gs://<build bucket>/out/infra-7641
export CONTINUATION_COMMIT=<the pushed head, 40 hex>
CONTINUATION_RUN=cost-1 bash continuation-run.sh render cost >"$TMPDIR/infra-7641-cost-1.yaml"
CONTINUATION_RUN=negative-control-1 bash continuation-run.sh render negative-control >"$TMPDIR/infra-7641-negative-control-1.yaml"
KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create --dry-run=server -f "$TMPDIR/infra-7641-<run>.yaml" -o jsonpath='{.spec.managedBy}'
KUBECONFIG=$TMPDIR/multikueue-kubeconfig kubectl -n builds create -f "$TMPDIR/infra-7641-<run>.yaml"
# once job-where names the worker that runs the Job and its pod has a node, before the Job ends:
CONTINUATION_RUN=<run> KUBECONFIG=<that worker's kubeconfig> bash continuation-run.sh bed <the Job's name>
gcloud storage ls "$CONTINUATION_BUCKET/<run>/"
gcloud storage cat "$CONTINUATION_BUCKET/<run>/cost/report.md"
```

`cost` and `negative-control` take two optional SQL hooks, so one run can measure a candidate (an
index, say) and record `EXPLAIN (ANALYZE, BUFFERS)` of its statements at 178,440 issues. Each is
the `gs://<bucket>/<object>` URI of one SQL file, given at render like the other `CONTINUATION_*`
values and passed into the container's env (empty where unset); `render` refuses a value that is
not such a URI, and either hook for `copy`. The run copies each file with the pod's own
Google identity (`gcloud storage cp`, as its uploads) before anything is built, so a URI that names
no object the pod can read ends the run with 4 before the seed, and writes each file's URI and
sha256 to `sql-hooks.txt`. Each runs as `psql -X -v ON_ERROR_STOP=1 -f <file>` on the stack's
Postgres as its `postgres` user: `-f` runs each statement in its own transaction unless the file
opens one, so `create index concurrently` works in it.

- `CONTINUATION_SQL_BEFORE` runs on the template `dispatch_seed` once the seed is done and checked,
  before the built-server test and `stack.sh reset`, whose clone of it, `dispatch`, is the database
  every timed phase reads: what the file makes is there in every timed phase. Its output is
  `sql-before.log`.
- `CONTINUATION_SQL_AFTER` runs on `dispatch` once `loadgen continuation-cost` has returned and the
  cost run's outputs are in the bucket, before the verdict: a quiet database that holds the run's
  continuations. Its output is `sql-after.log`.

A statement that fails ends the run with 4, a harness failure, naming the file and its log; the
after hook's failure takes the verdict's place, after the cost run's outputs reached the bucket. A
run with either hook is a measurement of a candidate, not the continuation cost run at the head. A
run with neither is the same as before: no `sql-*` file and no line of them.

```bash
gcloud storage cp <index>.sql <explain>.sql gs://<build bucket>/in/infra-7641/
CONTINUATION_RUN=explain-1 CONTINUATION_SQL_BEFORE=gs://<build bucket>/in/infra-7641/<index>.sql \
  CONTINUATION_SQL_AFTER=gs://<build bucket>/in/infra-7641/<explain>.sql \
  bash continuation-run.sh render cost >"$TMPDIR/infra-7641-explain-1.yaml"
gcloud storage cat "$CONTINUATION_BUCKET/explain-1/sql-after.log"
```

The copy's variant renders the same Job for namespace `dispatch-scratch` of cluster `dispatch`,
with the Secret, its key and the caller that the copy's instructions name; the role that needs the
run posts the rendered manifest on the copy's issue, which the header of `continuation-run.sh` names,
and INFRA's controller dry-runs and creates it there:

```bash
CONTINUATION_RUN=copy-1 CONTINUATION_COPY_SECRET=<its Secret> CONTINUATION_COPY_SECRET_KEY=<its key> \
  CONTINUATION_COPY_CALLER=<its caller's login> bash continuation-run.sh render copy >"$TMPDIR/infra-7641-copy-1.yaml"
kubectl -n dispatch-scratch create --dry-run=server -f "$TMPDIR/infra-7641-copy-1.yaml"
kubectl -n dispatch-scratch create -f "$TMPDIR/infra-7641-copy-1.yaml"
CONTINUATION_RUN=copy-1 KUBECONFIG=<cluster dispatch's kubeconfig> bash continuation-run.sh bed <the Job's name> dispatch-scratch
```

The render names the session `OMP_SESSION_ID`, `DISPATCH_SESSION_ID` or `PI_SESSION_ID` holds, a
36-character id, and `OMP_SESSION_TITLE` its title (default `INFRA-7641 continuation <mode> <run>`).
Create a `builds` Job only after the dry run prints `kueue.x-k8s.io/multikueue`, and follow it as
the deployment's heavy-work page says: the worker deletes the pod and its log seconds after the Job
ends, so the bucket and Cloud Logging keep what it said.
