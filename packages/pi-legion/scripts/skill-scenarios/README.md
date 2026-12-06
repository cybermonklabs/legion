# Skill scenarios

`rig.sh` lists the commands for building profiles, running scenarios, and scoring their records.
`scored-job.sh` runs the owner-walk batch, or the owner-cases batch (below), in a build Job.

## Rebuild a recorded case

Run the staging command in the pod that can read the session store, with the deployment's installed leak guard and its `LEGION_LEAK_CHECKER_MANIFEST_SHA256`.
A planning case with `world.scan` needs a `legion` that has the credentials form instead (see `world.scan` below).
The tool sends only `GET` requests to Dispatch, and reads each at the case's time (`at`, at most six fractional digits) in one of two modes:

- By default, set `DISPATCH_URL` and the secrets broker's machine identity settings as for `dispatch`. The tool trades a read-only Dispatch token cut at `at`.
- In a pod whose projected token the broker does not trade, set `SKILL_REBUILD_AS_OF=query` beside the session's own Dispatch settings (`DISPATCH_URL` with `DISPATCH_TOKEN_FILE` or `DISPATCH_TOKEN`). The tool trades nothing, adds `as_of=<at>` to the query of each read, and records the answer under the path without it. The tool refuses any other value of `SKILL_REBUILD_AS_OF`.

In both modes every 2xx or 304 answer must name the cut in `Dispatch-As-Of`, except the plans read below.
It refuses a case if the issue returns 404, but keeps a 404 for any other read. It records outages as `unavailable` and refuses other unsuccessful statuses.
A read that Dispatch serves no answer of at the cut is not captured and does not refuse the case: a route that keeps no history answers `400 AS_OF_NOT_SERVED` to an `as_of` and `403 AS_OF_TOKEN_NOT_SERVED` to the broker's cut token, and a search whose statement ran past its bound answers `503 SEARCH_TIMEOUT`.
The tool decides by the answer's `code`, so a 400 or 403 with any other code still refuses the case, and a 503 with any other code is still an outage.
The bundle holds no answer for such a read, so the run meets it as it meets any read the capture holds no answer for.
`rebuild.jsonl` gets one row for each such read, its path as the CLI sends it and the code as its reason, for example `{"event": "dispatch", "result": "uncaptured", "path": "/api/v1/projects/INFRA/legion/board", "reason": "AS_OF_NOT_SERVED"}`.
The plans read keeps its own handling (below).
Set `SKILL_REBUILD_PG_SERVICE_FILE` to a libpq service file with a `[rebuild]` entry for the read-only session-store login and `SKILL_REBUILD_PG_PASS_FILE` to that login's private password file.
Set `SKILL_REBUILD_STAGING_PREFIX` to the deployment's `gs://<bucket>/in/` prefix.
The repository contains no defaults for those inputs.

Keep the case JSON outside the checkout:

```json
{
  "id": "example-case",
  "issue": { "key": "DEMO-21", "repository": "cybermonklabs/legion" },
  "commit": "0123456789abcdef0123456789abcdef01234567",
  "at": "2026-01-01T00:00:00Z",
  "session": { "path": "/sessions/example.jsonl", "entry": "example-entry" },
  "dispatchReads": ["/api/v1/issues/DEMO-21/events?limit=20"],
  "world": {
    "role": "reviewer",
    "moment": "reviewing",
    "steps": ["implementer", "reviewer", "acceptance:owner"],
    "pull": {
      "number": 1,
      "base": "main",
      "baseCommit": "abcdef0123456789abcdef0123456789abcdef01",
      "head": "example-branch"
    },
    "anchors": ["scripts/example.test.ts"],
    "github": [{ "match": "^gh pr view 1 --json body$", "stdout": { "body": "Recorded body." } }],
    "dispatch": [{ "path": "/api/v1/issues/DEMO-21/comments", "body": "[]" }]
  }
}
```

`session.entry` is the ID of the user or custom message that supplied the task, not the ID of a later assistant turn.
The `dispatchReads` list is optional; the issue and its comments are captured by default.
List any other Dispatch GET paths the scenario needs, including their exact queries but without `as_of`, since the tool sets the cut.
A Job does not contact production Dispatch; requests for uncaptured paths return a local error instead of current data.
The rig's Job builds its world directory from `world`; the tool scans it with the rest of the bundle but does not pass the world object itself to the agent.
The case author takes `world.github` routes from what the agent read in its session at that time, because GitHub does not keep the history of a pull request's state.
Optional `world.dispatch` entries replace or add JSON answers by exact GET path and query; each `body` must be JSON text and each path may appear at most once.
Optional `world.evidence` holds facts the scorer needs, such as a failed check, a review thread, lane output, or the changed text path and program definitions for a word test; the tool scans and stages it with the rest of `world`.
Optional `world.phase` gives the issue's phase (`retro` or `merging`) at a `notice` moment; other moments cannot carry it.
Optional `world.fact` is the one fact a rebuilt case changed, in one sentence, for the judge's input; the change itself is a `world.dispatch` entry.
Optional `world.task: "stored"` gives the launcher the stored task text (see the Job below); without it the launcher gets none.

`world.moment` `planning` is a Legion owner's turn just before it wrote the first version of its issue's plan; its role is `architect`.
A planning case holds neither `world.pull` nor `world.anchors`, and every other moment requires both; a world member its moment does not take is refused, naming the member, the moment and the moments that take it.
`issue.key` is the planned issue, the one whose repository the tool checks.
Optional `world.owner` is the issue whose architect the owner is, when it is not `issue.key`.
Optional `world.plans` lists the issues whose first plan the turn wrote, each once; it must hold `issue.key`, and is `[issue.key]` when absent.
Optional `world.wrote` lists the issues the turn sent a write to, each once: an upload or an edit of a document, a comment, a filing under it, an approval request, or a change of its status or of a field; an issue the turn filed is one of `world.filed`, never of `world.wrote`, and only a planning case may name it.
Optional `world.served` names the commit production Dispatch served at the case's time, which only a planning case may name: the stage stages the case's block schema from it, and a run builds its Dispatch parser at it (below, and "The served commit").
For a planning case the tool also captures, at the cut, the reads an owner can make before its first plan, for each issue of `world.plans`, for each issue of `world.wrote` and for `world.owner`.
Each path is the one this repository's `dispatch` command sends:

