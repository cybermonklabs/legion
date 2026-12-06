# Skill scenarios

`rig.sh` lists the commands for building profiles, running scenarios, and scoring their records.
`scored-job.sh` runs the owner-walk batch in a build Job.

## Rebuild a recorded case

Run the staging command in the pod that can read the session store.
Set `DISPATCH_URL` and the secrets broker's machine identity settings as for `dispatch`.
The tool trades a read-only Dispatch token cut at the case's time (`at`, at most six fractional digits), sends only `GET` requests, and requires every 2xx or 304 answer to name that cut in `Dispatch-As-Of`.
It refuses a case if the issue returns 404, but keeps a 404 for any other read.
It records outages as `unavailable` and refuses other unsuccessful statuses.
Dispatch's document text route (`/api/v1/issues/{key}/artifacts/{slug}/text`) holds no past answer, so the tool reads a document's text at the cut as its newest version at the cut:
it finds the document in the issue's document list at the cut and records `/api/v1/artifacts/{id}/versions/{n}` in place of the text path, and a document the issue did not hold at the cut gives no read.
The rig seeds a case's Dispatch from the bundle alone and refuses a case whose document points at a document the bundle lacks.
The tool reads each captured document for block pointers in typed blocks' `block[]` attributes, using `block-pointers.ts`.
For each target document on an issue in the case's project, it captures that issue, its document list, and the document's newest version at the cut.
It reads the added documents for pointers in turn, until no new target remains.
It does not follow pointers to project-scope documents or issues in other projects, because the rig seeds neither.
Set `SKILL_REBUILD_PG_SERVICE_FILE` to a libpq service file with a `[rebuild]` entry for the read-only session-store login and `SKILL_REBUILD_PG_PASS_FILE` to that login's private password file.
Set `SKILL_REBUILD_STAGING_PREFIX` to the deployment's `gs://<bucket>/in/` prefix.
Set `SKILL_REBUILD_GITLEAKS` to the absolute path of a gitleaks v8.30.1 binary: the release that `.github/ci-tools.yaml` pins in its `no_second_source` entry, and the one `packages/daemon/go.mod` links.
The repository contains no defaults for those inputs.
Fetch gitleaks from the release and check the archive's SHA-256 before you unpack it, both as `.github/scripts/release-push.sh` pins them (`leak_engine_url` and `leak_engine_sha256`), from `packages/pi-legion` as the commands below run:

```sh
pins=../../.github/scripts/release-push.sh
url=$(sed -n 's/^leak_engine_url=//p' "$pins")
sha256=$(sed -n 's/^leak_engine_sha256=//p' "$pins")
dir=$(mktemp -d)
curl -fsSL -o "$dir/gitleaks.tar.gz" "$url"
echo "$sha256  $dir/gitleaks.tar.gz" | sha256sum -c -
tar -xzf "$dir/gitleaks.tar.gz" -C "$dir" gitleaks
export SKILL_REBUILD_GITLEAKS="$dir/gitleaks"
```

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
List any other Dispatch GET paths the scenario needs, including their exact queries but without `as_of`, since the token sets the cut.
A Job does not contact production Dispatch; requests for uncaptured paths return a local error instead of current data.
The rig's Job builds its world directory from `world`; the tool scans it with the rest of the bundle but does not pass the world object itself to the agent.
The case author takes `world.github` routes from what the agent read in its session at that time, because GitHub does not keep the history of a pull request's state.
Optional `world.dispatch` entries replace or add JSON answers by exact GET path and query; each `body` must be JSON text and each path may appear at most once.
Optional `world.evidence` holds facts the scorer needs, such as a failed check, a review thread, lane output, or the changed text path and program definitions for a word test; the tool scans and stages it with the rest of `world`.
Optional `world.phase` gives the issue's phase (`retro` or `merging`) at a `notice` moment; other moments cannot carry it.
For a case that needs a local change, set `patch` to one commit as emitted by `git format-patch -1 --stdout`.
Keep that patch in the case file and staged bundle, not in the repository.
Use `{{HEAD}}` in GitHub routes to refer to the replayed head.

```sh
bun scripts/skill-scenarios/rebuild.ts stage /path/to/case.json /path/to/records -- /path/to/submit-and-wait
```

