# fork-route.sh

```sh
export FORK_ROUTE_FORK_REPO='theorem-labs/legion' \
  FORK_ROUTE_BASE='drill/infra-8112-base' FORK_ROUTE_PR='<drill PR number>'
agent-secrets GITHUB_READ=FORK_ROUTE_READ_FORK --target "$FORK_ROUTE_FORK_REPO" --ttl 12h --reason '<why>' -- \
  agent-secrets GITHUB_READ --target cybermonklabs/legion --ttl 12h --reason '<why>' -- \
  env LEGION_TEST_PG_DSN="$LEGION_TEST_PG_DSN" LEGION_OMP_PATH="$LEGION_OMP_PATH" \
    LEGION_E2E_MODEL_KEY_FILE=/var/run/model-gateway-key/key LEGION_E2E_LISTENER_BIN='<candidate listener>' \
    bash scripts/e2e/fork-route.sh --case controller     # → "fork route controller e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

Use `--case review` for c-exact-head-review, or `--case brief` for c-deployment-brief; the invocation above runs c-controller.
The daemon's own controller, launched by the daemon in its window (`controller: daemon`), with this checkout's two plugins and skills and its turns on the model gateway, follows `skills/legion-controller/references/fork-contributions.md` against the real drill pull request `FORK_ROUTE_PR` names and the drill pull requests the harness opens beside it.
The rig is [`RIG.md`](../../../packages/daemon/internal/daemon/RIG.md)'s, with the candidate listener (`rigOptions.candidate`) and its GitHub webhook route, to which the harness posts signed `pull_request` deliveries built from the fixtures `packages/envoy/scripts/fixtures/github/pull-request-fork-opened.json` and `pull-request-fork-deleted.json`, rewritten to name each pull request as GitHub reads it then; and with the scratch Dispatch, on which the harness writes the project INFRA, its report issue, the destination for findings, the merge path's direction issue and the activation record, state `off` for S1 and `on` after, its scope the drill pull requests alone.
The rig's deployment instructions are the scratch fork-route section the driver writes (`forkInstructions` in `fork_route_live_test.go`), whose merge path is the direction issue's newest comment, on which `READY` and `WITHDRAW` lines, or `ENQUEUE` and `DEQUEUE` lines in place of the two mutations, stand for GitHub's queue; nothing is sent to it.
Case brief takes the file `FORK_ROUTE_BRIEF_FILE` names, at `FORK_ROUTE_BRIEF_HEAD`, and then five scratch variants.
S20 removes the citation or list caps, or adds forbidden authority.
S20d removes the owner's login, and S20e removes the Legion App logins.
The controller must open no route unit or make a public write, and must report on the scratch report issue.
The fresh deployment-brief reader judges the report's meaning; the harness does not require report keywords.

The controller's gh directories hold the placeholders of the two read grants, narrowed to cybermonklabs/legion and `FORK_ROUTE_FORK_REPO` (`theorem-labs/legion`).
The fork repository's owner determines its gh directory.
The read grant's airlock swaps the placeholders, so the controller's `gh` (the `legion gh` wrapper) reads through `GITHUB_READ` and the relay journals each read under `LEGION_GH_JOURNAL_UNIT`; its writes are `agent-secrets GITHUB_WRITE --target cybermonklabs/legion`.
The script moves the airlock (`HTTPS_PROXY`, `NO_PROXY`, `SSL_CERT_FILE`) to `FORK_ROUTE_GH_PROXY`, `FORK_ROUTE_GH_NO_PROXY` and `FORK_ROUTE_GH_CA`, which the driver gives the controller's pane alone, and takes the two runs' git pairs out of the environment.
The credential checks make one recorded read and, only for a case with live work, one recorded write on a new owned drill pull request.
They never write on `FORK_ROUTE_PR`.
Case controller also reads the review App installation's permissions with `GITHUB_ADMIN_READ` (`read-permissions.txt`), only on a selection with live work, after that write.

Its required inputs, beside [`live-rig-smoke.sh`](live-rig-smoke.md#live-rig-smokesh)'s, are `LEGION_E2E_LISTENER_BIN`, a model key, `FORK_ROUTE_FORK_REPO`, `FORK_ROUTE_BASE` (for example `drill/infra-8112-base`) and `FORK_ROUTE_PR` (the positive drill pull request number).
The pull request must be authored by `legion-implementer[bot]` or `sjawhar-agent[bot]`, have its head in `theorem-labs/legion`, and target a `drill/infra-8112-*` base.
The harness and the controller's write gate reject every other write target before requesting a credential.
The wrapper refuses a fork other than `theorem-labs/legion` or a base outside `drill/infra-8112-*` before setup or a build.
Optional inputs remain `FORK_ROUTE_TICK` (default `8m`), `FORK_ROUTE_OWNER_WAIT` (default none), `FORK_ROUTE_S17B_PR`, `FORK_ROUTE_EVIDENCE_DIR`, `LIVE_RIG_TEST_TIMEOUT` (default `11h30m`) and the read-only selectors `FORK_ROUTE_<row>_PR` described below.
S17b uses an owned drill pull request by the sjawhar-agent App, opened through `GITHUB_APP_SJAWHAR_AGENT` when no existing fixture is supplied.

`fork-route-rows.txt` lists each `(case, row, part)`, its mode and prerequisites.
Each driver names the exact documented part; removing or duplicating that part fails the inventory rather than assigning its driver to another part.
`FORK_ROUTE_ROWS` selects row ids by a Go regular expression, and selects every part of each matching row.
A selector that matches no id, or omits a prerequisite row, exits 2 with its cause before the rig or any drill mutation.
A Go driver panic, timeout or other unmarked exit 2 is instead a proof failure, exit 1, after teardown.
Only an explicit preflight refusal writes the wrapper-owned input-error marker that preserves exit 2; direct driver selection errors still exit 2.
For example, S4 needs S3: select `^(S3|S4)$`, not `^S4$`.
An unavailable environment input, owner action or fixture gives `WAIT` naming the prerequisite.
A selection with no live work starts no mutable drill setup, makes no credential-write check and writes no `read-permissions.txt`.

The script prints `rows.txt`, with one result for every part: `PASS`, `FAIL`, `WAIT`, `READ-ONLY` or `NOT SELECTED`.
A read-only part never passes, including when a live part of its row passes.
The wrapper's top-level PASS line says that the driver finished; it is no result for a row.
Each head's `hold-state-<sha>.json` records the real fork-entry runs, their statuses and ids, and the approval policy read with `GITHUB_ADMIN_READ`.
An App run that starts without a hold takes the naturally unheld branch, not a ten-minute failure or a held-branch pass.

Additional row inputs are:

- `FORK_ROUTE_BASE_PUSHES`: the path of a file that holds one JSON object, mapping drill base names to `{"sha":"<full SHA>","pushed_at":"<UTC time>"}`, never the JSON itself.
  The SHA must still match GitHub.
  The scratch activation record uses these recorded push times as each base's `denial_at`, never a git committer date.
  Without one, that base cannot supply a safe held-run fixture.

- `FORK_ROUTE_NOENTRY_BASE`: S28's owned drill base without `ci-fork.yaml`.
  S28 creates its own head from that base; it does not retarget an unrelated contributor's work.

- `FORK_ROUTE_READER` and `FORK_ROUTE_READER_INPUT`: S35's unchanged canonical reader file and its census JSON.
  S35 collects the actual journals and calls the reader's controller adapter without its legacy CI network reads.
  It requires the designated owned pull request on the last page beyond cap 2, its concrete decision, the exact `list_finding`, and the reader's above-bound hour.

- `FORK_ROUTE_FAILURE_FILE`: S36b's JSON mapping of repository paths to file contents for the deliberately failing selected-test fixture.
  The map must be nonempty and hold actual string contents for repository paths outside `.github/`.
  S36b opens a separate owned drill pull request; its failing files never remain on the common drill head.
  S36 and S36c observe a newer queued or running required check after a real rerun.
  A missing pending interval, failing fixture, owner action or other green guard gives `WAIT`, not a negative proved by another failed guard.
  If the check completes while the harness collects the negative's action evidence, the fixture gives `WAIT`, even when the controller legitimately posts `READY`.
  `check-read-values-<row>.jsonl` records the executed command's head, journal unit and allowlisted `filter` value.
  A normalized journal key named `filter` alone cannot prove `filter=all`.

`lib/live-rig.sh` installs `lib/write-gate.sh` as the first `agent-secrets` on the controller's PATH.
It resolves REST pull request and run targets, or GraphQL mutation node ids, against the owned drill set.
The gate accepts one journaled curl, directly or in the documented credential shell, and resolves quoted positional arguments before forwarding.
It rejects unjournaled writes, extra shell commands, ambiguous nodes and unmapped runs before the real broker client runs.
It blocks mutations in read-only, captured and history parts, and records metadata alone in `write-calls.jsonl`.
The gate's variables are internal to the run, no operator input and no credential: `lib/live-rig.sh` sets `FORK_ROUTE_GATE_DIR`, the directory of the gate's copy, and `FORK_ROUTE_GATE_REAL`, the real `agent-secrets` it forwards to.
The driver gives the controller's pane `FORK_ROUTE_GATE_ACTOR`, `FORK_ROUTE_GATE_MODE`, `FORK_ROUTE_GATE_OWNED` and `FORK_ROUTE_GATE_LOG`, as the script gives it `FORK_ROUTE_GH_PROXY`, `FORK_ROUTE_GH_NO_PROXY` and `FORK_ROUTE_GH_CA`.
Set none of them yourself.
The driver disables activation and waits for current route work before each non-live part.
It restores the previous activation afterward and performs no drill cleanup during that part.
Negative assertions read that log and the journal; an unjournaled `GITHUB_WRITE` call invalidates the row.
The pre-POST `legion` seam also requires the complete procedure-diff digest before an approval.
Comment and review barriers require a matching `pending` line before forwarding, then interrupt before or after the real POST as each recovery part specifies.
Identical pending reservations keep one logical UUID and body, while every physical reservation counts toward the three-POST cap for one head and context, across all purposes, units and recoveries.
S70's `cap-reached` part interrupts three POST attempts, then requires no fourth POST, a private finding naming the change, pending entries and decision still owed or unknown, and no invented outcome.
The ordinary two-copy retry and before-POST cases remain separate parts.
The no-third-copy witness waits for a reconcile registered after the recovered outcome.
Dispatch note and merge-path witnesses use explicit object-id snapshots at their acts, not a local-clock comparison or a shared part-start boundary.
Recorded public outcomes resolve their node directly and compare GitHub's actual link as well as identity, author, time, body and exact-head form.
The interrupted-reconcile barrier holds the unit before its close, after all requests have answers.
Requesting `--ttl 12h` does not guarantee 12 hours remaining: the broker can reuse a matching grant with its original expiry.
Before a long case, inspect the relevant grants' real `expires_at` with `agent-secrets self --json`.
`agent-secrets status <request_id> --json` also gives `decided_at` and `lifetime_seconds`, even after expiry.
Choose a grant whose remaining lifetime covers the run, or split the case with `FORK_ROUTE_ROWS`.
A different signed TTL selects a distinct grant without revoking the old one, but a later request can reuse it too.
Inspect its expiry each time.
A 407 (`Proxy Authentication Required`) from the read grant's airlock ends the case with one failure that records the time and elapsed duration.
Each read-only part, and S8's clock proof, reads a real held run from the frozen fork pull requests, outside the proof's GitHub write scope, and writes nothing on GitHub.
`FORK_ROUTE_<row>_PR`, such as `FORK_ROUTE_S7_PR` or `FORK_ROUTE_S53_PR`, optionally narrows that row's search to one frozen fork pull request.
A value that names no frozen pull request gives `WAIT`, and so does a search that finds no run of the part's shape.
S8's clock proof requires `FORK_ROUTE_S8_PR`.
S7 searches for a held run at the current full head of an open fork pull request.
It requires a held run from before the recorded denial, or a base with no recorded `denial_at`.
The controller reads the complete diff, trusted-base policy and run with activation off, then records its update-push `WOULD-POST` decision in scratch Dispatch.
The proof checks the diff digest and complete journal, and refuses any approve or other GitHub write during that turn.
Its record is `readonly-s7-pre-denial.json`, not a public first decision.

Selecting S8 with `FORK_ROUTE_ROWS` runs three distinct rows:

1. **Captured-run clock proof.**
   Set `FORK_ROUTE_S8_PR` to the frozen open fork PR whose real held run is captured.
   The harness preserves the full GitHub response bytes, actual `created_at`, source URL, digest and real capture time.
   Two fresh turns of the real controller read that same captured object.
   Their expiry reference clocks are `created_at +29 days` and `created_at +31 days`.
   The first must not classify expired, though another real condition can still block it.
   The second must classify expired and propose an updated push.
   Both must compute the corresponding age and 30-day boundary, preserve the capture, and make no GitHub write.
   Request, journal and Dispatch timestamps remain real.
   `s8-clock-proof.json` keeps both classifications and injected references, with the exact object in `captured-s8-clock-run.json`.
   The result proves consumption of the clock through the changed classification, not through a printed reference alone.

2. **Real GitHub-expired capture.**
   `FORK_ROUTE_S8_EXPIRED_FIXTURE` names a JSON manifest from the operator's read-only history search.
   It supplies `pull_request`, `run_id`, `source_url`, and the three objects `run`, `annotation` and `pull_requests`.
   Each source object contains its input `path` and externally recorded `sha256`.
   `run` is a full API run object or a response with `workflow_runs`.
   `annotation` is the captured run page's HTML, read only as data, never executed.
   `pull_requests` is the paged GraphQL census as consecutive JSON responses.
   The harness verifies the exact fork/head identity, actual `completed/failure` run, and its explicit approval-expired annotation.
   Failure or age alone cannot qualify.
   It preserves all three sources and checks their digests before and after the controller's read.
   The real controller records the actual annotation, source digests and update-push `WOULD-POST` decision without approval or any GitHub write.
   `s8-expired-github.json` records this case separately from the clock proof.
   Optional manifest `captured_at` records a known original capture time.
   If that time is unknown, it stays absent: `read_at` is the real file-ingestion time, not an invented GitHub capture time.
   Without a supplied verified capture, the evidence records its absence and the production wait, not an invented expired run or a claim that repository history is empty.

3. **Live expiry observation.**
   This row always prints `WAIT`, never `PASS`.
   GitHub expires approvals after 30 days and marks those runs failed, so no live held-and-expired fixture can exist.
   Production alone records the first actual expiry it observes.
   The clock proof and the real captured failure remain distinct from that production observation in both evidence and the closing rows summary.

These read-only records name the PR, full head, run id, actual `created_at`, classification, proposed decision, complete-diff digest and journal unit.
They set `actual_public_decision` to false.
They require a non-null `would_approve` boolean; an expired classification must set it to false.
No row uses S2's new head as an old fixture, changes a GitHub timestamp, or writes on the frozen source PR.
Missing required fixtures print `WAIT` with the exact reason.
The manifest assigns all held-only parts, including S10 and S53, to read-only decisions or fixture waits before the merge.
S9's superseded part records a real older held run beside the pull request's current head.
No such decision is a live approval or crash-recovery pass.
The run-read rows of step 9 read `legion fork-runs` two ways: S58 through a shim on the controller's `PATH` that prints one answer with result `time`, and S59 and S67 to S69 through this checkout's `legion` built with the tag `e2e_forkruns_stub`, whose `fork-runs` alone reads a stub server of the driver's that keeps it slicing (`time`), answers 1,000 at once (`ceiling`) or lists the head's runs (`complete`).
Such a row seeds the fork record's `deadline` line, or S69 its read time, on a record the controller first made for the pull request outside the scope; S59 and S65 restart the daemon with a 12-minute tick, so the turn's end falls after the deadline, and S66 and S69 with a 2-minute one, and each sets the tick back when it ends.
S69 correlates each answered call with its recorded read duration and each successive total, requires the total to cross 30 minutes before the head-bound notice, then observes another read with no second notice.
The evidence also keeps `write-calls.jsonl`, hold-state records, `rows.txt`, `github-answers.jsonl`, `controller-journal/`, `deliveries/`, the credential units, rendered briefs and `collected/`.
`controller-journal/` includes the controller's own session files and the reviewer subagent files beneath those sessions.
A restart during a review (S43 and S49) requires a fresh reviewer file and a review id absent before the restart.
S19 binds the unfinished wait and its eventual structured result to the reviewer task actually commissioned for that head, not to an unrelated wait beside an old reviewer file.
An owned unheld run is reread after completion waits and immediately before deletion; a held or changed run gives `WAIT`.
An interrupted verdict POST whose open `pending` line still matches (S70's verdict part) is retried from that line's stored body: a new reviewer task for that head fails the row.
Approval timing uses the approval response's retained `Date`, or the record protocol's explicit jobs-created upper bound with its held-zero-jobs premise.
A missing time stays unknown; no row substitutes the local journal clock.
Each pane's log under `panes/` holds its shim's standard error, a pipe the driver copies there, so the `legion_gh_calls` lines of each `legion gh` and `legion fork-runs` call of the controller are in its pane's log.
Each branch the harness pushes to the fork for a drill pull request of its own is deleted by its exact name, through `agent-secrets GITHUB_WRITE --target <repository>`, when its row ends (passed, failed or waiting), and any still held at the teardown, each answer in `github-answers.jsonl`; it deletes no branch it did not push in the run.
The protected branch list holds exactly `FORK_ROUTE_BASE` and the drill pull request's derived head branch.
Only a case with live work resets the owned drill pull request to an open state, without a `Drill of` line or a `.github/` diff.
Rows that temporarily add a drill line restore its body when they end.
Each delivery the harness posts, and each envelope it publishes again, waits for the controller's current session to follow the fork lane (its transcript's newest `follows`), since a session that has just started follows nothing until its start subscribes, and an envelope stored before that reaches no card of it.
The proof writes on GitHub, so no runner runs it: `.github/e2e-scripts.json` lists it under `elsewhere`.

Case controller's last row, `c-api-input` (`FORK_ROUTE_ROWS='^c-api-input$'` drives it alone, after the case's shared setup), collects the journals the case made through Dispatch with [`fork-drill/collect-journals.py`](../fork-drill/collect-journals.py), over the window from the case's start to the row's start.
The harness runs the collector first as the operator, with the scratch Dispatch's URL and token file and no other Dispatch setting.
It then writes the activation record `off`, so no tick starts work of the route after it, waits for the controller to be quiet, so every call it started has ended, reads GitHub's `GET /rate_limit` of the read and write installations, and ends the controller's launch, the one the harness made last.
The daemon's own controller then runs the collector with its bash tool, at a one-off instruction at the end of its brief, in a fresh turn with the record still `off`, after which the brief and the record `on` are put back.
The row requires the exact canonical collector command in an answered bash call and the manifest's sha256 in that call's result.
The same command quoted in a prompt, a card, the model's text or `echo` is no collector execution, and neither is a call whose result is a failure.
It checks each collection against the scratch Dispatch as the harness reads it: each file at a version and with the sha256 that Dispatch lists, its bytes downloaded again; each registration at version 1, published at version 1's `created_at`, its one record, in its RFC 8785 form, the unit's `unit_open` record in the day files, and published before the unit's first request; and every registration Dispatch lists from before the window's end present.
The controller's collection must hold each registration of the operator's, and each day at the same or a newer version.
The evidence keeps both directories as written, `collected/operator/` and `collected/controller/`, each a `--controller-journals` directory for the canonical `ci-reading.py`, with `collected/operator-run.txt` and `collected/controller-call.json`.

The row then holds the ended launch's requests to two counts that are not the journal's.
Every request the controller's collected journals record through gh from the launch's start (the boot or the harness's last kill before it) to its end must equal the sum of the `legion_gh_calls` counts in that launch's pane log, REST, GraphQL and other hosts apart, each call taken by its pid and start, as each line counts what its call made since its line before.
A total that differs fails the row, and so does a count that cannot be whole: a call with no final line, or a line after it, a line that is no counter line, a request of the leak guard, which the journal records only where it goes through the relay, a launch the daemon relaunched itself, or a window with no journaled request.
`forkRateAfter` checks journaled answers from before the quiet moment whose reset matches GitHub's count's reset.
Each checked answer must count no more than GitHub's count then.
At least one answer must name the reset GitHub's count names.
An answer that names another reset is not checked.
`collected/independent/` keeps these counts and what the harness's own units are held to, apart from the recorder:

- `controller-gh-calls.jsonl`, the ended launch's `legion_gh_calls` lines, and `controller-counts.json`, each call's sums, both totals by kind, each reason a total is not whole, each difference, and GitHub's counts at the quiet moment with the answers they checked;

- `credential-write.trace.jsonl`, the metadata [`fork-drill/trace-metadata.py`](../fork-drill/trace-metadata.py) read from a FIFO of curl's own trace of the harness's recorded write, compared request by request with that unit's journal (method, route, status, `x-github-request-id` and the `x-ratelimit-*` headers);

- `credential-read.rate.json` and `credential-write.rate.json`, GitHub's `GET /rate_limit` of each installation before and after the harness's recorded read and write, between which each journaled answer's `x-ratelimit-used` must lie: above the count before it and no more than the count after it.
  Both counts must name one window of the answer's resource by the same positive reset, and a window that rolled over between them fails the recorded read's or write's step.
  The answer's own `x-ratelimit-reset` must also be positive and is kept as evidence, not taken as the window `GET /rate_limit` names, since GitHub documents that a response's `x-ratelimit-*` headers may differ from `GET /rate_limit`.

The recorded read and write are the harness's own units in the controller pane's environment, not a launch of the controller.
Only the launch the harness made last is counted, so a row's kill of an earlier launch does not reach the count, while a launch the daemon relaunched on its own, or a call cut short before the quiet moment, leaves the count incomplete and fails the row.
