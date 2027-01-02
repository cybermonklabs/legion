**Approved at `e128a6c1c78488adf1e2d7d550ef7e2ced68f064`.** From the new release alone I found one way for a reader without access to get lines of a private file. It needs an answer that nobody has seen GitHub send, and it does not hold this change: see "missing id" in the last section.

I read `1bec3f7587..49807fcd3dd` whole over three rounds, in this round `2a59b0ea19d..49807fcd3dd`, and the merge of `main` in `e128a6c1`.
Applied from the base at 1bec3f7587: AGENTS.md, CONTRIBUTING.md, packages/envoy/AGENTS.md, packages/envoy/ARCHITECTURE.md

## What I checked

Runs on the build cluster at `49807fcd`. `e128a6c1` adds only `main`: our part of the diff is the same before and after the merge, nothing was solved by hand, and what `main` changed in our folders does not touch this code.

- **Whole packages:** `github` (110 tests), `api/tests/github` (141) and `githubapp` (1,074, and 3 skipped that need the real GitHub) pass.
- **Required outcomes:** a read that learned "private" gives its lines to nobody without access, also beside another read's "public", in a recheck, and when GitHub fails afterwards. Two reads that agree are both stored. The recheck uses the same `Publish`. Each read keeps its limit of 30 seconds. No rule about who sees what changes, and no table does.
- **My two points of `2a59b0ea`:** both of my tests pass now. When I take out either new rule, a test of this pull request and mine fail.
- **45 seconds of concurrent calls of the store** on two names that change hands all the time: 884 answers stored, 493 files served to everyone, no wrong line and no deadlock.
- **Each of 15 other parts of the repair taken out at `2a59b0ea`:** a test fails for 14. The exception is the cache lock before the deletion, and my own test does not show that one either.
- **The browser tests and the program of orders** did not run again after `2a59b0ea`, and need not: none of their orders reaches the new code. The fake GitHub of the browser tests always sends the id, and no order leaves a file without a visibility row.
- **`ci`:** the vets for Linux and macOS passed at `49807fcd`. Its one failing test there was broken on `main`, and #22157 repaired it. At `e128a6c1` `ci` passes.
- **Reviews by two fresh readers:** the structure review approves. The correctness review asks for changes. Two of its points need an old server and are the limit below. The third is the smaller point on a missing id beside an error.
- No check of the issue names this pull request. All seven threads are answered and resolved.

Runs: `20270102T035630Z-49807fcd3dd5-0ba7` (this head), `20270102T021405Z-2a59b0ea19d3-22c2` and `20270102T022750Z-2a59b0ea19d3-f39a`.

## Known limit, accepted by the architect

While old and new servers run together, an old server can still do what `main` does:

Shown by my test, with `Publish` of `main` beside the new code:

- Its late answer stores a file of the earlier repository, after a new server has stored the id of the one that took over the name. The file then counts as one of the new repository, also after the rollout.
- It drops its late "private" and keeps the file, so the "public" of a new server opens that file.

Read in the code, not tested:

- It stores the new id itself and does not delete the files of the earlier repository.
- It stores its "public" after a newer "private" of a new server.

A wrong "public" stands for up to 24 hours, or until an event of GitHub. A file under the wrong id stays until something deletes it. A reader needs no commit and no path for either: a comment with a link to the file is enough. The description says that this lasts "until the rollout ends", which is too short. The architect accepted the state until the migration of `unused-writes` cleans it up.

**The statements for that migration, in this order and in one transaction,** once no server without this change runs any more:

```sql
update public.github_repository_generations set generation = generation + 1;
select pg_notify('dispatch_github_authority', '');
delete from public.github_snippet_files;
delete from public.github_snippet_refs;
```

- The first ends every stored visibility and every proof of access. The second makes each server drop its copies in memory.
- The generations come first because `Publish` locks a generation before it touches the files.
- I ran them on PostgreSQL 18.7 with the tables of the baseline. A stored "public" and a proof stopped counting, both tables were empty, and a listener got the notification. Beside a transaction that held a generation and then deleted a file, they waited and finished.

## Smaller points, for the next change

- `packages/envoy/ARCHITECTURE.md`, the sentence on an answer without an id: its reason is not right. After such an answer the name keeps no id in `github_repository_generations`, so any event that names ids does end it (`authority_events.go`). The true reason is that nothing says whose lines they are.
- `github/snippets.go`, `storeVisibility`: a stored id of 0 counts as another repository even when the name has no files, and then GitHub is asked once more. `coalesce(nullif(v.repository_id, 0) <> $3, exists (...))` would treat it like a missing row. Nothing leaks either way.
- `github/snippets.go`, the comment on `Publish`: "the stored id" and "the name keeps no id" are about two tables. Naming them would help.
- No test row fails if the new case in `GitHubSnippetPublication` is limited to linked readers, because no row looks at the other file after the app's own read.
- `api/core/github_snippet.go`: the three checks for a missing `publication.Decision` can no longer be true.
- `githubapp/repository_authority.go` and `file_at.go`: look for the missing id before the errors. An answer with "private", without an id and with an error counts as a failed request today, so it ends no "public" that stands. `main` does the same, and nobody has seen GitHub send it. The architect gives this to `unused-writes`, with one test.
- After an answer without an id, a browser can keep "no lines" for up to a minute longer than the server does.