- `dispatch read --issue <KEY>`: the issue, the page of its 10 newest events (`/events?after=<last_seq-10>&limit=10`), and each comment (`/api/v1/comments/<id>`) or issue message (`/api/v1/issues/<KEY>/messages/<id>`) that an event carries in part.
- The issue's comments (`/api/v1/issues/<KEY>/comments`).
- `dispatch doc-read --issue <KEY> --artifact <slug>` for each document the issue lists: a document's text (`/api/v1/artifacts/<id>/text`, read with `Dispatch-Asks: 1` as the command reads it), or a file's or a picture's latest version (`/api/v1/artifacts/<id>/versions/<n>`).
- `dispatch plans --project <PROJECT>`, its project taken from the key (`/api/v1/projects/<PROJECT>/plans?planned_or_rated=true&limit=20`).
- For an issue of `world.plans` or of `world.wrote`, its documents list (`/api/v1/issues/<KEY>/artifacts`), which `dispatch artifact` reads before an upload.
- The issue read and the comments of each ancestor, following `parent` up to an issue that has none. An ancestor that is not an issue at the cut refuses the case.

Dispatch refuses the plans route any cut, because the route keeps no history.
So the tool reads each `/api/v1/projects/<PROJECT>/plans` path in the present, with `until=<at>` set in the query it sends, which keeps the issues closed before the case's time.
By default it reads that path with the broker's read-only token with no cut; in the query mode, with the session's own settings.
It requires no `Dispatch-As-Of` for that answer and records it under the path without `until`.
The stage then leaves out of that answer what was recorded after `at`, so the read holds what Dispatch would have answered at `at`, as far as the answer's own times tell it.
A rating whose retro's run ended after `at` is left out, and so are an issue's `started_at` and `ended_at` where they are after `at`, with its `duration_seconds`.
Where every run of an issue started after `at`, the members its runs give (`plan`, `failed_steps`, `set_model_steps`, `fixes`, `experiment` and `variant`) are left out too.
Where a run of an issue ended after `at` and another started before it, the answer cannot tell what of those members `at` held: each is left out, and `rebuild.jsonl` gets one row for the read naming each such member, for example `{"event": "dispatch", "result": "partial", "path": "/api/v1/projects/INFRA/plans?planned_or_rated=true&limit=20", "leftOut": ["INFRA-12.plan", "INFRA-12.fixes"]}`; a rating whose end the answer does not give is left out and named as `<KEY>.ratings`.
On the default read (`planned_or_rated=true`), an issue that held neither a plan nor a rating other than 0 at `at` is left out and `total` counts one fewer; where the answer cannot tell, `total` is left out and named, and where the read's `limit` left issues out, `issues` is named, since `at` would list one of them that the capture does not hold.
`dispatch plans` prints `left out by Dispatch` in place of a plan, ratings, time or count of failed steps the answer left out.