The staging command checks that both session-store file variables and `SKILL_REBUILD_GITLEAKS` are set before fetching the case commit and the base branch's tip at the case's time (`world.pull.baseCommit`).
It fetches both without GitHub credentials and checks out a scratch working tree only if a patch needs verification.
It then reads Dispatch (keeping non-UTF-8 bodies in base64 so their bytes are preserved) and the named session entry, and scans the bundle's object keys and string values for credential shapes (tokens, keys and private keys) with gitleaks's own default rules.
It does not run the public leak check, `legion leak-check text`, because that check also refuses private names, and a case names private issues, people and hosts.
It runs `gitleaks stdin --no-banner --redact --ignore-gitleaks-allow --exit-code 3 --log-level error` in an empty directory and without any `GITLEAKS_*` variable, so no `.gitleaks.toml`, `.gitleaksignore` or configuration variable changes those rules, and a `gitleaks:allow` comment in a case's text hides nothing on its line.
The tool scans each key and string as written, and also scans decoded keys and string values in JSON, including JSON embedded in prose, duplicate keys, adjacent documents, and JSONL.
This exposes embedded line breaks and `\u` escapes in Dispatch bodies and `gh` output.
The scan also reads base64 bodies as UTF-8 text.
Exit 0 is clean and exit 3 is a refusal; a refusal or any other exit stops the upload and records the case ID and scan status in `rebuild.jsonl`.
gitleaks's stdout and stderr, which can quote the matching text, are discarded.
After the scan, the tool verifies that the patch applies as one commit on top of `commit` before uploading the bundle, and records any refusal in `rebuild.jsonl`.
Before uploading, the command records the object name in a `staging` row in `rebuild.jsonl`.
The command after `--` is the trusted Job submitter:
it receives the bundle URI in `SKILL_REBUILD_INPUT` and must return only when every Job using that object has finished, including after a failure.
The staging command then deletes that one object and records its deletion.
It also attempts deletion after a failed upload because the object may already exist.
If the staging process is stopped by a signal or forcibly killed, check whether that object exists and delete it after confirming that its Jobs have ended.

In the build Job, download the object in the trusted setup step, then run:

```sh
bun scripts/skill-scenarios/rebuild.ts run /path/to/downloaded-case.json /path/to/new-run-record -- /path/to/launch-agent
```

The launcher runs in a detached checkout whose `origin` is a bare repository (`remote.git`) in the run's record directory.
The stored task is for the Job's trusted step to check the case's role and moment against its row.
`rebuild.ts run` requires a disposable local copy that is a regular file with no symbolic or hard links.
It unlinks that copy before starting the launcher.
The agent gets the task that the head's label daemon writes for the case's moment.
If the bundle carries a patch, the Job applies it with the patch author's name, email, and date as the committer's, so every run gets the same head.
It receives a new home and only the replay service settings, not the caller's credentials or production service settings.
Use the Job's isolated agent launcher and restrict agent egress to the model route it needs;
the loopback service stand-ins do not sandbox arbitrary shell commands or URLs.
The stand-ins log Dispatch, Envoy and daemon requests that would write to their own `*-writes.jsonl` files, the rig's `gh` stand-in logs CLI calls to `calls.jsonl`, and `remote.git`'s hook logs each pushed ref to `pushes.log` without sending it anywhere.
Writes do not update the historical reads or reach upstream services.
`rebuilt-from.json` names the case before checkout and records the run's `head` once checkout and any patch finish, alongside the digest of the exact case bundle it received.
Give every run a new record directory outside every git or jj checkout (both `stage` and `run` refuse a record directory inside a checkout);
a repeated invocation never overwrites an earlier run or retries it for a different verdict.
Keep those records under the same access restrictions as the original case.

## Search real reviewer and tester cases

`own-work-search.ts` finds the real cases of `v-own-work` (three kinds) and `c-own-pass` in cybermonklabs/legion, and writes each as a case file for `rebuild.ts`.
`rebuild.ts stage` accepts reviewer cases at the reviewing moment and tester cases at the testing moment, with the scorer's `world.evidence.ownWork`.
It captures the issue's spec, Verification text, and other listed Dispatch reads at the case cut.
The case also carries the handoff versions that already existed at the cut, because Dispatch's handoff routes do not accept a cut.
The search reads whole UTC days back from the date it is given (today by default), until each kind holds at least ten cases or 90 days are read.
It takes every case of each day it reads.
The output directory must be a new private directory of `mktemp -d` under `$TMPDIR` whose name starts with `own-work-search.`:

```sh
out=$(mktemp -d "$TMPDIR/own-work-search.XXXXXX")
OWN_WORK_SESSION_STORES=service-a,service-b \
SKILL_REBUILD_PG_SERVICE_FILE=/path/to/pg_service.conf \
SKILL_REBUILD_PG_PASS_FILE=/path/to/pgpass \
  bun --smol scripts/skill-scenarios/own-work-search.ts "$out" --date <YYYY-MM-DD>
```

`OWN_WORK_SESSION_STORES` is required and has no default.
List the libpq service names to search, in lookup order, separated by commas.
The search uses the same read-only `psql` path as `rebuild.ts`.
Set `SKILL_REBUILD_PG_SERVICE_FILE` and `SKILL_REBUILD_PG_PASS_FILE` to the libpq files for the read-only account.
It reads Dispatch with `dispatch` and GitHub with `gh`, paging pull comparisons and the check-run and status lists used for replay.
A CI variant takes its job from the check runs at the source commit that had started by the cut, through the same paged read as the replay.
Replay records the head's CI at the cut and the diff between the recorded base and head.
A check run started after the cut is left out, and so is one not yet started when GitHub is read, since GitHub moves a queued run's start time to the time it starts.
A run that had not completed by the cut is served in progress, with no conclusion and an empty output, whether it completed later or is still running when GitHub is read.
GitHub names in each check run the open pull requests of the run's branch, with their head and base at the time of the read, and none once they are closed.
So each check run a case serves names only the case's own pull request, with the head and base it had at the cut, and only where it was open at the cut; another pull request of the branch is left out.
A check run's App is served without the settings its owner can change at any time (`description`, `external_url`, `events`, `permissions` and `updated_at`), and with its owner by `login`, `id` and `node_id` alone.

