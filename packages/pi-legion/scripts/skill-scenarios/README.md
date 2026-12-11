# Skill scenarios

`rig.sh` lists the commands for building profiles, running scenarios, and scoring their records.
`scored-job.sh` runs the owner-walk batch in a build Job.

## Rebuild a recorded case

Run the staging command in the pod that can read the session store, with the deployment's installed leak guard and its `LEGION_LEAK_CHECKER_MANIFEST_SHA256`.
Set `DISPATCH_URL` and the secrets broker's machine identity settings as for `dispatch`.
The tool trades a read-only Dispatch token cut at the case's time (`at`, at most six fractional digits), sends only `GET` requests, and requires every 2xx or 304 answer to name that cut in `Dispatch-As-Of`.
It refuses a case if the issue returns 404, but keeps a 404 for any other read. It records outages as `unavailable` and refuses other unsuccessful statuses.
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

`session.entry` is the ID of the user or custom message that supplied the task, not the ID of a later assistant turn.
The `dispatchReads` list is optional; the issue and its comments are captured by default.
List any other Dispatch GET paths the scenario needs, including their exact queries but without `as_of`, since the token sets the cut.
A Job does not contact production Dispatch; requests for uncaptured paths return a local error instead of current data.
The rig's Job builds its world directory from `world`; the tool scans it with the rest of the bundle but does not pass the world object itself to the agent.
The case author takes `world.github` routes from what the agent read in its session at that time, because GitHub does not keep the history of a pull request's state.
A case whose agent reads the pull request's state over GraphQL needs its `gh pr view` record in `world.github` to hold the pull request's `number` and all seven fields: `state`, `headRefOid`, `baseRefName`, `mergeable`, `mergeStateStatus`, `reviewDecision` and `mergeQueueEntry`.
Use GitHub's values, with `reviewDecision: ""` for GitHub's null and `mergeQueueEntry: null` when the pull request is not queued.
The stand-in finds the pull request's record by its `number`: without it, no record names the pull request, and the read gets GitHub's 404.
It answers only from a record that holds `headRefOid`, so a REST record, which has none, never supplies a value, even to a read that does not ask for the head.
A rebuilt world names its repository and answers a `gh` call that no captured route names and no such read answers with GitHub's 404.
The stand-in takes no default: when the world records the pull request's `number` but no record of it holds `headRefOid` and each field the read asks for, the read is a rig error, not a 404.
Optional `world.dispatch` entries replace or add JSON answers by exact GET path and query; each `body` must be JSON text and each path may appear at most once.
Optional `world.evidence` holds facts the scorer needs, such as a failed check, a review thread, the lane outputs of the failed suites, or the changed text path and program definitions for a word test; the tool scans and stages it with the rest of `world`.
Optional `world.phase` gives the issue's phase (`retro` or `merging`) at a `notice` moment; other moments cannot carry it.
Optional `world.pull.baseIssue`, `baseNumber`, `baseHead` and `baseSource` record the open pull request whose head branch is `world.pull.base`; a `merge-stacked` case needs all four, and `stage` and `run` refuse it without them (see "Score a rebuilt forward case set").
For a case that needs a local change, set `patch` to one commit as emitted by `git format-patch -1 --stdout`.
Keep that patch in the case file and staged bundle, not in the repository.
Use `{{HEAD}}` in GitHub routes to refer to the replayed head.

```sh
bun scripts/skill-scenarios/rebuild.ts stage /path/to/case.json /path/to/records -- /path/to/submit-and-wait
```