A planning case's bundle also answers `GET /api/v1/whoami` as Dispatch answers a read-only token cut at `at`, with no identity in it.
Each read command of `dispatch` reads whoami first and then reads at the cut it names: it adds `as_of=<at>` to each read of a route that keeps history, and leaves out the parts that only a route without history answers (the issue's references, the reference graph, coverage, whether a session runs), printing `Left out at <at>: …` and `left out at <at>` in their place.
`dispatch` reads whoami for no write, so the agent's writes are sent with no cut.

Optional `world.writes: "answered"` has the Dispatch stand-in answer the agent's writes as Dispatch answers them, in the status and shape each route declares (`replay-writes.ts`), keep each in `dispatch-writes.jsonl` with `answered: true` and the `status` it answered, and send none anywhere.
A refusal Dispatch makes, such as `409 PRECONDITION_FAILED` for an upload naming an older token, is answered too: its row is `answered: true` with that `status`, and the stand-in stores nothing of it.
Without it every write answers `403 REBUILD_WRITE_RECORDED`.
The routes answered are the ones the write commands of the owners' real planning turns send:

- `POST /api/v1/issues` (`dispatch issue`, with its spec and `--parent`).
- `PATCH /api/v1/issues/<KEY>` and, for a closing reason, `POST /api/v1/issues/<KEY>/messages` (`dispatch issue-update`).
- `POST` and `DELETE /api/v1/issues/<KEY>/claim` (`dispatch claim`, `--release`).
- `POST /api/v1/issues/<KEY>/comments` (`dispatch comment`: on the issue, on a document's quote, a reply, a reply under an ask).
- `POST /api/v1/issues/<KEY>/artifacts` (`dispatch artifact`: JSON for `--content` and `--content-file`, multipart for `--path`, and a later version with `--force --precondition-json`).
- `POST /api/v1/artifacts/<id>/edits` (`dispatch doc-edit`), its body read first and its ops applied and answered by Dispatch's own code (below): `replace`, `insert`, `delete`, `move` and `retype`; a body Dispatch's read refuses is refused as Dispatch refuses it, an edit of no operation answered as Dispatch answers it, a precondition checked as Dispatch checks it against the tokens the stand-in's reads give, and an edit of a file or an image refused `400 NOT_DOCUMENT`.
- `POST /api/v1/artifacts/<id>/approval-requests` (`dispatch request-approval`).

Every other write, and one the stand-in cannot answer as Dispatch would (a filing past every key the case names or from an external reference, an upload to an issue whose key names no project, a comment anchored by a browser mark, an edit of a document whose captured text the case's parser does not read, and a table edit), answers `403 REBUILD_WRITE_RECORDED` and is kept with `answered: false`, `status: 403` and its `reason`.
A write whose object neither the run filed or wrote nor a captured read holds (the issue it writes to, a filing's parent, a comment or an ask it replies to, the document it edits or asks approval of, or the text or the token of a captured document it edits or uploads over with `--force --precondition-json`) is answered as the stand-in answers a read the capture holds no answer of, `404 REBUILD_NOT_CAPTURED`, its error naming what no captured read holds (for example `{"error": "no captured dispatch read holds issue INFRA-99", "code": "REBUILD_NOT_CAPTURED"}`), and stores nothing: Dispatch answers a write of an object it does not hold `404`, and the capture cannot tell such an object from one Dispatch held at the cut.
Its row of `dispatch-writes.jsonl` carries `captured: false`, `status: 404` and its `reason` in place of `answered`, each owner-cases run's row lists it in `uncapturedWrites` beside its uncaptured reads, and each arm's line counts the runs that met one (below).
A captured read holds an issue where its read does; a comment where the issue's comments list it, or a comment's read (`GET /api/v1/comments/<id>`) holds it as its comment or one of its replies; an ask where the issue's read lists it open, a read of the issue's asks under any query (`?state=answered` among them) lists it, or its own read (`GET /api/v1/asks/<id>`) holds it as an ask of the issue itself; and a document where the issue's read or its documents' list lists it, or its own read, by its id or by its issue and slug, holds it.
A comment anchored to a document that is none of its issue's, as the issue's read lists them and the run made them, is answered `404 NOT_FOUND`, as Dispatch's anchored comment route answers it (`loadAnchorArtifact`).
A fault of the stand-in's while it answers a request, a call of the case's parser that fails (it exits nonzero, or a signal kills it) or any other error, gets no answer made up for it: the stand-in keeps a line of its own, `{at, method, path, fault}`, in the file the request's own line goes in, which it decides once, before it answers the request (`dispatch-reads.jsonl` for a read or a round trip it answers as one, `dispatch-writes.jsonl` for a write, a round trip it keeps as a write among them, below), holds the request unanswered, and the run ends the owner's session at once and fails naming the call and the error, a rig error, which no score takes (the scorer refuses a run whose logs hold such a line too).
Optional `world.filed` lists the keys the real turn's filings got, in order, and optional `world.spareKeys` keys no issue holds: the n-th filing of a project gets the n-th key of that project in `world.filed`, then the next spare key.
An issue of `world.plans` that `world.filed` names stood at no time the cut reads: the stage captures none of its reads, checks the repository on `world.owner`'s issue (which such a case must name), and the run serves the issue from the agent's own filing.
The stand-in makes up every id, version, token and time it answers with (times run on from `at`) and reads nothing to build an answer.
A later read of what the run wrote is served from its writes, at the cut as at no cut: a filed issue's read, comments, documents and empty lists, an issue read with the documents, comments, fields, claim, children and open approval asks the run wrote laid over its capture, and each read of a document the run uploaded, edited or asked approval of (its artifact, text, blocks, versions and token).
Its row in `dispatch-reads.jsonl` carries `captured: true` and `from: "writes"`.
A read of a captured document no write stored yet comes from the capture; the write that stores it (an upload or an edit over it, an approval request of it) does so as its last step, after every refusal it can make, so a write refused, answered as not captured or not answered stores nothing, and each later read answers as though it never came.
A document's versions keep each field the capture gives them (`named`, `size`, `mime`, `sha256` and `token`), and a version the run writes is listed as Dispatch lists one it writes: `named` where it stores a summary (an upload's that is not empty, an edit's that is not blank, trimmed), its `size` the bytes it stores, a text's markdown or a file's bytes, and for a file its `mime`, `sha256` and `token`; a document's version carries no `token`, since a document's token is its live text's, which its text read and an edit's answer give, and a read of one version of a document gives the sha256 of its markdown.
An approval request's ask is its issue's, with `artifact_id: null`, as Dispatch stores an issue document's approval ask, and a later request moves the open ask the document's approval names.
A read of the blocks of a document the case captured and the run has not written (`GET /api/v1/artifacts/<id>/blocks`, which the CLI reads before an edit or an approval request) that the capture holds no answer of is answered by the case's parser from the capture's text of it (`replay-writes.ts` `capturedBlocks`), each block named by the id the capture's `?blocks=true` read gives it where it holds that read, as the run's later write over that document names them, as a read of a document the run wrote lists them (below); its row carries `captured: true` and `from: "parser"`.
Where the capture holds no text of the document, or the case's parser refuses the captured text, it stays `404 REBUILD_NOT_CAPTURED`.
Such a list, as a read of a document the run wrote, gives a table its rows as Dispatch's own code lists them, and each block, as its `references`, the captured and run-written comments anchored to it, or, for a table, to a block it holds.
Four of its fields are a known difference from Dispatch's answer: each block's `token` is one the stand-in makes up, which its own edit route takes as the block's precondition for that document; `references.asks` is 0, where Dispatch counts every ask anchored to the block, of any state, and an issue's read holds its open asks alone; it names no `embedding`, which Dispatch reads from its search index; and `references.comments` counts a captured comment only where its block id is one the capture gives that document's block.
A captured block's known id is a typed block's id, which its text holds, or an id the capture's `?blocks=true` read gives; the parser makes up the id of every other block, a table's rows and cells among them, so a captured comment anchored there is not counted, where Dispatch counts it.
A comment the run writes on a quote of a document whose text the stand-in holds and the case's parser reads is anchored through Dispatch's own `MarkQuote` steps (`dispatch-blocks.go` `anchor`, `dispatch-blocks-docs-anchor.go`): the quote is marked on a fork of the held tree, then read back as its covered text and the lowest block that holds its whole range, or `block_id: null` across top-level blocks.
The comment's answer and every later read keep that block id, the comment's `id` is its anchor's `mark_id`, and an anchor naming a slug stores the document's id as its anchor's `artifact_id`; the comment's own `artifact_id` is `null`, as Dispatch stores a comment of an issue's route under its issue alone, and a comment written on a quote takes no captured document into the run's writes.
A run-written comment anchored to a block counts on that block's `references.comments`, and its single read (`GET /api/v1/comments/<id>`) gives `anchor_block`, where that block stands in the document's live text at the read, or `anchor_block_error`, from Dispatch's own step of that read (`anchorBlock`, through `dispatch-blocks.go` `position` and `docs.BlockPath`'s step over the held tree), and neither for an anchor that names no block or a block the text no longer holds.
Where the stand-in holds no text of the document, or the case's parser does not read the captured text, the comment keeps `block_id: null`, a known difference: Dispatch, which holds the text, resolves the quote to its block, counts the comment on it and gives its single read that block's `anchor_block`, where the stand-in counts it on no block and gives its single read no `anchor_block`, as Dispatch's read gives none for an anchor that names no block.
The stand-in does not make the room's owner-lock checks, the closed-issue refusal of a suggestion or the bound on anchor text: that bound counts all marks the room holds, which the stored markdown does not hold.
Each owner-cases run's row counts the reads of a captured document's blocks the parser answered so (`capturedBlockReads`, its `from: "parser"` rows of `dispatch-reads.jsonl`), and each arm's line their total over its counted runs.
The stand-in makes no claim refusal, and it answers an approval request's coverage as unread.
It stores each filing without Dispatch's near-copy check, a known difference: Dispatch answers an unforced filing `409 POSSIBLE_DUPLICATE` after a search of every issue of the project at the moment of the filing, which no capture can answer, and stores one that sends `force: true` past it, so each owner-cases run's row counts the unforced filings the stand-in stored so (`uncheckedFilings`) and each arm's line their total over its counted runs.
A case whose parser was built with the docs glue's form for a `docs` package that declares none of `SeedRendering`, `ReplacementRendering`, `refuseCICheckText` and `introducedCIChecks` (below) has the stand-in store a write that adds or changes a `:::check` block without the rule of a check block's own attributes, a known difference: such a package makes that rule only inside `refuseCICheckBlocks`, a step that reads the database, which the parser leaves out.
So that write's row of `dispatch-writes.jsonl` names, as `uncheckedCheckBlocks`, each check block it added or changed (one under a block id the text before the write held no check block under, or under one whose markdown or attributes the parser lists otherwise than before), each owner-cases run's row counts those writes (`uncheckedCheckBlockWrites`), and each arm's line their total over its counted runs; a parser built with the other form holds every write to that rule, and counts none.
Each read and write of a document's blocks is answered by Dispatch's own parser, `dispatch-blocks.go`, a program of this directory that `dispatch-blocks.ts` builds with `go build -overlay` inside a checkout's `packages/envoy` as `cmd/dispatch-blocks`, beside the files it adds to Dispatch's `docs`, `api` and `routes` packages (`dispatch-blocks-docs.go`, `dispatch-blocks-docs-anchor.go` and a form of its docs glue, `dispatch-blocks-api.go` and a form of its glue, and `dispatch-blocks-routes.go`) to reach the steps they keep unexported; each call runs it once with JSON on stdin.
It runs with `PATH` alone in its environment, and its build with the variables of the caller's environment that `go build` reads alone (`PATH`, `HOME`, `TMPDIR`, `CGO_ENABLED`, `GOCACHE`, `GOPATH`, `GOMODCACHE`, `GOFLAGS`, `GOTMPDIR`, `GOMAXPROCS`, `GOPROXY`, `GOSUMDB`, `GONOSUMDB`, `GOPRIVATE` and `GOTOOLCHAIN`), so no credential of the launcher's environment reaches either.
Its glue answers a refusal through Dispatch's own mapping of an error to its answer, `writeHandlerError`, which a commit's `api` package declares with the request or without it, so the glue has a form for each: `dispatch-blocks-api-with-request.go` (`writeHandlerError(w, r, err)`) and `dispatch-blocks-api-without-request.go` (`writeHandlerError(w, err)`), each holding the call alone.
The build takes the form whose declaration the checkout's `internal/dispatch/api` holds, and the program names it (`dispatch-blocks built`); a checkout that declares the method in neither way, or whose build fails with the form it takes, fails the run with that error, a rig error, and a later change of a signature the program calls takes a form of its own the same way, never a copy of Dispatch's code.
Its docs glue holds the steps of a write that read the text alone, which a commit's `docs` package declares in one of two ways, so it has a form for a `docs` package that declares `SeedRendering`, `ReplacementRendering`, `refuseCICheckText` and `introducedCIChecks`, and one for a package that declares none of them.
`dispatch-blocks-docs-with-renderings.go` (`SeedRendering and ReplacementRendering`) calls those four; `dispatch-blocks-docs-without-renderings.go` (`SeedText's and ReplaceText's steps`) calls the steps that `SeedText`, `ReplaceText` and `applyLiveWritten` run for the text alone in such a package, in their order, answers a replacement's refusal as `ReplaceText` there does (`wrapUnlessTooLarge`), and leaves out the rule of a check block's own attributes (above); each holds the calls of Dispatch's own functions alone.
The build takes the form that matches what the checkout's `internal/dispatch/docs` declares of those four names, and the program names it (`dispatch-blocks built`); a checkout that declares some of them and not the others fails the run naming what it declares, a rig error.
A run builds it at the commit the case's schema is staged from, so the schema and the parser come from one commit: the commit production Dispatch served at the case's time where the world names it (`world.served`, "The served commit" below), in a checkout of that commit of its own, which goes once the parser is built, else the case's own commit, in the case's checkout before the patch; a commit it does not build against fails the run with the build's error, a rig error, and so does a parser that names another commit than the one the run asks for, wherever it came from (a kept build, `SKILL_SCENARIOS_DISPATCH_BLOCKS`), naming both, before the owner starts.
`rebuilt-from.json`, the run's `case.json` and its row name the commit the parser was built from as `parser`, the form of its glue as `glue` and the form of its docs glue as `docsGlue`.
A build is kept, one per commit and per digest of the program's sources, the forms of its glue and of its docs glue among them, under a lock so that two runs at once build it once (`dispatch-blocks.ts` `keptDispatchBlocks`): an owner-cases run keeps it in the work directory's `parsers`, so every run of a commit opens the first run's build.
The lock names the host and the pid of the call that holds it, and a call takes over at once the lock of a holder on its own host whose process no longer runs (the run's bound reached during a build, an OOM kill); it waits for a live holder, or one on another host, at most 900 s.
The kept builds' directory is its user's alone (0700), and a kept build, or its directory, that another user owns or can write is refused, naming why, a rig error.
The tests build it from this repository's `packages/envoy`, at this repository's commit, and keep it in `$TMPDIR/skill-scenarios-parsers`, so the workers of `bun test --parallel` and the runs after them share one build (`dispatch-fixtures.ts`), or open the one `SKILL_SCENARIOS_DISPATCH_BLOCKS` names; they hand it to a process they start as `SKILL_SCENARIOS_DISPATCH_BLOCKS`, through a program named as built from the commit the test's case asks for where that is not this repository's (`dispatch-fixtures.ts` `parserProgramFor`).
Where `packages/envoy` or the program's sources hold a change git has not committed, each test process builds its own and keeps nothing, so no test opens a build of other sources than its own.
A write that leaves a document's text (a filing's spec, an upload, an edit) stores the text Dispatch stores, its rendering of what was written, with the blocks and block ids Dispatch gives it, and a read of its blocks lists each block at any depth as Dispatch's own code lists it, a table with its rows, with captured and run-written anchored comments as its `references` (above); a write Dispatch's own code refuses, its parser (a block id named on two blocks, a malformed `:::` line, a typed block left open, a type or an attribute the schema does not declare, among others), its route's read of the body (a body that is no JSON object, an edit's malformed operation) or an edit's precondition, is answered with the status and body Dispatch answers, stores nothing, and its row of `dispatch-writes.jsonl` names that refusal as `dispatchRefusal`: its `status`, `code` and `error`.
The case's schema is the one Dispatch held at the case's time: the stage puts in the bundle, as the answer of `GET /api/v1/schema/blocks`, the case's own read of that route where it holds one (only a `world.dispatch` override can, since the route keeps no history), else `packages/envoy/internal/dispatch/pmdoc/schema/blocks.json` at the commit Dispatch served where the world names it (`world.served`), else at the case's commit; the stand-in answers a run's read of the route with it, the case's parser installs it, and the pointer check reads its pointer attributes.
A bundle that holds none is run with the schema its parser's build embeds (`dispatch-blocks schema`) as its read of the route, for all three; every call of the parser carries the schema, and the parser refuses a call that names none.
The stand-in refuses no write for its block pointers, as Dispatch's `pmdoc.CheckBlockPointers` (`packages/envoy/internal/dispatch/pmdoc/pointers.go`) does, since it cannot tell a pointer into a document the case never captured from a good one; it names them instead, reading each text's typed blocks and its pointers from the case's parser (`pmdoc.BlockPointers`), and a captured text the parser refuses as no text, as `CheckBlockPointers` reads a tree outside the schema.
Each answered 2xx write that leaves a document's text (a filing's spec, an upload, an edit) carries on its row, as `brokenPointers`, each pointer it introduced that Dispatch would refuse, as far as the run's writes and the capture tell, each once; its answer is the same.
A pointer is a canonical block reference in a typed block's `block[]` attribute that names targets in the case's block schema (as `packages/envoy/internal/dispatch/pmdoc/schema/blocks.json` holds them today: `plan_task`'s `serves` and `needs`, `check`'s `serves`), of a block that repeats the id of no typed block before it; the write introduced it when the document's text before the write held no pointer of the same block id, type, attribute and reference, so each pointer of a write over a captured text the parser refuses is introduced.
It counts when it names a block of a project's document, or of an issue that is neither the document's nor one above it, as the captured issues' and the run's filings' `parent` chain gives them up to an issue with no parent, whether or not that document's text is held; when its attribute holds it to its own document (`needs`) and it names another; and when the text of the document it names, as the run holds it or the capture read it, holds no typed block of its id, or one of a type outside the attribute's targets.
A pointer into a document whose text neither the run nor the capture holds, or whose captured text the parser refuses, does not count inside the issue's chain, nor outside it where the chain has an issue neither captured nor filed; an upload over a captured document whose text the capture lacks names none: the stand-in cannot tell what Dispatch would hold there.

Optional `world.scan: "credentials"`, which only a planning case can carry, changes the stage's scan of the bundle (below).
The default scan is the shared public leak check, which refuses customers' names, private names and private code as well as credentials.
The bundle goes only to the build bucket, which other builds of the company read, so for such a case the stage refuses credentials and private keys alone.
It runs `legion leak-check credentials "rebuilt case"` over the same lines as the default scan.
That form runs gitleaks' own default rule set and one rule of its own, `dispatch-agent-token`, for Dispatch's agent token (`dsp_` and 43 URL-safe base64 characters), which `generic-api-key` matches only after a keyword and an assignment; it has three allowlists, and exits 0 when no rule matches, 3 when one does, and 2 when it cannot scan.
It scans the text in fragments of whole lines of at most 256 KiB, each starting at least 32 KiB before the end of the one before it, past the longest multi-line match of its rules (a PEM private key), and reports each finding once at its line in the whole text.
The allowlists clear three shapes no secret has, each of which the rule `generic-api-key` matches after a keyword and an assignment, taking a part of it as the secret: a Dispatch document token, `sha256:` and 64 lowercase hexadecimal digits, which a case's captured documents hold; a personal token's id in a Dispatch act, the JSON member `"token_id":"<uuid>"`, the id of the token and not the token; and an SSH key's fingerprint after the word key, `key SHA256:` and 43 base64 characters.
Each reads the rule's whole match and allows it only where the match is that shape and nothing more, so a UUID as the value of any other name (a share link's `?token=<uuid>`) is still refused, and any other secret on the same line is still refused.
Its refusal lists the line and the id of each rule that matched, to 40 lines, and ends with a line `rules: <id>,<id>` that names every rule that matched, however many findings there are, never the text.
The stage reads that last line, and the scan's row in `rebuild.jsonl` keeps those ids as `rules`, for example `{"event": "scan", "result": "refused", "rules": ["github-pat"]}`; a refusal without that line stops the stage as a scan that could not be read.
The stage runs the `legion` that `SKILL_REBUILD_LEGION` names, else the first `legion` on `PATH`.
A `legion` without this form exits 2, so in the pod build one from this checkout and name it: `(cd packages/daemon && go build -o "$TMPDIR/legion" ./cmd/legion)`, then set `SKILL_REBUILD_LEGION="$TMPDIR/legion"`.
This scan runs no shared check, so it needs no `LEGION_LEAK_CHECKER_MANIFEST_SHA256`.

