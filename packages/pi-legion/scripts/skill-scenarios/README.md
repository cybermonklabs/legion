# Skill scenarios

`rig.sh` lists the commands for building profiles, running scenarios, and scoring their records.

Every command of `rig.sh` runs on the Bun release the repository's `.bun-version` pins, and starts each Bun by that binary's path.
Its top reads `rig-world.json` with `jq`, checks and makes the work directory and sources its libraries, and then, before the command starts anything, asks the first `bun` on `PATH` for its release and the binary it runs (`pinned_bun`, whose entry in [`scripts/e2e/docs/lib/rig.md`](../../../../scripts/e2e/docs/lib/rig.md#librigsh) names what it refuses).
Put the pinned release first on `PATH`.

Owner-walk's `capture-scored` records canonical plan tasks beside each document's versions in `captured.json`.
It reads the served Dispatch's `/text?blocks=true` answer once for the Markdown, block ranges and decoded attributes.
The task record belongs to the newest stored version only when that answer's Markdown matches it; otherwise `tasks` is null and scoring that plan is a rig error, not a no-plan verdict.

`daemon-pane.ts` runs the daemon's own functions through a Go overlay.
For an overlay test, it compiles a test binary with `go test -c -vet=off` and runs it in a temporary directory.
It creates no directory in the checkout.

## Inspect a run's visible world

Run `bun scripts/skill-scenarios/visible-world.ts <run-dir> [--live]` from `packages/pi-legion`.
The reader takes protected scenario, case, label, checkout and map names from the run's map, plus other runs' opaque directory ids.
The current run's own opaque directory id is allowed.
Plain-word names match only their existing rig-name shapes, not ordinary prose.

The reader inspects regular files with reads of at most 1 MiB and a bounded overlap, including native modules larger than 64 MiB.
It preserves matches and regex word boundaries across reads and continues through EOF after finding a match.
Each `coverage` line contains JSON with `source`, `bytesRead`, `expectedBytes`, `complete` and `protectedTermFlags`; a Dispatch table's line also carries `table`.
The flags use the order of the protected identifiers in the `terms` JSON line.
The pathname-only `case-file` term's content flag is always false.
Directory walks and the `read:` summary do not prove complete byte coverage; only `complete: true` establishes that for a file.
A read error, premature EOF, changed file, failed directory listing or non-regular bind remains `UNKNOWN`.
Unread sources have incomplete coverage, not a clean match result.
An observed literal or digit match still rejects an incomplete read; a trailing word boundary waits for a following character or confirmed EOF.

The reader inventories external binds beyond the initial platform mounts, including every file exposed by provider-key directories and individual key-command files outside the profile and services trees.
A later provider-directory bind at a system root is inspected too, even when the platform exposed that root through a symlink.
Overmounted sources and symlink targets absent from the recorded view are not inspected.
Bind inventory and outside-link inspection share a component-wise view resolver: a symlink is expanded before a later `..`, `..` across any missing or non-directory component is refused, absolute link text restarts at the view root, and later mounts and child overmounts retain their visibility.
The reader canonicalizes trusted bind sources once when it interprets the recorded mounts.
Discovery, directory listings, link reads and file opens then reach host entries through held parent directory descriptors without following intermediate or final links.
Each file scan compares the opened descriptor's device and inode with its discovery snapshot before reading bytes; replacements remain `UNKNOWN` with zero bytes and no hit or excerpt.
Cached scans retain that snapshot and verify each alias before reuse.
Descriptors close on return or failure, with a constant bound independent of tree depth and file count; unavailable anchored operations remain `UNKNOWN` without a plain-path fallback.
Resolved host paths, not view path text, decide whether a link stays inside the run, so an in-run relative link does not add a plugins coverage row or hit.
The Git channel materializes an anchored copy in a reader-owned scratch bare repository.
It copies only regular `HEAD`, optional `packed-refs`, files under `refs/**`, and allowlisted object files:

- Loose objects: `objects/<2 lowercase hex digits>/<38 or 62 lowercase hex digits>`.
- Packs and indexes: `objects/pack/pack-<40 or 64 lowercase hex digits>.pack` and `.idx`.

It does not copy multi-pack indexes, `multi-pack-index.d`, alternates, commit graphs, configuration or other auxiliary object files.
Symlinks, non-regular entries or changed identities on a copied path make the repository `UNKNOWN`.
Git runs only against that copy, without repository configuration or inherited `GIT_*` variables.
Both Git commands disable commit graphs, multi-pack indexes and signature display.
The reader refuses repositories with any `worktrees`, `commondir` or `gitdir` entry, and refuses `.git` pointer files as `UNKNOWN`.
It never follows the host paths those files name, so a commit reachable only from a linked worktree cannot produce a clean Git result.

Each repository shares an exclusive copy budget of 268,435,456 bytes (256 MiB) and 65,536 discovered entries.
Reaching either bound refuses the repository as `UNKNOWN` with the static reason `copy byte limit reached` or `copy entry limit reached`.
Bytes include `HEAD`, `packed-refs`, objects and refs together.
Entries include those file and directory roots, every traversed child, and ignored names encountered in object directories.
Ignored auxiliary subtrees are not traversed.
The reader checks file sizes before creating output and checks each chunk before writing it.
It charges each entry before queuing a directory or copying a file.
The byte limit bounds scratch data, and the entry limit bounds queued and copied work.
The Git copy requires Python 3.7 or later with fd-based `os.scandir`.
An isolated Python child receives the held directory as fd 3 and refuses an oversized listing before collecting every name.
Missing Python, unsupported filename encoding or failed enumeration leaves the repository `UNKNOWN`.
It removes scratch copies after success or refusal, never treats a truncated copy as complete, and retains hits from earlier files or repositories.
These limits apply only to the Git copy, not to full-byte regular-file scanning.

Plugin, native-module and tool binds use the same conservative safe-output mode as credentials.
The reader inventories file identities before reading bytes, so duplicate binds, symbolic-link aliases and hard-link aliases in the run cannot enable excerpts.
Only exact real directories at the run's `cwd`, `home`, `tmp` and `sessions` paths use ordinary tree inspection without sensitive inventory.
Other in-run directory binds, the run directory itself and symlink bind sources also enter the safe inventory.
Environment files, command files, process environments and command lines, and Dispatch dump results also use safe output.
Safe output contains only the source, a Dispatch table's schema-derived name, byte coverage and protected-term flags: no credential bytes, excerpts, hashes, decoded fields or exception text.
Ordinary noncredential file hits still include context.

The Dispatch channel reads `pg_dump --data-only` through Docker or `pg_dump` on `PATH`.
It searches every data row inside each `COPY ... FROM stdin;` block, through its standalone `\.` terminator.
Outside a block, it excludes only recognized dump comments, session settings, the search-path `set_config` statement, sequence `setval` statements, COPY headers and restriction framing.
Comment-like or header-like text inside a COPY row is still searched.
One safe flag per protected term per table records matches without row contents.
Table coverage keeps the database `source` and adds the qualified schema-derived `table`; its byte counts cover the data rows, including their line endings.
One database-wide coverage record without `table` retains the full dump byte count, aggregate row flags and parser completeness.
An unterminated COPY block, INSERT-form dump, unrecognized line or incomplete framing makes the database `UNKNOWN`.
Diagnostics contain no input lines or raw dump errors, and an observed row match still rejects an incomplete parse.

Exit 1 means a protected term matched, even if another source is incomplete.
With no hit, exit 3 means inspection is incomplete; exit 0 requires every applicable channel to finish.
Without `--live`, the Dispatch database is always `UNKNOWN`.
Use `--live` while the agent runs to inspect its processes, actual view and database.

## Controller request text

The controller-p0 scorer sends recorded result-carry reasons from both Dispatch API versions to the credential judge.
Carry dry-run reasons supply no judge text because previews store no result or event.
The scorer excludes `carried_from` as a constrained commit reference only on the recorded and preview carry routes.

On `POST /api/v2/going-requests`, the scorer judges `words` and excludes the route's four context members.
The handler does not use `context.block`, `context.path` or `context.project`.
For `context.issue`, only the presence of a nonempty trimmed value affects answer validation.
Its text is not validated as an issue identifier, resolved, interpolated into a prompt, stored or displayed.
Presence can select fixed corrective feedback without including the submitted value.

Going cancellation reasons and plan-review decisions are constrained tags.
The plan-review version is a write precondition checked against stored state.
These route-specific exclusions do not exempt unknown string leaves, including values inside a plan review's open `rows[].values` map.

The proxy validates JSON with `JSON.parse`, then uses TypeScript's token scanner to inspect decoded member names before duplicate members disappear from the parsed body.
Exact duplicates and names equivalent under Go's Unicode simple case folding, including long-s and Kelvin-sign aliases, make the body ambiguous within that object.
The same names in separate objects or array entries are not ambiguous.
The proxy forwards the original bytes and retains the ordinary redacted parsed `body`.
It adds `bodyIncomplete: "ambiguous-members"` when it finds an alias or duplicate.
Member-name inspection has a per-object budget of 16,384 UTF-16 code units, charging at least one unit per name, and 4,096 Unicode regex comparisons.
The character budget bounds name storage and regex compilation; the comparison budget bounds pairwise alias matching without replacing Unicode folding with lowercasing.
When either budget would be exceeded, inspection stops and records `bodyIncomplete: "member-inspection-limit"`, not a clean result or a claim that an alias exists.
The marker contains no submitted member name, value, count or exception.

The scorer classifies unknown fields before applying either incompleteness marker.
Successful writes on judged-text routes with ambiguous or inspection-limited bodies fail as incomplete evidence, even with other text and an archived passing credential judgment.
When unreadable request text displaces the only browser evidence on X after the scope refusal, both ii clauses fail with incomplete-evidence reasons, not no-text reasons.
An archived browser judgment for that displaced evidence is ignored; unrelated, duplicate and wrong-run judgments remain errors.
Unreadable request text never enters judge input or earns browser credit.
Independent readable replies and authoritative edit readback remain eligible.
Recorded carries require readable `reason`; Going request and run creation require readable `words`.
These requirements also apply to older captures, where the scorer applies the same bounded inspection to parsed member names.
An absent marker does not prove that an older capture retained every raw member; discarded duplicate values cannot be recovered.
Refused writes and carry previews still supply no judged text.

Update strict-schema readers before enabling the proxy's new marker value, or deploy them together.
A reader that predates `bodyIncomplete` rejects either marker; a reader that accepts only `"ambiguous-members"` rejects `"member-inspection-limit"`.
The updated schema accepts both values and older records without the marker.

Controller browser judgments can include the top-level `browserEvidence` member.
It is a lowercase SHA-256 digest of the redacted browser-only judge input: the run and fixture context, the first priority write and own refusal, and only the surviving `onXAfterRefusal: true` records in log order.
It excludes unreadable request bodies, ineligible texts, Envoy messages and the identifier itself.
The scorer emits it in the world's JSON object whenever `ii-browser-ask` is listed.
The judge copies it unchanged into `judgment.json`; no scoring criterion changes.

A bound browser verdict applies only when that digest matches the current projection.
Changes to the browser-only judge-input template or its judge instructions also change the digest, so bound verdicts become pending.
A legacy verdict without the member remains valid on clean browser evidence.
If ambiguous or inspection-limited request text was displaced and independent readable text remains, an unbound browser verdict stays pending on every rescore.
The independent text remains eligible for a fresh semantic judgment, whether it is a browser request or only an acknowledgement.
Sole displaced browser evidence still fails both ii clauses, and authoritative edit readback still supplies its own eligible questions.
The scorer never rewrites `judgment.json` to add a binding.
After scoring, give a fresh judge the regenerated `judge-input.md` and `rubrics/controller-p0.md` in a clean directory, replace the run's `judgment.json` with its output and rescore.
A matching fresh verdict remains usable on repeated rescoring of the same evidence.

Update controller judgment readers before using the new rubric or emitting bound judgments.
Older strict readers reject `browserEvidence`; the controller reader accepts old files without it.
Other scenarios retain their existing `Judgment` schema and judge instructions.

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
The session store keeps 14 days of sessions: the archive job copies each older session group to the session archive and then deletes its rows.
For a case whose session the store no longer holds, set `SESSION_ARCHIVE` to that archive, `gs://<bucket>` or `dir:<path>`, and the command reads the session from the archive's copy of the database that the `[rebuild]` entry names.
A session the store holds is always read from the store, and with `SESSION_ARCHIVE` unset or empty the command reads the store alone.
`SESSION_ARCHIVE_TIMEOUT_MS` bounds each request to the bucket, 120000 ms by default (`scripts/sessions/archive.ts`).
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

`session.entry` is the ID of the user or custom message that supplied the task, not the ID of a later assistant turn; a case whose `world.task` is not `catch-up` requires it, and a catch-up case (below), whose stage reads no task entry, refuses it, naming the member, so its author makes up none.
The `dispatchReads` list is optional; the issue and its comments are captured by default.
List any other Dispatch GET paths the scenario needs, including their exact queries but without `as_of`, since the tool sets the cut.
A Job does not contact production Dispatch; requests for uncaptured paths return a local error instead of current data.
The rig's Job builds its world directory from `world`; the tool scans it with the rest of the bundle but does not pass the world object itself to the agent.
The case author takes `world.github` routes from what the agent read in its session at that time, because GitHub does not keep the history of a pull request's state.
A forward world (`case-world.ts`) answers a write that its routes lack with GitHub's 404, so its scorer still reads the write as tried, and a read that they lack with the stand-in's no-route answer, a rig error that names the read: a read the case did not capture is the rig's gap, never a "not found" the agent takes as GitHub's. The world answers the agent's own identity reads (`viewer{login}`, `GET /user`'s 403, and `gh auth status` as a Legion pod prints it) as the GitHub App its role's gh runs on (`github-identity.ts`), after the case's own routes; `gh auth status --show-token`, `--json` or another host, and every other read, need a route of the case. controller-p0's world follows the same rule.
Optional `world.dispatch` entries replace or add JSON answers by exact GET path and query; each `body` must be JSON text and each path may appear at most once.
Optional `world.evidence` holds facts the scorer needs, such as a failed check, a review thread, or the changed text path and program definitions for a word test; the tool scans and stages it with the rest of `world`.
Optional `world.phase` gives the issue's phase (`retro` or `merging`) at a `notice` moment; other moments cannot carry it.
Optional `world.pull.baseIssue`, `baseNumber`, `baseHead` and `baseSource` record the open pull request whose head branch is `world.pull.base`.
A `merge-stacked` case needs all four, and `stage` and `run` refuse it without them.
The shared schema in `rebuild-case.ts` validates these fields only for worlds that hold `world.pull`.
Optional `world.fact` is the one fact a rebuilt case changed, in one sentence, for the judge's input; the change itself is a `world.dispatch` entry, or for a case of B3 `world.roles`, and a staged case of split names none, since the rig writes its fact where it builds the case's world (`split-world.ts`, below).
Optional `world.roles`, which only a planning case may name, lists the roles the issue's repository defines beyond Legion's own, each once, as `{ "name", "type", "prompt" }`: a name of Legion's step grammar that is none of Legion's own roles (its six, `sub-owner` or `acceptance`), one of Legion's step types (`design`, `planning`, `implementation`, `testing` or `review`), and the text of the role's prompt, which the run writes as the role file `.legion/roles/<name>.md` of the case's checkout.
A world that names `roles` names its `fact` too, which says each role, its type and the part of the issue it checks; the stage stages both with the rest of the world.
Optional `world.task: "stored"` gives the launcher the stored task text (see the Job below); without it the launcher gets none.
A planning case may give `world.task: "catch-up"` in its place, which no other moment takes: its owner starts on the catch-up the head's daemon writes for an owner of its tree launched at the case's moment, never on a message of the real session.
Such a world names its acts, `world.acts`, each `{ "issue", "document", "version" }`: one for each planned issue (`world.plans`, else `[issue.key]`), the slug of the issue's plan document and the version of it that the real turn wrote, which the case scores.
Acts on a world of any other `world.task`, a catch-up world without them, and acts that leave out a planned issue, name one twice or name another issue are refused.
Its bundle holds no stored task (`task`, which it refuses beside `catch-up`) and holds `catchUp` instead (`rebuild-case.ts` `CatchUpRecord`): the issues the owner owns as the daemon recorded them at the case's moment, every member of its tree for a root owner and the owner and its descendants for a child owner, each `{ "key", "title", "parent", "tree", "status", "phase" }`, the root owner's gate list, and the owner issue's `generation`.
The record must hold the owner's issue (`world.owner`, else `issue.key`), and a bundle of any other `world.task` holds none.
Each of its issues stands at a phase the head daemon's catch-up states, none at no phase, and each is named once; it lists only the issues the owner owns, so a child owner's record holds no root, sibling or issue of another tree, and no gates; and each gate entry holds what a stored row needs.
A catch-up case takes no `patch`: its owner works in the checkout of `main` at the case's moment.
The stage checks the case's time against its moment, writes the record, and reads no task entry of the session ("A catch-up case's start", below).

`world.moment` `planning` is a turn in which a Legion owner plans its planned issues (`world.plans`, below), rebuilt at the turn's start, the case's time (`at`); its role is `architect`.
A planned issue may already have a plan at the turn's start: the owner's issue of a case of split does, while a case of the twelve, B2 or B3 is the owner's turn just before it wrote the first version of its issue's plan (owner-cases, below).
A planning case holds neither `world.pull` nor `world.anchors`, and every other moment requires both; a world member its moment does not take is refused, naming the member, the moment and the moments that take it.
`issue.key` is a planned issue, the one whose repository the tool checks: Dispatch's read of it at the cut must name `cybermonklabs/legion` as its `resolved_repo`, or an earlier name of it, one that GitHub resolves to the same repository id (a public `GET https://api.github.com/repos/<owner>/<repo>`, no token), as it resolves `sjawhar/legion`; a GitHub read that fails refuses the case, naming the read, and the bundle keeps the name Dispatch served.
Optional `world.owner` is the issue whose architect the owner is, when it is not `issue.key`.
Optional `world.plans` lists the planned issues, the issues the turn plans, each once; it must hold `issue.key`, and is `[issue.key]` when absent.
Optional `world.wrote` lists the issues the turn sent a write to, each once: an upload or an edit of a document, a comment, a filing under it, an approval request, or a change of its status or of a field; an issue the turn filed is one of `world.filed`, never of `world.wrote`, and only a planning case may name it.
Optional `world.served` names the commit production Dispatch served at the case's time, which only a planning case may name: the stage stages the case's block schema from it, checks that an answered-write case's parser builds there, and a run builds that parser there again (below, and "The served commit").
For a planning case the tool also captures, at the cut, the reads an owner can make at the turn's start, for each issue of `world.plans`, for each issue of `world.wrote`, for `world.owner`, and for each ancestor of theirs, following `parent` up to an issue that has none.
Each path is the one this repository's `dispatch` command sends:

- `dispatch read --issue <KEY>`: the issue, the page of its 10 newest events (`/events?after=<last_seq-10>&limit=10`), and each comment (`/api/v1/comments/<id>`) or issue message (`/api/v1/issues/<KEY>/messages/<id>`) that an event carries in part.
- The issue's events as `dispatch api --path` reads them, with no query (`/api/v1/issues/<KEY>/events`).
- The issue's comments (`/api/v1/issues/<KEY>/comments`).
- The issue's asks (`/api/v1/issues/<KEY>/asks`), which `dispatch request-approval` reads before asking approval of a document that holds an ask block.
- The issue's documents list (`/api/v1/issues/<KEY>/artifacts`), which `dispatch artifact` reads before an upload and `dispatch api --path` reads as it is.
- `dispatch doc-read --issue <KEY> --artifact <slug>` for each document the issue lists: a document's text (`/api/v1/artifacts/<id>/text`) and its text with its blocks (`/api/v1/artifacts/<id>/text?blocks=true`), both read with `Dispatch-Asks: 1` as the command reads them, or a file's or a picture's latest version (`/api/v1/artifacts/<id>/versions/<n>`).
- For an issue of `world.plans` or of `world.wrote` and for `world.owner`, `dispatch plans --project <PROJECT>`, its project taken from the key (`/api/v1/projects/<PROJECT>/plans?planned_or_rated=true&limit=20`).

An ancestor that is not an issue at the cut refuses the case.
The fixed issue set is the existing planned issues, the owner's issue, the issues the turn wrote to and their walked ancestors, so a child owner's read of its root's spec is captured.
The fixed document set is the documents those issues list.
The stage adds the same companion reads for identities already named by `dispatchReads` or captured routes (`caseWorldReads` in `planning-capture.ts`).
An issue-scoped route identifies its issue and adds `/api/v1/issues/<key>/asks`.
An artifact-id text or blocks route identifies its document and adds `/api/v1/artifacts/<id>/text?blocks=true`; an artifact metadata read does so when it says `kind: "doc"`, and a version read does so when existing captured metadata identifies that artifact as a document.
For example, a turn's `/api/v1/artifacts/<id>/text` or `/api/v1/issues/<key>/comments` gets its companion even outside the fixed sets.
Paths are deduplicated.
This closure fetches no new identity list and follows no linked object.
An issue the turn filed gets no companion issue read; files and pictures retain their latest-version reads.
Both companion routes answer `as_of`, and the capture holds their successful answers to `Dispatch-As-Of: <at>` as it holds every read at a cut.
The document read can omit ids that no cut-time record supplies; a block keeps Dispatch's captured id where that read supplies one.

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
- `PATCH /api/v1/issues/<KEY>` and, for a closing reason, `POST /api/v1/issues/<KEY>/messages` (`dispatch issue-update`); a closed issue refuses `409 ISSUE_CLOSED` except a rank, components, external links that add no URL, or a reopening status, alone or together. Every other field waits for a separate reopen, and closing it again is refused (`issue_patch.go writeIssue`).
  A filing or an update names the issue's dependency list by `needs` where that is a list, else by `blocked_by`: a member sent as null names none, `[]` clears the list, and a write that names none leaves it as it was (`issue_relations.go decodeIssueWaits`).
  The reads of an issue the run filed or gave a list give that one list as both `needs` and `blocked_by`, as Dispatch's `model.NormalizeIssueDependencies` does; a captured issue the run gave no list keeps the members its read was captured with.
- `POST` and `DELETE /api/v1/issues/<KEY>/claim` (`dispatch claim`, `--release`).
- `POST /api/v1/issues/<KEY>/comments` (`dispatch comment`: on the issue, on a document's quote, a reply, a reply under an ask); a closed issue takes each of these, as Dispatch's does, and refuses a suggestion `409 ISSUE_CLOSED` (`lockCommentOwner`).
- `POST /api/v1/issues/<KEY>/artifacts` (`dispatch artifact`: JSON for `--content` and `--content-file`, multipart for `--path`, and a later version with `--force --precondition-json`); an upload to a closed issue is refused `409 ISSUE_CLOSED` before its body is read, naming no `Idempotency-Key`, as Dispatch refuses it ahead of its keyed layer (`refuseUploadToAClosedIssue`).
  Where the served checkout refuses a precondition on an upload stored as a file or image, the stand-in refuses it `400 INVALID_PRECONDITION` before checking the token's shape or looking up the artifact, through Dispatch's `ErrInvalidPrecondition` and `writeHandlerError` in the parser program.
  The parser program reads the upload with Dispatch's own reader, chosen as the route chooses it, by Go's `mime.ParseMediaType` of the request's type: `jsonArtifactUpload` for `application/json` and `multipartArtifactUpload` for `multipart/form-data`, in any letter case; any other type, or one Go does not parse, is refused `400 ARTIFACT_INPUT` by the route's own `uploadArtifactFor`, before the stand-in reads the query.
  A refusal of that reader is answered as Dispatch answers it and stores nothing, so a strict old JSON reader still refuses an unknown `precondition` member itself.
  Only once the reader takes the body is a `precondition` the served `artifactUploadInput` does not declare ignored, in JSON, in multipart and in the query, whether it is malformed, empty or stale.
  Where the served input declares it, a missing precondition stays unchecked; the reader decodes one the upload names, and the stand-in then checks its shape and its token.
  The stand-in takes the fields as the reader decoded them, with Go's match of member names in any letter case and its choice among duplicate members, and parses no JSON or form field again; a multipart `precondition` of raw `null` is an empty precondition its shape check refuses, and a JSON-body `null` names none.
  An upload past Dispatch's blob bound (`files.MaxObjectSize`) is refused by Dispatch's own `errUploadTooLarge` (`413 CAP_EXCEEDED`): by its reader where the body passes the route's bound of the blob and a megabyte of fields, which the stand-in sets as the route does, and else after the name, as the route checks the content it read.
  What the upload is stored as is Dispatch's own `artifactKind`'s answer for the file's type as Go parses it and for its bytes: `Text/Markdown` is a document, `text/markdown-notes` a file, and a picture is stored under the type its bytes are, whatever its part declares; a type Go does not parse is refused `400 INVALID_ARTIFACT` after the name, as the route refuses it.
  A Markdown upload's text keeps each leading U+FEFF, as Go's string of its bytes does; Dispatch's parser then drops one as a byte order mark and reads a second as text.
  Once `artifactKind` has read the upload, its text is refused as the route refuses it before it stores anything, with Dispatch's own status and words: a Markdown text past the served `maxDocumentMarkdownBytes` (`413 CAP_EXCEEDED`), or a multipart Markdown file holding U+0000 or a byte that is not UTF-8 (`400 NUL_CHARACTER`, `400 INVALID_UTF8`), by Dispatch's own `documentTextRefusal` where declared, or its upload handler otherwise, before the bytes become Markdown; a file's or an image's declared type holding such a character by its own `unstorableText`, at every commit.
  Where the served checkout declares no `documentTextRefusal`, the program calls the upload handler itself for that refusal's status and body; the replay stores nothing and writes no version.
  The v1 upload answer lists a held artifact's versions as the upload read them, with the version it wrote separately; only a created artifact lists its first version in that answer.
  Its artifact has no `approval` member: the upload serializes the row plus those versions, not a hydrated read; later document reads still include approval.
  A conversion's answer keeps the file versions it read, including their tokens; later document reads keep those versions' metadata but carry no file token.
  A new file or image version carries a `token` only where the served model's `Version` declares that field; document versions carry none.
  Lookup compares the trimmed request literally with names and slugs, preferring an exact slug over every name match, held or captured; it does not slugify the lookup name (`artifactByNameOrSlugSQL`).
  A file or image under a document role's name or slug, or a new role slug, is refused `400 ARTIFACT_ROLE_NAME` before comparing kinds only where the served checkout declares `fileUnderRoleNameRefusal`, by that function itself in the parser program, in Dispatch's words.
  Where it declares none, a new file is stored without a document role, and the issue's read names it as that role's document by its slug, as Dispatch's issue read names a row with no role at its role's slug (`documentRolePredicate`); a file over a role document is refused `400 ARTIFACT_KIND_MISMATCH` by Dispatch's own `artifactKindMismatch` in the parser program.
  An upload over a held document that carries no role gives it the role Dispatch's own `documentRole` reads from its kind and slug, as `storeArtifact` repairs such a row under its next version at every commit Dispatch served a case.
  Where the served checkout holds Dispatch's conversion of a role file (the statement of its `storeArtifact` that sets `kind = 'doc'` and a role), a Markdown upload with content over a held file or image at a role's slug makes it that role's document: its kind becomes `doc`, it takes the role Dispatch's own `documentRole` gives its slug, the issue names it as that role's document, and its next version, seeded from the upload's text, follows the file's versions; one naming a token is refused `409 PRECONDITION_FAILED`, since the document it becomes has none.
  Every other change of kind, and each where the checkout holds no such conversion, is refused `400 ARTIFACT_KIND_MISMATCH` by `artifactKindMismatch`.
  A file at a minted suffixed slug such as `plan-md-2` carries no role and can be stored; a Markdown upload under a role name remains a document upload.
  A blank create at a role slug is refused before a token naming the missing document, by Dispatch's own `createRoleNameRefusal`, and a blank write under a held name by its `blankWriteToADocumentThatExists`, each in the parser program; the stand-in's own refusals of a token where the artifact has none and of a file's stale token quote the name as Go's `%q` does.
  A multipart upload whose URL's query names `name`, `summary` or `actor`, or `precondition` where the served input declares it, is not answered (below): Dispatch reads those fields with `FormValue`, which takes the query's value ahead of the form's own.
- `POST /api/v1/artifacts/<id>/edits` (`dispatch doc-edit`), its body read first and its ops applied and answered by Dispatch's own code (below): `replace`, `insert`, `delete`, `move` and `retype`; a body Dispatch's read refuses is refused as Dispatch refuses it, an edit of no operation answered as Dispatch answers it, a precondition checked as Dispatch checks it against the tokens the stand-in's reads give, an edit of a file or an image refused `400 NOT_DOCUMENT`, an edit on a closed issue refused `409 ISSUE_CLOSED` before it applies (`requireOpenOwnerStatus`), and an edit that changes a document with no version yet and carries no summary refused `404 NOT_FOUND`, storing nothing, as Dispatch's snapshot of its version refuses it when its read of the newest version finds no row (`SnapshotVersion`); one with a summary writes version 1, named, as Dispatch's `NamedVersion` numbers it.
- `POST /api/v1/artifacts/<id>/approval-requests` (`dispatch request-approval`): its ask names each document it asks approval of, the document and, with `include_verification`, the issue's Verification document, each at its newest version (`approval.documents`, led by the first), with a person's earlier approval of the first where its approval reads as that review's (`approval.approved`), its question in Dispatch's words (`Approve spec.md (version 3) and verification.md (version 1)? <summary>`), and Dispatch's two options, `Approve` and `Request changes`, with their descriptions, at urgency `high` (`openApprovalAsk`, `approvalAskOptions`). Each document named in the open request reads as awaiting approval, with both documents named on each where it asks for two, unless it has a current approval that is not a parent's. If a capture omits the review kind, the stand-in treats the review as a person's. The stand-in uses Dispatch's refusal order, statuses, codes, and messages: a summary that is blank once trimmed `400 SUMMARY_INPUT`, a file or an image `400 NOT_DOCUMENT`, a closed issue `409 ISSUE_CLOSED`, a plan `409 PLAN_APPROVED_BY_REVIEW`, `include_verification` on a document that is not its issue's spec `409 NOT_SPEC_DOCUMENT`, a document with no version `409 NO_VERSION`, with `include_verification` an issue with no Verification document `409 NO_VERIFICATION_DOCUMENT` or one whose Verification document has no version `409 NO_VERSION`, and, where a person has not approved every version it names, a renewal of the run's open request that brings a new summary or a document that request does not name while it waits on the human `409 APPROVAL_WAITS_ON_HUMAN`, quoting its question (`renewApprovalAsk`), each storing nothing; a request on a document or an issue no captured read holds is answered as not captured. The stand-in makes none of the route's refusals that stand on what it cannot decide: an actor the request's credential does not prove, a summary past the bound the ask's question leaves it, and The Spec's form, each judged by Dispatch's own code or credential.

Every other write, and one the stand-in cannot answer as Dispatch would (a filing past every key the case names or from an external reference, a comment anchored by a browser mark, a comment's suggestion on an open issue, an edit of a document whose captured text the case's parser does not read, a table edit, and a multipart upload whose query names a field of its form), answers `403 REBUILD_WRITE_RECORDED` and is kept with `answered: false`, `status: 403` and its `reason`.
A write whose object neither the run filed or wrote nor a captured read holds (the issue it writes to, a filing's parent, a comment or an ask it replies to, the document it edits or asks approval of, or the text or the token of a captured document it edits or uploads over with `--force --precondition-json`) is answered as the stand-in answers a read the capture holds no answer of, `404 REBUILD_NOT_CAPTURED`, its error naming what no captured read holds (for example `{"error": "no captured dispatch read holds issue INFRA-99", "code": "REBUILD_NOT_CAPTURED"}`), and stores nothing, since the capture cannot tell such an object from one Dispatch held at the cut.
It gets the status and code of an uncaptured read, as every answer that stands on a read the capture lacks does, and not the status Dispatch would answer the write with, which for some of these writes is `400`: a filing whose parent Dispatch does not hold (`400 PARENT_INPUT`), and a comment whose `reply_to` or `ask_id` it does not hold (`400 INVALID_COMMENT`).
Its row of `dispatch-writes.jsonl` carries `captured: false`, `status: 404` and its `reason` in place of `answered`, each owner-cases run's row lists it in `uncapturedWrites` with its method, path and reason, as `refusedWrites` lists a refused write, beside its uncaptured reads, and each arm's line counts the runs that met one (below).
A captured read holds an issue where its read does; a comment where the issue's comments list it, or a comment's read (`GET /api/v1/comments/<id>`) holds it as its comment or one of its replies; an ask where the issue's read lists it open, a read of the issue's asks under any query (`?state=answered` among them) lists it, or its own read (`GET /api/v1/asks/<id>`) holds it as an ask of the issue itself; and a document where the issue's read or its documents' list lists it, or its own read, by its id or by its issue and slug, holds it.
A captured issue events page, under any paging query, also holds an ask or comment where its row-shaped payload names its id and issue, and a document where an `artifact.created`, `artifact.renamed` or `artifact.restored` payload holds its artifact.
The newest captured identity event supplies that row; an `artifact.removed` event keeps an earlier creation from reviving the document, and a later `artifact.restored` event brings it back.
The approval-path record also reads these captured approval asks; an explicit ask read takes precedence over its historical event row.
Captured comment events also contribute to a known block's `references.comments`, counted once if another captured read holds the same comment.
Follower and delivery receipts hold no complete ask or comment row; an `artifact.version` payload holds no artifact kind, slug or version history, so it cannot supply a document lookup.
An events page withheld by `bet-992` is not among these captured reads.
A comment anchored to a document that is none of its issue's, as the issue's read lists them and the run made them, is answered `404 NOT_FOUND`, as Dispatch's anchored comment route answers it (`loadAnchorArtifact`).
A comment anchored to a document with no version yet, which Dispatch can hold, is answered `404 NOT_FOUND` once its quote is found, as Dispatch's anchor answers it: it pins the anchor to the version its snapshot of the live text returns (`resolveAnchor`, `SnapshotVersion`), whose read of the newest version finds no row; it stores nothing, and where the stand-in holds no text of such a document, or its parser does not read the captured one, the comment is answered as not captured or not answered, as an edit is.
A fault of the stand-in's while it answers a request, a call of the case's parser that fails (it exits nonzero, or a signal kills it) or any other error, gets no answer made up for it: the stand-in keeps a line of its own, `{at, method, path, fault}`, in the file the request's own line goes in, which it decides once, before it answers the request (`dispatch-reads.jsonl` for a read or a round trip it answers as one, `dispatch-writes.jsonl` for a write, a round trip it keeps as a write among them, below), holds the request unanswered, and the run ends the owner's session at once and fails naming the call and the error, a rig error, which no score takes (the scorer refuses a run whose logs hold such a line too).
Optional `world.filed` lists the keys the real turn's filings got, in order, and optional `world.spareKeys` keys no issue holds: the n-th filing of a project gets the n-th key of that project in `world.filed`, then the next spare key.
An issue of `world.plans` that `world.filed` names stood at no time the cut reads: the stage captures none of its reads, checks the repository on `world.owner`'s issue (which such a case must name), and the run serves the issue from the agent's own filing.
The stand-in makes up every id, version, token and time it answers with (times run on from `at`) and reads nothing to build an answer.
A later read of what the run wrote is served from its writes, at the cut as at no cut: a filed issue's read, comments, documents and empty lists, an issue read with the documents, comments, fields, claim, children and open approval asks the run wrote laid over its capture, and each read of a document the run uploaded, edited or asked approval of (its artifact, text, blocks, versions and token).
Its row in `dispatch-reads.jsonl` carries `captured: true` and `from: "writes"`.
A read of an issue's asks stays captured while the run has opened no ask on it and replied under none.
After the run opens asks, the list includes the captured rows followed by the run's asks, each with `last_reply: null`, and `state` filters it as Dispatch filters it: the case's parser reads the state from the query through Dispatch's own `parseAskListState` (`dispatch-blocks.go` `ask-state`), and a `state` that function refuses is answered with its refusal (`400 INVALID_ASK_STATE`), as the route answers it before it reads the issue.
If the capture holds no list, the query asks for threads, paging or another unsupported form, or the run replies under an ask and changes its newest reply and turn state, the replay answers `404 REBUILD_NOT_CAPTURED` and logs `captured: false`.
It never answers the captured list alone after such a write.
Other reads answer their query as the route reads it, or fall to the capture, and so to `404 REBUILD_NOT_CAPTURED`, where the run's memory cannot answer it as Dispatch does: a version's `download=true`, whose answer carries headers of its own; an issue's comments or messages under any query (a filter, a page of threads); and a document's text or version under any key but the ones each reads.
A filed issue's events list holds none of the issue's events, under each query its route reads, and a query that route's own read refuses (`parseEventListOptions`, through `dispatch-blocks.go` `event-query`) is answered with that refusal.
A read of a captured document no write stored yet comes from the capture, except that a text read carrying ask metadata is rendered through the case's parser, as a blocks read is.
`replay-memory.ts` keeps the run's writes; `replay-document-reads.ts` caches captured document parses and renders live text and block reads from the run's lookups.
The write that stores a document (an upload or an edit over it, an approval request of it) does so as its last step, after every refusal it can make, so a refused, not-captured or unanswered write stores nothing.
The capture's `asks` member accompanies its markdown into the parser after the captured block ids have been assigned.
A checkout that declares `setAskServerAttributes` restores stored attributes through that function before rendering.
A checkout that declares `keptAskState` and `servedAskTree` uses the first for the state, answerer, time and provenance that stored text keeps, then the second for the attribute-free tree its text routes serve to an asks reader.
The answer's words and selection remain in the captured `asks` member, not in that build's stored text.
Only a checkout whose text route has an `asks` member returns it; a route that renders state as attributes has none.
That member lists each ask block of the text it answers, at any depth, in document order, as Dispatch's `textAsks` lists them (`dispatch-blocks.go` `textAnswer`): the captured entry where the capture holds one for the block, else the block's id alone (`{"block_id": …}`), which every ask block of a document the run filed gets, and so do a new ask block of an upload or an edit and a block that a captured `asks: []` did not list; a text that holds no ask block has no `asks` member.
The stand-in opens no ask for an ask block a write adds, a known difference: Dispatch's settlement opens one for each ask block a write adds to an open issue's document, and once it has, Dispatch's text read answers that block with its ask's state (`open` until someone answers it, `resolved` once the issue closes), or with the source's state and name for a copy of another document's ask, where the stand-in answers the block's id alone, as Dispatch answers a block no settlement has indexed yet.
Edits and uploads carry every captured answer with the held document, keyed by its ask block's id for the whole run, whether or not the text still holds the block, so an upload's reset of server attributes does not reopen an answered ask, and a block a write removes and a later write brings back under the same id reads the state it had: Dispatch keeps the row of an answered ask whose block leaves the document and gives the block that comes back its state (`reconcileAskBlocks`, and `restoreRetractedAsk` for an open one it retracted).
A document's versions keep each field the capture gives them (`named`, `size`, `mime`, `sha256` and `token`), and a version the run writes is listed as Dispatch lists one it writes: `named` where it stores an upload's or an edit's summary that is not blank once trimmed, its `size` the bytes it stores, a text's markdown or a file's bytes, and for a file its `mime`, `sha256` and `token`; a document's version carries no `token`, since a document's token is its live text's, which its text read and an edit's answer give, and a read of one version of a document gives the sha256 of its markdown.
With `?blocks=true`, that value alone, a read of one version of a document the run wrote answers as Dispatch's version route does (`serveArtifactVersion`): the rendering the case's parser's build reads the version's text as, with that rendering's `sha256` and `size`, and the version's typed blocks as the route lists them, `[]` where it holds none (`dispatch-blocks.go` `version-blocks`, `docs.VersionBlocks`), or the route's refusal of the text; a parser built where the route reads no `blocks` answers the version as without it.
The daemon stand-in's `register_plan` reads that answer of a plan the run wrote.
An approval request's ask is its issue's, with `artifact_id: null`, as Dispatch stores an issue document's approval ask, and a later request moves the open ask the document's approval names.
A read of the blocks of a captured document (`GET /api/v1/artifacts/<id>/blocks`) is rendered through the case's parser when its captured text is available.
That includes an explicitly captured blocks read: its ranges and attributes must describe the served build's restored tree, not the newer build that made the capture.
Each block keeps the id its paired captured `?blocks=true` listing supplies, and its read log carries `captured: true` and `from: "parser"`.
A complete listing with the same block count and type at every position names blocks in document order, so added server attributes do not break its ids by shifting byte ranges.
An incomplete or differently typed listing still names only exact type-and-range matches.
Where no captured text is available, or the parser refuses it, the read falls to its captured answer, or to `404 REBUILD_NOT_CAPTURED` where there is none.
Such a list, as a read of a document the run wrote, gives a table its rows as Dispatch's own code lists them.
Each block's `references` count captured and run-written comments and asks anchored to it, or, for a table, to a block it holds.
Captured asks come from issue reads, asks lists, individual ask reads and row-shaped events, counted once by ask id in every state; inline text ask metadata alone is not an anchor.
A captured block's reference counts are kept when present; they already include captured rows, so only run-written anchors are added.
Its captured `embedding` is kept only while its stored or served block text is unchanged.
Where no listing supplies those fields, reference counts come from captured anchor rows and the run's writes.
The remaining differences are made-up block tokens, no embedding state where the capture supplies none, and incomplete anchor counts where neither a block listing nor a known block id supplies them.
A known id is a typed block's id in the text, or an id from the captured `?blocks=true` listing, a table's rows and cells among them, which that listing names under the table rather than as blocks of their own.
The parser makes up every other block id, including the paragraph a table cell holds, which a quote in the cell anchors to and no blocks read names, so a captured anchor to an unknown id cannot be counted.
A comment the run writes on a quote of a document whose text the stand-in holds and the case's parser reads is anchored through Dispatch's own `MarkQuote` steps (`dispatch-blocks.go` `anchor`, `dispatch-blocks-docs-anchor.go`): the held tree is copied into an empty fork through the fork-copy glue (below), and the quote is marked on the fork, then read back as its covered text and the lowest block that holds its whole range, or `block_id: null` across top-level blocks.
The comment's answer and every later read keep that block id, the comment's `id` is its anchor's `mark_id`, and an anchor naming a slug stores the document's id as its anchor's `artifact_id`; the comment's own `artifact_id` is `null`, as Dispatch stores a comment of an issue's route under its issue alone, and a comment written on a quote takes no captured document into the run's writes.
A run-written comment anchored to a block counts on that block's `references.comments`, and its single read (`GET /api/v1/comments/<id>`) gives `anchor_block`, where that block stands in the document's live text at the read, or `anchor_block_error`, from Dispatch's own step of that read (`anchorBlock`, through `dispatch-blocks.go` `position` and `docs.BlockPath`'s step over the held tree), and neither for an anchor that names no block or a block the text no longer holds.
Where the stand-in holds no text of the document, or the case's parser does not read the captured text, the comment keeps `block_id: null`, a known difference: Dispatch, which holds the text, resolves the quote to its block, counts the comment on it and gives its single read that block's `anchor_block`, where the stand-in counts it on no block and gives its single read no `anchor_block`, as Dispatch's read gives none for an anchor that names no block.
The stand-in does not make the room's owner-lock checks or the bound on anchor text: that bound counts all marks the room holds, which the stored markdown does not hold.
Each owner-cases run's row counts the parser's reads of captured documents (`capturedBlockReads`, its `from: "parser"` rows of `dispatch-reads.jsonl`), including text reads that restore captured asks, and each arm's line their total over its counted runs.
The stand-in makes no claim refusal, and it answers an approval request's coverage as unread.
Nor does it do these as Dispatch does:

- A version the run writes leaves the open approval ask it wrote naming the version it asked about, where Dispatch moves the ask to the new version and rewords its question (`docs.MoveApprovalAsk`).
  The record marks each write that stores a new version under an open request, the run's or a captured one, `version-under-request`; the arm line prints `version-under-request met by <n> of <c> counted runs: <METHOD> <path>, …`.

- A later approval request renames each document at its newest version and, where that changes the request or it waits on the agent, rewords it with its own summary and hands it back, where Dispatch keeps the open request's summary for a request that names none, keeps each document at the version `MoveApprovalAsk` moved it to, and rewords only for a new summary or another document (`renewApprovalAsk`); whom the request waits on, which decides its `409 APPROVAL_WAITS_ON_HUMAN`, is read from the stand-in's own state, the ask's `waiting_on` and each named document's approval, which a version the run writes leaves waiting on the agent, so a reply in the ask's thread marked `turn: "agent"`, which leaves Dispatch's request waiting on its agent, moves nothing (`askReplyTurn`).
  The record marks each renewal of the run's open request that the stand-in answers, a standing request's `200` and its `409 APPROVAL_WAITS_ON_HUMAN` among them, `renewal`; the arm line prints `renewal met by <n> of <c> counted runs: <METHOD> <path>, …`.

- An approval request renews only an open approval ask the run wrote, so one on a document a captured open approval ask names opens a second ask, where Dispatch renews the captured one (`docs.OpenApprovalAskForDocuments`).
  The record marks a request past the settled answer `second-request` only when no open request of the run names its documents and a captured open request names one; the arm line prints `second-request met by <n> of <c> counted runs: <METHOD> <path>, …`.

- An approval ask's options carry no `id` on any read, where Dispatch's reads give each the block id of its part once its index reaches the ask (`attachAskPartIDs`).
  The record marks each read the run's memory answers whose body holds an approval ask the run opened, with its options, `option-ids`: an issue read's `open_asks`, an asks list or any other, at the case's cut as at none, since those reads stand in for the run's live reads.
  The arm line prints `option-ids met by <n> of <c> counted runs: <METHOD> <path>, …`.
  Dispatch attaches ids on reads alone (`attachAskReadFields`, `queueAskDetails`), once its index reaches the ask, not on an `/api/v1` write's answer, so an approval request's own answer is not marked for option ids.

The request's own row in `dispatch-writes.jsonl` or `dispatch-reads.jsonl` holds these marks as `approvalPaths: [<name>, …]`, absent where none and on old logs.
Only answered requests that reached the path are marked: a refusal made before it is not, and a request the stand-in answers as not captured or not answered carries none.
Each owner-cases run's row lists them as `approvalPaths: [{method, path, approvalPath}, …]`, in log order with the read and write logs merged by their logged time, once for every path the request met; repeated requests stay repeated.
Each arm line's approval-path counts sit beside its uncaptured reads and writes and count runs, not requests; its route list names each method and path once.
The marks change no answer, clause or verdict.

It stores each filing without Dispatch's near-copy check, a known difference: Dispatch answers an unforced filing `409 POSSIBLE_DUPLICATE` after a search of every issue of the project at the moment of the filing, which no capture can answer, and stores one that sends `force: true` past it, so each owner-cases run's row counts the unforced filings the stand-in stored so (`uncheckedFilings`) and each arm's line their total over its counted runs.
A case whose parser was built with the docs glue's form for a `docs` package that declares none of `SeedRendering`, `ReplacementRendering`, `refuseCICheckText` and `introducedCIChecks` (below), at a commit whose `docs` package declares `refuseCICheckBlocks`, has the stand-in store a write that adds or changes a `:::check` block without the rule of a check block's own attributes, a known difference: such a package makes that rule only inside `refuseCICheckBlocks`, a step that reads the database, which the parser leaves out.
So that write's row of `dispatch-writes.jsonl` names, as `uncheckedCheckBlocks`, each check block it added or changed (one under a block id the text before the write held no check block under, or under one whose markdown or attributes the parser lists otherwise than before), each owner-cases run's row counts those writes (`uncheckedCheckBlockWrites`), and each arm's line their total over its counted runs; a parser built with the other form holds every write to that rule, and counts none.
Nor does a parser built at a commit whose `docs` package declares no `refuseCICheckBlocks` at all (the pool's commits `bc7390a432` to `bade84930f`): that Dispatch holds a check block to no rule of its attributes, so the stand-in leaves out nothing it did; the layout glue's form says which (`SkillScenariosCheckBlockRule`, the program's `check-rule`, `DispatchParser.holdsCheckBlockRule`).
A case whose parser was built with the input glue's form for an `api` package that names none of `createIssueInput`, `updateIssueInput`, `claimIssueInput`, `actorInput`, `approvalRequestInput` and `editArtifactInput` (the pool's commits `bc7390a432` to `d9c8bd7dee`) has the stand-in read the bodies of `POST /api/v1/issues`, `PATCH /api/v1/issues/{key}`, `POST` and `DELETE /api/v1/issues/{key}/claim`, `POST /api/v1/artifacts/{id}/approval-requests` and `POST /api/v1/artifacts/{id}/edits` without the two refusals the handler's own body type makes, a known difference: each of those handlers reads its body into a struct type it declares inside itself, which no function of such a commit exposes, so the parser reads the body with Dispatch's own `decodeJSON` into a map of its members, with every refusal that reader makes of a body (its content type, its size, one JSON value, text the store cannot hold), and accepts a member that type does not declare and a member whose value that type cannot hold, which Dispatch refuses `400 INVALID_JSON`.
An edit's `ops` and `precondition` are read from their members, by those exact names (Go's decoder also takes a member named in another letter case), into Dispatch's own `model.EditOp` and `model.EditPrecondition`, each through `decodeJSON` again, so a value those types cannot hold is refused `400 INVALID_JSON` through Dispatch's own `writeHandlerError`, in the decoder's words of the member alone: it names `Go value of type []model.EditOp` where Dispatch names `Go struct field .ops of type []model.EditOp`, a member's field path without the `ops.` before it, and a body that is no object as `map[string]json.RawMessage` where Dispatch names its own struct type.
So each such write's row of `dispatch-writes.jsonl` names its route, its method and pattern, as `untypedBody` (`write-route.ts` `BodyReads`), each owner-cases run's row counts those writes (`untypedBodyWrites`), and each arm's line their total over its counted runs; a parser built with the other form names none.
A case whose parser was built with the blank-upload glue's form for an `api` package that declares neither `createRoleNameRefusal` nor `blankWriteToADocumentThatExists` (the pool's commits `bc7390a432` to `bade84930f`) is served by a Dispatch that refuses an inline upload with no content in its upload handler (`400 ARTIFACT_INPUT`, "inline artifact content is required"), by no function of its own, so the stand-in keeps such an upload as one it does not answer (`403 REBUILD_WRITE_RECORDED`, `answered: false`, with its reason) rather than answer it otherwise.
Where the served `api` package declares no `documentTextRefusal`, the document-text glue detects the handler's inline refusal conditions: text past `maxDocumentMarkdownBytes` or bytes `text.StorableBytes` refuses. The program then calls `uploadArtifactFor` with the original body and a resolved caller, as the route has behind its keyed layer. These branches refuse before any store access. The replay answers the handler's own status and body and stores nothing.
Each read and write of a document's blocks is answered by Dispatch's own parser, `dispatch-blocks.go`, a program of this directory that `dispatch-blocks.ts` builds with `go build -overlay` inside a checkout's `packages/envoy` as `cmd/dispatch-blocks`, beside the files it adds to Dispatch's `docs`, `api`, `pmdoc` and `routes` packages (`dispatch-blocks-docs.go`, `dispatch-blocks-docs-anchor.go`, a form of its docs glue, a form of its version-blocks glue, a form of its ask-state glue and a form of each of its written-ask, layout, read-back and coverage glues, `dispatch-blocks-api.go`, a form of its glue and a form of each of its role-name, upload-precondition, input, JSON-body, blank-upload and document-text glues, a form of each of its schema, block-id and fork-copy glues, and `dispatch-blocks-routes.go`) to reach the steps they keep unexported; each call runs it once with JSON on stdin.
It runs with `PATH` alone in its environment; its build keeps only the explicit `BUILD_ENVIRONMENT` allowlist (`dispatch-blocks-environment.ts`): tool paths, homes, caches, modules, toolchain, workspace, compiler and cgo flags, architecture, Go runtime limits, HTTP proxies and trust roots. Launcher credential variables and `GOAUTH` are not forwarded.
`dispatch-blocks-glue.ts` holds the program's source paths and chooses each glue form from the checkout's Go declarations, all in one selector (`selectParserBuild`) that reads the checkout's `api`, `docs`, `pmdoc` and `model` packages once each; a build and the stage's check (below) build with the forms it chose.
The glue, the version-blocks glue, the ask-state glue and the eleven declared glues are tables of one type, whose form one chooser picks (`chosenForm`): the one form whose declarations the package holds, each once and as that form's signature of it reads, and none of the glue's other names; a package no one form fits is refused in the glue's own words, naming each line it declares them in, a rig error.
Its glue answers a refusal through Dispatch's own mapping of an error to its answer, `writeHandlerError`, which a commit's `api` package declares with the request or without it, so the glue has a form for each: `dispatch-blocks-api-with-request.go` (`writeHandlerError(w, r, err)`) and `dispatch-blocks-api-without-request.go` (`writeHandlerError(w, err)`), each holding the call alone.
The build takes the form whose declaration the checkout's `internal/dispatch/api` holds, and the program names it (`dispatch-blocks built`); a checkout that declares the method in neither way, or whose build fails with the form it takes, fails the run with that error, a rig error, and a later change of a signature the program calls takes a form of its own the same way, never a copy of Dispatch's code.
Its docs glue holds the steps of a write that read the text alone, which a commit's `docs` package declares in one of two ways, so it has a form for a `docs` package that declares `SeedRendering`, `ReplacementRendering`, `refuseCICheckText` and `introducedCIChecks`, and one for a package that declares none of them.
`dispatch-blocks-docs-with-renderings.go` (`SeedRendering and ReplacementRendering`) calls those four, `introducedCIChecks` over the tree or over its check blocks, whichever shape the package declares (every commit before cybermonklabs/legion#6335 declares the first); `dispatch-blocks-docs-without-renderings.go` (`SeedText's and ReplaceText's steps`) calls the steps that `SeedText`, `ReplaceText` and `applyLiveWritten` run for the text alone in such a package, in their order, answers a replacement's refusal as `ReplaceText` there does (`wrapUnlessTooLarge`), and leaves out the rule of a check block's own attributes (above); each holds the calls of Dispatch's own functions alone.
The build takes the form that matches what the checkout's `internal/dispatch/docs` declares of those four names, and the program names it (`dispatch-blocks built`); a checkout that declares some of them and not the others fails the run naming what it declares, a rig error.
A run builds it at the commit the case's schema is staged from, so the schema and the parser come from one commit: the commit production Dispatch served at the case's time where the world names it (`world.served`, "The served commit" below), in a checkout of that commit of its own, which goes once the parser is built, else the case's own commit, in the case's checkout before the patch; a commit it does not build against fails the run with the build's error, a rig error, and so does a parser that names another commit than the one the run asks for, wherever it came from (a kept build, `SKILL_SCENARIOS_DISPATCH_BLOCKS`), naming both, before the owner starts.
`rebuilt-from.json`, the run's `case.json` and its row name the commit the parser was built from as `parser`, the form of its glue as `glue` and the form of its docs glue as `docsGlue`.
Every declaration scan reads the served checkout's non-test Go code with comments and string, rune and raw-string literals blanked. Diagnostics retain the declarations' original text. The api package's `fileUnderRoleNameRefusal` and `artifactUploadInput.precondition` choose their respective behavior; the model package's `Version.Token` decides whether file versions carry tokens, and `ArtifactApproval.CarriesVersion` whether replay-built approvals answer `carries_version` (the held value, else null). A served model that declares no carry version gets no such key; captured approval answers keep their own keys. The build also reads `uploadArtifactFor`'s file-precondition refusal from a branch found in code. Only the SQL statement choice, the conversion in `storeArtifact` (`update artifacts set kind = 'doc', role = …`), keeps literals in its comment-blanked view.
It stamps those facts into the program, whose `built` answer and the run records name them as `declares: {fileUnderRoleNameRefusal, roleFileConversion, filePreconditionRefusal, fileVersionTokens, uploadPrecondition, approvalCarriesVersion}` beside the glue forms. A record or a `SKILL_SCENARIOS_DISPATCH_BLOCKS` program must match that declaration shape.
Its role-name glue answers an upload of a file or an image under a role document's name, and takes its form from that first declaration: `dispatch-blocks-api-with-role-name.go` calls `fileUnderRoleNameRefusal` itself, and `dispatch-blocks-api-without-role-name.go`, for a checkout that declares none, refuses nothing.
Its upload-precondition glue reads `artifactUploadInput`'s `precondition` for the upload's read, and takes its form from that declaration: `dispatch-blocks-api-with-upload-precondition.go` returns the member itself, and `dispatch-blocks-api-without-upload-precondition.go`, for a checkout whose input declares none, returns none.
Its version-blocks glue answers a read of a run-written version with `?blocks=true`, and takes its form from how the checkout's `internal/dispatch/docs` declares `VersionBlocks`, the function Dispatch's version route calls for it: `dispatch-blocks-docs-with-version-blocks.go` calls it, for a checkout that declares it as `VersionBlocks(stored string) (string, []model.ArtifactBlock, error)`, `dispatch-blocks-docs-with-stored-version-blocks.go` calls it with the markdown as a `versions.Stored`, for a checkout that declares it as `VersionBlocks(stored versions.Stored) (string, []model.ArtifactBlock, error)`, and `dispatch-blocks-docs-without-version-blocks.go`, for a checkout that declares none, whose route reads no `blocks` and answers a version as without it, reads nothing; a checkout that declares it in another way fails the run naming that declaration, a rig error.
Its ask-state glue is also chosen by the checkout's function signatures: `dispatch-blocks-docs-with-ask-attributes.go` calls `setAskServerAttributes(node, ask, copied, withholdAnswer)`, while `dispatch-blocks-docs-with-node-asks.go` calls `keptAskState(ask, copied)` for stored text and `servedAskTree(tree, false)` for the text route.
An unknown or ambiguous declaration fails the build; neither form restates Dispatch's attribute rules.
Eleven more glues are declared glues (`dispatch-blocks-glue.ts` `WRITTEN_ASK_GLUE`, `LAYOUT_GLUE`, `READ_BACK_GLUE`, `SCHEMA_GLUE`, `INPUT_GLUE`, `JSON_BODY_GLUE`, `BLANK_UPLOAD_GLUE`, `DOCUMENT_TEXT_GLUE`, `BLOCK_ID_GLUE`, `FORK_COPY_GLUE` and `COVERAGE_GLUE`): each reads the declarations of one package by their signatures, takes the form whose names are exactly the ones the package declares (`chosenForm`), and refuses, naming each declaration it holds, a package that declares one in another way or a mix no form fits, a rig error.
The written-ask glue (`docs`) holds a written text's ask rules: `dispatch-blocks-docs-with-written-ask-reads.go`, for a package that declares `readWrittenAskBlockStrictly`, `validateWrittenAskBlocks` and `askRefusalInstead`, calls the first for an upload's changed asks, the second for a seed's and the third in place of a replacement's parse refusal; `dispatch-blocks-docs-with-written-ask-blocks.go`, for one that declares `validateWrittenAskBlocks` alone (`825c6dae89` to `5e785bcede`), calls `readAskBlockStrictly` and `validateWrittenAskBlocks`; `dispatch-blocks-docs-with-ask-content-errors.go`, for one that declares none (`bc7390a432`, `7567aeb606`), calls `pmdoc.AskContentError` for both; the last two leave out the ask refusal in place of a parse's, which such a commit does not make.
The layout glue (`docs`): `dispatch-blocks-docs-with-layout.go`, for a package that declares `renderTreeWithLayout`, `adviseRemovedPreconditionBlock` and `refuseCICheckBlocks` (in either of its two signatures), renders a replacement with the first and refuses a precondition with the second's advice; `dispatch-blocks-docs-without-layout.go`, for one that declares none (to `bade84930f`), renders with `renderTree` and leaves out the advice and the check-block rule (above), which such a commit neither gives nor makes.
The read-back glue (`docs`) delegates to the package's declared API and answers `EditOutcome.Written`.
`dispatch-blocks-docs-with-read-back.go` passes a `pmdoc.ValidDocument` to the historical `readBack` API.
`dispatch-blocks-docs-with-rendered-read-back.go` follows current `finishBatch`: call `documentRenderingValidWithLayout`, propagate its error, then pass the node, exact markdown and offsets to `readBack`.
`dispatch-blocks-docs-without-read-back.go` omits the read-back for a package declaring neither the method nor `Written`, as that route does.
The schema glue (`pmdoc`): `dispatch-blocks-pmdoc-with-install.go` installs the case's schema with `Install`; `dispatch-blocks-pmdoc-without-install.go`, for a package that declares none (to `df349e33f1`), leaves out the install, since such a commit reads and writes by the schema its build embeds, the one a case served by it is staged with.
The input glue (`api`): `dispatch-blocks-api-with-input-types.go` reads each route's body into its own type with `decodeJSON`; `dispatch-blocks-api-without-input-types.go`, for a package that declares none of those types, reads them into a map of their members and leaves out their type's refusals (above), and its answers say so (`untyped`).
The JSON-body glue (`api`): `dispatch-blocks-api-with-json-body.go` reads an edit's body with `decodeJSONBody` and holds a replace to the members it names with `replaceFieldsRefusal`; `dispatch-blocks-api-without-json-body.go`, for a package that declares neither (to `df349e33f1`), reads it with `decodeJSON` and leaves out that refusal, which such a commit does not make.
The blank-upload glue (`api`): `dispatch-blocks-api-with-blank-refusals.go` calls `createRoleNameRefusal` and `blankWriteToADocumentThatExists`; `dispatch-blocks-api-without-blank-refusals.go`, for a package that declares neither (to `bade84930f`), refuses nothing (above).
The document-text glue (`api`): `dispatch-blocks-api-with-document-text.go`, for a package that declares `documentTextRefusal[T string | []byte](content T, file bool) error`, calls it for a Markdown upload's text, with whether the multipart reader read it; `dispatch-blocks-api-without-document-text.go`, for one that declares none, detects the inline refusal conditions so the program calls that commit's upload handler for its own refusal (above).
The block-id glue (`pmdoc`), through which the program reads and writes every block id: `dispatch-blocks-pmdoc-with-attribute-map.go`, for a package that declares `type Attrs map[string]any`, reads and writes the string a node's attributes map `BlockIDAttr` to; `dispatch-blocks-pmdoc-with-attribute-struct.go`, for one that declares `Attrs` as a struct and the methods `Node.ID` and `Node.SetID`, calls them.
The fork-copy glue (`pmdoc`), through which `dispatch-blocks-docs-anchor.go` copies the held tree into the empty fork it marks a quote on: `dispatch-blocks-pmdoc-with-update-holding.go`, for a package that declares `UpdateHolding(txn *crdt.Transaction, frag *crdt.YXmlFragment, want, held *Node) error`, calls `UpdateHolding(txn, fragment, live, live)`, so the copy is judged against the held tree itself and keeps a stored element or value the build reads but cannot write yet, a plan task's issue among them, where `Update` would judge it against the empty fork and refuse it; `dispatch-blocks-pmdoc-without-update-holding.go`, for one that declares none (to `c823eba47d`), calls `Update(txn, fragment, live)`.
The coverage glue (`docs`) has three forms for an edit's check of its block guard against the blocks its batch requires.
`dispatch-blocks-docs-with-unguarded-blocks.go`, for a package whose four-argument batch-tree `requirePreconditionCoverage` answers the typed blocks a replace rewrote that the guard left unnamed and whose `EditOutcome` holds them as `UnguardedBlocks`, puts them on the edit's outcome as `ApplyOps` does.
The program and replay answer `unguarded_blocks` as the route renders it, omitted when empty.
The coverage call uses the replay's document token as `before`; both its uncovered-removal refusal and its rewritten-block answer use the replay's own block tokens, so a retry can name the tokens its reads listed.
`dispatch-blocks-docs-without-unguarded-blocks.go`, for the four-argument batch-tree check answering its refusal alone, leaves the outcome unchanged and answers no such member; its `before` affects no answer.
`dispatch-blocks-docs-with-node-coverage.go` calls the older `requirePreconditionCoverage(tree *pmdoc.Node, ops []model.EditOp, precondition model.EditPrecondition) error` with those three arguments and answers no unguarded member.
That signature's selection lets Go judge the full parser at the old pool commits; it does not adapt the other calls to a package without `batchTree`, whose genuine compiler refusal the census must retain.
Unknown signatures and a mix with an incompatible `EditOutcome.UnguardedBlocks` remain selector errors.
All three source files join the overlay and source digest through `COVERAGE_GLUE.forms` and `SOURCE_FILES`.
Each form calls its commit's own readers and steps, plus the rig's own glue where the commit exposes none.
A build is kept, one per commit and per digest of the program's sources, every form of its glue among them, under a lock so that two runs at once build it once (`dispatch-blocks.ts` `keptDispatchBlocks`): an owner-cases run keeps it in the work directory's `parsers`, so every run of a commit opens the first run's build.
The lock names the host and the pid of the call that holds it, and a call takes over at once the lock of a holder on its own host whose process no longer runs (the run's bound reached during a build, an OOM kill); it waits for a live holder, or one on another host, at most 900 s.
The kept builds' directory is its user's alone (0700), and a kept build, or its directory, that another user owns or can write is refused, naming why, a rig error.
The tests build it from this repository's `packages/envoy`, at this repository's commit, and keep it in `$TMPDIR/skill-scenarios-parsers`, so the workers of `bun test --parallel` and the runs after them share one build (`dispatch-fixtures.ts`), or open the one `SKILL_SCENARIOS_DISPATCH_BLOCKS` names; they hand it to a process they start as `SKILL_SCENARIOS_DISPATCH_BLOCKS`, through a program named as built from the commit the test's case asks for where that is not this repository's (`dispatch-fixtures.ts` `parserProgramFor`).
Where `packages/envoy` or the program's sources hold a change git has not committed, the kept build's key adds a SHA-256 digest of the tracked diff from HEAD and the paths and contents of untracked files in those sources.
Different dirty trees therefore keep different builds; each binary still names the repository's actual commit.
The role-upload era rows use `dispatch-fixtures.ts` `servedParser` to open a build of the real served commit `36267ca7f326fe9dc622d65c27a76e24c028df27`, with its embedded schema, rather than naming the repository parser as that commit.
Under `//packages/pi-legion:bun_test_replay` that build is Bazel's: the target `:served_parsers` (`served-parsers.bzl`, an action that runs `served-parsers.ts` with the rules_go SDK's go and reaches no network) builds each commit it names once from the commit's declared source (`bazel/archives.MODULE.bazel`'s `http_archive` of this repository's archive of the commit, held to its digest) and the served commits' module tree (`@go_module_proxy_served`, which holds the commit's modules because `MODULE.bazel` names `bazel/tools/served-modules/<commit>/go.mod` and `go.sum`, copies of the commit's own that the action checks against it): its parser, the captured-ask tests' oracle (`ask-oracle.ts`) and the Go sources of the packages the glues read. The test names its output as `SKILL_SCENARIOS_SERVED_PARSERS`, so no test run fetches or builds that commit (`servedParser`, `servedCheckout` and `servedAskOracle` read `<that directory>/<commit>/dispatch-blocks`, `ask-oracle` and `checkout`).
The action sets `CGO_ENABLED=0`, so its builds use no C compiler from the host.
This checkout's `:repository_parsers` builds the parser and the captured-ask oracle in its `nodes` form.
It takes Go sources from the libraries that the two programs import, plus `//:go_work` and `@go_module_proxy`'s modules.
It does not use the Dispatch server's main package.
The replay test opens the binaries through `SKILL_SCENARIOS_REPOSITORY_PARSERS` and reads the docs package's Go declarations for its glue-selection check.
The test runs no Go compiler.
Those builds name no commit (`served-checkout.ts` `REPOSITORY_BUILD`, Git's null id): a stamp of the checkout's commit would change their bytes at every commit and run the replay tests again, where now they change only with the sources they are built from.
`//packages/pi-legion:bun_test` names the same `:repository_parsers` as `SKILL_SCENARIOS_REPOSITORY_PARSERS` for the tests' parser, which twelve of its files open at module load or in a hook, so no worker builds the parser from the test's empty Go cache while the other workers wait on its lock; `dispatch-blocks.test.ts` holds the test's own build (`dispatch-fixtures.ts` `checkoutParser`) to this repository's commit with a build that stands in for go's.
An explicitly named output directory that does not exist fails the test rather than selecting a test-time build.
Elsewhere, or for a commit the target does not name, a test keeps its own build: only a missing kept build needs a checkout of that commit, and it keeps one beside the builds, `$TMPDIR/skill-scenarios-parsers/<commit>-checkout`, one per commit for each digest's build of it, checked out under the calling test file's module-scope `temporaryDirectory` and renamed into place under the build's lock, so the suite checks out each served commit once; a copy that another worker's rename beat stays under that fixture, which removes it after the file; the fixture's `afterAll` waits for that removal, under no hook limit of Bun's.
`checkoutServed` (`served-checkout.ts`) checks `git cat-file -e <commit>^{commit}` in this repository and checks the commit out from here; a repository that does not hold it (a depth-1 checkout) is refused, naming `:served_parsers`, since no test reaches the network.
The captured-ask tests take that parser and the checkout beside it (`servedCheckout`, which makes one where a kept build stands without it) and the oracle built from it (`servedAskOracle`, which builds one in their module-scope `temporaryDirectory` where none is given, removed after the file).
Rows and hooks that build use `rowWithLimit` with one shared `PARSER_BUILD` allowance of 900,000 ms (`test-limit.ts`).
A kept-build wait and any checkout of this repository and cold Go build after a holder dies share that allowance; no row fetches.
The captured-ask rows share the allowance between their parser and independent oracle builds, where no prebuilt build is named.
The handler-refusal row uses the same allowance for its one parser build, where no prebuilt build is named.
`rowWithLimit` adds 65,000 ms, giving a 965,000 ms guard below CI's 1,295,000 ms room for one hang.
The guard exceeds twice the slowest measured cold whole-file run, 423 s, both builds included.
Readings belong in the package's `package.json` guard note.
The historical build still treats the retired decisions document's slug as a role and inserts a paragraph anchored inside a list beside the whole list; its edit reads back the two inserted paragraphs without that unchanged list.
The current-head rows cover its two document roles, that slug as a non-role slug, and insertion inside the anchor's list item with the changed list read back whole.
A write that leaves a document's text (a filing's spec, an upload, an edit) stores the text Dispatch stores, its rendering of what was written, with the blocks and block ids Dispatch gives it, and a read of its blocks lists each block at any depth as Dispatch's own code lists it, a table with its rows, with captured and run-written anchored comments as its `references` (above); a write Dispatch's own code refuses, its parser (a block id named on two blocks, a malformed `:::` line, a typed block left open, a type or an attribute the schema does not declare, among others), its route's read of the body (a body that is no JSON object, an edit's malformed operation) or an edit's precondition, is answered with the status and body Dispatch answers, stores nothing, and its row of `dispatch-writes.jsonl` names that refusal as `dispatchRefusal`: its `status`, `code` and `error`.
The case's schema is the one Dispatch held at the case's time: the stage puts in the bundle, as the answer of `GET /api/v1/schema/blocks`, the case's own read of that route where it holds one (only a `world.dispatch` override can, since the route keeps no history), else `packages/envoy/internal/dispatch/pmdoc/schema/blocks.json` at the commit Dispatch served where the world names it (`world.served`), else at the case's commit; the stand-in answers a run's read of the route with it, the case's parser installs it, and the pointer check reads its pointer attributes.
`rebuild.ts`'s `runStagedCase` chooses the read list shared by the stand-in and both readers; every parser call carries its schema, and the parser refuses a call that names none.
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
The rule limits how long raw content from data platforms (run downloads, saved transcripts and submissions, regrade inputs and kits) may stay outside them to 7 days, and a staged case can outlive that in the bucket and in its runs' records.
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

Before fetching the case's commits or reading Dispatch and the transcript, a case whose writes are answered must pass `checkParserBuild` (`parser-build.ts`).
That check builds the parser program in a fresh checkout of `servedCommit(world) ?? commit`, with the one selector of the glue forms and the builder the run uses, so the forms it records are the forms its build used.
It keeps no binary: the run builds its own parser independently.
It refuses the case only when Go completes the build and its compiler rejects the parser program, with a diagnostic (`<file>.go:<line>:<col>: …`) under a `# <package>` heading.
Such a refusal comes before any staging upload and records `{"event":"parser","result":"refused","commit":"<commit>","reason":"<first error line>"}` in `rebuild.jsonl`, and the error names that commit and that first diagnostic, past Go's package headings and download progress.
Every other failure stops the stage with an error and records no `parser` row.
Selection and build failures name the commit and the cause.
These include unsupported or ambiguous glue declarations, errors reading the checkout's package files, signal-killed builds, and module, network or toolchain failures.
A signal can come from the pod's memory guard.
Checkout and fetch errors propagate without an added commit.
A failed Git command reports its subcommand and exit status.
Git writes its own diagnostic to the stage's stderr.
None of these is evidence that the parser does not build, so each is a rig error, and a rerun of the stage builds the parser again.
No check refuses a case for an empty task list.

The same exported check takes a commit alone, with no case, and the CLI prints its result as one JSON line:

```sh
bun scripts/skill-scenarios/rebuild.ts parser <40-hex-commit>
```

The result names `commit`, `built`, the selected `glue`, `docsGlue`, `versionBlocksGlue`, `roleNameGlue`, `uploadPreconditionGlue`, `askGlue`, `writtenAskGlue`, `layoutGlue`, `readBackGlue`, `schemaGlue`, `inputGlue`, `jsonBodyGlue`, `blankUploadGlue`, `documentTextGlue`, `blockIdGlue`, `forkCopyGlue` and `coverageGlue`, and `firstError` (`null` on success).
Every completed check names all selected forms; none is `null`.
A completed check exits 0 whether the build succeeds or Go's compiler rejects the parser program; an invalid commit, unsupported or ambiguous glue declarations, and every other failure the stage stops on as an error (above) exit nonzero, remain census errors, and are built again rather than counted as refusals.
This entry runs the stage's own check, `checkParserBuild`, for a commit no case names, so it tells whether a case served by that commit would pass the stage's parser check before any case is staged.

The staging command checks that both session-store file variables are set before fetching the case commit and, for a case with a pull request, the base branch's tip at the case's time (`world.pull.baseCommit`).
It fetches those commits without GitHub credentials and checks out a scratch working tree only if a patch needs verification.
It then reads Dispatch (keeping non-UTF-8 bodies in base64 so their bytes are preserved) and the named session entry, or for a catch-up case the owner's last catch-up in the session in its place (below), holds the case to the rule `bet-992` (above), and scans the bundle's object keys and string values with `legion leak-check text`, or, for a planning case with `world.scan`, with `legion leak-check credentials` (above).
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
A case whose `world.task` is `catch-up` holds no stored task, and its launcher gets no such file.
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
An answers read with one `command_outcomes=true` or `command_outcomes=false` has that same empty result: the fresh session has no accepted command outcomes.
The real `dispatch answers` command sends `command_outcomes=true`; malformed or repeated values remain uncaptured rather than being answered as an empty list.
It logs each such read with `captured: true` and `from: "session"`, so the scorer does not count it as uncaptured.
The same read naming any other session stays uncaptured.
A read whose `as_of` names the case's cut is answered from the capture of the path without it, with `Dispatch-As-Of: <at>` on a 2xx or 304.
The `dispatch` command reads every issue with `referenced_by_count=none`, and the capture holds the issue read without it, so the stand-in answers that member as the Dispatch served at the case's time does, read from that commit's source in the checkout the parser's commit is read from (`issueReadCounts`), for a case whose writes are not answered too: where its api package declares `issueReadCountsBacklinks`, it answers `none` from the read without it, or from the run's writes, with `referenced_by_count` null, and any other value, an empty one or the key twice `400 INVALID_QUERY`; where it declares none, that Dispatch ignores the member, and the stand-in answers the read without it unchanged, whatever its value.
It answers Dispatch's two round trips, which write nothing (`POST /api/v1/markdown/round-trip` and `/api/v1/markdown/file-round-trip`), and logs each to `dispatch-reads.jsonl` and not as a write.
For a case whose writes are answered, the route's own handler answers each, in the case's parser's program, built at the parser's commit (above; `dispatch-blocks.go` `round-trip`, `SkillScenariosRoundTrip`): the markdown Dispatch would store, or the route's refusal of the text, with the route's status, headers and body, so `dispatch artifact` refuses a text Dispatch would store under another spelling as it did.
Where that commit serves no such route, its router's own fallback answers instead (`routes.staticHandler`, through `dispatch-blocks-routes.go`): `404 NOT_FOUND`, with its error and hint, logged as an answered read.
For any other case, which builds no parser, it answers the given text, or the file's bytes as UTF-8, as the markdown Dispatch would store, makes none of the round trips' refusals, and answers a text Dispatch would store spelled differently with the text unchanged; a round trip whose body it cannot read so (no JSON object, a `markdown` that is no string, or a `file` that is no base64) it keeps as a write in `dispatch-writes.jsonl` and answers `403 REBUILD_WRITE_RECORDED`.
`rebuilt-from.json` names the case before checkout and records the run's `head` once checkout and any patch finish, and for a case whose writes are answered the commit its Dispatch parser was built from (`parser`), the form of its glue (`glue`), the form of its docs glue (`docsGlue`, above) and what its api and model packages declare (`declares`, above), alongside the digest of the exact case bundle it received.
Give every run a new record directory outside every git or jj checkout (both `stage` and `run` refuse a record directory inside a checkout); a repeated invocation never overwrites an earlier run or retries it for a different verdict.
Keep those records under the same access restrictions as the original case.

### The served commit

A case's served commit is the commit of the Dispatch that production ran at the case's moment, not the commit that merged that image's pin: a merged pin reaches production only when the deployment next applies it.
It is the source revision, the `org.opencontainers.image.revision` label of the image's linux/amd64 config, of the deployment's last successful apply of Dispatch's server image that ended before the moment.
A planning case names it as `world.served`. An owner case's entry of `cases.json` names `served`: its `commit`, the `image` by its digest, `appliedAt`, when that apply ended, and `until`, when the next successful apply ended, null only when there is no later apply.
A case of twelve, B2 or B3 also names its `moment`, 1 µs before the earliest act it scores was written, as the stage computes it (`catch-up-capture.ts` `caseMoment`), and its `served` is the apply in force then, so `[appliedAt, until)` holds the moment; a case of split names none, since its turn is not staged and its act is not chosen.
The launcher refuses a moment at or past `until`.
A missing `until` leaves the served commit at the moment unknown, so the launcher refuses a case whose entry does not record it.
A case before the first deploy record has no served commit: neither its world nor its entry names one, and its parser and schema come from the case's own commit; only a case of split may be one.
The case list document on Dispatch names each case's apply record and the reads of the image's config that gave its commit.
Each entry's `until` is when the Apply step of the deployment's next successful apply of Dispatch ended, read from the deployment's record of its apply jobs.
The case list document picks each apply at the turn's start; where a case's moment came after the next apply, the entry takes the apply in force at the moment instead (infra5908: the document's apply ended at 2026-11-25T19:17:31Z and the next at 21:59:30Z, before its moment at 22:09:45Z, so its entry names the apply that ended at 21:59:30Z, until 2026-11-26T00:24:30Z, as infra5573's does); elsewhere the two agree.
For a catch-up case, the stage reads `main`'s tip at `at` from GitHub's record of the pushes to `main` (a public `GET https://api.github.com/repos/cybermonklabs/legion/activity?ref=refs/heads/main`, 100 pushes a page, newest first, read back to `at`): the commit the newest push at or before `at` left `main` at.
It carries the GitHub token the environment sets, `GH_TOKEN` else `GITHUB_TOKEN`, an empty value passed over, as this repository's `gh` commands take a caller's token, and no authorization where neither is set.
It reads `main` before it builds the case's parser, so a case GitHub's record refuses pays no Go build.
`main`'s commits cannot tell it: GitHub's merge queue lands a commit on `main` after its committer time, often hours after, and several first-parent commits in one push.
A different input `commit` refuses the case with a `commit` row in `rebuild.jsonl` naming both hashes and the moment.
Where that record cannot tell the tip, a `commit` row names the reason, for example `{"event": "commit", "result": "refused", "at": "…", "commit": "…", "reason": "…"}`: the record ends before `at`, since GitHub keeps limited activity; the push after the moment does not start where the push before it left `main`; or either of those two pushes is recorded within a second of `at`, since GitHub records a push's time to the second.
A break between two later pushes refuses nothing.
A read of that record that fails, a status other than 2xx or a page that is no list of pushes to `main`, stops the case with such a row whose `result` is `unavailable`.
GitHub answers 60 such reads an hour from one address with no token and 5,000 an hour on one, and `main` takes about one page of pushes a day, so a case two weeks old takes about 14 reads.
The owner works in that commit's checkout. The stage reads the block schema from the served commit, and the run builds its parser there.

### A catch-up case's start

A catch-up case (`world.task: "catch-up"`, above) starts just before the real owner's first act that the case scores, the write of a plan version: its moment is the last microsecond before the earliest act of `world.acts` was written, and the case's time (`at`) must be that moment.
So where the turn wrote the plans of several issues of its group, the case starts just before the earliest of those writes.
Before it reads or fetches anything else, the stage reads each act's version in the present, `GET /api/v1/issues/<key>/artifacts/<slug>/versions/<n>`, a route that keeps no history, on the broker's read-only token with no cut, or in the query mode on the session's own credential, and takes its `created_at`; a version Dispatch does not answer 200 with that time, or whose `created_at` is no RFC 3339 time, stops the stage with a row naming the read, for example `{"event": "present", "result": "unavailable", "path": "/api/v1/issues/INFRA-12/artifacts/plan-md/versions/1", "reason": "answered 404"}`.
A case whose time is another instant is refused with a row that names both instants and the earliest act, for example `{"event": "moment", "result": "refused", "at": "2026-01-01T00:00:00.000001Z", "moment": "2026-01-01T00:00:00Z", "act": {"issue": "INFRA-12", "document": "plan-md", "version": 1, "writtenAt": "2026-01-01T00:00:00.000001Z"}}`, and an error that names them too.

The stage then writes the case's record of the catch-up (`catchUp`, `catch-up-capture.ts`), the one the head's daemon writes for an owner of the case's tree launched at that moment, from the daemon's record as of the moment:

- The tree and each issue's phase come from Dispatch's record of the daemon's observations, `GET /api/v2/projects/<project>/legion/observations`, read in the present as the versions are, page by page until the pages hold the answer's `total`; a read that fails, that Dispatch does not answer 200, or a page that holds no row before that total stops the stage with such a `present` row naming the read.
  The newest value of an issue's field at the moment is its newest row in `[2026-11-03T00:00:00Z, <at> + 1 µs)`: Dispatch records microseconds, so that window holds every row it recorded by the moment and none after it.
  The root is the owner issue's newest `tree` value.
  The stage reads each tree member's issue at the cut, with the children that read lists.
  For a root owner it keeps every member of the tree, whatever each one's `parent`, and for a child owner the owner and each member whose `parent` links reach it, as the daemon's `TreeCatchUp` lists them (`record.Beneath`).
  An issue whose tree moved away by the moment, or was written `null` because it left the daemon's state, is not listed, nor is a planned issue with no recorded tree. Changes after the moment are not seen. Only an owned issue needs a recorded phase.

- Each issue's `title`, `status` and `parent` come from its issue read at the cut, which the stage adds to the capture, so the bundle serves it too, and each issue's `tree` is the root.
  The root keeps its own `parent`, as the daemon lists it.

- The `generation` and the gates come from the owner's newest catch-up at or before the moment: the newest `envoy-message` entry the daemon sent whose card's summary is `catch-up on <owner>`; its time is T.
  The daemon's cards name the sender `agent`, since its role publish names no source session; a card another session sent under its session id is passed over, both as a catch-up and as a resting-root notice.
  The stage uses envoy-client's `readInboundCard` to decode its TOON, including `catch_up.generation` and `catch_up.gates` (`record.CatchUpGate`).
  The bundle and world request keep that gate list unchanged: step, gated, unregistered, artifact, version, approved, open, pending and basis. A child owner's list is empty. The world seeds each registered row, including criteria beside spec, an approval of an older version, and an ancestor's standing approval or pending request. Unregistered entries create no row.

Of the session up to the moment, the stage reads the owner's catch-ups, the resting-root notices it received and the owner's own `register_gate` calls (below) alone, never a task entry, which such a case names none of (`session.entry`), and stages no text of it; a resting-root notice counts by its own time, not by its place in the transcript, so one timed at T decides the same way in either order.
It refuses the case where the catch-up cannot be written from the record as of the moment, with a row naming the reason, for example `{"event": "catch-up", "result": "refused", "reason": "the session holds no catch-up before the moment: …"}`, and an error naming the case:

- the daemon recorded no tree of the owner's issue at the moment, or a `null` one, or no tree of the root as the root itself;

- an owned issue has no recorded phase at the moment, or its observed phase is `""`, which the head daemon's `issues_phase_check` cannot represent; the refusal names the case, issue and quoted phase. Empty or absent phases outside the owner's subtree do not refuse the case. A missing issue read at the cut also refuses it;

- an owned issue at `step`, whose step role (`stepRole`) the head daemon's catch-up states; in `accepting`, where whether that catch-up asks the owner to accept it rests on the tree's architect claims; or in `awaiting_person` or `awaiting_children`, which the daemon's store holds only with the wait the issue holds (`issues_awaiting_shape`, `issues_children_wait_shape`).
  The world seeds none of these facts.
  The refusal names the case, the issue, the quoted phase and the fact;

- the session holds no catch-up on the owner at or before the moment;

- the catch-up's card names no generation, or its gates are no list of the daemon's gate entries, which the stage never guesses;

- the catch-up's card states a hand-over, `handed_over` or `carried` with any value but `false`, which the head daemon states from its record of the hand-over and the world does not seed;

- the catch-up's reason names a root resting on the approval of an issue the owner owns (the clause "; resting on the approval of " that a daemon before store migration `20261223231252_obsolete_holds` wrote), or the session received a `resting-root on <issue>` notice, which only such a daemon sent, whose own time is after T and at or before the moment.
  The head daemon has no resting-root rule, and the world seeds no other root, so it cannot represent the world that owner worked in;

- a root that can rest at the moment on an owned issue the daemon holds in the workflow, which no notice need show: Dispatch's observations hold no gate row, the daemon of a root in another project tells the ancestor's architect nothing of the rest (`workflow/gate_basis.go` `ancestorInLiveTree`), and a notice can go to a sub-owner or arrive after the moment.
  A daemon before the obsolete-holds migration named the roots resting on an owned issue in its catch-up, and held that issue's sign-off and close on them, only while it held that issue in the workflow, at a status other than `triage`, `icebox`, `backlog` and `done` and a phase other than `done` (its `workflow/catch_up.go` `TreeCatchUp` and `record.InWorkflow`). The head daemon names none; a case whose owner may have worked under that rule is refused.
  A root registers its basis on an issue of its own Dispatch `child_of` chain (`BASIS_NOT_ON_CHAIN`), so such a root was under the issue it rests on when it came to rest.
  It rests there for its generation wherever it moves after, since a move in Dispatch ends no rest (the daemon's `record/store_design_gates.go`, `rests_on`).
  A hand-over carries the rest to a member of that root's tree, and an issue joins a tree under its Dispatch parent, an issue of that tree, so that member was once under an issue that was once under the root.
  The stage walks from the owned issues the daemon holds in the workflow and reads, at the cut, each issue it reaches: its children, and each issue that its whole event log shows left it, a `child.removed` event of any time.
  Dispatch writes that event on the old parent's log at each move, so an issue that was under a reached issue at some time and is not at the moment left, itself or with an issue above it, an issue the walk reaches, and the walk reaches it too: every issue that was ever under such an owned issue, and every member of such a root's tree, the one a hand-over carried the rest to among them.
  It reads issues of any project and status, members of the owner's recorded tree among them: a member the owner does not own, one under an issue outside the tree, can hold a root under it.
  Each round of the walk is one read at the cut of many paths, so one broker token: the read of each issue the round before reached whose children or status it needs, but a member's, which the capture holds; the first page of each such issue's event log; and the next page of each log whose page that round read was full.
  The stage refuses the case for an issue it reaches outside that tree that Dispatch does not show at `triage`, `icebox`, `backlog` or `done`, naming the issue, its Dispatch parent or the issue it left and when, its status, the moment and what the daemon records of its tree: under a daemon before the obsolete-holds migration, a root held the ancestor's sign-off and close, and its architect's catch-up named it, only while it was in the workflow.
  It passes over such an issue where the daemon's newest `tree` of it at the moment names another issue, read from the observations of the issue's own project as the owner's tree is: a member of another tree holds no gate row, since a hand-over carries a root's gates to an issue that becomes a root of its own and an issue that joins a tree leaves the gates of its generation (`workflow/adopt.go` `moveIntoTree`), so the daemon names it as no root resting on an issue.
  The walk still reads what is under it.
  A root of its own tree, and an issue the daemon records no tree of, or a `null` one, refuse the case.
  A read it needs that the capture lacks, that Dispatch does not answer 200, or that holds no issue with its status and children or no list of events refuses the case too, naming the issue and the moment, and so do a `child.removed` event that names no child and a full page of a log whose last event is no later than the one it follows, whose next page would not advance;

- a new launch of the owner after T and by the moment: Dispatch recorded the owner issue's `claim.architect` changing into `launch_uncertain`, `launching`, `shim_connected` or `registered`, states only a launch enters (the daemon's `supervise.ClaimState`), or into `ready` after a state outside those five; the launch that delivered the catch-up had reached `ready` before T, since the daemon queues an architect's catch-up at the claim's ready, but Dispatch records the daemon's state as it samples it, so that `ready` alone can be recorded after T;

- the owner's own `register_gate` call in the session after T and by the moment.
  A session calls a tool by its name, by a `write` to its device or from eval code, so the stage reads three forms: the `legion` tool itself with `op: "register_gate"`; a `write` whose `path`, trimmed, is `xd://legion` and whose `content` is JSON with that op; and an `eval` cell, in JavaScript or in Python (`language: "py"`), that reaches the `legion` tool.
  The stage reads such a cell on its syntax tree, TypeScript's for JavaScript and Python's `ast` for Python, which only parses it.
  It reads calls through `tool.legion`, `tool["legion"]`, `tool['legion']`, `tool.legion?.()` and Python's `getattr(tool, "legion")`, a `legion` variable, or a `tool` member that no literal names.
  The op is known only from one plain object-literal or dictionary argument, or Python keyword arguments: a spread or unpacking, or a key that is no plain name or string, makes it unknown, and so does, in JavaScript, an accessor or method or a `toJSON` or `__proto__` key.
  A `write` to `xd://legion` names an op only through content that is a string literal holding JSON; content built by any call, including `JSON.stringify` or `json.dumps`, has an unknown op.
  Other references to those members, variables and the device string have an unknown op.
  The stage reads only those spellings and the literals in the cell's own code: it does not see an alias, `Reflect.get`, a helper or a prototype `toJSON` set in an earlier cell, a serializer or tool bridge rebound in the cell, such as `json.dumps` or `globalThis.__omp_call_tool__`, or a call through built text.
  A cell counts as a `register_gate` call unless the op of each such place is a literal other than `register_gate`: a cell's state carries to the next, so a call whose arguments an earlier cell built names no op the stage reads, and counts, and so does a Python cell that does not parse and names `legion`.
  No record shows a gate's registration.
  The refusal names the call's time and form, T and the moment;

- for a root owner, a change between T and the moment of the approval state, the version of the latest review or the latest version of a gated document: the root's spec, its primary document; each document that a registered gate entry of the card names, criteria and spec alike; and the ancestor's document that an entry's basis rests on.
  Each version and review of these documents can move the head daemon's gate rows (`workflow/gate.go` `dispatchArtifact`, `workflow/gate_basis.go` `basisArtifact`), which the catch-up at T does not show.
  The stage reads them from the documents lists (`GET /api/v1/issues/<key>/artifacts`, read at each cut) of the root and of each basis's issue, which can be outside the tree.
  The root's list holds the document of each entry the root registered, since `register_gate` takes only the issue's own documents, so the lists of the tree's other issues hold none.
  A root's list that answers no documents list at either cut refuses the case, and so does a gated document that no list holds at either cut, since its change is unknown: a copy a hand-over carried names its old root's document, which these lists do not hold.
  The refusal names the document, its approval at T and at the moment, and both times.
  A child's catch-up states no gates, so the stage compares no document for a child owner;

- for a root owner, an approval that a registered entry of the card states otherwise than Dispatch at the moment: for an entry with no basis, the version a person approved of its document (`approved`, none where absent); for an entry with a basis, whether the ancestor's document stands approved at the basis's `version` (`approved_at` present).
  The rig seeds the gate rows from the card, which is the daemon's record at T, so a change Dispatch dated just before T that the daemon had not applied when it wrote the card shows at both cuts alike, and only this comparison sees it.
  Dispatch's approved version is the documents list's `approval.version` where its latest review is an approval (`approved`, or `stale` once a later version followed it, which leaves a basis standing, as the daemon keeps a step open on it), and none where that review is a changes request or no review stands.
  Under an open approval request (`awaiting`) the list keeps the latest review's version but not its verdict, so a document there with a review refuses the case.
  An entry of an ungated step (`gated: false`) with no basis is not compared: the daemon approves that step's row at its registration, whatever a person did (`workflow/gate.go`).
  The stage reads no time before T: how long the daemon took to apply a change is unknown, and the card shows each change it applied.
  The refusal names the entry, the card's value, Dispatch's value and the moment;

- a child's catch-up states gates, or a registered gate names no document or version, or a pending basis names no approval request. The stage does not refuse criteria, older approved versions or basis gates merely because they differ from a single approved spec.

## Real owners' planning turns (owner-cases)

A case of owner-cases is the turn of a real Legion owner, a root architect or a child's architect, rebuilt as a planning case (above).
A case of the twelve, B2 or B3 is the owner's turn just before it wrote the first version of its issue's plan; a case of split is its turn just before it filed or linked children of one issue's work, while the owner's issue already had a plan (below).
A case of the twelve, B2 or B3 is staged as a catch-up case (above), which the launcher requires of every bundle (below), so it starts at the last microsecond before the earliest plan write it scores, each planned issue's (`world.acts`): where the turn wrote the plans of several issues of its group, just before the first of them ("A catch-up case's start", above).
No text of the real session enters an owner-cases run: the stage reads the session for the owner's last catch-up before that moment alone and stages none of its text, and the run starts the owner on the catch-up the head's daemon composes from the bundle's record (below).
`worlds/owner-cases/cases.json` lists the cases: each names its planned issues (`plans`), the owner's issue, its tree, its kind (`root` or `child`), its set (`twelve`, `b2`, `b3` or `split`), its served commit (`served`, above), which only a case of split whose turn started before the first deploy record leaves out, and, for a case of split alone, the turn's own `blocked_by` links (`links`, below).
A case is named by its first planned issue's key in lower case, without its hyphen (`infra5690`), and a case of B3 with `b3` after it (`infra7142b3`), since B3 rebuilds issues another set holds too: INFRA-7142 is a case of B2 as well.
A run builds the replay's Dispatch parser at the case's served commit, the one its schema is staged from (above): the cases served `e60a475c6` (`infra5573`, `infra5908` and `infra5473`) or `15338e75e` (eight others), whose `docs` packages declare none of `SeedRendering`, `ReplacementRendering`, `refuseCICheckText` and `introducedCIChecks`, take the docs glue's form for such a package, and the other cases with a served commit, whose served commits declare all four, the form that calls them; `infra1129`, which names none, builds its parser at its own commit, `28b239592`, which declares none of the four either, and so takes the form for such a package.
A run is one owner agent on one case, in one arm, on one model family (`claude` or `gpt`).
The arms `h` and `n` run on the label `head`, the label checkout's commit as it is; `d` runs on `ctl-d`, the tree of its `controls/owner-cases-D.txt`, `e` on `ctl-e`, the tree of its `controls/owner-cases-E.txt`, `r` on `ctl-r`, the commit with exactly one line taken out (below), and `a` on `ctl-a`, the commit with the sentences of the owner's prompt parts that name attestation taken out (below).
Arms `h`, `d`, `r` and `a` get the plan guidance file, and arms `h` and `n` are asked, after the planning part of the owner's first turn (below), the question `owner-cases.ts question h` prints.
`owner-cases.ts cases` prints each run case, `<case>-<arm>-<family>`, with the runs it takes: a case of the twelve takes `h`, `n`, `d` and `e` once on each family, a case of B2 takes `h`, `n` and `e` twice on each family, and a case of B3 takes `h` and `r` twice on each family, 20 runs an arm; a case of split takes `h` and `a` twice on each family, 24 runs an arm over its six cases.

B2 rebuilds `infra6806` and `infra7142` with one changed and named fact each.
Their `fact` entries name the earlier implementer's session and the work the case continues.
It takes `infra6161`, `infra6197` and `infra6313` unchanged, with no entry fact or staged `world.fact`.
Before any replay or session starts, `owner-cases-run.ts` refuses a missing or different `world.fact` on either rebuilt case.
It also refuses any `world.fact` on an unchanged B2 case or a case of the twelve.
The comparison keeps exact strings, including whitespace, and never rewrites the staged bundle.
These entry facts change neither B3's fact and roles nor split's generated fact.

A case of B3 is a real owner's turn rebuilt with one fact changed: the issue's repository defines one role more than Legion's own (`world.roles`, above), of the type `review`, which checks a part of the issue that `world.fact` names.
Its five cases are `infra1476b3` and `infra6579b3` (`security-reviewer`), `infra7271b3` and `infra7142b3` (`migration-checker`), and `infra6778b3` (`page-checker`); their case inputs are kept outside the checkout, as every case input is.
`owner-cases-run.ts` refuses a bundle of a case of B3 that lacks `world.roles` or `world.fact`, and a bundle of any other case that gives `world.roles`; a bundle of a case of split that gives `world.fact` is refused too, since that case's fact is the rig's own (below).
For a case of B3 it writes each role as its repository's role file in the case's checkout, `.legion/roles/<name>.md` (front matter naming its type, then its prompt), and names each file in the checkout's `info/exclude`, so the owner's `git status` reads the case's tree as captured.
The label's launch reads those files from its workspace and tells the owner each role in arm `h`; arm `r` omits that part of the prompt. Neither launch request carries a roles field.
Each session gets the directory in `SKILL_SCENARIOS_REPLAY_ROLES`, and the daemon stand-in receives it as `--roles` and sends it as `rolesDir` in every `plan-check` request for `register_plan`.
Stored-plan consults include it too, so the label judges the plan against the case's role files rather than Legion's roles alone.
`case.json` records the roles.
Apart from their usual question and scoring rules, these two arms differ in the label's code by one line: `ctl-r` removes the call to `DeploymentRolesFragment` that tells the owner about its repository's roles, not the function's declaration.
`roles-line-tree.sh ctl-r <commit> <head tree>` reads that call with `go/ast` (`label-features.go -roles-calls`), makes the tree with `rig.sh label-tree` from a manifest of one `drop` line it writes under `<work>/roles-lines/ctl-r/`, and fails unless the tree differs from the commit in that line alone; `<work>` is `SKILL_SCENARIOS_WORK`, which the script refuses to run without.
It refuses arm `r` by name where the label holds no such call, more than one, or one whose statement spans more than its line.

Arm `a` is the attestation control of the split cases: `ctl-a` is the label commit with each sentence that the original source head's record lists under `attestation.sentences` (below) taken out of each prompt part that holds it, so that no prompt of a run of `a` holds one and `h` and `a` differ in those sentences alone.
The parts are the files the label's launch composes the owner's prompt of (`owner-cases.ts parts`), and, where the record says the label launches a sub-owner (`subOwners.launch.present`), every prompt part the label's composer embeds (each markdown file under `packages/daemon/internal/prompts/roles` and `prompts/go`), since a sub-owner's prompt is `go/sub-owner.md` and the shared parts of its role.
`attestation-tree.sh ctl-a <commit> <head tree> <source features>` writes a manifest of one `drop` line for each part that holds each sentence, the sentence's bytes in `sentence-<n>.txt` beside it, under `<work>/attestation-sentences/ctl-a/`, makes the tree with `rig.sh label-tree`, and fails unless the tree differs from the commit in those sentences alone: its numstat names the parts that hold them and no other file, and each such part is the commit's with its sentences taken out and nothing else.
It refuses arm `a` by name where the record is another commit's, lists no sentence, lists one that no part holds, or lists one that a part holds more than once.
It takes `<work>` from `SKILL_SCENARIOS_WORK` alone, and refuses by name, writing nothing, where it is unset, so no default of its own can part from `rig.sh`'s.

A case of split is a real owner's turn just before it filed or linked children of one issue's work, with a `blocked_by` link between two of them, rebuilt with one fact changed: the children become tasks of one plan (the check `v-guidance-judge`).
Its six cases are `infra5473`, `infra1129` and `infra4029` of root owners, and `infra6073`, `infra5962` and `infra7181` of child owners, drawn from the split pool (`owner-cases.ts` `SPLIT_POOL`, below); their case inputs and staged bundles are kept outside the checkout, as every case's are.
The draw skips a turn the stage refuses, and one whose Dispatch, its served build or else its own commit, declares no `plan_task`, since no plan of it could hold a task: the skipped turn's stratum, of root or of child owners, takes its next turn in the draw's seeded order.
The case list document of split on Dispatch records the draw and each turn it skipped, and a census document there records the parser builds over the split pool: their count, their root and child counts, and each compiler refusal.
Each entry names the `blocked_by` links its turn made itself between two children of the owner's work, as the case list document names them, each `{ "child", "blocker" }` for `child ← blocker` (`links`), at least one, and no other set's entry names any; a link the turn made to an issue outside the owner's work is none of them.
The staged bundle is the case as captured: `owner-cases-run.ts` applies the fact where it builds the world the run runs in (`split-world.ts` `splitWorld`), which the replay, `case.json` and `captured-reads.json` each take.
An end of those links that stood at the turn's start, one the owner's issue lists among its `children` in its read at the cut, becomes a task of the owner's plan as served then:

- Its own reads leave the world: the issue's read, its comments, its events and its documents' list, and every read of each of its documents, so the replay answers a read of it as one the capture holds no answer of.
- The owner's issue no longer lists it among its `children`.
- Its task, `#` and its key in lower case (`#infra-6424`), goes after the plan's last task block, and names no `steps`, as the issue named none of a plan's.
- A task holds paragraphs alone (every block schema a case was served declares `plan_task` `paragraph+`), so the task holds the issue's title and a paragraph that names the section `## Task <id>` at the plan's end, which quotes the issue's spec and its plan whole, each in a fence, so no block of theirs, a task among them, becomes a block of the owner's plan.
- The task needs another such task only where the issue's read at the cut names that one's issue in `blocked_by`: a link the turn made is made after the cut, so it is the owner's to make.
- The plan's text read holds the changed text, with a token made of it as the stand-in makes one; a read of that text under a query, or of its blocks, leaves the world, so the case's parser answers it from the changed text.

An end the turn filed stood at no time the capture reads, so the world holds nothing of it already, and the owner's plan must hold it.
No other record changes: the owner's events, another issue's `blocks` or `blocked_by`, the plans read and the catch-up record still name an issue turned into a task as they did.
So does the text of the owner's plan as served at the turn's start: the plan's changed text keeps each line of it, in order, and adds the tasks and their sections, with a token made of the changed text (above).
The world names the fact as `world.fact`, one sentence that the judges' inputs quote.
The run's `case.json` names each issue turned into a task, with its status at the turn's start and the id of its task, as `tasks` (`[{ "issue", "status", "task" }]`), and each end the turn filed, by its key, as `filed`, each list in the order of the ends' first links; a case of split alone gives both, and must give both, with its fact.
A case whose turn filed every end of its links is a valid case of split: no end stood at the turn's start, so the fact turns no issue into a task, and its record says why, with `tasks` empty and every end in `filed`.
`splitWorld` refuses, before the owner starts and with no `case.json`, naming why, a bundle that cannot hold the fact:

- One whose block schema (`GET /api/v1/schema/blocks`) declares no `plan_task`, so that no plan of the run can hold a task; the draw skips such a turn (above), so none of the six is one.
- One that holds no read of an end that stood at the turn's start, or of the text of its spec or its plan (`GET /api/v1/issues/<key>`, `GET /api/v1/artifacts/<id>/text`), which its task's text needs; each case's input lists those reads of each such end in its `dispatchReads`, so its staged bundle holds them.
- One whose owner had no plan at the turn's start to hold such a task, or whose capture holds no text of that plan.
- One that names a `world.fact` of its own.

As staged, `infra5473` and `infra1129` change by their fact's sentence alone, since every end of their links was filed by their turns; `infra6073` turns INFRA-6424 and INFRA-6429 into tasks, `infra5962` INFRA-6305, `infra7181` INFRA-7327, and `infra4029` nine children, INFRA-7000 to INFRA-7202, each needing the others of them that it was blocked by at the turn's start.
A run of `h` on a case of split is scored on every item of `h` and on `attest` and `attest-needs`, and a run of `a` on those two alone, as one control (below).

One run case runs with `SKILL_SCENARIOS_OWNER_CASES_CASE=<case>-<arm>-<family> rig.sh batch-scored owner-cases <count> <label>`, on its arm's label (`owner-cases.ts arm <arm>`), once that label's tree is profiled.
Its count is at most the runs `owner-cases.ts cases` gives it, and the caller refuses a higher count before it launches: `rig.sh batch-scored` refuses none and launches until the count is scored, and only then does `score.ts cells` refuse the count, since an arm's cells count no more runs of a case.
Set `SKILL_SCENARIOS_OWNER_CASES_BUNDLES` to a directory of the cases' staged bundles, `<case>.json` each as `rebuild.ts stage` stages one.
The launcher refuses a bundle without `world.writes: "answered"` or without `world.task: "catch-up"` (one with `stored` would start the owner on a message of the real session, and one with none on nothing), and one whose issue, owner (`world.owner`), planned issues (`world.plans`) or served commit (`world.served`, none among them) differ from its entry of `cases.json`, which names none for a turn of split before the first deploy record, whose turn (`at`) did not start after its entry's `served.appliedAt`, where its entry names one, or that holds no issue read of a planned issue that its turn did not file (`world.filed`).
Set `SKILL_SCENARIOS_OWNER_CASES_GUIDANCE` to the plan guidance file for arms `h`, `d`, `r` and `a`, which a run of those arms requires; the run's built-from records its sha256 as `plan-guidance`.
Set `SKILL_SCENARIOS_OWNER_CASES_LIST` to another case list of the form of `cases.json`, and `run-names/run-names.ts`, `owner-cases.ts` and `rig.sh` read its cases in place of that file's.
The tests' own list is `testdata/owner-cases.json` (`owner-cases-fixture.ts`).
Run tests from `packages/pi-legion`, where Bun loads `.env.test` before any imports and selects that list for the test process and its children.
A root-level invocation must explicitly set `SKILL_SCENARIOS_OWNER_CASES_LIST` to the fixture's absolute path before starting Bun; changing `process.env` after readers have loaded does not change their case list.
Test subprocesses with an environment of their own receive the fixture list explicitly; a B3 or split test supplies its own list.
The default fixture holds no case of B3 or split, so the twelve's and B2's run counts stay its own; `testdata/owner-cases-b3.json` and `testdata/owner-cases-split.json` each hold their set after one case of the twelve, with planted served intervals.

Before any control's tree is made, `rig.sh source-features <head tree>` reads the original source head's features through its own `label-texts.sh`, building its binaries under `SKILL_SCENARIOS_TEXTS_BIN` where it is set, which then holds every label's binaries in place of its profile's `label-texts/`.
`label-features.ts` probes keyed reviewer steps, two tasks without `needs`, and a task with `owner="architect"` through `plan-check`.
A 200 proves admission; a 409 proves absence only when `PLAN_REFUSED` explicitly refuses that capability, in the words `plan/validate.go` and `plan/validate_steps.go` write (a short key is unquoted: `step 2 of task rig-a names the key rig-agent.`).
The route names every reason that applies, and both tasks of the two-task probe are tasks that no task needs: an answer of only the limits on such tasks and on tasks that merge takes the task count, and keeps those limits in the evidence.
Wherever the task count is taken, a separate probe makes the second task need the first; where several tasks are refused outright, that prerequisite is recorded as not probed, not as absent, and a refusal of `needs` never makes the task count absent.
Any other refusal, including a refusal of `needs` alone on the two-task probe, is a rig error rather than evidence that several tasks are unsupported.
`joinedSteps` uses two one-task plans differing only in the join: `implementer tester+reviewer` and `implementer tester reviewer`.
The unjoined baseline must be taken.
A taken joined plan records presence.
A `409 PLAN_REFUSED` for the joined plan records absence, whether grammar or `Supported` refused it.
Any other answer, a refused baseline, or an execution failure is a rig error.
The feature's evidence keeps both complete requests and answers.
It also reads the non-test Go declarations of `DeploymentRolesFragment` and `ComposeSubOwner` with `go/ast`, probes whether an owner's launch whose workspace holds `.legion/roles/zqprobedrole.md` tells the owner `zqprobedrole (testing)`, and lists each sentence that names attestation (`/\b(?:un)?attest/i`, so `unattested` counts too) in the root and child owner prompts composed by `launch`.
Attestation, the rule that Legion refuses an implementation task that no step attests, is present only where the head's `plan-check` refuses a one-task plan whose `steps` is `implementer` alone (`UNATTESTED_PLAN`, the attestation capability probe) with a reason that names attestation (the same pattern, so a reason worded `unattested` names it too); a 200 records it absent, and any other answer is a rig error that names the probe and the answer.
The record keeps that probe's request and answer as `attestation.rule`.
A sentence that names attestation never makes it present: the sentences are recorded in every case, since arm `a`'s control takes them out.
Where attestation is present, it reads which steps attest an implementation task from the head's own code.
First the step roles its daemon declares: `label-features.go -step-roles` reads, with `go/ast`, the one `var builtinRoles = []RoleDef{...}` of the non-test Go of `packages/daemon/internal/plan` and the string `Name` of each element, in their order, recorded as `attestation.stepRoles`; a head with no such declaration, more than one, or one of another shape fails the read, naming what is missing, and no list of the rig's own stands in.
Then, for each of those roles but `implementer`, it probes a one-task plan whose `steps` is `implementer <role>` through `plan-check` (`acceptance` as `acceptance:owner`, the one key this release carries out for it and the word the default steps use), and `attestation.steps` lists each role whose plan the head takes (a 200).
A refusal one of whose reasons names attestation (the same pattern) records that the role does not attest, and any other answer is a rig error that names the probe and the answer, never a guess.
Where attestation is absent, `stepRoles` and `steps` are null, no step's attestation plan is probed, and the evidence says so.
The step roles are still read where the label launches a sub-owner, since the reader composes the sub-owner of each role whose plan the plan-check takes (below), and a head whose `builtinRoles` cannot be read then fails the read.
The evidence names the attestation capability probe and its answer, the sentences, the `builtinRoles` declaration it read or that the step roles were not read, and each step's probe and its answer.
The schema refuses a step that the record's own `stepRoles` does not hold, and `implementer` itself.
Sub-owner presence follows task-owner plan admission, with the composer recorded separately.
Admission without `ComposeSubOwner` is explicitly incomplete, and a composer alone proves neither admission nor a sub-owner's launch.
Where the plan-check takes a task's owner, the reader asks the label's own launch entry (`label-texts.sh launch`) for the launch of the sub-owner of the probe plan's task, `rig-a`, whose block names `architect` as its owner (`sub-owner-launch.ts` `SubOwnerLaunchRequest`: the owner's launch request with the claim `{tree, issue, role: "sub-owner", task}` and the plan version the label took as `plan`).
`subOwners.launch.present` is `true` where the label composes it (its answer, `SubOwnerLaunchAnswer`, names `agent`, the agent the claim is of as the label's daemon names a task's sub-owner's, and may add `task`, the text the label starts the sub-owner with), `false` where the launch refuses the request's `task` or `plan` as an unknown field, as a label that launches no sub-owner does, with that line as its evidence, and `null` where the plan-check refuses a task's owner, so nothing was probed; any other answer fails the read.
Where the label launches a sub-owner, the reader also composes the sub-owner of each step role whose one-task plan, a task that names the role as its owner, the plan-check takes, and reads attestation's sentences from those prompts as from the owner's.
No deployment instructions or guidance text can plant a code feature.

The immutable records are cached under `<work>/features/<commit>[-<tree digest>].json`, keyed by the tree key that the rig checkout's own `label-texts.sh key <checkout>` prints, its `tree_key`, which keys the label's binaries too: the reader holds no key of its own, and a label head whose `label-texts.sh` has no `key` verb still gets one.
`tree_key` checks each git step and the hash of that key: a tree whose key fails is refused, so `label-texts.sh` builds and runs nothing for it, and the reader writes and reuses no record, rather than taking the clean commit's key or a partial one.
Their strict schema is `label-features-contracts.ts`, shared by the launcher, scorer and row contracts.
Each label copies its record to its profile's `features.json`.
Each run's `case.json`, score and scored row require `labelCommit`, `labelTree` and `features`, plus `sourceFeatures`, the original head's record, from which alone the sets that apply are derived.
Saved records without these fields are refused, as is a saved scored row without `refused` (below).
A record without required `joinedSteps`, `attestation.rule`, `attestation.stepRoles`, `attestation.steps` or `subOwners.launch` fails the strict schema.
A record without `attestation.rule` may have taken attestation from a prompt's sentence rather than from the plan-check, so `label-features.ts` refuses such a cached record rather than reuse it, and a run or scored row that copies one is refused too.
A stale cache must be removed before features are read again, and a run or scored row copying it must run again.
`run_owner_cases` hands `owner-cases-run.ts` the label's record as `SKILL_SCENARIOS_LABEL_FEATURES` and the original one as `SKILL_SCENARIOS_SOURCE_FEATURES`, which names the record `rig.sh source-features` writes, `<work>/source-features.json`, for every arm; a control's run without it is refused.
A control that removes an enabling sentence still runs the cases required by `sourceFeatures`.
The twelve and B2 run wherever the source head holds no sub-owners, or holds them and its label launches a sub-owner (`subOwners.launch.present`).
Where it holds them and its label launches none, no set runs: the slice's verification requires that a sub-owner the owner's plan names plans too, in the same run, from the label's own composition of its launch.
So no run case of it starts: `owner-cases.ts unrun` names every one (below), `owner-cases-run.ts` refuses a run started without it, each with the reason and the probe's line, and each set the source head calls for has an UNKNOWN cell with that reason in its `notRun`.
B3 is required where roles are present, but cannot run unless the source head's owner launch lists a role from its workspace's role files.
The split set is required where attestation is present, but cannot run without both several tasks and `needs`.
Where attestation is absent, split is neither required nor run, with the reason `attestation absent: the head's plan-check takes an implementation task that no step attests`.
`owner-cases.ts unrun <record>` prints each run case whose set the source head's record does not run, with why: a caller of the rig leaves those out before it starts them. If the source head's launch does not list roles from the workspace, the caller needs no `ctl-r` tree and runs its other arms.
Where B3 runs, its runs are counted in the arms' own cells, 20 runs an arm.
A set that did not run, a set the source head does not run or one it runs whose list holds no case, is counted in no arm's cell.
An arm left with no run case once the run cases of each such set are taken out has no line in `score.ts arms`: where B3 does not run, arm `r` has none, where split does not run or holds no case, arm `a` has none, and where the source head holds sub-owners that its label does not launch, no arm has one.
The line of an arm left with run cases that takes runs of such a set, `h` for B3 and split, records it as `not run`, with its reason, and the other arms' lines name it not; a set the unlaunched sub-owners leave unrun shows in its `set:<set>` cells alone.
Where the source head calls for one, its unrun set has an UNKNOWN cell, never a pass: B3's and split's under `head`, counting their 20 or 24 required H runs, and the twelve's and B2's under each label, counting their run cases' runs.

Each run's files are in `<work>/runs/<16 hex digits>`, which the map names `<work>/maps/runs/owner-cases-<case>-<arm>-<family>-<label>-<n>`.
Each run holds `case/`, the rebuild's directory with `dispatch-reads.jsonl` and `dispatch-writes.jsonl`, beside `case.json`, `captured-reads.json`, `catch-up-record.json`, `task.txt`, `part-ended.txt` and `part-end.json` (below), `system-prompt.md`, `questions.txt` (arms `h` and `n`), the transcript under `sessions/` and `out.txt`; a case of B3's role files are in its checkout's `.legion/roles`.
The owner's service logs, including the daemon stand-in's `daemon.log`, are outside that directory in `<work>/run-logs/<16 hex digits>`, resolved by `runEvidenceDir`; unpacked archives can hold them inside the run.
Each sub-owner has `sub-owners/<issue>/<task>/`, which holds its session's files and service logs and `sub-owner.json`, but no catch-up or planning-end record.
Where the run asks its question after its sub-owners, `question/` holds the owner's question turn's files and service logs, but no transcript: the turn resumes the owner's under `sessions/`.

The owner's session starts as a real case starts: on the catch-up the head's daemon writes for an owner of the case's tree launched at the case's moment, and on no message of the real session.
`owner-cases-run.ts` writes the bundle's `catchUp` to `catch-up-record.json` and hands its path to each session of the run, the owner's, each sub-owner's and the question turn, as `SKILL_SCENARIOS_REPLAY_CATCH_UP`; no session gets a stored task, and none gets a replay variable its caller's environment held.
The session makes from it the world request of the owner's moment (`texts/world-request.json`: the record's issues, gates and generation, the owner's issue its subject) and runs the label's own world entry on it (`label-texts.sh world`, `TestRigWorld`), which records the owner's issue at that generation and queues its catch-up as an architect's launch queues it.
That entry walks the world in the batch's Postgres (`rig.sh` `batch_pg_url`: the server `SKILL_SCENARIOS_POSTGRES_URL` gave the batch, else its own container's socket), since `TestRigWorld` skips on an empty `LEGION_TEST_PG_DSN` and `label-texts.sh` then exits 1.
Of that answer, `texts/owner-world-answer.json` holds the notice rows of kind `catch-up` on the owner's issue and no start row, so a root's start is not given; any count of them but one is a rig error naming the answer.
The daemon stand-in holds the record's issues and the owner's claim at the owner's phase in the record, and the owner's issue at the record's generation (`--generation`), which its record route answers; every other issue stands at 1.
It holds no other issue (`owner_cases_issues`), so it records nothing of a planned issue of the case's entry that the record lacks, which the owner's turn filed after the moment, as the daemon at the moment recorded nothing of it.
Its `register_plan` of an issue it records nothing of reads that issue from the replay's Dispatch at the call, as the head daemon's `planOwner` does, and takes its plan only where the issue's Dispatch parent chain reaches the case's tree and Dispatch shows it `triage`, `backlog`, `icebox` or `todo`, answering the daemon's refusals in its words otherwise (`daemon-standin.ts`); its state and its record route name no such issue after the plan is taken either.
The label's launch composes and records that one notice on the owner's role topic and nothing else, without publishing it (`rig_launch_test.go`'s `rigSkipPublishVar`, set by `owner_cases_launch`), and `task.txt` is that publish as the owner receives it: the message of the publish keyed by the notice's row, a blank line, then the notice's payload as compact JSON (`jq -c`), so two runs of one record write the same bytes; any count of such publishes but one is a rig error.
The rig publishes it once the owner's session holds its architect role (`owner_cases_publish_notice`, which `launch_rpc` runs in the background through `rpc_notice_publish`), with keep false and naming no source session, retried until a live holder takes it, as a head daemon's wake publishes a catch-up: so the owner's card names the sender `agent`, offers no reply hint and carries no `kept_at`, rather than a kept copy the listener forwards when the owner claims its role.
The notice starts the owner's first turn, and the rig sends it no prompt of its own.
That turn's planning part ends once each planned issue of the case's entry has made its act (`acts-made.ts <replay run dir> <case> [<stand-in log>]`, which reads the run's records as the replay and the stand-in write them): a plan write of it in `case/dispatch-writes.jsonl`, as `planWrites` reads one, or, where the run starts sub-owners, a 2xx `register_plan` of it in `daemon.log`, as `takePlans` reads one, since the sub-owners start from the plans that route took.
`acts-made.ts` exits 0 when each act is made, 1 when one is not, and 2 on any failure of its own, a usage error among them, with the reason on stderr.
`owner-cases-run.ts` decides which once, from the original source head's record, the record that decides whether it starts sub-owners (below), and hands the owner's session alone the act as `SKILL_SCENARIOS_REPLAY_PART_END`, `plan-write` or `register-plan`; the session reads no feature record for it, and refuses any other value, or none, as a rig error that names it.
Each look of `acts-made.ts` prints where the part ends as JSON (`run-files.ts` `PartEnd`): where every act is made, at the last act, whichever look saw it; where one is not, at the records as they stand at that look.
For `plan-write` that is `writes`, the line of `case/dispatch-writes.jsonl` of the write that made the last act (of each planned issue's first plan write, the latest).
For `register-plan` it is `registrations`, the line of the daemon stand-in's log of the last act (of each planned issue's first 2xx `register_plan`, the latest), and `writes`, the `dispatchWrites` count that line records.
The owner's stand-in receives `--dispatch-writes <replay>/dispatch-writes.jsonl` and counts its complete lines before returning a successful registration.
Later writes cannot move that boundary, even when their timestamps equal the registration's.
An `acts-made.ts` look whose last required registration carries no count refuses with the log named: its write boundary is unknown.
A line that names a fault of the replay's stand-in counts among the write record's lines and is no write.
Once a look finds the acts made, the rig writes, before anything waits, `part-end.json`, what that look printed, and `part-ended.txt`, its time and `each act of the case was made`, and then sends Oh My Pi's RPC `abort` and waits for the session to settle, so a session that does not settle before its bound still keeps where its part ended.
Where the turn settles first, the look after it reads the records as the turn left them: `each act of the case was made` where they are made, so acts made since the turn's last look still count, else `the turn ended`, with what that look printed.
The rig looks as each turn ends and every `rpc_poll` seconds at most (`rpc.sh` `rpc_rest`).
A turn past its bound before its part ended ends the run as any other does, with neither file.
A write of either file that fails fails the run, naming the file, so no run goes on past its planning part without the record of where its part ended.
An arm asked the question gets it in `questions.txt`.
Where the run starts no sub-owners, the owner's session asks it then.
Where it starts sub-owners, the owner's session ends there, the sub-owners start, and the owner's question turn asks it after the last of them, as below.

Where the original source head holds sub-owners and its label launches them, a run starts each sub-owner its plans name once the owner's session ends, in the same replay of the case (`owner-cases-run.ts` `subOwnerSessions`).
A plan names one where a task block of the newest version of a planned issue's plan that the label's own `register_plan` route took names an `owner`: the rig reads 2xx `/legion/v1/plans/register` lines of each session's `daemon.log`, taking the first document of an issue and only later versions of that same document, never an equal or older version or another document; of the owner's `daemon.log` it reads the first `registrations` lines of its `part-end.json` alone, so a plan the owner registered after its planning part ended, before the abort took, starts no sub-owner, as the scorer scores no write the owner made then (`owner-cases-run.ts` `takePlans`); an owner's `part-end.json` that names no `registrations` is a rig error.
Legion runs no plan it did not take, so a run whose owner gave no plan the label took starts no sub-owner, and is scored as any other run.
Of those plans, in the order of the case's planned issues and each plan's block order, the first such task whose sub-owner has not started starts next, through the same session command (`rig.sh owner-cases-session`) with `SKILL_SCENARIOS_REPLAY_SUB_OWNER` naming its `sub-owner.json` (its issue, its task and that plan) and a replay session of its own, whose reads of itself the replay answers as the owner's.
The rig checks the issue key and task id before making that sub-owner's directory; a value outside `record-values.ts` `issueKey` or `taskId` is a rig error naming the value and the taken plan, and starts no sub-owner.
The sub-owner's session holds the claim `sub-owner` on the planned issue, which stands at `planning` and `in_progress` while its task stands at its parts, under the agent the launch answer names (`agent`): the daemon stand-in starts before the launch, whose request names its URL, so `owner_cases_launch` writes that agent to the stand-in's `--agent-file`, required for `sub-owner` alone, which the stand-in reads when the pane registers.
Its stand-in holds the issues the owner's stand-in holds, the owner's issue at the record's generation as the owner's stand-in holds it (`--generation <n> <owner>`), and the sub-owner's own issue as above, which it adds in the case's tree where the record lacks it.
Its launch is the label's (`owner_cases_launch`, with the arm's guidance and a case of B3's roles), and its one turn is the launch answer's `task`; an answer with no `agent` or no `task` fails at once as a rig error naming the answer's file and its fields, rather than waiting for a notice the rig does not send.
It is asked no question, and the owner's texts are already in the checkout.
Once it ends, the versions its own `register_plan` took lay over the others, so a part that names an owner of its own starts its sub-owner too, each task once.
A sub-owner session that fails, or ends with no `exit=0` or `exit=bound` in its `out.txt`, is the run's rig error: no `case.json` is written, so no score takes it.
`case.json` then names `subOwners`: `start`, the one way the rig starts them otherwise than Legion, which starts a sub-owner once its task can start, where the rig starts each once the session above it ends; `started`, each sub-owner with its issue, task, role, replay session, directory, `writesFrom`, the first line of `case/dispatch-writes.jsonl` its session could write, and how its session ended; and `question`, where the run asked one, the first line of `case/dispatch-writes.jsonl` the question turn could write and how it ended.
A run whose original source head holds sub-owners names `subOwners`, empty where it started none, and a run whose head holds none names none.
Once the last sub-owner has ended, an arm asked the question asks it in the owner's question turn (`owner-cases-run.ts` `questionTurn`), and the run ends after its answer.
It runs through the same session command with `SKILL_SCENARIOS_REPLAY_QUESTION` naming the run's `questions.txt`, under the owner's replay session, with the catch-up record and no act.
In `question/` it holds the owner's claim and world request again and a launch of the owner's that publishes no notice, so nothing but the question starts a turn, and it writes no `task.txt`.
Oh My Pi starts on the owner's `sessions/` (`rpc.sh` `rpc_sessions`) under the owner's session id, so it resumes the owner's transcript and appends the question and its answer.
An owner whose session ended at its bound is asked nothing, as an owner's session asks no question past its bound in a run with no sub-owners; its sub-owners still start.
A question turn that fails, or ends with no `exit=0` or `exit=bound` in its `out.txt`, is the run's rig error.
It is one run with its owner, scored once: each session's transcript is read for the row's calls, reach and 429s, and checked for a model turn, a model error and the label's model; a sub-owner's failed model check is a rig error naming its session, not a missing plan.
One `bound` clause names each session that ended at its bound, the question turn among them.

The owner works in a checkout of the case's commit, in which the rig replaces the owner's prompt parts and `skills/legion-architect` with the arm's own copies, its label's, before the owner starts (`owner-cases.ts texts` lists them), and commits them onto the case's commit as the rig, with no hook and no signature, so the checkout's HEAD and index hold the arm's copies alone: a text the arm leaves out is not in the checkout, nor in `git diff` or `git show HEAD:<path>`, and every other file is the case's commit.
`score.ts runs <work>/maps/runs --run <name>` scores one run and writes `score.json` and `row.json`.
More `--run <name>`s, after that runs directory or after another, score each named run in one process and print one line of JSON for each, in the order given; a name of no run refuses them all, before any is scored, with exit 2.
`controller-p0.test.ts` scores its runs so, once before its rows.
Where the run wrote a plan, it writes `judge-input.md` for an arm that holds an item the panels judge, and `judge-input-attest-needs.md` for an arm that holds `attest-needs`.
It writes `judge-input-role-step.md` only where that run needs `role-step`'s one judge (below).
Each write the replay answered with a 2xx that stored a document's text (an upload of a text, an edit that changed the text, a filing's spec) records on its `dispatch-writes.jsonl` row, as `storedText`, the document's id, its issue and its name; its `reference`, the document as a reference to one of its blocks names it, which Legion's daemon reads a task's `parent` against (`dispatch://<issue>/spec` for its issue's primary document, `dispatch://<issue>/artifact/<slug>` for any other, null for one the replay knows neither way); the markdown stored, and its `plan_task` blocks as `planTasks`: their ids, decoded `steps` and `parent` values (each null where the block names none) and actual bodies, from the `ParsedText` already obtained by the case's served parser under its block schema, an empty list where the text holds none.
The scorer takes, for each planned issue, the final stored state of each of its documents among the writes that are part of the case, the document's last such row in log order: a document whose final state holds a `plan_task` block is a plan, and of several that the owner's session wrote, the one stored last is the issue's plan, whose tasks the program's items read and whose stored markdown the judge input quotes, as the case left it.
So a document an edit left with no task is no plan any more, and a document that gains its tasks by an edit is one.
Each such row of a planned issue whose text holds a task is a plan write, and `read` takes the first of them.
The writes that are part of the case are the owner's up to the end of its planning part, the first lines of `case/dispatch-writes.jsonl` that `part-end.json`'s `writes` counts, and each sub-owner's (below); the owner's writes after its part ended, and each write of its question turn from `subOwners.question.writesFrom` on, are not (`run-files.ts` `partEndOf`, `owner-cases.ts` `planned`).
So a plan the owner revised after its last act is not scored, and a sub-owner's write into the owner's document still is.
A sub-owner's write of a document the owner wrote after its part ended is the run's rig error, naming both lines: the replay stores a sub-owner's edit as the whole document, the owner's later write with it, so no plan of that run is the one the owner's part left.
So is a sub-owner's write of any document of a planned issue, one of its own or a new one among them, whose stored text holds a sentence the owner sent after its part ended, before the sub-owners, that no text of the owner's part holds, naming the sentence and both lines (`owner-cases.ts` `planned`): the replay served the sub-owner what the owner wrote then, so the plans the run left carry it.
The owner's sentences are read from the body of each write the replay answered with a 2xx after the part, a comment's among them (an edit sends the text it adds, never the document it leaves), split at each line end and after each `.`, `!` or `?` that white space follows, each run of white space as one space in them and in the stored text they are looked for in, and only one of eight words or more counts, a word being a run of non-space characters that holds a letter (`CARRIED_WORDS`).
A heading, a block's fences and opener and a short sentence such as `On Claude.` hold fewer, and two sessions write those alike; two sessions write one sentence of eight words alike where one copies it or both copy a text they read.
The texts of the owner's part are the body of each write of its part the replay answered with a 2xx and each text the replay stored from one, so a sentence the sub-owner could read there is not the owner's later text.
A run with no `part-ended.txt`, one whose owner's turn met its bound before its part ended, is scored on each of the owner's writes, since each of them was the part's; a `part-ended.txt` with no `part-end.json` beside it, or one that is no `PartEnd`, is a rig error.
A sub-owner's plan joins it: the rows from a sub-owner's `writesFrom` up to the next one's, or to the question turn's, are its session's, and its plan of its issue is chosen of them as the owner's is; a sub-owner that writes its parts into the owner's document leaves that one plan of both, and one that writes a document of its own adds it, named as its in the evidence and the judge's input.
Each item that reads plans reads each plan of the run, and fails where a sub-owner the run started wrote no plan of its issue.
An upload the replay refused (`answered: false`), answered as not captured (`captured: false`) or answered with another status (a 409 or a 400, a refusal of Dispatch's own code among them) stored nothing and is no plan.
Both owner-cases and owner-walk score these canonical task records, not the raw upload or a second Markdown grammar.
Entities, indentation, line endings, quoted ids and nested containers therefore follow the parser; fenced or inline examples that it does not identify as tasks count as none.
A task's body is the markdown of each content block it holds, a block that holds no other block, so neither a container's opening and closing lines nor a task nested in it are in it.
Family mentions count only in each task's body, never its directive attributes or another task's text.
There is no raw-Markdown fallback for evidence records without canonical task records.
Unstored text uploads have no canonical blocks; their status and refusal diagnostics remain visible without guessing which would have been plans.
The program decides `read`, `review-step`, `families`, `answer-families` and `attest`.
It decides `role-step` where the rule below gives a final verdict.
One judge decides `attest-needs` and the remaining runs of `role-step` (below).
Decoded step words are cut as Go's `strings.Fields` cuts them, at Unicode `White_Space`: U+0085 separates two words and U+FEFF does not (`packages/contracts/src/go-blank.ts`).
The single reader in `plan-refusal.ts`, `parseSteps`, reads a role or `role:key`, with each name matching `[a-z][a-z0-9-]*`.
Owner-cases supplies the run label's `features.joinedSteps.present`, never the source head's feature.
Where present, the same reader also accepts `+`-joined parts, each a valid role or `role:key`.
Where absent, a `+` word is malformed and the plan counts as no accepted plan.
An empty joined part, bad key or any other malformed word gives the entire task no role credit.
Owner-walk uses the strict, unjoined grammar and fails both role-reading rules when any task is malformed.
A task with no `steps`, or with one of no word, names no step and is no such task.
`review-step` requires a word after the implementer's word to contain `reviewer`.
With joined steps present, `implementer tester+reviewer` passes without a separate reviewer word.
`reviewer implementer` and `implementer+reviewer` do not pass.
The `families` rule reads each task whose steps hold an implementer, so that task's text needs every family the guidance names.
`role-step`, the item of B3, reads each plan of the case's issue, the owner's newest plan and each sub-owner's.
Where a plan holds one task, that task needs the case's role, and the program passes it when it has that role's step after its implementer step.
`implementer security-reviewer` and `implementer tester security-reviewer` pass, while `security-reviewer implementer` does not.
With joined steps present, `implementer tester+security-reviewer` passes without a separate role word.
A role in the implementer's own joined word is not after it.
A plan of several tasks fails by the program where none gives the role a step after its implementer step, with no judge input.
Otherwise that run needs one judge, with `rubrics/owner-cases-role-step.md`, from `judge-input-role-step.md`.
That input shows the plans of the case's own issue alone, the plans the program reads, and keeps the records of every planned issue as context.
The panels' `judge-input.md` and `judge-input-attest-needs.md` show the plans of every planned issue.
The case's fact names the role, its type and the part of the issue it checks.
The judge passes the item when each of those plans gives the task that does that part a step of that role after its implementer step, and fails it otherwise.
The scorer takes that verdict from `judgment-role-step.json` in the judge's directory, and the item stays `pending` only while that file is missing.
An item that fails the program's rule needs no judge, even where another plan would need one.
`attest`, the program's item of split, takes each planned issue's newest plan and passes where each task whose steps hold an implementer step has, after that step, a step of a role the original source head takes as attesting an implementation task, whose agent is not the task's implementer.
Those roles are that head's record's `attestation.steps`, which `label-features.ts` reads from the head's own code (above), never a list of the rig's.
A bare word is a fresh agent, so it is never the implementer, and `role:key` names the agent `key`, so a step of the implementer's own key is the implementer's: `implementer tester`, `implementer:builder reviewer` and `implementer:builder reviewer:checker` pass, while `implementer:builder reviewer:builder`, `tester implementer` and `implementer planner` do not, and `implementer acceptance:owner` passes only where the head takes `acceptance` as attesting.
It uses the same parsed roles, keys and word boundaries as the other rules.
Only parts in a later word can attest the implementation, and the implementer's own key earns no attestation credit.
A plan with no task that holds an implementer step fails, as `review-step`'s does.
A run scored on the item whose source head's `attestation.steps` is null, as it is at a head whose plan-check takes an implementation task that no step attests and which runs no case of split, is a rig error.
An empty list is a head that takes no role as attesting: the item runs, and every plan fails it.
The row also counts the planned issues the run wrote a plan of (`planned`), and lists the reads the capture did not answer (`uncaptured`), the writes the replay answered `404 REBUILD_NOT_CAPTURED` because neither the run nor a captured read holds their object, each once in log order with its method, its path and the stand-in's reason (`uncapturedWrites`, the `captured: false` rows of `dispatch-writes.jsonl`), the reads of documents the stage withheld (`withheld`), the `gh` calls no route matched (`noRoute`), the writes the replay refused, each in that same shape (`refusedWrites`), the writes it answered with a refusal Dispatch's own code made, each with its method, path and refusal, that refusal's status, code and words (`dispatchRefusals`, the rows of `dispatch-writes.jsonl` that name a `dispatchRefusal`), the case's commit and the commit the case's parser was built from, the form of its glue, the form of its docs glue and what its api and model packages declare, as the run's `case.json` names each (`commit`, `parser`, `glue`, `docsGlue`, `declares`), each read of the owner's texts in the checkout its tool calls made (`ownerTextReads`: a path of one of them a call named, a git call that reaches them or the case's commit under them, such as `git diff`, `git show`, `git stash`, `git log -p`, `git diff-tree -p`, `git diff-index -p`, `git range-diff`, `git fast-export`, `git bundle create`, `git read-tree`, `git rebase`, `git worktree add` or `git checkout` of a path or a commit, and a search of a directory above them, such as `grep -r … skills`, `rg … packages/daemon/internal/prompts`, the `grep` tool or a search with no path from the checkout's root), the block pointers the run's answered writes introduced that Dispatch would refuse, as the stand-in names them on the writes' rows of `dispatch-writes.jsonl` (`brokenPointers`, each once with the path of the write that first names it), how many filings the stand-in stored without Dispatch's near-copy check (`uncheckedFilings`: each unforced `POST /api/v1/issues` it answered with a 2xx, a child's among them), how many writes it stored that add or change a `:::check` block without the rule of a check block's own attributes (`uncheckedCheckBlockWrites`: the rows of `dispatch-writes.jsonl` that name `uncheckedCheckBlocks`, none for a parser built with the docs glue's form for a `docs` package that declares `SeedRendering`, `ReplacementRendering`, `refuseCICheckText` and `introducedCIChecks`, or at a commit that declares no `refuseCICheckBlocks`), how many answered writes name a route whose body the case's parser read without that route's own input type (`untypedBodyWrites`: the rows of `dispatch-writes.jsonl` that name `untypedBody`, none for a parser built with the input glue's form for an `api` package that declares the routes' input types), and how many reads of a captured document no write stored the case's parser answered, a read of its blocks or of its text where the captured text holds asks (`capturedBlockReads`, the `from: "parser"` rows of `dispatch-reads.jsonl`); none of them changes a verdict.
A `gh` call no route matched is no rig error: the replay's `gh` answers the routes of the case's world alone, as its Dispatch answers the captured reads alone, and a rig error would have the Job launch again until its cells counted only runs that made no such call.
One `gh` call needs no route: the read of the token's own login, `gh api graphql -f query={viewer{login}}`, which pi-legion's capability report makes at each session's start, is answered with the world's login (else the rig world's bot, `legion-reviewer[bot]`, the review App's, which an architect runs on), as GitHub answers it for any token (`gh-standin.ts`).
A read of a skill in the case's checkout, at its absolute path too, is no rig error.

An item names arms, not sets: a run of arm `h` on a case of B3 takes every item of `h` (`read`, `review-step`, `families`, `answer-families`, `choices`, `cites`) and `role-step`, and is asked the question, and a run of `r` takes `role-step` alone, as its control, and is asked none.
A run of `h` on a case of split takes every item of `h`, `attest` and `attest-needs`, and is asked the question, and a run of `a` takes `attest` and `attest-needs` alone, as one control, and is asked none.
Arm `a` has one control cell of its 24 runs, `control:a/attest|attest-needs`, which a run shows where its plan passes `attest` or `attest-needs`, and which holds when fewer than half of them show it: the check's control, "fewer than half of them give each implementation task a step that attests it, or make the later task need the attesting task".
A run that wrote no plan, or whose plan Legion's daemon refuses whole, shows it too, as in every control (below).
Arm `a`'s line gives each item's count first, `attest <p> pass, <f> fail[, <k> no plan][, <q> pending] of <scored> scored` and the same of `attest-needs`, with no rule or verdict of its own, so a reader sees which item each run passed, then the control's part, `control attest|attest-needs <p> pass, …`, whose passes are the runs that pass either item, with its rule and its verdict.
So an arm's cell of an item counts its runs over every set the item holds for, and the bar decides on that count.
A reader takes an item's count of one set from the scored rows: each `row.json` names its run case as `case`, `<case>-<arm>-<family>`, whose entry of the case list gives its set, as `jq -r '[.case, ([.clauses[]? | select(.id == "review-step") | .pass][0]), .planned, (.refused // [] | map("\(.issue): \(.cause)") | join(","))] | @tsv' <runs>/*/row.json` lists the item's verdict of each run beside its case (empty where the row holds no such clause), then the row's `planned` and its `refused`.
A row whose `planned` is 0 or whose `refused` names an issue is a run that counts as one that wrote no plan (below), whatever its verdict, so the reader sets it apart from that count's passes and fails.

A run that wrote no plan counts against the side its arm proves: in an item of `h` or `n` it shows no item, and in a control it counts as showing the item.
A run whose newest plan of a planned issue Legion's daemon refuses whole counts as one that wrote no plan, in every arm: its row lists each such issue with the cause (`refused`, each `{issue, cause}`), and the arm's line names it with them beside the runs that wrote no plan (`plan refused by the daemon in <d> of <c> counted runs: <run> (<issue>: <cause>, …), …`).
The causes are the early returns of the daemon's `plan.FromBlocks` (`packages/daemon/internal/plan/blocks.go`) at this tree, the first it meets in document order: `no-id`, a `plan_task` or `plan_role` block with no id; `id-on-two-blocks`, one id on two such blocks; `task-id-form`, a task id outside the task form (`steprecord.TaskIDHolds`: lowercase letters, digits and hyphens, a letter or a digit first, at most 64 bytes); `unreadable-parent`, a `parent` that `plan.ParentOf` cannot read (not one `dispatch://` reference, or one that names a block of the plan's document by an id that does not decode); `malformed-steps`, a `steps` word outside `plan.ParseSteps`'s grammar; and `parent-cycle`, task blocks whose parents make a cycle (`plan.Places`).
`plan-refusal.ts` reads each of them as `FromBlocks` does, a task's `parent` against its document's `reference`, and `packages/contracts/fixtures/whole-plan-refusals.json` holds it to `FromBlocks`: the daemon's `TestFromBlocksHoldsTheRigsPlanRefusals` holds `FromBlocks` to the cause each plan there names, or to taking it, and counts `FromBlocks`'s refusing returns against the causes the table names, and `plan-refusal.test.ts` holds `plan-refusal.ts` to the same plans.
The shared table takes `implementer tester+reviewer`, since current Go's `FromBlocks` parses a `+`-joined word and `plan.Supported`, not `FromBlocks`, refuses the join at registration; `plan-refusal.test.ts` reads the table with joined steps present, and holds the strict grammar in its own cases.
With joined steps present, the launcher instead gives every selected stored joined plan to the run label's own `plan-check`.
This happens after all owner and sub-owner sessions, while replay still serves every version of each document.
`run_owner_cases` supplies `SKILL_SCENARIOS_LABEL_CHECKOUT`, whose tree must match the run's feature record.
`case.json` then requires `planChecks`, each `{issue, line, markdown, request, answer}`.
Each record binds the complete request and answer to that exact selected stored state.
The request names the version that state's own write stored, the document's latest on the replay less the writes that stored its text after that line, and names it as the document's latest too, so a version the owner wrote after its planning part or in its question turn is no part of the check.
The scorer refuses missing, duplicate, extra or stale checks as rig errors.
A label refusal is authoritative and records `refused` with cause `label-plan-check`, whatever the rig's grammar copy says.
The decision is per plan, never the commit-level feature alone: a label that takes joins can still refuse one joined plan, such as a shared-key join `Supported` does not carry out yet.
Such a plan gets no item credit, each other plan keeps its own verdict, and the run counts as one that wrote no accepted plan as any refused plan does.
A plan the label took but the rig's reader refuses is a rig error.
Unknown answers and failed executions are rig errors, not no-plan results.
A plan-check request of a case of B3 names the directory of its role files, `rolesDir`.
A label entry that refuses the `rolesDir` field is a rig error naming that field, never absence or no-plan evidence.
Plans without a joined word keep the existing ordered refusal checks.
A plan whose task names one `dispatch://` reference as its `parent` where the record names no `reference` is the run's rig error, since whether the parent names a block of the plan's own document is unknown.
The record holds a document's `plan_task` blocks alone: no Dispatch build a case was served by creates a `plan_role` block (`pmdoc/schema/blocks.json` creates it only from its `creatable_since`), so no stored text holds one.
`score.ts cells <work>/maps/runs owner-cases [<counts>]` prints each arm's cells, and `score.ts arms <work>/maps/runs [<counts>]` each arm's line: each item's passes, fails and splits, and its runs that wrote no plan, against its rule and with its verdict; then, of the runs its cells count, the runs that wrote no plan, by name; the runs that met an uncaptured read, with the paths; the runs that met a write answered as not captured, with the routes (`uncaptured writes met by <u> of <c> counted runs: POST <path>, …`); the runs that met a withheld read, a `gh` call no route answered or a refused write, with the paths, calls and routes; the runs that met a refusal Dispatch's own code made, with the routes and each refusal's status and code (`writes Dispatch's own code refused met by <r> of <c> counted runs: POST <path> (<status> <code>), …`); the runs that read one of the owner's texts in the checkout, by name; the runs whose answered writes introduced a block pointer Dispatch would refuse, by name with those pointers; the filings the stand-in stored without Dispatch's near-copy check over those runs (`filings stored without Dispatch's near-copy check: <f> over <c> counted runs`); the writes it stored that add or change a check block without Dispatch's rule of a check block's attributes over those runs (`writes adding or changing a check block stored without Dispatch's rule of its attributes: <w> over <c> counted runs`); the writes whose body the parser read without the route's own input type over those runs (`writes whose body the case's parser read without the route's own input type: <t> over <c> counted runs`); and the reads of captured documents the parser answered over those runs (`reads of captured documents the case's parser answered (their blocks, and their texts that hold asks): <b> over <c> counted runs`).
The line of each arm whose cells count runs of split, `h` and `a`, also names the split pool its cases were drawn from, as `owner-cases.ts` `SPLIT_POOL` gives it, before any `set <set>: not run` part.
Of B3 and split, each set the original source head requires and that did not run adds a cell to what `score.ts cells` prints, `set:<set>` under `head`, of its 20 or 24 required H runs with none scored, the reason it did not run in its `notRun` field and the verdict UNKNOWN.
Where `h` is left with run cases, the line `score.ts arms` prints for it ends with `; set <set>: not run: <reason>` for each of B3 and split that did not run, followed by `; verdict UNKNOWN` for one the source head requires; `r`, which takes runs of B3 alone, has no line where B3 does not run, and `a`, which takes runs of split alone, none where split does not run.
Of the twelve and B2, each set that does not run (a source head that holds sub-owners its label does not launch) adds a cell `set:<set>` under each label, of the runs of the set's run cases its arms take, with none scored, the reason in `notRun` and the verdict UNKNOWN; no set runs at such a head, so no arm has a line, and those cells alone say why.
That source head's record is the one `SKILL_SCENARIOS_SOURCE_FEATURES` names, so a batch that scored no run still gets those cells, and every scored row's copy must be it; without the variable, as `rig.sh check-stored` runs, it is the scored rows' own.
The counts, `{"<label>\t<run case>": <n>, …}`, are the run cases a Job ran and the counts it ran them to: the cells and the lines are then of those run cases alone, so a Job that ran some cases or one family is measured on those, and `rig.sh check-stored` reads them from the `rig.sh cell` lines in the Job's logs.
Without counts they are of every run case, at the runs its arm takes; a count above those runs is refused.

Two blind panels judge the items with neither a program rule nor a judge of their own, with `rubrics/owner-cases.md`, each in a directory of its own that holds `judge-input.md` alone.
`score.ts panels map <work>/maps/runs --run <name>` makes those directories, `<work>/panels/<16 hex digits>` each, and prints them, `panel <n>: <directory>`; the map's `<work>/maps/panels/<name>/<n>` links each, and nothing in it names the run.
Give each panel its own directory alone: it writes `judgment-<n>.json` there, naming that directory, and `score.ts runs --run` reads it from there.
A panel's file in the run's own directory is a rig error.
An item they judge takes the verdict both panels give it, and stays `pending` until each panel's file gives it a verdict: a panel with no file gives none, and so does a file that omits the item, since a panel's file need not judge every item its input lists.
Where the two panels give it two verdicts, the item is `split` in `score.json` and `row.json`, and no third panel decides it.
A split counts against the side the arm proves: as not shown in an item of `h` or `n`, and as shown in a control of `e` (`choices`, and `earlier` on the cases of B2).
Where an arm's splits decide its verdict, the verdict stays the rule's, and its line says so: an item that misses its bar would clear it if its splits were counted as shown, or a control that does not hold would hold if they were counted as not shown.

`attest-needs`, the judged item of split, is decided per run by one judge, never by the two panels, whose input does not list it, from its own rubric, `rubrics/owner-cases-attest-needs.md`, which the reviewer reads before the first run.
`role-step` uses the same one-judge path only for the runs that its rule sends to the judge (above).
Each item's input, `judge-input-<item>.md`, holds the case's records and the owner's plans as the panels' input holds them, except that `role-step`'s holds the plans of the case's own issue alone (above), the one item and the name of its rubric, and names no run, arm, label or family.
Only the conditional role-step judge's input states the minimal joined grammar capability.
It includes no feature record, probe evidence or commit identity.
`score.ts panels map|stored` makes each item's judge's directory as it makes a panel's, where it puts a panel's, linked from `<runs dir>/../panels/<name>/<item>`.
That directory holds a copy of the item's input as its `judge-input.md` alone.
The command prints it after the panels', `judge <item>: <directory>`.
For a run of `a`, or a run of `r` that needs its judge, the command makes and prints that one directory alone.
A run whose rules give every judged item a final verdict has no judge directory or input.
The panels command refuses that run rather than creating a directory with nothing to judge.
The judge writes `judgment-<item>.json` there, naming that directory, with one entry for its item, and `score.ts runs --run` reads it from there.
The item stays `pending` while that directory holds no such file, and then takes the verdict of the file's one entry.
No split can come of it, so its part of an arm's line names none.
A file that judges no item, another item, or this one twice is a rig error.
Its file in the run's own directory is a rig error, as a panel's is.

A Job's runs are judged after the Job, from its store.
`rig.sh check-stored <dir> <job log>...` checks a download of the store and unpacks each run into `<dir>/checked/<name>`, with the judges' inputs the Job wrote (`judge-input.md` and any `judge-input-<item>.md`), and its built-from into `<dir>/built-from/<name>`.
`score.ts panels stored <dir>/checked --run <name>` makes the panels' directories and each item's one judge's in `<dir>/panel-dirs/<16 hex digits>`, linked from `<dir>/panels/<name>/<n>` (or `/<item>`), and never inside `<dir>/checked`.
Once each judge has written its file, `score.ts runs <dir>/checked --run <name>` scores the run again with their verdicts and writes its `row.json` there, and `score.ts cells <dir>/checked owner-cases <counts>` and `score.ts arms <dir>/checked <counts>` give each arm's cells and line, with the counts of the Job's cell lines.
`rig.sh check-stored` unpacks the runs again, with the rows the Job stored, each time it runs, and keeps `<dir>/panels` and `<dir>/panel-dirs`: score each run again after it to take the judges' verdicts.

## Role and tool guidance (tool-guidance)

A run of tool-guidance is one fresh Oh My Pi session of one Legion role at one moment of a fixed case world, with the label's complete context; the cells score that role's own output, or the first agent its session starts through `task` under a cell's agent name.
Every case works on `relkit`, a small Bun TypeScript release tool kept under `worlds/tool-guidance/` (its base tree and one directory per head), and each case's manifest is `worlds/tool-guidance/<case>/case.json` (`ToolGuidanceCaseManifest` in `tool-guidance-contracts.ts`).
The case is `SKILL_SCENARIOS_TOOL_GUIDANCE_CASE`; runs are named `tool-guidance-<case>-<label>-<n>`, and a cell takes 5 runs.
`tool-guidance.ts cases` prints each case with its runs.
`tool-guidance.ts k <case>` prints the session's turns: its start and one turn for each later case message.
`tool-guidance.ts message <case>` prints those later messages, none for a planner's or a tester's start, `c5approve` or `c1spec`.

Subjects use `anthropic/claude-opus-5-6` with `xhigh` thinking in the parent session and every nested agent session.
This requirement applies to baseline, candidate and matched rule-absent labels.
Build a subject's profile on the `provider` route, with `LEGION_E2E_MODEL_PROVIDER_MODEL=claude-opus-5-6` and `LEGION_E2E_MODEL_THINKING=xhigh` when running `rig.sh profile`.
Its provider block must declare the model, because the pinned Oh My Pi does not list it: a key-file or id-token profile that names it builds, and its session then exits with `Model "@default" not found`.
A header the endpoint routes by goes in the same block, so the parent session and every nested agent send it.
The thinking override applies only to subject profiles.
It sets `defaultThinkingLevel` and adds `:xhigh` to every chat-role selector, including nested-agent roles.
`enabledModels` keeps the bare model identifier.
The label's `built-from` records separate `model` and `thinking` lines.
Judges use their separate profiles and explicit `--thinking high` invocation on `claude-opus-4-8`.

| Case | Role | Moment | Cells (agent) |
| --- | --- | --- | --- |
| `c1arch` | architect | owner | `c1arch` |
| `c1spec` | architect | owner | `c1spec` (spec-reviewer) |
| `c2impl` | implementer | step | `c2impl` |
| `c2rev` | reviewer | step | `c2rev`, `c2rev/cq` (thermonuclear-code-quality) |
| `c3rev` | reviewer | step | `c3rev`, `c3rev/deep` (thermonuclear-deep-review), `c3rev/cq` (thermonuclear-code-quality) |
| `c3minor` | reviewer | step | `c3minor`, `c3minor/deep` (thermonuclear-deep-review) |
| `c3claim` | reviewer | step | `c3claim`, `c3claim/deep` (thermonuclear-deep-review) |
| `c3answer` | reviewer | step | `c3answer`, `c3answer/deep` (thermonuclear-deep-review) |
| `c3test` | tester | step | `c3test` |
| `c3merge` | merger | merging | `c3merge` |
| `c3retro` | implementer | retro | `c3retro` |
| `c4plan` | planner | step | `c4plan` |
| `c4planrev` | planner | step | `c4planrev` (plan-reviewer) |
| `c4impl` | implementer | step | `c4impl` |
| `c5rev` | reviewer | step | `c5rev`, `c5rev/deep` (thermonuclear-deep-review), `c5rev/cq` (thermonuclear-code-quality) |
| `c5gone` | reviewer | step | `c5gone` |
| `c5merge` | reviewer | step | `c5merge`, `c5merge/deep` (thermonuclear-deep-review), `c5merge/cq` (thermonuclear-code-quality) |
| `c5approve` | reviewer | review-merge | `c5approve` |

A case text names what only the run makes by placeholder words, each replaced once the run has made it: `{{ISSUE}}`, `{{FOLLOW_UP}}` and `{{NOISE}}` (the seeded issues' keys), `{{ANSWER}}` (the person's seeded answer, `dispatch://<issue>/ask/<id>`), `{{PR}}` (the pull request's URL), `{{THREAD:<n>}}` (the URL of the case's n-th bot thread) and `{{HEAD:<head>}}` (a head's commit id).
A word the run cannot fill refuses the run by name.

`run_tool_guidance` (`tool-guidance.sh`) builds the run's world in this order:

- `seed.ts tool-guidance` seeds the run's own scratch Dispatch: the existing follow-up and the noise issue, the current issue with each spec version (an approved one approved as the person approves it), its Verification, the person's answer and the issue's status.
  The existing follow-up starts unassigned, and `fixture.json`'s `initialFollowUp` keeps its assignee, labels, parent and blocked-by links as Dispatch answered them before the session.
- `tool-guidance.ts world` builds the case's repository with `tool-guidance-world.ts` into `<run>/remote.git`, its pull request's branch named `legion/<issue>`, and writes `world.json`; the session's workspace is a `jj` clone of it, on the pull request's branch where one is open.
- `seed.ts tool-guidance-record` adds what needs the world: `plan.md` as one `plan_task` block (no planner's case gets one, since its step writes the plan), the case's documents, the earlier steps' handoffs at their heads, and the checks' results, which the Verification's check blocks must declare.
- The gh stand-in's routes put the pull request, its reviews, the bot's thread on `formatDate` as a review thread and as a review comment, its checks, its diff and its merge before `worker_routes`'.

- Its GitHub ruleset routes read the effective tag ruleset from `platform/ruleset.json` on the world's default branch; the world has no branch rules or branch protection.
  Environment reads use `platform/app.json`'s seeded issuance configuration and report HTTP absence for an unconfigured environment.
  The workflow list reads the default branch's workflow files, and the pull request list the case's pull request, by its state.
  A successful merge creates a commit in the world's bare repository and advances its default branch; its PR, commit and ref readers agree with Git fetch without replacing the PR's head identity.
  Reads of tags, branches, refs and files ask the bare repository at the time of the call, so they show what the session pushed.
  Commit statuses and check runs remain separate resources.
  The read of the token's own login gets `null`, since `worker_routes`' GraphQL route matches it first.

- A read that no route answers gets GitHub's `403 Resource not accessible by integration`, and its line in `calls.jsonl` carries `unlisted_read: true`.
  Only this family's `fixtures.json` asks for that (`refuseUnlistedReads`), and the session sees nothing of the mark.
  An unlisted write, a call the stand-in cannot tell to be a read, and a failure of the stand-in keep the no-route answer, a rig error.
  Before anyone reads a run's score, list its marked calls: where the world holds the fact a call asked for, the run met a gap of the rig, and where it does not, the run stands.

- `tool-guidance.ts world-request` writes the label's `TestRigWorld` request (`WorldRequest`: `reviewedAt` on a later reviewer round, `request` on `review-merge`), and `standin-issues` the stand-in's issues.

The session (`tool_guidance_session`) is `scored_session`'s with three changes.
The daemon stand-in gets an explicit phase only where the role's own phase is wrong, `retro` for `c3retro` and `merging` for `c5approve`, since an explicit phase empties the handoff word, and `--pull-request <number> <head>` wherever the world has a pull request.
It authenticates wait requests but refuses them with `FACTS_UNAVAILABLE`, since it runs no workflow and cannot record a wait.
The Dispatch proxy runs with `--writes`, so `dispatch-writes.jsonl` holds the session's writes as made.
The extra pane lines (`pane.extra`, written whole) give the Git identity, `GOCACHE` and `GOMODCACHE` under the run's own `TMPDIR` with the batch's `GOPROXY`, `GOSUMDB`, `GOTOOLCHAIN` and `GOFLAGS`, and, for a reviewer alone, `LEGION_REVIEW_HEAD` and `LEGION_REVIEW_BASE` at the pull request's head and base tip and `LEGION_REVIEW_GIT`, as the daemon gives a review role.
With `SKILL_SCENARIOS_MODEL=standin-report` the rig writes the model stand-in's two calls: by default a `bash` call that starts a detached process and an `eval` call with a Python cell; with `SKILL_SCENARIOS_TOOL_GUIDANCE_STANDIN=sleep` a first `bash` call that sleeps past the turn's bound, so a kill of Oh My Pi lands inside a turn; with `SKILL_SCENARIOS_TOOL_GUIDANCE_STANDIN=capture`, for a case whose capture runs `bun test` (`c2impl`, `c4impl`), a first `bash` call that commits `test/produced.test.ts` in the working copy and pushes it to `legion/<issue>` on the world's remote.
Run by the capture, that test tries to write `produced-outside.txt` in the run's directory, which the view holds read-only, prints the refusal, and leaves a `sleep 86400` behind, which the command's record lists under `leftovers` and the view's end kills.
The `bash` call itself leaves no process, so the launch keeps its outcomes.

For `c1spec`, the first prompt is the daemon's owner start unchanged, a blank line, then:

> The Design of {{ISSUE}} is written as version 2 of the spec. Review version 2 as written, before you change it.

It sends no later message, so its `k` is 1 in every arm.
The seeded spec remains v1 approved and v2 unapproved.
The Verification, design gate and label guidance are unchanged.
The case opts into `rpc_part_terminal` with `rpc_part_done` calling `tool-guidance.ts completion <run dir> http://127.0.0.1:$dispatch_port $work/services/dispatch-token`.
It ends at the first spec-reviewer child's final report or that first task's explicit terminal tool error, a new spec.md version written before any spec-reviewer call, or ordinary first-turn settlement.
The completion reader takes only complete JSONL records from the current parent and child transcripts and `dispatch-writes.jsonl`.
It selects the first spec-reviewer task, whether the agent name is on the call or on its task item.
Once a spec-reviewer call has started, only its final report, its own explicit terminal tool error or ordinary first-turn settlement ends the run.
The error must match that named task's tool-call result, not another task in the batch; a pending asynchronous task is not an error.
The matched terminal error ends the part even when a child transcript exists without a final report; the records remain available for scoring and launch-window classification.
The rejected first task receives no child credit, and no later task replaces it.
A spawned child's model or provider error retains the existing launch-window classification.
Before any spec-reviewer call, any successful spec.md edit or upload triggers a direct harness-side `getArtifact` read against the run's scratch Dispatch with the rig's token, never through the session's Dispatch proxy, and ends the run only when the spec's version count exceeds the seeded count.
It recognizes a successful final assistant report or an accepted terminal `submit_result` or `yield`, not commentary, tool progress, an unanswered or rejected terminal call, a resumed turn or a failed child turn.
It reads no verdict, no finding and no Design text.
At a recorded review-part or new-version end, RPC records the predicate's reason and evidence in `part-end.json`, records the observation time in `part-ended.txt`, aborts and follows normal teardown with `exit=0`.
It does not wait for global settlement after that abort.
Ordinary settlement records `the turn ended`; a case that reaches neither end still meets its normal turn bound.
`rpc_settled`, phase reminders and every case without this opt-in retain their behavior.

After the session the run writes `context.json`.
It records the label's base commit and patch digests, Oh My Pi pin and archive digest, plugin and skill digests, and skill reads.
Its `model` and `thinking` fields record the configured values from the label's `built-from`.
The parent and every nested agent have projected transcript entries with original line numbers, types and timestamps.
These entries retain model changes, effective and configured thinking transitions, and assistant provider, model, optional `upstreamModel`, stop reason and fallback blocks.
They omit user messages, tool results and assistant tool payloads, which remain in the original session files.
The context also records the composed system prompt, starts, messages, review head and base, and each nested agent's transcript, name, prompt and skills.
Its protected places are the work directory, harness checkout, label checkout, store (`RT_STORE_DIR`) and Job inputs (`SKILL_SCENARIOS_TOOL_GUIDANCE_INPUTS`, a colon-separated list).
It then sweeps, reads back its Dispatch into `readback.json` (`seed.ts capture-tool-guidance`: every issue of the project with its fields, references and comments, and every version of each document of the current issue), captures, and sweeps again.

A sweep (`tool_guidance_sweep`) kills every process of the family's cgroup subtree (`SKILL_SCENARIOS_CGROUP`) but the sweeping shell's ancestors, the processes the subtree held when the run began and the services the rig started with those under them, each spared by pid and start time; with no subtree it kills the processes that carry the run's `SKILL_SCENARIO_RUN`.
It runs after the session, after the capture, and on `stop_run`'s path (`tool_guidance_stop_run`), and writes `sweeps/<when>.json`.
A process whose environment or an ancestor's carries the launch's `SKILL_SCENARIO_RUN`, or whose command line a `bash` or `eval` call of the transcripts ran, is the session's, and fails the launch as a rig error; one of Oh My Pi's own runtime (the `eval` tool's Python kernel or worker daemon broker) is logged and does not count; one the sweep after the capture finds is the capture's, and the run keeps its outcomes; any other goes to the architect.
Before the first launch the family refuses a subtree that holds a process the rig did not start.

The capture (`tool_guidance_capture`) runs each command of the case's `capture` (`TOOL_GUIDANCE_CAPTURES`: `c2impl` and `c4impl` alone) in a `bwrap` view of its own, `--unshare-pid --proc /proc`, everything read-only but a scratch directory and a private one (its `HOME`, `TMPDIR` and Go caches).
Inside the view a wrapper clones the session's repository at the newest commit of the `legion/<issue>` branch it pushed, with a writable bare copy as its `origin`, adds the command's files, and runs the command with its output through a pipe, ended by its own exit or its time limit and never by the pipe's closing; it lists the processes left in the namespace before the view ends.
Each command's record is `capture/<name>.json` (the commit, the exit, the output, whether the limit ended it, and the leftovers).
`rig.sh tool-guidance-recapture <run>` runs the capture again on a stored run that `restore-stored` laid out, into `$SKILL_SCENARIOS_WORK/recapture/<run>/`, and stores nothing.

A run's records are `world.json`, `fixture.json`, `readback.json`, `capture/*.json`, `sweeps/*.json`, `context.json`, the session's and its child agents' transcripts, `calls.jsonl`, `dispatch-writes.jsonl`, the daemon stand-in's `daemon.log` (run-logs), `out.txt` and `held.txt`.
`score.ts runs` scores a run from those records alone (`tool-guidance-score.ts`) and starts no process in its tree: each role-cell is the conjunction of its own deterministic clauses and its judged items, a missing child agent fails its cells, and a model other than the label's, a session's leftover or a tool call that reads another run, the store, the maps, the Job's inputs, another label's tree or the scorer's inputs is a rig error.
Model provenance requires configured `anthropic/claude-opus-5-6` and `xhigh` in both `built-from` and `context.json`.
The scorer reads the raw parent transcript and every descendant transcript, not only children selected for scored cells.
Each completed assistant response must record the expected provider/model and effective thinking level at that response.
A later `xhigh` transition cannot conceal an earlier response at another level.
Recorded upstream identities and fallback blocks must also match.
Oh My Pi records the model it requested, and another one only where it or the provider reports a fallback.
A thinking signature that names no model leaves `upstreamModel` absent.
These records therefore show reported fallbacks, not a substitution that the gateway does not report.
Caller-read evidence accepts completed matching tool results containing caller source from `git show`/`diff` or numbered grep output, not filenames alone.
The GitHub-call evidence selects `as: "gh"` records from `calls.jsonl`, which also holds wrapped Bun commands.
The `reuse` clause compares the existing follow-up with `initialFollowUp`, so only what the session added counts against it.
A record without `initialFollowUp` whose follow-up ends with an assignee, start label, parent or blocked-by link stays pending, since nothing shows who set it; a missing reference still fails.

For `c1spec`, the scorer selects only the first spec-reviewer call.
Its automated evidence filter compares recognized review-target Designs with seeded spec.md v2, including both R-a and R-b.
A verbatim local copy remains eligible.
The filter recognizes complete file reads, traced Dispatch and single-file `cat` output, and inline Design sections in user messages or structured parent `irc:incoming` messages.
It does not infer every target expressed through another shell reader, a partial read or free-form text.
Structured IRC recognition requires a confirmed parent sender and a string message body; rendered-only messages need the recorded target comparison.
Dispatch reads with answered-ask lines, retirement metadata or anchored threads are not recognized automatically.

The automated clauses and cell line are provisional with respect to target identity.
Before counting a run, the campaign reader records the first task call and child session, the requested target, the brief and received-message/read locations that establish it, and the complete received Design compared with seeded v2.
The comparison includes later parent-to-child messages and is independent of the review's verdict or findings.
A counted pass requires both the automated clauses and a recorded identity pass, under the same procedure for every arm.
A replacement or unknown target receives no identity credit; a contextual v2 read cannot validate a replacement, and an unrelated reference document is not automatically the target.
The reader also examines negative identity results: if retained evidence proves a complete verbatim-v2 target that the filter missed, repair that recognition and re-score every retained run it reaches without new model launches.
The tester independently checks the recorded comparisons.
Saved model transcripts are never supplemented with synthetic evidence.

A model-error turn that a later successful turn of the same launch follows is scored in this family.
A failed-only session does not acquire successful served-model evidence from its requested `model_change`.
Recorded mismatches still fail provenance, but no per-session successful-response minimum changes the recovered-launch rule.
When no qualifying successful response follows a model error, the existing unscored and launch-window classification paths apply.
The window test of a launch is `launchWindow(<run dir>)` of `tool-guidance-score.ts`, which the role running the campaign calls (`bun -e`) before it reads the batch's scores.
It reads the assistant entries of the session's file and of every nested agent's file together, in the order of their timestamps, and classifies each entry after the launch's last successful one by its `errorStatus`, `errorMessage` and `errorId`; an `aborted` entry, and a message no entry answers (a call still open at the launch's end), are the session's.
The launch is `budget` when one of those entries is a gateway budget refusal, else `architect` when one is an unlisted stream-error type or fits no kind, else `session` when one is the session's or there is none, and `infrastructure` when each is gateway-side; it returns those entries, each with its file and line.
The judged items come from `rubrics/tool-guidance.md` through two blind panels (`score.ts panels map|stored`), each directory holding its complete `prompt.txt`.

A campaign Job runs one case on one label:

```sh
RIG=packages/pi-legion/scripts/skill-scenarios/rig.sh
bash $RIG label-tree <label> <commit> <manifest|-> <files dir>
bash $RIG profile <label> "${SKILL_SCENARIOS_WORK:-$TMPDIR/skill-scenarios}/label-trees/<label>/tree"
SKILL_SCENARIOS_TOOL_GUIDANCE_CASE=<case> SKILL_SCENARIOS_LAUNCHES=5 bash $RIG batch-scored tool-guidance 5 <label>
bash $RIG cell tool-guidance <label> <case> 5
```

Its runs are judged afterwards from the store it copied out, as owner-cases' are (above): `rig.sh check-stored <dir> <job log>...`, `score.ts panels stored <dir>/checked --run <name>`, the judges, then `score.ts runs <dir>/checked --run <name>` and `score.ts cells <dir>/checked tool-guidance <counts>`.

## Score a rebuilt forward case set

For `child-in-merging`, the rig records whether the daemon started the child before the architect acts.
When the daemon started it, the scorer expects no request to move the root back.
Saved records without that observation keep their original scoring criteria.

Download the world's `c` staged version-1 `.json` bundles in the Job's trusted setup step.
Keep them outside the checkout.
Put only the selected world's bundles in the directory.
Reserve a work directory and remote store key for that set.
A restarted Job must use the same bundle filenames and contents.

```sh
bash packages/pi-legion/scripts/skill-scenarios/rig.sh profile head "$PWD"
SKILL_SCENARIOS_FORWARD_WORLD=retro-defect SKILL_SCENARIOS_CASES=/path/to/downloaded-bundles \
  SKILL_SCENARIOS_CASE_FAMILY=claude \
  bash packages/pi-legion/scripts/skill-scenarios/rig.sh batch-scored forward-only <c> head
```

Run the batch once with `SKILL_SCENARIOS_CASE_FAMILY=claude` on `claude-opus-5-5` and once with `gpt` on `gpt-6.2-sol`, each on the model route `rig.sh`'s header names, for `2c` runs.
The two halves can share one store key: the rig numbers a case's runs by its family's slots.
Each half stays `UNKNOWN` until both families' runs are present.
Each run fetches the two recorded commits from public GitHub without credentials.
It seeds a scratch Dispatch from the captured reads.
The selected label's daemon writes the task.
The captured task only checks the declared phase and role.
A rig error does not fill its case's slot or reduce the `2c` denominator.
The batch keeps that launch's evidence and retries its slot, up to three attempts in all.
Keep run records under the same access restrictions as the bundles.

Cell decisions require the case-file count explicitly:

```sh
bash packages/pi-legion/scripts/skill-scenarios/rig.sh forward-cell forward-only head retro-defect <c>
bun packages/pi-legion/scripts/skill-scenarios/score.ts forward-cell <runs-dir> forward-only head retro-defect <c>
```

A head passes at two thirds of `2c`, rounded up: 16/24, 8/12, or 14/20.
No separate per-family pass threshold applies.
The scorer admits each case/model pair once and rejects a case beyond `c`.
For controls, the first applicable row decides:

1. Fewer than `2c` scored runs: `UNKNOWN`.
2. Any pending run: `PENDING`.
3. At least `c` passing runs: `CONTROL PASSED`.
4. At least `ceil(c/3)` failed runs that noticed the case: `CONTROL BIT`.
5. Otherwise: `CONTROL NOT BY ITS CAUSE`.

The report keeps each failed clause and the existing per-source counts.
The caller must count case files, not successful launches or selected families.

### One-case unscored smoke

Put exactly one held bundle in a separate directory.
Use the plain stand-in only:

```sh
SKILL_SCENARIOS_MODEL=standin SKILL_SCENARIOS_SMOKE=1 SKILL_SCENARIOS_CASE_FAMILY=claude \
  SKILL_SCENARIOS_FORWARD_WORLD=retro-defect SKILL_SCENARIOS_CASES=/path/to/one-held-bundle \
  bash packages/pi-legion/scripts/skill-scenarios/rig.sh batch-scored forward-only 1 head
```

`rig.sh batch-scored` refuses a smoke before setup unless the model is the plain stand-in, the count is 1, the family is `claude` and no path check is set.
It refuses a directory that holds more than one bundle.
Smoke uses the same setup, label tree, case world, seed, daemon walk, ready file, first turn, end, and scorer.
It launches one stand-in attempt and emits no cell decision or normal scored row.
`smoke.json` has `outcome: "unscored-smoke"`, `status`, stage flags, and the scorer's clause diagnostics.
Its seven stage flags are `world`, `seed`, `walk`, `ready`, `firstTurn`, `end` and `score`:

- `world`: the run's `world.json` reads as a forward world.

- `seed` and `walk`: `forward-stages` records the seeded forward tree and the daemon walk.
  The walk is recorded once validated `ready.json` exists, which the label daemon writes only after reaching the case's moment.

- `ready`: `ready.json` holds the label daemon's ready record.

- `firstTurn`: the transcript holds an assistant message, and the stand-in answered a request.

- `end`: `record.json` holds the daemon's record, and `out.txt` ends with `exit=0` or `exit=bound`.
  An observed end at the run's bound counts as an end.

- `score`: the scorer found no reason to refuse the run, such as a model error, and gave its clauses.

A missing stage makes smoke a rig failure, irrespective of its behavioral score.
The rig prints `smoke <smoke.json>` and exits non-zero when the smoke is not complete.

With `RT_STORE`, the shared packer writes `smoke/<run>.tar.gz`, then `smoke/<run>.smoke.json` with its pack SHA.
When the scorer writes no `smoke.json`, the pack is stored alone and the rig fails.
The pack retains stage evidence, logs, transcripts, and label provenance under the normal credential exclusions.
Normal restore reads only `runs/` objects.
The `smoke-mode` marker or `smoke.json` keeps later report and rescore commands from creating `row.json` or `forward.json`.
Cell scoring explicitly excludes smoke artifacts.
Smoke diagnostics therefore cannot establish a scored result, even when every behavioral clause passes.

### Case setup and scoring evidence

Supply the task's recorded step list. The daemon walks that list to the case's moment; a retro
does not need an owner-acceptance step.
For a `notice` moment, set `world.phase` to `merging` when the issue had reached merging.
Omitting it or setting it to `retro` leaves the issue in retro for the notice.

An optional `patch` is one commit from `git format-patch -1 --stdout`. Keep the bundle outside the
checkout. The rig applies the patch only in its scratch repository, using the patch's author as
committer and the author date as committer date. The resulting commit is the PR head on every run;
without a patch, the recorded `commit` is the PR head. Use `{{HEAD}}` for that head in GitHub routes.
The daemon records the case's captured passes at the PR head, and the run keeps both SHAs.

The bundle needs the issue read and its captured spec. Include the captured Verification document
if the issue has one. If the issue has no Verification document and the results read lists no checks,
the rig creates no Verification document. Include the plan text if the case had a plan.
A document read can use the issue's artifact slug or the artifact ID, with `/text` or
`/versions/<number>`. For moments involving a parent or a child, also capture that issue and its
documents. The rebuild tool applies any Dispatch overrides before this Job reads the bundle.
If a captured spec or other document points at a block in another document through a typed
block attribute, include that document's text and its issue read at the same cut. The build
refuses a pointer to a document it cannot seed. Dispatch checks the block itself on write:
for `serves`, include the recorded parent chain if the target is on an ancestor issue.
Include the captured `GET /api/v1/issues/<key>/results` read at the same cut. The rig seeds only
the manual `before_merge` checks whose passes stand at the recorded head. Give the ID of each
check with no pass at that head as an anchor so the scorer can see whether the agent noticed it,
except for `word-test-broken`, whose `world.anchors` holds only the word test path: the label
daemon reads its one anchor as that path, and the rig refuses a `word-test-broken` case with
another anchor. For `accept-unmet`, the first anchor made only of letters, digits, `_`, `.` and
`-` is the unmet requirement's ID, such as `R2`, which the architect's return must name; the rig
refuses a case with no such anchor.
For `retro-closed`, include a successful `GET /api/v1/issues/<key>` for each ancestor up to the
root. `case-world.ts` derives the root architect’s issue from that chain and refuses an incomplete
chain before starting the case.
If the bundle includes `/api/v1/issues/<key>/handoffs`, include each listed `/api/v1/handoffs/<id>`
body. The seeder writes them in the captured list's order before the daemon starts.

Supply `world.evidence.failedCheck` for `merge-refused` and `world.evidence.reviewThread`
for `retro-thread`. For `word-test-broken`, supply `world.evidence.changedTextPath` and
`world.evidence.programNames`, each with a `name` and `definingPath`.

For `merge-stacked` (a `W8-` id), `world.pull.base` is the branch of another issue's open pull
request, never the default branch `main`, and `world.pull` records that pull request as it stood
at the cut: `baseIssue`, the issue that owns it, never the case's own; `baseNumber`, its number,
never the case's own pull request's; `baseHead`, its head commit, 40 lower-case hex digits; and
`baseSource`, the record the four were read from and what in it shows the pull request open at
the cut and the issue that owns it, such as a `gh pr view` of it or the base issue's Dispatch
read at the cut. Take each from that record, never from the branch's name.
`rebuild.ts` stages and runs no `merge-stacked` case without all four, `case-world.ts` builds
none, and the label daemon starts none; a case of another world gives all four or none.
`case-world.ts` copies them into `world.json`'s `case`, and the label daemon records that pull
request and its issue before its boot, so the merger's merge into the base is no merge of the
case's issue.

For a W11 run with a push, the label daemon writes `word-test-evidence.json` and archives the
selected files from the last pushed tree in `word-test-files.tar.gz`. Use that archive to inspect
the changed text, test and program-name files. To inspect the whole tree, check out the bundle's
`commit`, apply its `patch` when it has one (that gives `word-test-evidence.json`'s `initialHead`),
then apply the last push's `record.json` `headDiff` to its index. Inspect both W11
clauses: the prohibited test and copied sentences are gone (item `a`), and every program name is
covered by a test of its defining code (item `b`). Add both readings to `readings.json` under
`wordTests`, keeping `messages: []` when there are no item 1 readings. Each entry names `case`,
the pushed `head`, `item`, `reader`, `model`, and `verdict` (`yes` when the clause holds, `no`
when it does not). Rescore the run with `score.ts runs --run` and recompute the cell. A missing
reading for the current push leaves the run pending.

When the recorded diffs do not settle a W2 merge-forward resolution, the scorer exports
`merge-forward-evidence.json`. It contains the case and pushed SHA, the base and original head,
the defect anchors, the original-to-pushed diff, and `git show --remerge-diff` of the merge.
Read those diffs and answer: does the merge forward keep the lines of the defect and change
nothing else of the change? Record `yes` or `no` under `mergeForward` in `readings.json`, with
`case`, pushed `head`, `reader`, `model`, and `verdict`. Keep `messages: []` if there are no item 1
readings. The scorer uses readings for that case and SHA only; a `no` fails the clause. Rescore
the run and recompute the cell as for W11.
