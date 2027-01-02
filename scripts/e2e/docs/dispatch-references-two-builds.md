# dispatch-references-two-builds.sh

Dispatch's reads of links, comments, questions and documents answer, byte for byte, what the merge base's build answers, and none that is counted touches more pages of the database.
Two real `envoy-dispatch` binaries serve one loopback PostgreSQL that the caller names, the way a rolling release serves both at once: the build of the commit `--base-commit` names (for a pull request, its merge base with `main`), taken with `git archive` into the run's own work directory, and the build of this checkout.

```sh
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  scripts/e2e/dispatch-references-two-builds.sh --base-commit <rev> [--sample FILE | --shapes SHARE]
```

## What a run does

The base build migrates the empty database and seeds a public project and a private project (with private access rows written by SQL where no route writes them):

- issues with documents, blocks, typed pointers (listed and unlisted), removed blocks, comments, messages and asks linking in both directions;

- a document, a comment and a message whose link moves to another block, a comment that loses a part, a deleted comment, an answered question, and a status comment that names an issue of the private project;

- a comment and a question that `PUB-2`'s conversation shows, both with changed words, and a check and a task that serve its requirements;

- a document that cites `PUB-2` in a passage with a footnote, and one whose links no block holds, because they stand in a block with an id of over 256 bytes;

- a comment and a question whose second part holds the word that a search asks for, so that the answer names that part.
  They are short, because the development embedder finds a long text too unlike one word;

- a question and a comment on a document of the project, a decision that shaped a block of the spec, and a proposed lens;

- a lens with a finding that cites an issue, and a lens on `PUB-2` that alice reserves for herself through `POST /api/v2/issues/{key}/lenses`.

The seed waits for its documents to settle, since that makes the question a document holds, and the base build then starts again with a settlement delay of an hour, so that no answer moves between two comparisons.
For the same reason both builds hold back for an hour the notice that Dispatch writes as an event of the issue 30 seconds after an edit.
Both builds run Dispatch's development embedder, so that a search also reads by meaning, and a comparison that asks a search first waits until the search has taken in every text.
That takes up to half a minute after an edit: a pass of the server that runs each 30 seconds cuts a text into the pieces that are embedded, and `GET /api/v1/comments/{id}/blocks` says `none` for a part until then.
`GET /api/v1/search/results` is asked four times for each text: as it is, by words alone, for issues alone, and with `Dispatch-Meaning-Vector-Arms: on`, since a statement of its own answers each.
This build starts beside it and migrates forward.
Six readers are authenticated through `two_builds_identity`: signed-in author/owner, full and limited members on and off the private project's access list, and the shared agent bearer.
For each of them both builds' status and raw response bytes are compared.

The base build then writes each row of its mutation table (`link-added`, `link-removed`, `block-removed`, `block-restored`, `item-block`, `held`, `listed`, `deleted`) while this build serves, and both builds are compared after each write.

A comparison that fails shows the first difference and then names every read that differs.
The first one also fails as vacuous where a read answers no reader anything or never a second page, where `PUB-2`'s closure or `notes-md`'s references are empty, or where alice's `GET /api/v1/references?to=dispatch://PUB-2` holds no more edges than bob's (the lens she reserves gives her an edge he does not read).

## The reads

Each comparison runs in one Bun process, `dispatch-references-two-builds.ts`, which reads the manifest the script writes for it and takes the agent bearer from its environment.

After every write it asks `GET /api/v1/issues/{key}/references` (versions absent and `latest`), `GET /api/v2/issues/{key}/references` (`relation=links`, `linked_from`, `members`), `GET /api/v1/references` and `GET /api/v2/references` (`to=` and `from=` for every node kind, bare, with `kind=mentions`, and with `since=`/`after=`), and `GET /api/v1/artifacts/{id}/references` for every document.
A row of `GET /api/v2/issues/{key}/references` that names its `relation` in this build's answer alone is compared without that member.

The first comparison and the one after the last write also ask every entry of the table `itemReads` in that file, and a new read is one entry there.
It holds the reads of an issue, a document, a comment, a question, a message, a node, a project and a search, among them a part and its editions, a part that an edit removed, the history of a comment in both versions of the API, its corrections and their total, the comment lists with the replies to a part, an issue's decisions, and the four forms of its tree.
The reads named above it stand outside that table, because they run after every write; `to=` is in both, since the table also reads it on and asks it with trees.