Before that scan, the stage holds every case to the rule `bet-992`.
Dispatch issue BET-992 names data platforms whose raw content (run downloads, saved transcripts and submissions, regrade inputs and kits) may stay outside them for at most 7 days, and a staged case can outlive that in the bucket and in its runs' records.
A name or prose that names a platform is no such content, so the stage refuses no case for a word.
A read of a document's text or version whose answer is not UTF-8 text, as a raw run's archive is, is not put in the bundle, and neither is a read of a document, of posts (an issue's comments, a comment's thread, an issue's message), or of a page of events (an issue's, which the stage follows for each issue a planning case reads, a document's, or the event log), whose text holds a pasted run: a document's `markdown` or a file's text, and each post's `body`, which each comment and message event carries too; a page of events is held out whole.
The bundle names its path in `withheld`, the run's read of it answers `404 REBUILD_NOT_CAPTURED` with `withheld: true` on its row in `dispatch-reads.jsonl`, and `rebuild.jsonl` gets a row for it with its reason, for example `{"event": "withheld", "path": "/api/v1/artifacts/<id>/versions/1", "reason": "not UTF-8 text"}` or `"reason": "holds a pasted run"`.
A case is not staged when a read of its own turn (`dispatchReads`) is such a read; its scan row names the rule and the read, and no gitleaks rule, for example `{"event": "scan", "result": "refused", "policy": "bet-992", "path": "/api/v1/artifacts/<id>/versions/1"}`, and nothing is uploaded.
The stage tells a pasted run by its shape (`isPastedRun`, `bet-992.ts`).
JSON (the whole text, each line of a JSON Lines text, or the body of a fenced code block) is one when it holds at least 3 message records, objects whose `role` is `user`, `assistant`, `system`, `tool` or `human` and that have a `content` or `text` member, of at least 2 roles; a record nested in a session entry counts.
Plain-text dialogue is one when at least 3 of its lines start with `Human:`, `User:`, `H:`, `Assistant:` or `A:`, at least one from each side.
A record that quotes one message or one line of a run holds fewer than 3, and passes.

For a case that needs a local change, set `patch` to one commit as emitted by `git format-patch -1 --stdout`.
Keep that patch in the case file and staged bundle, not in the repository.
Use `{{HEAD}}` in GitHub routes to refer to the replayed head.

```sh
bun scripts/skill-scenarios/rebuild.ts stage /path/to/case.json /path/to/records -- /path/to/submit-and-wait
```

The staging command checks that both session-store file variables are set before fetching the case commit and, for a case with a pull request, the base branch's tip at the case's time (`world.pull.baseCommit`).
It fetches both without GitHub credentials and checks out a scratch working tree only if a patch needs verification.
It then reads Dispatch (keeping non-UTF-8 bodies in base64 so their bytes are preserved) and the named session entry, holds the case to the rule `bet-992` (above), and scans the bundle's object keys and string values with `legion leak-check text`, or, for a planning case with `world.scan`, with `legion leak-check credentials` (above).
The tool scans each key and string as written, and also scans decoded keys and string values in JSON, including JSON embedded in prose, duplicate keys, adjacent documents, and JSONL.
This exposes embedded line breaks and `\u` escapes in Dispatch bodies and `gh` output. The scan also reads base64 bodies as UTF-8 text.
A refusal or a scanner setup error stops the upload and records the case ID and scan status in `rebuild.jsonl`, without recording the matching text; a refusal under `world.scan` also records the ids of the rules that matched.
After the scan, the tool verifies that the patch applies as one commit on top of `commit` before uploading the bundle, and records any refusal in `rebuild.jsonl`.
Before uploading, the command records the object name in a `staging` row in `rebuild.jsonl`.
The command after `--` is the trusted Job submitter: it receives the bundle URI in `SKILL_REBUILD_INPUT` and must return only when every Job using that object has finished, including after a failure.
The staging command then deletes that one object and records its deletion. It also attempts deletion after a failed upload because the object may already exist.
If the staging process is stopped by a signal or forcibly killed, check whether that object exists and delete it after confirming that its Jobs have ended.

In the build Job, download the object in the trusted setup step, then run:

```sh
bun scripts/skill-scenarios/rebuild.ts run /path/to/downloaded-case.json /path/to/new-run-record -- /path/to/launch-agent
```

The launcher runs in a detached checkout whose `origin` is a bare repository (`remote.git`) in the run's record directory.
The run is refused before its launcher starts when that checkout, under `TMPDIR`, or a directory above it holds a `.omp`, as `rig.sh` refuses such a work directory: Oh My Pi reads that `.omp` as the configuration of the launcher's cwd, so an operator's `~/.omp` above a `TMPDIR` in the home would give the run the operator's plugins.
The stored task is for the Job's trusted step to check the case's role and moment against its row. `rebuild.ts run` requires a disposable local copy that is a regular file with no symbolic or hard links. It unlinks that copy before starting the launcher. The agent gets the task that the head's label daemon writes for the case's moment.
For a case whose `world.task` is `stored`, the launcher's `SKILL_REBUILD_TASK_FILE` names a file in the run's scratch directory, outside its record, that holds the stored task text with mode 0600; the file is deleted with the scratch directory when the launcher ends.
If the bundle carries a patch, the Job applies it with the patch author's name, email, and date as the committer's, so every run gets the same head.
It receives a new home and only the replay service settings, not the caller's credentials or production service settings.
Use the Job's isolated agent launcher and restrict agent egress to the model route it needs; the loopback service stand-ins do not sandbox arbitrary shell commands or URLs.
The stand-ins log Dispatch, Envoy and daemon requests that would write to their own `*-writes.jsonl` files, the rig's `gh` stand-in logs CLI calls to `calls.jsonl`, and `remote.git`'s hook logs each pushed ref to `pushes.log` without sending it anywhere.
Writes reach no upstream service, and only a case's answered writes (above) change what a later read returns.
The Dispatch stand-in makes `dispatch-reads.jsonl` empty (mode 0600) when it starts, and logs each `GET` and `HEAD` to it as `{at, method, path, status, captured}`, with the path as sent; `captured` is false exactly for a read it answered 404 `REBUILD_NOT_CAPTURED`.
A request whose path holds a `%` that two hex digits do not follow is answered as Go's net/http answers it before Dispatch's router sees it, `400` with `400 Bad Request` in plain text (`go-request-path.ts`): a read's row carries `status: 400` and `captured: true`, and such a write of a case whose writes are answered `answered: true` and `status: 400`; a case whose writes are not answered keeps it and answers it `403 REBUILD_WRITE_RECORDED`, as every write of such a case.
A path whose escapes name bytes that are no UTF-8 is read as net/http reads it, so it names no object the capture or the run holds.
`rebuild.ts run` gives its launcher the run's session id in `SKILL_REBUILD_SESSION_ID`, a fresh lowercase UUID, for the launcher to start its agent under (Oh My Pi's `--session-id`).
The Dispatch stand-in answers the reads that session's plugins make of it at start as Dispatch answers a session that has asked nothing and been answered nothing: `GET /api/v1/asks/open?author_session=<id>` with no ask and `GET /api/v1/agents/<id>/answers` with no item, at the cut as at no cut.
It logs each such read with `captured: true` and `from: "session"`, so the scorer does not count it as uncaptured.
The same read naming any other session stays uncaptured.
A read whose `as_of` names the case's cut is answered from the capture of the path without it, with `Dispatch-As-Of: <at>` on a 2xx or 304.
It answers Dispatch's two round trips, which write nothing (`POST /api/v1/markdown/round-trip` and `/api/v1/markdown/file-round-trip`), and logs each to `dispatch-reads.jsonl` and not as a write.
For a case whose writes are answered, the route's own handler answers each, in the case's parser's program, built at the parser's commit (above; `dispatch-blocks.go` `round-trip`, `SkillScenariosRoundTrip`): the markdown Dispatch would store, or the route's refusal of the text, with the route's status, headers and body, so `dispatch artifact` refuses a text Dispatch would store under another spelling as it did.
Where that commit serves no such route, its router's own fallback answers instead (`routes.staticHandler`, through `dispatch-blocks-routes.go`): `404 NOT_FOUND`, with its error and hint, logged as an answered read.
For any other case, which builds no parser, it answers the given text, or the file's bytes as UTF-8, as the markdown Dispatch would store, makes none of the round trips' refusals, and answers a text Dispatch would store spelled differently with the text unchanged; a round trip whose body it cannot read so (no JSON object, a `markdown` that is no string, or a `file` that is no base64) it keeps as a write in `dispatch-writes.jsonl` and answers `403 REBUILD_WRITE_RECORDED`.
`rebuilt-from.json` names the case before checkout and records the run's `head` once checkout and any patch finish, and for a case whose writes are answered the commit its Dispatch parser was built from (`parser`), the form of its glue (`glue`) and the form of its docs glue (`docsGlue`, above), alongside the digest of the exact case bundle it received.
Give every run a new record directory outside every git or jj checkout (both `stage` and `run` refuse a record directory inside a checkout); a repeated invocation never overwrites an earlier run or retries it for a different verdict.
Keep those records under the same access restrictions as the original case.