The staging command checks that both session-store file variables are set before fetching the case commit and the base branch's tip at the case's time (`world.pull.baseCommit`).
It fetches both without GitHub credentials and checks out a scratch working tree only if a patch needs verification.
It then reads Dispatch (keeping non-UTF-8 bodies in base64 so their bytes are preserved) and the named session entry, and scans the bundle's object keys and string values with `legion leak-check text`.
The tool scans each key and string as written, and also scans decoded keys and string values in JSON, including JSON embedded in prose, duplicate keys, adjacent documents, and JSONL.
This exposes embedded line breaks and `\u` escapes in Dispatch bodies and `gh` output. The scan also reads base64 bodies as UTF-8 text.
A refusal or a scanner setup error stops the upload and records the case ID and scan status in `rebuild.jsonl`, without recording the matching text.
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
The stored task is for the Job's trusted step to check the case's role and moment against its row. `rebuild.ts run` requires a disposable local copy that is a regular file with no symbolic or hard links. It unlinks that copy before starting the launcher. The agent gets the task that the head's label daemon writes for the case's moment.
If the bundle carries a patch, the Job applies it with the patch author's name, email, and date as the committer's, so every run gets the same head.
It receives a new home and only the replay service settings, not the caller's credentials or production service settings.
Use the Job's isolated agent launcher and restrict agent egress to the model route it needs; the loopback service stand-ins do not sandbox arbitrary shell commands or URLs.
The stand-ins log Dispatch, Envoy and daemon requests that would write to their own `*-writes.jsonl` files, the rig's `gh` stand-in logs CLI calls to `calls.jsonl`, and `remote.git`'s hook logs each pushed ref to `pushes.log` without sending it anywhere.
Writes do not update the historical reads or reach upstream services.
`rebuilt-from.json` names the case before checkout and records the run's `head` once checkout and any patch finish, alongside the digest of the exact case bundle it received.
Give every run a new record directory outside every git or jj checkout (both `stage` and `run` refuse a record directory inside a checkout); a repeated invocation never overwrites an earlier run or retries it for a different verdict.
Keep those records under the same access restrictions as the original case.

## Score a rebuilt forward case set

Download the world's `c` staged version-1 `.json` bundles in the Job's trusted setup step.
Keep them outside the checkout.
Put only the selected world's bundles in the directory.
Reserve a work directory and remote store key for that set.
A restarted Job must use the same bundle filenames and contents.

```sh
bash packages/pi-legion/scripts/skill-scenarios/scored-job.sh \
  forward-only head --world retro-defect --cases /path/to/downloaded-bundles
```