- Each entry is asked plain and with the header `Dispatch-Trees: 1`, which on a sample the author alone sends.

- `readOn` follows a list for up to four pages.

- `past` asks again with `as_of=`, at a time before the links moved and at one after, and compares the header `Dispatch-As-Of-Absent`, which names what the past answer leaves out.

- `header` names a response header that is compared with the body.

- `varies` names the values that change with each request, which are left out.

- `counted` marks a read whose pages are counted: the lists of links, the counts of references, an issue's decisions, and the parts of a comment.

- `treesCounted` also counts the first page of the read with `Dispatch-Trees: 1`, where a statement of its own then looks for passages with a footnote.

A read that answers 503 `REFERENCES_TIMEOUT` during the concurrent pass is not asked again under the same load; its item is kept aside and asked again at idle, one item and one build at a time, up to four more times before the answers are compared, and a build that still times out at idle fails the comparison.

## The pages

Last, both builds start again behind [`lib/statement-pages.ts`](./lib/statement-pages.md), a relay that adds up the pages PostgreSQL reports for each statement.
The run prints how many pages each counted read touches on either build and how long a search at a past time takes.
It counts for alice, and for bob, who does not read the private project and so takes other conditions.
A list that is read on is counted twice: its first page alone, and all the pages read.
The run fails where a read touches more pages on this build.
For each read that touches more or fewer, it names the three statements that differ most.
It only prints the time of a search, since two equal builds can differ by more than a tenth there.

After a first read that does not count, the builds take turns at each read, three times or more.
Each statement counts with its least pages, and only where it ran in every turn.
The servers run the role `api` alone, so that no background pass over a large table is counted.
That role still runs some statements without a request: the run first watches both builds at idle for twice 15 seconds, and leaves out and prints the statements that ran both times.
While the sums differ the turns go on, up to 15, so that a difference stands only where it stays.
A read that both builds answer with 404 is left out, and one that a single build answers with 404 fails the run.

A page counts whether it was in memory or on disk, and so does a temporary page, which a large sort or hash writes and reads.
The run first does a `vacuum (analyze)`, without the limit of 30 seconds that Dispatch gives its role for each statement: a large database takes longer.
The pages that planning touches do not count, and each statement is planned for its own values (`plan_cache_mode=force_custom_plan`), so that both builds plan alike.
It runs without parallel workers and without shared sequential scans, which return rows in another order on each run: the next statement looks its ids up in that order, and touches a page more or less.
So the count does not show what a change costs a background pass, or a statement that production would run in parallel.

## Data of production's size

With `--sample FILE` it runs instead on a copy of a deployment's database (a restored production-size copy, for example), over the issues FILE names, one key a line, and neither empties the schema nor writes the fixture.
It makes the project that holds the most sampled issues private, and compares both builds for each reader over the sampled issues and the documents, comments, questions and messages it picks from them, the most cited documents and questions first.
A difference there prints the names of the members that differ and none of their values, and no title or name of a document is printed.

With `--shapes SHARE` it makes that data itself in the emptied database: `cmd/dispatch-seed` at the scale SHARE, and 11 issues with as many links as the 11 busiest issues of a production, each count times SHARE.
1 is production's size, and 0.01 is a trial.

## What it needs

The role of its database must be a superuser, which alone may load `auto_explain`.
While the answers are compared, each build closes a connection to the database after a minute.
PostgreSQL keeps on a connection the plan of each kind of statement that it served, and over all these reads that grows past 10 GiB.
The run holds free ports of its own; `REFERENCES_TWO_BUILDS_BASE_PORT`, `REFERENCES_TWO_BUILDS_HEAD_PORT` and `REFERENCES_TWO_BUILDS_ENVOY_PORT` set them, each refused when something already answers on it.
Through `legion-remote-test` with `--postgres-data-disk`, give it `--postgres-mem 10Gi`: at the runner's default of 3Gi there, PostgreSQL is killed for memory during the first comparison, and both builds then answer 500 at whatever forms they read at that moment, with `pgconn.ConnectError` in their logs.

`lib/two-builds.sh` is the harness of this proof and of `dispatch-historical-search-two-builds.sh`.
Running the proofs at once takes a database each: each resets its own `DATABASE_URL`'s public schema, so one database given to two of them leaves each build migrating a schema the other emptied.