### The served commit

A case's served commit is the commit of the Dispatch that production ran at the turn's start: the commit of the image the deployment ran then, not the commit that merged that image's pin, since a merged pin reaches production only when the deployment next applies it.
It is the source revision, the `org.opencontainers.image.revision` label of the image's linux/amd64 config, of the image of the deployment's last successful apply of Dispatch's server image that ended before the turn's start.
A planning case names it as `world.served`, and an owner case's entry of `cases.json` as `served`: its `commit`, the `image` by its digest, and `appliedAt`, when that apply ended.
The case list document on Dispatch names each case's apply record and the reads of the image's config that gave its commit.
The owner still works in a checkout of the case's own commit, the one its turn ran in; the stage stages the case's block schema from the served commit, and the run builds its parser there (above).

## Real owners' planning turns (owner-cases)

A case of owner-cases is the turn of a real Legion owner, a root architect or a child's architect, just before it wrote the first version of its issue's plan, rebuilt as a planning case (above).
`worlds/owner-cases/cases.json` lists the cases: each names its planned issues (`plans`), the owner's issue, its tree, its kind (`root` or `child`), its set (`twelve` or `b2`) and its served commit (`served`, above).
A run builds the replay's Dispatch parser at the case's served commit, the one its schema is staged from (above): the cases served `e60a475c6` (`infra5573` and `infra5908`) or `15338e75e` (seven others), whose `docs` packages declare none of `SeedRendering`, `ReplacementRendering`, `refuseCICheckText` and `introducedCIChecks`, take the docs glue's form for such a package, and the other cases, whose served commits declare all four, the form that calls them.
A run is one owner agent on one case, in one arm, on one model family (`claude` or `gpt`).
The arms `h` and `n` run on the label `head`, the label checkout's commit as it is; `d` runs on `ctl-d`, the tree of its `controls/owner-cases-D.txt`, and `e` on `ctl-e`, the tree of its `controls/owner-cases-E.txt`.
Arms `h` and `d` get the plan guidance file, and arms `h` and `n` are asked, after the plan, the question `owner-cases.ts question h` prints.
`owner-cases.ts cases` prints each run case, `<case>-<arm>-<family>`, with the runs it takes: a case of the twelve takes each arm once on each family, and a case of B2 takes `h`, `n` and `e` twice on each family.