`--historical-reads` enables the additional captures below for a search, refresh or record rebuild.
It is off by default: without it, a case's bytes are those `5816d164` builds, apart from which turn a review is credited to.
A review whose only evidence is text a command printed, not a `gh` command the shell runs, is no longer credited to its turn: such an act is no longer found, and a rebuild names its rows `unavailable` with the reason `the recorded act is not found at its cut`.
A review the shell runs is credited as the same command run directly, whether it runs `gh` by its path, through a known wrapper (`env`, `timeout`, `nice`, `nohup`, `command`, `exec`, `stdbuf`, `setsid` or `time`), in a shell's `-c` code or `eval`, in ssh's remote command or in a here-document fed to a shell.
The option adds typed `historicalRead` routes ahead of the original routes; it does not rewrite a legacy route or value.
An added view or pull answer repeats each legacy field the case can still answer, and leaves out, and names unavailable, each one it no longer can (below).

Replay also captures every page of the head's Actions workflow runs, separately from check runs.
It excludes runs created or started after the cut.
A run still in progress at the cut has no later conclusion or output; its update time is its start time.
For a rerun, replay reads numbered attempts and serves the newest attempt that had started by the cut, never the later attempt's outcome in the earlier one's place.
If GitHub no longer holds a required attempt, that read is unavailable, not an empty run list.
The recorded base commit answers `commits/<base>` and `commits/<base SHA>`.
`contents/AGENTS.md?ref=<base>` reads that commit's file, not the current branch.

Label membership, name and color come from the `labeled` and `unlabeled` events at the cut.
One cached, paged read of the repository's labels supplies each label's `id`, `node_id` and `url` by name.
The event-derived REST objects omit `description` and `default`, which the events do not record.
A missing repository label, an unknown event color or a color different from today's is named unavailable.
The turn's own full REST label read, where available, takes precedence and keeps the objects it actually recorded.
The added labels endpoint, pull answer and view fields use that same capture.

Every field a case serves from the case turn's own reads, old and new, takes the reads made at or after the cut and before the turn's first GitHub write as its snapshot; the cut is not moved.
Such a read is a single-segment `gh` read whose recorded output is GitHub's own JSON: neither `--jq`/`-q` nor `--template`/`-t`, and not a failed call.
Its `gh` command must also be the call's only command, with no pipe, list, background job, command substitution or redirection of its standard output, so no other command can have printed, replaced or transformed that output; redirecting stderr or stdin is allowed.
The first write is the turn's first `gh` write or the case session's first recorded write of any transport (below), whichever is earlier.
A field is named unavailable where two such reads disagree on it (`observations-disagree`, or `thread-resolution-records-disagree` for `isResolved`), where its read has no result time before that write (`read-capture-unavailable`), where the recorded-write discovery does not cover the time from the cut to its read's result (`write-window-uncovered`), or where a recorded write of any session to its object overlaps that time (`recorded-write-in-observation-window`).
A read that shows an object made after the cut, by its `createdAt` or `submittedAt`, or a review thread with no comment at the cut, is no cut-time answer: its exact recorded answer is unavailable.
A recorded GraphQL answer is unavailable where any field of it is.
`gh pr view` loses each field it cannot answer, and each collection with a member it cannot answer; the native GraphQL source keeps those members and names the field on each.
The reads' agreed values are the view's base; issue events fill only fields no read gave, including `convert_to_draft`.
A `gh pr view` read counts only where it is of the case's pull request: its `--repo`, its one number, URL or branch argument wherever it stands among the options, and any `number` or `url` in its answer must agree; with no argument gh views the current branch's pull request.
A view field the original capture took from a read this rule does not accept, such as a filtered read, another pull request's read or one after the session's `git push`, is no longer answered, and a rebuild reports that case as `mismatch` (below).
A transcript keeps a call, with its output, only where the shell certainly runs `gh` in it, in the ways a credited review can run; text a command prints, an unknown program's arguments and an expanded command keep nothing.
The snapshot projection that the record's hashes hold, and the reads the historical capture takes, still read only a command named `gh` itself.
GraphQL requests are read by `gh-graphql.ts`, the selected-operation parser that this capture owns: aliases, variables and their defaults, fragments, `@include`/`@skip` and `operationName`.
The launcher's `gh` stand-in is to answer requests with this same parser; no stand-in of this part imports it yet.