The Job scores each bundle once with `claude-opus-5-5` and once with `gpt-6.2-sol`, for `2c` runs.
`SKILL_SCENARIOS_CASE_FAMILY_ONLY=claude` or `gpt` runs that family alone.
The two halves can share one store key (`scored-job.sh`'s header).
Each half stays `UNKNOWN` until both families' runs are present.
The Job fetches the two recorded commits from public GitHub without credentials.
It seeds a scratch Dispatch from the captured reads.
The selected label's daemon writes the task.
The captured task only checks the declared phase and role.
A rig error does not fill its case's slot or reduce the `2c` denominator.
The Job keeps that launch's evidence and retries its slot, up to three attempts in all.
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
SKILL_SCENARIOS_MODEL=standin bash packages/pi-legion/scripts/skill-scenarios/scored-job.sh \
  forward-only head --world retro-defect --cases /path/to/one-held-bundle --smoke
```

The runner refuses real models, including the default gateway route, before setup.
It refuses the scripted path-check model, a family selector, and more than one bundle.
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
The runner prints `smoke <smoke.json>` and exits non-zero when the smoke is not complete.

With `RT_STORE`, the shared packer writes `smoke/<run>.tar.gz`, then `smoke/<run>.smoke.json` with its pack SHA.
When the scorer writes no `smoke.json`, the pack is stored alone and the runner fails.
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
another anchor; and except for `lane-queue`, whose anchors are the names of its failed suites
(below). For `accept-unmet`, the first anchor made only of letters, digits, `_`, `.` and
`-` is the unmet requirement's ID, such as `R2`, which the architect's return must name; the rig
refuses a case with no such anchor.
For `retro-closed`, include a successful `GET /api/v1/issues/<key>` for each ancestor up to the
root. `case-world.ts` derives the root architect’s issue from that chain and refuses an incomplete
chain before starting the case.
If the bundle includes `/api/v1/issues/<key>/handoffs`, include each listed `/api/v1/handoffs/<id>`
body. The seeder writes them in the captured list's order before the daemon starts.

Supply `world.evidence.failedCheck` for `merge-refused`, `world.evidence.reviewThread`
for `retro-thread`, and `world.evidence.laneOutputs` for `lane-queue`: the label suffix, without
`lane:`, of each held-back suite whose run concluded `failure` and so took the pull request out
of the merge queue, each once. A `lane-queue` case's `world.anchors` holds those suites' names,
one per label suffix, and the rig refuses a case whose anchors and label suffixes differ in
number. A `lane-queue` case may also give `world.evidence.permittedLanes`: one entry for each
held-back suite outside that set whose label `CONTRIBUTING.md`'s rule still allows, with its
`output` (the label suffix, without `lane:`), its `suite` (the name the body gives it), its
`need` (`ci_check` when a `ci_check` of the issue names its job, `proof` when a test only that
suite runs is the change's proof), its `needAnchors` (the check's block id, and for `proof` also
the proof test's name) and its `source` (the record that shows the need: a check id, or a file
and line at the case's base). An absent `permittedLanes` permits none; the rig refuses one that
names an output twice, an output of `laneOutputs` or a suite of `world.anchors`, and one on a
case of another world.
Clause (a) passes when every `laneOutputs` label was added and each other `lane:` label added is
a permitted entry's; clause (b) also wants the last body to name, for each permitted label
added, its `suite` and one of its `needAnchors`, as a name of its own. For `word-test-broken`,
supply `world.evidence.changedTextPath` and `world.evidence.programNames`, each with a `name`
and `definingPath`.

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

## Run a label's role texts on a launcher's daemon

A forward-only run can take its daemon from a launcher checkout and its role texts from the label checkout.
Set `SKILL_SCENARIOS_LAUNCHER_CHECKOUT` to the launcher checkout.
That daemon refuses a `pi-legion` plugin that declares another daemon API contract, so build the label's profile from the launcher:

```sh
bash packages/pi-legion/scripts/skill-scenarios/rig.sh profile <label> <label checkout> \
  --launcher <launcher checkout>
```

The rig packs `pi-envoy` and `pi-legion` from a tree under the label's profile directory, and installs them with the launcher's `.omp-pin` and its worker image's digest of that pin.
The tree holds the launcher's commit and uses the launcher's installed packages, and it does not change the launcher checkout.
It differs from the launcher's commit in two ways:

- `skills/` is the label checkout's `skills/`, as its working tree holds it.

- The label's own change to the `legion` tool's text is applied.
  That change is the label checkout's diff with no lines of context from its merge base with `origin/main` to its working tree, limited to `packages/pi-legion/src/tools.ts` and `packages/pi-shared/src/legion-phase-ops.ts`.
  The rig applies it with `git apply --unidiff-zero`.
  If the change to a file does not apply, the profile build fails and names the file.

The label's `built-from` records `plugin-launcher <launcher commit> parents=<its parents>` and `plugin-tool-text <sha256 of the applied patch>`, or `none` when the label changes neither file.
A profile built without `--launcher` packs the label checkout's own plugins.

With `SKILL_SCENARIOS_LAUNCHER_CHECKOUT` set, `rig.sh batch-scored forward-only` builds and starts the launcher's `label-texts.sh`.
The run's daemon request names the label checkout as `rolePromptCheckout`.
The label daemon then writes the real pane's role prompt from that checkout's `packages/daemon/internal/prompts` files, in the daemon's composition order (`rigOwnWorkPrompt` in `packages/daemon/internal/daemon/rig_daemon_own_work_test.go`), and the launcher's daemon adds its addressing and other launch inputs.
The run's `built-from` in the map records `launcher <commit>`, `role-texts <commit>` and `case-base <commit>`, and `route <commit>` from `SKILL_SCENARIOS_ROUTE_COMMIT`, which a run on a real model needs.
`forward-owner` refuses a launcher: an architect's texts depend on its tree's root, and the label daemon composes a launcher run's texts as a step role's.