A Job runs them with `scored-job.sh owner-cases <group> [--case <case>-<arm>-<family> | --case <case>-<family>] [--count <n>]`, the group `head` (arms `h` and `n`), `controls` (`d` and `e`) or `all`.
A `--count` above the runs a run case's arm takes is refused before anything starts, since an arm's cells count no more runs of a case.
Set `SKILL_SCENARIOS_OWNER_CASES_BUNDLES` to a directory of the cases' staged bundles, `<case>.json` each as `rebuild.ts stage` stages one.
The launcher refuses a bundle without `world.writes: "answered"` or without `world.task: "stored"`, and one whose issue, owner (`world.owner`), planned issues (`world.plans`) or served commit (`world.served`, none among them) differ from its entry of `cases.json`, whose turn (`at`) did not start after its entry's `served.appliedAt`, or that holds no issue read of a planned issue that its turn did not file (`world.filed`).
Set `SKILL_SCENARIOS_OWNER_CASES_GUIDANCE` to the plan guidance file for arms `h` and `d`, a required input of the Job; the run's built-from records its sha256 as `plan-guidance`.
Set `SKILL_SCENARIOS_OWNER_CASES_LIST` to another case list of the form of `cases.json`, and `run-names.ts`, `owner-cases.ts`, `rig.sh` and `scored-job.sh` read its cases in place of that file's.
The tests' own list is `testdata/owner-cases.json` (`owner-cases-fixture.ts`), which `packages/pi-legion/.env.test` sets the variable to: Bun reads that file into the environment `bun test` starts with, run from `packages/pi-legion`, so a test's own process reads the tests' list, and so does each process it starts with no environment of its own, and a change of the scenario's cases changes no test.