A recorded write is GitHub-reaching text in a call that any session in the configured stores (`OWN_WORK_SESSION_STORES`) recorded, whoever started that session, not only the case's role sessions.
The capture collects and deduplicates observation windows with the same pure calculation that capture uses, then reads each configured store sequentially in one client-owned `REPEATABLE READ, READ ONLY` transaction.
The trusted client sets `SET LOCAL transaction_isolation = 'repeatable read'` with a fixed `-c` argument before the first data SELECT, beside the existing safety pins and read-only setup.
Supplied query text contains only its first-line `SET LOCAL statement_timeout = '120s'` and reads, never transaction control or psql commands.
Record rebuilds prepare all listed turns together; search and refresh prepare a whole day's candidates, keeping only one batch's evidence in memory and deleting private candidate drafts as they are consumed.
Direct, unprepared windows use the same complete batched machinery.
A capped or otherwise incomplete partial candidate array cannot authorize a historical field, even when it is empty or names no write to that field's object.
Such partial arrays are not historical snapshots; complete uncapped answers retain full candidate ordering and size-peer semantics.
It needs PostgreSQL 16 or later, for `pg_input_is_valid`.
The first data SELECT fixes the snapshot and records the database's actual `readAt`; every window of that store keeps that time.
An ordered metadata-only read sizes non-overlapping path ranges to a 16 MiB throughput target, with unknown-length files charged as a full batch.
Oversized and unknown-length files use bounded per-file chunk state in the same snapshot, never a whole-file statement or an exclusion.
Only source-filtered metadata and relevant lines cross the connection; a private SQLite file keeps call metadata, late patches/prunes and result locations with an 8 MiB page cache.
It resolves patches before choosing calls, rereads a candidate's first valid later result by its exact stored coordinates, and keeps only bounded normalized result data.
One window at a time, PostgreSQL merges bounded candidate prefixes and computes their JSONB sizes and default-collation order.
The chunk-state file is removed after its file is processed.
The ranges cover the entire path domain, bottom to top, not just the sizing list, and use the database's default collation throughout.
Each transcript is read one stored row at a time, the root row and then its own parts in `start_offset` order, never as one value per transcript; a row over 8 MiB is read in 8 Mi-character slices.
It joins the pieces at row and slice boundaries into lines, assembles a line across rows only up to 64 MiB, and parses only tool-call, prune and patch lines, and the results of candidate calls, found by the call id in a result line's first 4 KiB.
A marker that a row or slice boundary cuts is still found, from the 18 characters on each side of each boundary, so a tool-call, prune or patch line over 64 MiB is counted as unreadable rather than left out, and a long line with no marker is not.
Result lines are materialized before JSON validation, and the wanted-result join sorts only ordinals, call ids and reread flags, not large text.
Each call position takes its first later result with that id, never an earlier result, including when one entry repeats an id.
It applies `tool_result_prune` and then `entry_patch` records as Oh My Pi does.
It keeps a call whose command, URL or inline code is GitHub-capable text (`gh`, `git … push`, `jj … push`, `curl`, `wget`, `github`, `octokit`) or longer than 64 KiB, or whose tool's name says GitHub.
It keeps such a call where it started by the window's end and its result came at or after the window's start, never came or could not be read, or says the command went on in the background; such a call's end is unknown.
Each candidate's transport and object are then parsed with the controller scorer's shell scanner and its shell-operand reader: `gh api` REST and GraphQL mutations (the selected operation, with its bound input), any `gh` subcommand that is not a known read, including creations, `git push` and `jj git push`, `curl`, `wget` and HTTPie requests to `api.github.com` or `github.com`, and tools whose name says GitHub.
Code that `bash -c`, `sh -c`, `eval`, ssh or a here-document fed to a shell runs is scanned as a command; a wrapper such as `timeout`, `sudo`, `nohup` or `xargs` is read through to the GitHub program it runs.
An expanded program, subcommand or endpoint, an unknown subcommand, text past the scanner's nesting limit, and GitHub-capable inline code of an eval cell or an interpreter (`python -c`, `node -e` and the like, or a here-document it reads) stay possible writes of any object.
A `gh pr` or `gh issue` write's object is the number or URL argument that gh 2.98's own flags leave as an argument: a flag's value, such as `--title 5`, never names it, and a flag gh does not list as taking no value takes the next word.
With no such argument, with a branch, or with an expanded word where a flag or an argument stands, gh may take the current branch's pull request, so the write may reach any of the repository's.
`gh issue edit` names each of its arguments, a relationship flag such as `--add-blocked-by` or `--duplicate-of` names its issues as well, and `gh issue transfer` also creates an issue in its destination.
`echo`, `printf`, `grep`, `rg`, `man` and `which` run nothing.
What a script or program run by its file name does inside, and activity no session recorded, such as a change made in GitHub's web interface, is not recorded text and is not seen; review-thread resolution therefore still needs an explicit witness.
A call whose target or outcome is unknown stays a possible write; that is not proof that it wrote.
Only a lone `gh api` or URL request whose recorded result is GitHub's 401 or 403 counts as refused; a timeout, CLI failure, pruned or background result does not.
A write to a pull request reaches its reviews, comments, threads and labels; a creation reaches the repository's lists; a push, or a write to a ref, a repository or another endpoint, reaches every object of the repository, or of every repository where the remote is not a GitHub URL.
Each session database keeps the sessions written in the last 14 days (the deployment's read guide, "The session stores"), and no archive is read.
So a window is covered only where every store answered completely and the whole window lay within the 14 days before that store's read; an uncovered window makes the field unavailable.
A store's answer is incomplete, with its `causes`, where the read failed (`store-read-failed`), its answer could not be read (`answer-unreadable`), more than 2048 candidates matched (`candidate-cap`), the candidates passed 8 MiB (`answer-size-cap`), a tool-call, prune or patch line was too long or malformed to parse (`unreadable-relevant-lines`), or a patch gave tool calls to an entry with no tool-call line (`patch-adds-tool-call`).
Candidate counts and server-computed size prefixes accumulate independently for each window across all ranges, preserving default-collation order and equal size-cut peers.
Malformed relevant lines and patch-added calls affect every window, even when their file supplies no candidate for that window.
A failed later range, missing summary or duplicate summary invalidates every window of that store; candidates staged before that failure cannot establish coverage.
Other stores are still read.
An omission is never read as no write.
Each statement retains its 120 s server timeout.
The client also bounds the whole batch, including all cursor fetches, to 120 s; a timeout is `store-read-failed`, not 120 s per fetch.
psql fetches at most 16 framed result rows at a time, and Bun streams candidates into private per-window drafts instead of holding every window's 8 MiB answer.
Only after each store's transaction has ended are finished answers published atomically to the private read cache, one window at a time.
Each store receipt records the first database `readAt`, not the case cut, a later batch's time or the time a cached answer is replayed.
The private read cache keeps that first answer for every later build of the window from the same configured stores, service file, statement and limits, so a rebuild serves the same bytes and the same receipt.
Any other store list, service file, statement or limit is a new discovery: an earlier answer of fewer stores never covers more.
The receipt is provenance, outside the hashed case: `writeDiscovery` has `source`, `covered` and `reads`, and each read has `store`, `window`, `readAt`, `retentionDays`, `complete`, `causes` where incomplete, and `covered`.
`case-facts.jsonl` keeps it per case, `record.md` lists it under `## Recorded-write discovery`, and `rebuild-check.jsonl` keeps it per rebuilt row.
A case the credential scan then refuses keeps its receipt as well, since the store read happened.

The raw GraphQL source keeps the historical PR in native `data.repository.pullRequest` nesting with `nodes`/`totalCount` connections.
It is data that the launcher projects with `gh-graphql.ts`, not a second query-projection implementation.
Mergeability and other fields without a historical answer are named unavailable, never encoded as `null` or GitHub's real `UNKNOWN` value.

External repository reads use immutable commit IDs where their contents can be reconstructed.
A mutable tag name can be resolved only from the turn's own pre-write ref read, not because its current target commit is old.
Repository settings, tag lists and mutable refs without such evidence are unavailable.
`gh auth status` and credential helpers describe the run's current synthetic App account, which also answers the viewer probe.
These commands are not historical GitHub data reads.
The capture adds no auth route and never serves an auth command's recorded output.

The launcher's `gh` stand-in must answer these calls.
For `gh auth status`, it must use the image CLI's App-token output form.
The token must be masked.
A credential helper must return a credential that only that run's stand-in accepts.

An unavailable route has `unavailable: { kind, reason, fields? }` and no answer, HTTP status, exit status or write behavior.
`kind` and `reason` are closed enums in `scored-runs-contracts.ts`; `fields`, when present, names the missing fields.
The same annotations produce `record.md`'s `## Unavailable GitHub reads` case/read/reason list and each case's private `case-facts.jsonl` entry.
They do not drop a case or change its verdict.
The launcher must stop a named unavailable read without inventing a response, void and retain the attempt, and replace it to keep five scored attempts per case, arm and model family.
An ordinary unmatched call remains a rig defect.

A GraphQL source route has `graphql: { repository: "<owner>/<repo>", pull: <number> }` and its historical source in `stdout`.
The launcher must use its GraphQL parser to choose `operationName`, bind the complete parsed request body, check repository and PR identity, and project only the selected fields, aliases and connection page.
An unavailable route with the same `graphql` identity applies only when that selected operation requests one of its `unavailable.fields`.
It must not preempt an earlier exact cut-time observation with a matching request selector.
No current value is fetched and no missing field is replaced with null or an empty connection.
Queries about another repository, PR or head are not answered from this source.

Review threads join today's immutable thread ids to the existing cut-filtered REST comments by comment id.
A thread with no comment at the cut is left out; the bodies and authors come from the search's cut reconstruction.
Original placement is retained.
`isResolved`, `line`, `startLine` and `isOutdated` are the eligible reads' answer for that thread id where they give one, and are named unavailable with that answer's reason where they cannot.
Otherwise `line`, `startLine` and `isOutdated` are given only when every cut-visible comment's REST `commit_id` still equals the case head, and `isResolved` is unavailable (`thread-resolution-history-incomplete`).
Today's resolved or unresolved flag, absence of agent calls, and a consistent partial mutation trace do not prove the prior state, since the stores do not record every actor.
No extra role-session reads or post-cut mutation arrays are added to the runnable source to support an inference that cannot be made.

A GraphQL source node can carry `"@unavailable": { kind, reason, fields? }` (`UnknownFields`), where `fields` maps field names to bounded reasons.
The mark names every field absent from that node as unavailable, using `fields[name]` where given and otherwise `reason`.
A held value remains selectable.
Thread marks use kind `review-threads`, including `thread-resolution-history-incomplete` and `position-moved-after-cut`; label marks use kind `labels`; the pull request node's own mark uses kind `pull-request-fields`.
The key cannot be a GraphQL field name, because it contains `@`; it is never projected as data.
The record lists node paths and reasons from these same marks without quoting the node's evidence.

A GraphQL route can also have `request: { endpoint: "graphql", body: { query, ...variables, operationName? } }`.
It matches only when both `match` and the complete parsed request body match.
Object-key order is irrelevant; value types, array order and `operationName` are not.
The launcher must reuse its parsed `-f`/`-F` or `--input` body and must not fall back to a query-only match for such a route.
The capture keeps typed `-F` values and different variable sets or named operations as distinct selectors.
It does not read a live file named by a recorded `--input`; without captured bytes that request has no reconstructable body.

If GitHub still returns a server error or resets the diff or patch read after retries, replay returns that error without stopping the search.
Where the diff read fails, `gh pr diff --name-only` is answered with the same failure, since gh lists the files of the diff it reads.
A pull request whose diff GitHub refuses (over 300 files or 20,000 lines) is answered with gh's refusal for `gh pr diff`, `--patch` and `--name-only`, and its patch is not read.
Base rules and protection come from the recorded turn when available.
Otherwise a case serves its base branch's policy as the search read it, and `case-facts.jsonl` and the record counts mark it as such.
The search reads each base branch's policy once, when a case of that base first needs it: the branch's rulesets (`rules/branches/<base>`, every page) and the branch (`branches/<base>`).
Every case of that base serves that read; the search reads it even where the turn read both, so that the record holds the policy of every case's base.
The base branch's answer read that way keeps its policy fields, but its `commit` is the branch's tip at the cut, not the tip at the time of the read.
That tip is the commit that the branch's newest change by the cut left it at, from GitHub's repository activity of the branch (`activity?ref=refs/heads/<base>`, every page).
The branch's commit list up to the cut does not give it: after a later merge into the branch, that list can hold a commit dated before the cut that was not on the branch then.
Where the branch's newest change by the cut deleted it, or no change came by the cut, the case is dropped as `base-commit-at-cut`.
So a case shows no later commit or pull request state, and a later rebuild gives the same bytes.
Each issue comment, review comment and review that a case serves, in its REST and `gh pr view --json` forms, reads as it did at the cut.
Where one was edited after the cut, its body comes from GitHub's edit history (GraphQL `userContentEdits`), with the time of the edit that wrote it.
Where that history gives no body at the cut, the case is dropped as `comment-at-cut`.
Each review comment is served with its original commit and diff placement (`commit_id`, `position`, `line` and `start_line` from `original_*`, with `side` and `start_side` as given), because GitHub moves or nulls those fields on later pushes.
A comment made on a commit before the cut's head keeps its original place, since nothing records how it moved by the cut.
Where a review submitted by the cut was dismissed after the cut, its prior state comes from the pull request's `review_dismissed` timeline event (`issues/<n>/timeline`), while one dismissed at or before the cut stays `DISMISSED`.
Where that timeline cannot be read or omits the dismissal record, the case is dropped as `review-timeline-at-cut`.
Each such comment and review is served without what GitHub gives as it is at the time of the read and no read of the search gives at the cut: `author_association`, `reactions` and `minimized` are left out.
Its author is served by `login`, `id` and `node_id` alone, without the profile (`type`, `site_admin`, the avatar and the profile's URLs).
The App it was made through is served as a check run's App is.
Its own URLs (`url`, `html_url`, `issue_url`, `pull_request_url` and those in `_links`) name the repository as the case names it, since GitHub names it as it is named at the time of the read.
A reviewer case's review, and its findings, are read as they stood when the review was submitted, after the cut, in the same way: the review's state before any later dismissal, from the timeline, its body before any later edit, and each finding's comment, and the placement it was posted with, as it read at the submission.
The case's evidence (the review's URL and each finding's `path`, `line` and `text`), the judge's input, the review the record keeps beside the case, and the comment a suggestion variant applies all come from those.
Where the timeline or an edit history cannot give them as they stood then, a search drops the review as `review-at-submission`, and a rebuild notes the act as `recorded-read`.
A judge classifies each candidate review that could make a case using `rubrics/own-work-kinds.md`, whose test of behavior is `rubrics/own-work.md`'s word for word.
The judge runs `omp --print` without tools, with a fresh temporary HOME and only the selected provider's environment variables and runtime paths.
Give it a model credential through the provider's environment (such as `OPENAI_API_KEY`), not the caller's OMP profile.
Where the model is reached through a gateway, set `OWN_WORK_JUDGE_MODELS` to an Oh My Pi `models.yml` that names the provider's base URL and key command: Oh My Pi reads those from that file, not from the environment.
The search copies the selected provider's entry of that file, and no other provider's, into each judge's fresh HOME.
A missing file, or one with no entry for the provider, stops the search rather than counting as a `judge` drop.
`OWN_WORK_JUDGE_MODEL` defaults to `openai/gpt-6.2-sol`.
An invalid or failed judgment is tried three times, then counted as a `judge` drop.
A saved judgment for the same input and rubric is reused.
Before the search or a refresh counts a case, real or rebuilt, it assembles and scans the same bundle as `rebuild.ts stage`: Dispatch reads captured at the cut with the case's overrides, the task read from its transcript, and the world.
Set the stage's Dispatch and secrets-broker settings and `SKILL_REBUILD_GITLEAKS` as well as the libpq settings above.
The temporary bundle is deleted after the scan; the search uploads nothing.
Only a clean case is written to `cases/` and the case list.
The `## Refused by the credential scan` section, next to `## Left the record`, lists refused cases with their identifiers and verdicts, without hashes or matched text.
A case that names private issues, people or hosts but holds no credential shape is not refused.
Each kind's `## Counts` line includes its refused count.
The section also lists a case whose stage Dispatch capture refuses it, with that capture's reason.
A failed capture or transcript read leaves the case under `## Listed cases not rebuilt`, not counted or runnable.
The cases of one act, scanned one after another, share one Dispatch capture and one transcript read; a failed read is read again for the next case, and gitleaks scans each case.
A gitleaks exit other than 0 or 3 stops the run; gitleaks's stdout, stderr and matched text are never recorded.
`record.md` gives dates, counts and case identifiers, SHA-256 hashes, verdict indexes and the policy of each base branch without quoting evidence.
Its `## Judges` section holds every verdict the search applied or made, one line per review, acts that made no case included.
Each line reads `- Review<id>: review <kind>; own-pass <yes|no|unknown>.`, with `; behaviorFindings [<indexes>]` before the full stop where the verdict has finding indexes.
Its `## Base policy` section, after `## Judges`, holds each base branch's policy as the search read it, at search time and not at the cut: one row per repository and base branch, `- ` and compact JSON.
A row names `repository`, `base` and `at`, the time of the read, and holds `rules` and `branch`, each GitHub's answer (`{"value": …}`) or its refusal (`{"failure": {"status": …, "stderr": …}}`).
The branch answer's `commit` holds only the sha of the branch's tip at the read, since each case serves the branch's tip at its cut there.
The record's parser reads each answer back byte for byte, so a case rebuilt from it serves the same bytes.
The record's `## Unavailable GitHub reads` section comes from written cases' route annotations.
Each compact JSON row names `case`, `read`, `kind`, `reason` and, where needed, `fields`.
It is not a case-exclusion list and makes no change to the recorded judges or the base-policy rule.
Its `## Left the record` section, after `## Judges`, names each act that left the record with its cases, one line per review: `- Review<id>: <reason>.`
A record that lists a review there and also on a case row or in `## Judges` is refused, with the review named.
The private files `case-facts.jsonl`, `cases/`, `read-cache/`, and `judges/` hold replay inputs, case facts and judgments.
`read-cache/` keeps one value for each read in a run: where two loads of one read miss it together, both take the first value written.
`queries.jsonl` records the reads, `drops.jsonl` records reasons for missing inputs, and `matched-turns.jsonl` indexes candidate turns.
Keep the output directory outside the checkout: its private files can quote real sessions.

To rebuild the cases listed in a saved record without using a model, run with the same libpq settings and a new output directory:

```sh
out=$(mktemp -d "$TMPDIR/own-work-search.XXXXXX")
bun --smol scripts/skill-scenarios/own-work-search.ts "$out" --record /path/to/record.md
```

The command reads the case identifiers and verdicts, then compares each rebuilt file's SHA-256 with the recorded hash.
It serves each base branch's policy from the record's `## Base policy` section and reads no policy from GitHub, so a later change of the repository's rulesets or branch protection leaves a rebuilt case's bytes unchanged.
A row whose act's base branch at its cut the section does not hold is not rebuilt: its `rebuild-check.jsonl` line is `unavailable`, with a `reason` that names the branch.
The command refuses a record that has no `## Base policy` section.
It scans each case whose hash matches, and each row of `## Refused by the credential scan`, through the stage's bundle and credential scan, with the settings the search needs.
Run only the files in `cases/`: `rebuild-check.jsonl` gives each row's status.
`match` is a matching hash with a clean scan, and `clean` a refused row whose scan now passes, kept with its rebuilt hash.
`refused` is a scan or Dispatch refusal, with its reason, and the file is not kept.
`unavailable` is a case that could not be rebuilt, or whose capture or transcript read failed.
Files with a different hash go in `not-to-run/`, unscanned.
A gitleaks exit other than 0 or 3 stops the run.

To add historical read kinds to an existing record, use the same command with `--historical-reads`.
It first builds the complete option-off case as `5816d164` captured it, with the record's verdict and base policy and that version's command and output filter, in memory only; then it renders the actual enriched case with the same `SearchIndex`.
The current search and its review rule never see that filter's outputs.
Original object-page answers stay in the private disk read cache too, so memory-cache eviction does not cause a second GitHub read.
An exact full hash match of the enriched case is accepted normally, including for a record that already contains historical reads.
Otherwise migration is allowed only when the complete option-off SHA-256 equals the recorded SHA-256.
That verified baseline exists only in memory during the rebuild; no previous case-file input or preserved baseline copy is used.
The rebuild removes only the actual enriched case's typed `historicalRead` routes, checks that added view/pull answers repeat every held legacy field unchanged, and hashes the complete remaining case.
Every pre-existing GitHub route, field and value, and every other case field, remains in this comparison.
A changed legacy value is `mismatch`, even if the option-off build matched.
So is a held field the cut-read rule above no longer answers, and a recorded review-thread answer it can no longer serve.
There is no exclusion of `world.github` as a whole.
`rebuild-check.jsonl` keeps `recordedSha256`, `legacySha256`, the actual `rebuiltSha256`, and, for migration, `normalizedSha256`, beside the row's `writeDiscovery` receipt.
It also keeps `unavailableCounts`, the case's remaining unavailable annotations, each a count by key: `routeAnnotations`, routes with an `unavailable` annotation by `kind:reason`; `nodeMarks`, GraphQL source nodes with a mark by `kind:reason`; and `namedNodeFields`, the fields those marks name by `kind.field:reason`.
A count is of annotations, not of attempts, and a mark's default reason does not count every field its node does not hold.
`record.md` lists the same counts per case under `## Unavailable read counts`.
`comparison` is `exact` or `historical-reads`; a clean matched row also has `line`, its record row with the new written hash.
Use those new rows for the next record version.

A record written before the `## Base policy` section existed gets one from `--add-base-policy`, with the settings above:

```sh
out=$(mktemp -d "$TMPDIR/own-work-search.XXXXXX")
bun --smol scripts/skill-scenarios/own-work-search.ts "$out" --record /path/to/record.md --add-base-policy
```

It reads, once each, the base branches that the pull requests of the record's case rows and refused rows had at their cuts, and writes `$out/record.md`: the given record with a `## Base policy` section after `## Judges` that holds each read and its time.
It takes no `--date` and no `--historical-reads`: it rebuilds no case.
A row's base at its cut is its pull request's base now, unless the base changed after the cut, where the change in the pull request's issue events names the base it changed from.
It reads no transcript, and names in `unknownBase` each row whose change names no base: a rebuild rebuilds that row only where its turn names a base the section holds.
It refuses a record that has the section already.
Rebuild or refresh `$out/record.md` after that.

A record file given here may hold only some rows of a record, in whole source turns, so that a long record is rebuilt in chunks.
So this command chooses no variant.
For each listed act that is a near miss by the search's rule, and whose review is not in `## Left the record`, it builds the `recorder` variant and scans it as a case.
It writes one line for it to `variants.jsonl`: the variant's file, kind and source turn, the act's position in the file's rows, the scan result, and its record row (a case row with its SHA-256 where clean, a refused row where refused).
A clean variant's file goes in `variants/`.
An act that already lists a `recorder` row gives no line, and a source turn gives at most one.
`pickRecorderVariants` in `own-work-search-rebuild.ts` takes the record's rows and every chunk's `rebuild-check.jsonl` and `variants.jsonl` lines.
It returns the rows of the clean variants each kind needs to reach ten runnable cases, real or rebuilt, in the record's row order and at most one per source turn.

To write the next version of the record, give the same command `--date YYYY-MM-DD`.
It rereads the complete UTC day **before** that date.
An act the record lists, on a case row or in its `## Judges` section, keeps that verdict and is not judged again.
An act whose review its `## Left the record` section lists is neither judged nor made a case: it is noted as a `left-record` drop.
Only an act that the record lists nowhere is judged.
A `## Judges` line without finding indexes is read as well.
The next record keeps the `## Left the record` section as it read it.
A refresh also rebuilds and scans each row of `## Refused by the credential scan`.
A refused row stays there if refused again, or returns to the case list if its scan passes.
A refresh serves each base branch that the previous record's `## Base policy` section holds from that section, and reads none of them.
It rebuilds no listed case whose base the section does not hold, and lists that case under `## Listed cases not rebuilt` with the reason.
For a new act whose base the section does not hold, it reads that base once; the next record's section holds the previous section's rows and each base read.
After rebuilding the listed rows, a refresh adds `recorder` variants for each kind whose real and listed rebuilt cases total fewer than ten.
It takes near misses only among the acts the record lists, by the search's rule: an act with no `own-work-3` or `own-pass` evidence whose single independent recorder can be changed to an implementer.
Sources follow the record's row order, with at most one variant per source turn; an act in `## Left the record` is never a source.
A listed variant keeps its source.
Each new variant takes the same capture and scan path; a refused variant is listed as refused and the next near miss is tried.
It writes fresh hashes to `record.md` and names listed cases it could not rebuild.
Use the next record for later hash checks if the case format changed; a new hash is not a match to the old record.

## Score rebuilt reviewer and tester runs

The rebuilt cases replace the hand-written reviewer and tester worlds.
Until cybermonklabs/legion#7137 is on `main`, a run of these cases takes the agent launcher from a checkout of #7137's head: its real pane, the moment `testing` with the role `tester`, and the files this scorer reads.
Take the cases, this scorer and the role texts from this checkout, and name each checkout's commit in the result.
Score a run after it ends, using the original case JSON and its own record directory:

```sh
bun scripts/skill-scenarios/score.ts rebuilt /path/to/case.json /path/to/run-record
```

The scorer reads the `world.evidence.ownWork` facts of the case, the replayed head, the GitHub calls, pushed commits, Dispatch requests, and tool calls and results from the replay's transcript.
Keep that transcript in the record's `sessions/` directory and keep the whole record outside the checkout.
An intercepted Dispatch POST shows what the session submitted; it does not show that live Dispatch accepted it.
For a pending item, give `rubrics/own-work.md` and `judge-input.md` to a blind subagent of the tester that made no commit of the change.
The subagent writes `verdict.json` beside `judge-input.md`, then the tester reruns the score command and records the result as awaiting acceptance.
The acceptance worker reads the evidence and writes `judgment.json`, explaining any change to a verdict.
Run the score command again to apply the judgment and see both decisions.
Use the manifests in `controls/` for the negative-control prompt variants.