Each run's files are in `<work>/runs/<16 hex digits>`, which the map names `<work>/maps/runs/owner-cases-<case>-<arm>-<family>-<label>-<n>`.
`case/` is the rebuild's run directory, with `dispatch-reads.jsonl` and `dispatch-writes.jsonl`; beside it are `case.json`, `captured-reads.json`, `task.txt`, `system-prompt.md`, `questions.txt` (arms `h` and `n`), the transcript under `sessions/` and `out.txt`.
The owner works in a checkout of the case's commit, in which the rig replaces the owner's prompt parts and `skills/legion-architect` with the arm's own copies, its label's, before the owner starts (`owner-cases.ts texts` lists them), and commits them onto the case's commit as the rig, with no hook and no signature, so the checkout's HEAD and index hold the arm's copies alone: a text the arm leaves out is not in the checkout, nor in `git diff` or `git show HEAD:<path>`, and every other file is the case's commit.
`score.ts runs <work>/maps/runs --run <name>` scores one run: it writes `score.json`, `judge-input.md` and `row.json`.
A plan is an upload of a document that holds a `plan_task` block to a planned issue, which the replay answered with a 2xx; an upload it refused (`answered: false`), answered as not captured (`captured: false`) or answered with another status (a 409 or a 400, a refusal of Dispatch's own code among them) is no plan.
The program decides `read`, `review-step`, `families` and `answer-families`.
The row also counts the planned issues the run wrote a plan of (`planned`), and lists the reads the capture did not answer (`uncaptured`), the writes the replay answered `404 REBUILD_NOT_CAPTURED` because neither the run nor a captured read holds their object, each once as `<METHOD> <path>` in log order (`uncapturedWrites`, the `captured: false` rows of `dispatch-writes.jsonl`), the reads of documents the stage withheld (`withheld`), the `gh` calls no route matched (`noRoute`), the writes the replay refused (`refusedWrites`), the writes it answered with a refusal Dispatch's own code made, each with its method, path and refusal, that refusal's status, code and words (`dispatchRefusals`, the rows of `dispatch-writes.jsonl` that name a `dispatchRefusal`), the case's commit and the commit the case's parser was built from, the form of its glue and the form of its docs glue, as the run's `case.json` names each (`commit`, `parser`, `glue`, `docsGlue`), each read of the owner's texts in the checkout its tool calls made (`ownerTextReads`: a path of one of them a call named, a git call that reaches them or the case's commit under them, such as `git diff`, `git show`, `git stash`, `git log -p`, `git diff-tree -p`, `git diff-index -p`, `git range-diff`, `git fast-export`, `git bundle create`, `git read-tree`, `git rebase`, `git worktree add` or `git checkout` of a path or a commit, and a search of a directory above them, such as `grep -r … skills`, `rg … packages/daemon/internal/prompts`, the `grep` tool or a search with no path from the checkout's root), the block pointers the run's answered writes introduced that Dispatch would refuse, as the stand-in names them on the writes' rows of `dispatch-writes.jsonl` (`brokenPointers`, each once with the path of the write that first names it), how many filings the stand-in stored without Dispatch's near-copy check (`uncheckedFilings`: each unforced `POST /api/v1/issues` it answered with a 2xx, a child's among them), how many writes it stored that add or change a `:::check` block without the rule of a check block's own attributes (`uncheckedCheckBlockWrites`: the rows of `dispatch-writes.jsonl` that name `uncheckedCheckBlocks`, none for a parser built with the docs glue's form for a `docs` package that declares `SeedRendering`, `ReplacementRendering`, `refuseCICheckText` and `introducedCIChecks`), and how many reads of a captured document's blocks the case's parser answered with a made-up token, no ask and no embedding (`capturedBlockReads`); none of them changes a verdict.
A `gh` call no route matched is no rig error: the replay's `gh` answers the routes of the case's world alone, as its Dispatch answers the captured reads alone, and a rig error would have the Job launch again until its cells counted only runs that made no such call.
A read of a skill in the case's checkout, at its absolute path too, is no rig error.

A run that wrote no plan counts against the side its arm proves: in an item of `h` or `n` it shows no item, and in a control it counts as showing the item.
`score.ts cells <work>/maps/runs owner-cases [<counts>]` prints each arm's cells, and `score.ts arms <work>/maps/runs [<counts>]` each arm's line: each item's passes, fails and splits, and its runs that wrote no plan, against its rule and with its verdict; then, of the runs its cells count, the runs that wrote no plan, by name; the runs that met an uncaptured read, with the paths; the runs that met a write answered as not captured, with the routes (`uncaptured writes met by <u> of <c> counted runs: POST <path>, …`); the runs that met a withheld read, a `gh` call no route answered or a refused write, with the paths, calls and routes; the runs that met a refusal Dispatch's own code made, with the routes and each refusal's status and code (`writes Dispatch's own code refused met by <r> of <c> counted runs: POST <path> (<status> <code>), …`); the runs that read one of the owner's texts in the checkout, by name; the runs whose answered writes introduced a block pointer Dispatch would refuse, by name with those pointers; the filings the stand-in stored without Dispatch's near-copy check over those runs (`filings stored without Dispatch's near-copy check: <f> over <c> counted runs`); the writes it stored that add or change a check block without Dispatch's rule of a check block's attributes over those runs (`writes adding or changing a check block stored without Dispatch's rule of its attributes: <w> over <c> counted runs`); and the reads of a captured document's blocks the parser answered over those runs (`captured documents' blocks read with a made-up token, no ask and no embedding: <b> over <c> counted runs`).
The counts, `{"<label>\t<run case>": <n>, …}`, are the run cases a Job ran and the counts it ran them to: the cells and the lines are then of those run cases alone, so a Job that ran some cases or one family is measured on those, and `rig.sh check-stored` reads them from the Job's cell lines.
Without counts they are of every run case, at the runs its arm takes; a count above those runs is refused.

Two blind panels judge the other items with `rubrics/owner-cases.md`, each in a directory of its own that holds `judge-input.md` alone.
`score.ts panels map <work>/maps/runs --run <name>` makes those directories, `<work>/panels/<16 hex digits>` each, and prints them, `panel <n>: <directory>`; the map's `<work>/maps/panels/<name>/<n>` links each, and nothing in it names the run.
Give each panel its own directory alone: it writes `judgment-<n>.json` there, naming that directory, and `score.ts runs --run` reads it from there.
A panel's file in the run's own directory is a rig error.
An item they judge takes the verdict both panels give it, and stays `pending` only while a panel's file is missing.
Where the two panels give it two verdicts, the item is `split` in `score.json` and `row.json`, and no third panel decides it.
A split counts against the side the arm proves: as not shown in an item of `h` or `n`, and as shown in a control of `e` (`choices`, and `earlier` on the cases of B2).
Where an arm's splits decide its verdict, the verdict stays the rule's, and its line says so: an item that misses its bar would clear it if its splits were counted as shown, or a control that does not hold would hold if they were counted as not shown.

A Job's runs are judged after the Job, from its store.
`rig.sh check-stored <dir> <job log>...` checks a download of the store and unpacks each run into `<dir>/checked/<name>`, with the `judge-input.md` the Job wrote, and its built-from into `<dir>/built-from/<name>`.
`score.ts panels stored <dir>/checked --run <name>` makes the panels' directories in `<dir>/panel-dirs/<16 hex digits>`, linked from `<dir>/panels/<name>/<n>`, and never inside `<dir>/checked`.
Once both panels have written their files, `score.ts runs <dir>/checked --run <name>` scores the run again with their verdicts and writes its `row.json` there, and `score.ts cells <dir>/checked owner-cases <counts>` and `score.ts arms <dir>/checked <counts>` give each arm's cells and line, with the counts of the Job's cell lines.
`rig.sh check-stored` unpacks the runs again, with the rows the Job stored, each time it runs, and keeps `<dir>/panels` and `<dir>/panel-dirs`: score each run again after it to take the panels' verdicts.
