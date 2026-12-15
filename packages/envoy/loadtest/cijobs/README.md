# CI job collection

This package collects the records needed to measure CI jobs and preserves every response as a raw answer envelope.
The `ci-jobs` command exposes `population`, `census`, `collect`, `upload`, `next-at`, `sweep-readings`, `summarize`, `verify`, `projection`, `reread` and `scrub`.
Each subcommand has `-h` help.
`summarize` counts the collected records into the inventory, `verify` holds an inventory to its evidence, and `reread` collects one day of named repositories again and compares it.
A successful collection exit means that every scheduled read has a result or a recorded cause, not that the inventory is complete.

## Broker routes

Every GitHub-reading command defaults to `-route broker`.
There is no runtime `gh` route or fallback after a refused request.
The `gh api -i` commands in the capture README describe how older fixtures were captured, not how collection runs.

Run each installation's command inside an owner-scoped `GITHUB_READ` grant.
`NewHTTPTransport` reads `GITHUB_READ` once and unsets it before log readers or Dispatch can start a subprocess.
The HTTP client uses `http.ProxyFromEnvironment` and Go's certificate handling, including `SSL_CERT_FILE`.
Requests carry the bearer only in memory, the GitHub JSON Accept header and API version `2022-11-28`.
The client refuses absolute API paths and does not follow redirects.
Request headers are never saved.
Response fields and error text that echo the placeholder are redacted.

`Router` selects a route by owner before making a request.
`-primary-owners <owner,owner>` names owners reached by the primary grant and defaults to the population's installation owners.
A restored collection can recover its installation owner from the uploaded state.
Other owners use `BrokerTransport` only when the operator supplies `-alternate-profile <PROFILE>` and `-alternate-reason <reason>`.
The profile must match `^[A-Z][A-Z0-9_]*$`; no alternate deployment profile is built in.
That transport runs the broker with the repository as its target and sends curl its Authorization header on standard input.
It consumes and unsets the alternate credential inside the broker child.
A missing or refused route remains an unread source with its cause.

A proxy 407 ends the batch with its read still pending and its admitted request charged.
The command does not renew a grant inside that batch or mark the repository inaccessible.
A new invocation obtains a new grant through the outer broker command.
A proxy 503 takes the same bounded backoff as a transport failure.
CONNECT refusals retain their proxy response status, headers and body.

## Population

```sh
agent-secrets GITHUB_READ --target "$owner" \
  --reason "$issue: $owner ci-jobs population, read-only collection" -- \
  "$TMPDIR/ci-jobs" population -project "$project" -dir "$dir" \
  -installation "$installation"
```

Use one invocation per installation because each grant is owner-scoped.
All invocations merge into the collection directory's `population.json`.
The command first reads the daemon's logs with `kubectl -n legion logs -l app=legion-infra-daemon -c legion --tail=-1`.
Cloud Logging is the fallback, with `--freshness=30m`, the supplied project and filters for the daemon, configured App and installation-list or legacy rate messages.
The raw log response is also saved as `population-source.json` outside the checkout.

The newest valid `github_installation_list` line supplies one atomic installation set, including a successful empty set.
The file records its source, timestamp, original snapshot and evidence.
A partial or malformed latest snapshot, or a later refused-list line, leaves the source incomplete.
A later complete snapshot replaces the installation set rather than mixing installations from different snapshots.
Legacy `github_rate_reading` lines supply provisional names only.
Their proof is exactly `provisional: no github_installation_list record; the github_rate_reading lines carry no pass boundary`.
Refused-list lines and lines without an installation supply no installation.
Neither matching times nor repeated sets establish completeness.
The live inventory still requires the deployed producer's independent proof; derived snapshot fixtures do not supply it.

The command lists every page of the selected installation's `installation/repositories?per_page=100` endpoint.
It retains those answers in `ci-population-<installation>-<nnnnn>.tar.gz` files and records their hashes in `population.json`.
Population pages append to one compressed open part for the installation.
The part closes at the 20 MiB default threshold, before an append would exceed 25 MiB, on completion, or when the command pauses or stops.
Every closed part has a name, byte count, SHA-256 and answer sequence range in the installation's manifest.
Resume verifies and retains older single-answer parts, then appends new answers to a new part without re-reading completed pages.
The operator supplies every authorized exclusion explicitly:

```sh
ci-jobs population -project "$project" -dir "$dir" -installation "$installation" \
  -exclude-repo '<owner>/<repository>' \
  -exclude-reason '<the authorization or repository policy>'
```

Run that command inside the same broker grant as the first example.
`-exclude-repo` is repeatable and requires `-exclude-reason`.
The private population file records the full repository name and reason.
`collect` skips an excluded entry before making any repository endpoint call.
No deployment-specific exclusion name is built into this public package.

## Census

```sh
agent-secrets GITHUB_READ --target "$owner" \
  --reason "$issue: $owner ci-jobs census, estimate the collection reads" -- \
  "$TMPDIR/ci-jobs" census -dir "$dir" -installation "$installation" \
  -window-end "$window_end"
```

`-window-end` is an RFC3339 UTC midnight ending in `Z`.
A census uses one `per_page=1` probe over the whole discovery range for each non-excluded repository.
A repository whose probe returns zero needs no daily probes.
For a repository with runs, the census reads the seven daily window ranges and splits any range above 1,000 down to one second.
It saves its progress and raw response parts locally.
It uses the same installation admission ledger as population and collection.

Standard output is JSON and standard error is a short table.
Measured request counts are separate from estimates for discovery pages, jobs, missing attempts, earlier attempt records, environments, deployments/statuses, approvals, commits, pulls, branches, retained history, check-suite pages and per-suite check-run pages.
The JSON records the assumptions behind the estimates and the hours at 20% of the observed installation limit.
Observed collection page counts update the estimates when a saved collection exists.
They are GitHub requests alone: an answer from an Actions-history directory is not one.
The estimates are planning inputs, never observed job counts or a completeness proof.

Census answers use the same appendable gzip/tar records and 20 MiB closure rule as population.
The saved `open_part` records only the synced answer frontier.
A resumed command discards bytes after that frontier.
Completion, pause and stop close the part and save its hash and sequence range in `ci-census-<installation>.json`.
Both input commands retain their existing closed single-answer parts unchanged.

## One collection batch

```sh
agent-secrets GITHUB_READ --target "$owner" \
  --reason "$issue: $owner ci-jobs collect, paced read-only collection" -- \
  "$TMPDIR/ci-jobs" collect -dir "$dir" -installation "$installation" \
  -window-end "$window_end" \
  -part-bytes 20971520 -batch-seconds 110
```

The first batch fixes the seven complete UTC days before `-window-end` and a discovery start 65 days before the window's start.
A later invocation with another window end exits 2.
The installation's state is `ci-collection-state-<installation>.json`.
This command only saves local parts and progress; it never calls Dispatch.
`-max-calls <n>` is an optional additional batch bound for a smoke run; zero leaves admission to the pacer.
`-actions-state <dir>` and `-actions-records <dir>` answer some Actions reads from directories instead of GitHub; see the next section.
`-batch-seconds` is an admission cutoff, not a deadline that cancels an admitted read.
The default is 110 seconds, and the existing range of 1 through 170 seconds remains accepted.
The actual cutoff is the earlier of the requested cutoff and 110 seconds from batch start, including setup.
Every built-in transport has a fixed 60-second per-read timeout, so the last admitted read stays inside the 170-second envelope.
The pacer's separate 170-second end guard remains in place.
An admitted read may finish after the requested cutoff; its complete answer is still saved.

Phase A completes for every repository before Phase B begins.
It reads all environment pages, splitting discovery ranges and preserving each final range's page-one count, rows, pages and proof result.
Only runs updated at or after the window's start get job reads.
All job pages use `filter=all`.
Missing attempts get their own job pages, and every earlier attempt gets its own run-attempt record.
A jobs or attempt 404 omits the entire run and triggers one run read to distinguish a missing run from a failed read.
The previously read job pages remain raw evidence but do not authorize a partial count of that run.

A repository with a `required_reviewers` environment gets every qualifying run's approval history, independently of deployments or job joins.
The compact run state retains the latest run start and creation timestamps needed for an approval-only model's later choice of time.
Deployment and status reads retain their own pagination and discovery bounds.
A refused deployment/status read remains `deployments refused` for that repository with its answer sequence, call and status.
It does not prevent approval reads or mark the whole repository unreadable.
Other refusals are scoped to their source; a refused run list marks the repository unreadable.
The later summary resolves positive approval evidence and job joins from the saved records.
Once a run has no later collection read, the cursor retains only omissions, unresolved work and non-empty approval-history time bases.
Other completed run details remain solely in the hashed raw parts, with a settled-run counter in state.
Discovery SHAs have one state copy in the deduplicated frame rather than a second copy on every run cursor.

Phase B reads window commits, updated pull requests and every current branch tip, without a protected-branch filter.
It combines their SHAs with discovery run heads and traverses reachable commit history from each unique retained root without a date cutoff.
Only completed history traversals enter the visited closure, so a restart cannot mistake a partial page for a completed shared history.
A root already in that closure needs no second traversal.
The state retains the ref-list time, roots, visited SHAs and failed histories.

A fixed seed orders the deduplicated frame and selects up to 200 readable heads.
Every sampled head's check suites are enumerated through every page.
Each suite's check runs are read with `filter=all`, through every page, rather than using the commit endpoint's capped suite view.
The state retains suite and page proofs and deduplicated check-run ids.
Superseded records remain in raw answers for the later counter.
A 422 or another missing required read stays an incompleteness cause even when another head replaces it in the sample.
The retained frame cannot reconstruct unobservable deleted or force-replaced history; the later inventory must state that model boundary.

Each batch logs its start and final budget reading as JSON and writes one final JSON line to standard output.
The final line includes installation, start/end, calls, `actions_state_answers`, exit, `next_at`, repository/run progress and the last `x-ratelimit-remaining` and `x-ratelimit-limit`.
`calls` counts GitHub requests alone.

| Exit | Meaning |
| --- | --- |
| 0 | All scheduled work is settled |
| 10 | More work remains; wait until `next_at` and invoke a new batch |
| 20 | Six lasting secondary-limit answers stopped the installation; explicit authorization is required |
| 1 | A state or part write failed; no unsaved progress is durable |
| 2 | Invalid flags or a different fixed window |

## Answers from an Actions-history directory

`collect -actions-state <dir>` names a directory in the Actions-history cache format: runs.tsv and jobs/DAY.tsv.
`-actions-records <dir>`, which needs `-actions-state`, names beside it the records directory of the same owner: the whole job and attempt records the cache's lines come from.
Both come from the loader, theorem-labs/agent-infra's `spend/github-actions/load.sh`, which `.github/workflows/spend-github-actions.yaml` runs every hour.
The cache directory is that workflow's artifact `spend-github-actions-state` for theorem-labs and `spend-github-actions-cybermonklabs-state` for cybermonklabs; the records directory is a copy of the loader's records bucket, `gs://theorem-app-spend-actions-records/<owner>/`.
agent-infra's `superfans/scanners/actions_state.py download --owner <owner> --dir <dir>` fetches the newest artifact the workflow uploaded on `main`, and `actions_state.py records --repo <owner>/<name> --from <day> --to <day> --dir <dir>` copies a repository's days of the bucket into the records directory's layout.
For the repositories of the directory's owner, the collector takes these reads from the two directories and sends them to GitHub no more:

- a run list (`actions/runs?created=<from>..<to>`) whose range lies inside the repository's span and holds no run of it;

- a jobs read (`actions/runs/<run>/jobs?filter=all`) of a run whose `run_attempt` in runs.tsv equals the one the run list gave and whose conclusion in runs.tsv is not `action_required`, when every one of those attempts is held: as having no job, or, with the records, by its job records, each of which names that attempt;

- an attempt's jobs read (`actions/runs/<run>/attempts/<n>/jobs`) of an attempt held as having no job, or, with the records, by its job records.

Every other read goes to GitHub as before: another owner's repository, a range that reaches past the span, a run list that holds a run, an earlier attempt's read (`actions/runs/<run>/attempts/<n>`), a job or attempt the directories do not hold, the current attempt of a run still going, the jobs read of a run held for approval, and every other purpose.
GitHub fills an attempt's record, like a run's, with the pull requests open for its head and the repository's current description when it answers the read, so the record the loader kept differs from GitHub's answer once one of them changes: an earlier attempt's read goes to GitHub.
A completed run can be re-run as its next attempt, and the loader reads a completed run again only while it lies inside its listing's overlap, so runs.tsv can hold a run at an attempt GitHub has since passed.
So a run list that holds a run goes to GitHub, and the attempt count it gives decides which attempts a jobs read needs.
A jobs read whose run GitHub lists at another attempt than runs.tsv goes to GitHub too, even when the records hold each of its attempts: runs.tsv's conclusion is that of runs.tsv's attempt, so only for a run listed at that attempt does it say whether the run is held for approval.
The loader writes an attempt's records before its lines, so a loader run whose cache was not saved can leave records of an attempt runs.tsv does not reach.
GitHub holds a fork's run for a maintainer's approval as a completed attempt with the conclusion `action_required` and no job, and approval gives the same run its next attempt.
So the held attempt's marker still answers that attempt's jobs read, but the run's jobs read goes to GitHub.
Without the records, a read whose answer holds a job record goes to GitHub even when the directory holds that job.
The counting rules read fields the cache lacks: a job's `created_at` and `steps`, and the whole compact bytes of each job record, from which the inventory takes its sizes and the projection its encoder input.
The records hold them, and the collector builds each answer as GitHub sends it: `total_count`, then the page's records, `per_page` of them on each page, a run's jobs attempt after attempt.
The rest goes to GitHub because the records cannot say what GitHub would send:

- how `filter=all` lists an attempt whose job names another attempt is not known;

- an attempt whose job records are fewer or more than its lines in the job file is held by neither.

So the inventory, its verification and the projection of a collection read through the directories are those of the same collection read from GitHub alone.

The directory holds these files, each line tab-separated:

- `owner`: the organization whose runs it holds.

- `listed.tsv`: a repository's bare name, then the start and the end of its last listing in epoch seconds.
  runs.tsv holds every run of the repository created in that span, apart from the days the loader has cut from runs.tsv since.

- `runs.tsv`: one line per run, of 19 or 21 columns.
  The collector reads the first 11: repository bare name, run id, workflow id, workflow path, status, `created_at`, `updated_at`, conclusion of the latest attempt, `run_attempt`, `head_sha` and event.
  The later columns are the head branch, the pull request's number, base ref and base SHA, the head repository's owner, the called workflows, the run name, the merge commit, and optionally the actor and the triggering actor.

- `jobs/YYYY-MM-DD.tsv`: the job lines of each finished attempt of the runs created on that UTC day: run id, attempt, job id, status, `started_at`, `completed_at`, labels joined by commas, runner name, runner group name, conclusion and job name.
  An attempt with no job has the one marker line `<run id>`, `<attempt>`, `-`, `none`.
  The current attempt of a run still going has no line.
  The loader writes no empty job file, so an empty one is outside the format: it would say nothing of its day.

A repository's span starts at the later of its listing's start and a day the job files give, and ends at its listing's end.
That day is the first day of the newest unbroken run of job-file days, or the day after the newest job file of that run that holds a run runs.tsv lacks.
The loader cuts runs.tsv at 00:00Z of a day, and deletes the job files of the days before it only when its run finishes.
A loader run with a past window adds job files of days before the cut and deletes none, so a day with no job file ends the run.
The first run list the directory could answer reads the job files of that run of days to find that day.
The command reads `owner`, listed.tsv and runs.tsv when it starts, and a job file when the collection first needs it.
A line outside the format, or an empty job file, stops it: exit 2 at the start, exit 1 for a job file.

The records directory holds three kinds of file under each repository's bare name, as runs.tsv writes it, and the UTC day of the run's `created_at`, as the bucket holds them under `<owner>/`:

- `<repository>/<day>/runs/<run>/<updated_at>.json`: the run's record, one file for each `updated_at` it was read at; the collector does not read it.

- `<repository>/<day>/jobs/<run>/<n>.jsonl`: the job records of the run's finished attempt `n`, one a line, in the order of that attempt's job pages; an attempt with no job has an empty file.

- `<repository>/<day>/attempts/<run>/<n>.json`: the record of attempt `n`, an attempt before the run's latest, as its own read gave it; the collector does not read it.

Each record is the bytes GitHub sent, or those bytes with space added outside strings.
A record the directory does not hold sends its read to GitHub.
A record file larger than 64 MiB, a record that is not JSON, and a job record whose `run_url` names another repository or run stop the collection with exit 1.
A job record that names another attempt is no refusal: a jobs read of its run goes to GitHub, and the attempt's own jobs read answers it as GitHub sent it.
A list read of many pages builds its list once, at its first page, and takes each later page from it.

An answer from the directories is saved with the other answers, with `"source": "actions-state"`, status 200, no headers and the body GitHub sends.
The collector neither admits, charges nor paces it: it adds nothing to `calls`, `own_calls`, the request-charge ledger or the rate-limit reading.
The pacer's checks before each read still run, so a pause or the batch cutoff also defers a read the directory would answer.
The batch line counts these answers in `actions_state_answers`, the state by purpose in `actions_state_counts` beside `request_counts`, and the inventory in each installation's `actions_state_answers` beside its `request_counts`.
Replay applies such an answer through the same cursor without the pacer, and refuses an answer that names another source.

`testdata/actions-state/` is a small directory in this format over the synthetic world.
`go test ./loadtest/cijobs/ -run '^TestActionsStateRequestCountsOnARecordedDirectory$' -v` prints the collection's GitHub requests by purpose without it, with it, and with it and records written from that world.
With `CI_JOBS_ACTIONS_STATE=<dir>`, `CI_JOBS_ACTIONS_STATE_DAY=<YYYY-MM-DD>` and `CI_JOBS_ACTIONS_RECORDS=<dir>`, the test does so for the runs that directory records as created on that day, with those runs' records.
The fake GitHub it collects from sends a record's bytes where the records hold that record, and builds the rest from runs.tsv and the job files.
Each answer is synced to disk in the test's directory under `GOTMPDIR`, so for a day of some 25,000 runs point `GOTMPDIR` at a memory file system.

## Parts, uploads and recovery

An answer has a unique increasing installation sequence, timestamp, exact API call, purpose, relevant repository/run/attempt/range/head/suite/deployment identifiers, response status/headers and raw JSON body.
An answer from an Actions-history directory also names its `source`; a GitHub answer names none.
A non-JSON body uses `body_text`, and a transport failure uses `error` and `error_kind`.
The same shape supports resume evidence, the later summary, verification and one-day comparison.
`EncodeAnswer` writes one JSON object per line; streaming readers retain their `json.Decoder`.

A raw collection part is `ci-raw-<installation>-<nnnnn>.tar.gz` and never exceeds 25 MiB.
Its gzip members form one tar stream, allowing batches to append without recompressing earlier answers.
The local `.open` file is not an uploaded artifact.
The part closes at the configured compressed threshold, on completion, on a secondary-limit stop, or with `ci-jobs upload -flush`.
`-part-bytes 0` closes it at each batch's end.
The state records names, compressed sizes, SHA-256 values, sequence ranges and upload status.
At every close, the collector atomically saves a separate `.checkpoint` snapshot with exactly the closed parts, their hashes and the answer cursor at that close.
The local cursor may later advance into another open part without changing that snapshot.
Run `ci-jobs upload -dir "$dir" -installation "$installation" -issue "$issue"` outside the GitHub grant, after the batch exits.
Only this subcommand calls Dispatch; it needs no `GITHUB_READ` and makes no GitHub request.
It verifies each closed part's size and SHA-256 before uploading unuploaded parts in order, then uploads the newest snapshot whose parts are all uploaded.
Parts and the checkpoint snapshot are saved durably before any network upload.
Upload flags in local state change only after Dispatch confirms the corresponding upload.
The uploaded cursor is the uploaded answer frontier, not a newer local cursor with its part list filtered.
A failed part or checkpoint upload exits 1 and stops the loop, preserving local progress and the prior uploaded checkpoint.
Retry the upload command before resuming collection.
A state from an older binary can have closed unuploaded parts but no close snapshot.
The upload command sends those parts first and waits for the next close or `-flush` before publishing a checkpoint; it never invents their earlier cursor.
Population and census retain their separate input parts and manifests in the private collection directory for the inventory's evidence upload.

`DispatchUploader` uploads file artifacts and uses `doc-read`'s document token when replacing the state.
On a new pod, run `ci-jobs upload` before the first collection batch: missing local state automatically restores from Dispatch.
Use `-restore` to restore missing uploaded parts and replay orphan parts in an existing local state.
Restore refuses to overwrite an open part or unuploaded parts; upload them with `-flush` first.
Restoring downloads the latest state's named version and any missing uploaded parts, then verifies their size and hash.
It also checks for a part whose upload succeeded before its checkpoint and replays those saved answers through the request cursor without calling GitHub again.
An upload retry compares an existing part's hash instead of replacing its bytes.
A clean same-pod restart keeps its exact local progress and charges, including its open part.
Uncommitted bytes beyond the saved open-part length are not counted.

Request accounting lives separately in `ci-request-charges-<installation>.json`.
All three reading subcommands share it.
The progress file's `pace` describes its answered frontier for replay; the separate admission ledger can be newer after an interrupted request.
It records admitted calls, the reset, pod identity (`POD_UID`, or the hostname outside a pod), an unclean marker and `recovery_not_before`.
The command saves admission before sending each request and marks the batch clean only after final accounting and progress are saved.
On a new pod or after an unclean batch, no request is admitted before the later of the saved reset and recovery time plus one hour.
That wait is saved locally and cannot be shortened by restarting recovery.
Replayed lost answers consume the new window's allowance; lost raw parts never refund calls.
An uploaded secondary-limit stop survives recovery even when no part is open.
`-resume-after-limit` clears that stop only when explicitly supplied and does not bypass the recovery wait.

The pacer counts this collector's calls, never GitHub's shared Used header.
It stops at 20% of the observed limit or when remaining allowance is below half the limit.
Primary limits and `Retry-After` pause to the later reset/retry boundary.
Transport failures and 5xx answers back off for 2, 4, 8, 16 and 32 seconds, then end the batch with a five-minute wait.
Two consecutive cycles of five read failures on the same pending request reduce that page from 100 items to 50, then from 50 to 10.
The smaller size always divides the old size: page 2 at 100 becomes pages 3–4 at 50, and page 3 at 50 becomes pages 11–15 at 10.
These pages cover exactly the failed page's items, without gaps or duplicates; collection returns to a larger size only at its item boundary.
Pagination and completeness proofs use each request's actual page size, including full smaller pages and short final pages.
Each pending request persists its `per_page` and `transient_failures` across batches; an absent `per_page` means 100.
The raw answer records `request_failures`, so resume, summary and verifier replay the same retry transitions, while older answers without that field keep their original retry behavior.
Proxy grant refusals (`proxy: true` on CONNECT responses, or a broker error header) do not count toward a split; neither do rate limits, other 4xx answers or parent cancellation.
Every attempted read remains charged, whether it succeeds, fails or triggers a split, and the existing pauses still apply.
After two more failure cycles at 10 items per page, the source is recorded as a failed read with its final saved answer's sequence, exact call and status.
A failed jobs or attempt read omits the whole run, including earlier successful pages, reads its own run record once to name the cause, and lets later runs continue.
The inventory remains INCOMPLETE and names that failed run.
A parent-context cancellation ends the batch with the read pending and charged, without advancing or clearing either failure streak.
Its saved error kind is `canceled`, so replay preserves that distinction.
The transport's own 60-second timeout remains a transport failure when the parent context is still active.
A headerless secondary limit backs off for 60, 120, 240, 480 and 960 seconds across batches; the sixth records exit 20.

Before an update round, flush each installation without a GitHub grant:

```sh
ci-jobs upload -dir "$dir" -installation "$installation" \
  -issue "$issue" -flush
ci-jobs next-at -state "$dir/ci-collection-state-$installation.json"
```

A background loop gets a fresh grant for each batch, uploads outside it, then waits for `next_at`.
For one installation, run only one command at a time: batch, upload, then wait.
Never overlap upload or restore with a reader for that installation.
State and snapshots use atomic saves, so each reader sees the complete old file or the complete new file.

```sh
while :; do
  agent-secrets GITHUB_READ --target "$owner" \
    --reason "$issue: $owner ci-jobs collect, paced read-only collection" -- \
    "$TMPDIR/ci-jobs" collect -dir "$dir" -installation "$installation" \
    -window-end "$window_end" \
    -part-bytes 20971520 -batch-seconds 110 >>"$dir/batches.jsonl"
  code=$?
  case "$code" in
    0|10|20)
      "$TMPDIR/ci-jobs" upload -dir "$dir" -installation "$installation" \
        -issue "$issue" || break
      ;;
    *) break ;;
  esac
  case "$code" in
    0) break ;;
    10)
      next=$("$TMPDIR/ci-jobs" next-at -state "$dir/ci-collection-state-$installation.json") || break
      delay=$(( $(date -u -d "$next" +%s) - $(date -u +%s) ))
      if [ "$delay" -gt 0 ]; then sleep "$delay"; fi
      ;;
    *) break ;;
  esac
done
```

Keep `$dir`, its population/census inputs and its batch log on the private issue volume, never in the public repository.
Do not resume an exit-20 job without the operator's authorization.

## Sweep readings

```sh
ci-jobs sweep-readings -project "$project" \
  -relay-service "$relay_service" -from 2026-12-07T21:00:00Z \
  -to 2026-12-07T22:00:00Z -dir "$sweep_dir"
```

Project and relay service names are required runtime inputs.
Repeat `-relay-service` for each relay service in the delivery population.
The command uses Google Application Default Credentials for the deployed read identity.
It does not acquire a personal identity or a GitHub grant.
Credentials stay in memory and Authorization headers, never in saved records.
Use a new private evidence directory for each reading.
The command refuses to replace an existing reading.

Cloud Logging's `entries:list` names the `k8s_container` resource type with the container, so Logging can use its container index.
It reads newest entries first, through every page, including empty pages with a next-page token.
The model orders the observations itself, so the read order changes no count or cadence.
It filters `textPayload` and parses slog's logfmt fields.
Only the exact summary and failed messages count as sweeps.
The resuming message is not a second sweep.
Copied log entries are deduplicated by timestamp, pod and text.
Requests are not deduplicated by GUID across sweeps.

For sweeps with summaries, the observed request range is `redelivered + request_refused` through that sum plus `rate_limited + expired`.
Failed sweeps have no summary counts.
Each adds a MODEL contribution equal to the sweep's own request cap, `SweepRequestCap`, which is 300.
In `packages/envoy/internal/dispatch/redeliver/sweep.go`, `defaultRequests` is 300, and `Sweeper.MaxRequests` "caps redelivery requests per sweep; zero is 300".
Only `sweep_test.go` sets `MaxRequests` in this repository, so Dispatch runs with the 300 default.
So failed sweeps × 300 is an upper end that the code proves, even where the busiest summary sweep sent fewer requests.
The reading keeps the measured summary range, the busiest summary sweep's upper end as an observation, the cap, and the model part's share of the axis in percent.
A window with failed sweeps and no summary sweep still gets this model.
Only a window with no sweep line at all leaves the request axis unknown.
The profile basis is the summary upper end plus this failed-sweep model.

Managed Prometheus reads `max by (pod)` of the stream's last sequence at both endpoints.
The result keeps every pod's end-minus-start and uses the maximum replica delta for writes, never a sum of replicas or `rate()` of the raw series.
A sequence delta counts writes, not retained messages.
An empty endpoint, a changed pod set or a sequence reset leaves writes unknown.

Cloud Monitoring reads every request-count page for the exact relay service names and sums their interval values.
Both integer and double point values are accepted.
An empty source or a zero delivery denominator leaves the failure share unknown.
The share uses the profile's redelivery total, including the failed-sweep model.
It applies to every event kind because these sources do not identify a kind.

The list-request MODEL records the measured cadence, including failed sweeps.
It uses 100 attempts per page and one first page per observed sweep.
The delivery-dependent part is the relay delivery count times the mean listing horizon divided by the mean sweep gap and by 100.
The steady horizon is 66 minutes, the first sweep uses 72 hours, and a gap can widen it.
The summary timestamp minus its `since` is a conservative horizon proxy because it includes the sweep's duration.
Failed sweeps use the largest observed summary horizon, so a window without a summary sweep leaves the list requests unknown.

`sweep-readings.json` records the window, completeness causes, summary and failed counts, observations, replica sequences and every value's measured/model label, source, command and basis.
Unknown numeric values are JSON `null`, not zero.
Each HTTP attempt is an `Answer` in `sweep-raw-<sequence>.json`, with its method, exact call, request body, size and SHA-256 in the evidence manifest.
Refusals and bounded retries retain their raw answers too.
An incomplete or refused reading exits 1 and still saves the evidence.
Keep these files on the private issue volume or Dispatch, never in this public checkout.

## Percentiles

`NearestRank` is the shared helper for CI p50 and p99 values.
For `n` ascending samples it returns the observed value at rank `ceil(p*n/100)`.
An empty sample returns zero; callers must label an empty measurement rather than treating it as observed zero.
The helper does not copy or sort its input.
`PercentileRule` names this rule for inventory and corpus metadata.

## The inventory

```sh
ci-jobs summarize -dir "$dir" -sweep "$sweep_dir/sweep-readings.json" \
  -producer-proof "$proof" -out "$out"
```

`-dir` holds `population.json`, each installation's `ci-collection-state-<installation>.json` and every part.
`-state` names the states explicitly instead; `-parts` names another parts directory.
The command writes `ci-inventory.json`, `ci-inventory-private.json`, `ci-inventory.md` and every referenced compressed JSON-lines distribution/source-evidence part in `-out`.
It finishes and hashes all parts before writing the inventory; the private map binds the exact final inventory bytes.
Copy or upload every path printed by `summarize`, preserving the relative layout and immutable file hashes.
The JSON must match `testdata/ci-inventory-v1.schema.json`, which the command embeds, and `verify` and `reread` refuse a document that does not.
Repositories, installations, runs and environments are HMAC-SHA256 opaque ids in the JSON.
The private map holds the key and the real repository, installation, run, environment and source-part names.
An opaque source-record id is reproduced from its exact saved part, answer and original record using that key, rather than duplicated in a second per-record private-name vector.
A later `summarize` into the same `-out`, or with `-key-from`, keeps the same ids.
The private map and the document name real repositories and stay on the issue volume and in Dispatch.

Counts come only from answers in parts a state names as uploaded, whose size and SHA-256 match.
An open part, an unuploaded part, a part with another hash and every later part contribute nothing, and each is a named cause.
The answers are replayed from an empty cursor through the collector's own state machine, so the saved cursor is never taken on trust.
The replay's ranges, failures, omissions and completion are the ones counted.

Each action counts at its own time in the half-open window:

- `workflow_job` `queued` at `created_at`, `in_progress` at `started_at` and `completed` at `completed_at`, each read from a job record.
  A skipped job's `in_progress` and a never-started job's absent `in_progress` are MODEL.

- `waiting` comes only from a non-empty approval entry that names one of the repository's `required_reviewers` environments.
  A collected job joined through a deployment status URL `https://github.com/<owner>/<repo>/actions/runs/<run>/job/<job>` counts once, MEASURED, at the deployment's `created_at` (a MODEL time).
  An entry with no joined job counts one MODEL waiting, whether the deployment read was refused or found no match.
  Its time is a matching deployment's `created_at`, else the run's `run_started_at`, else its `created_at`.
  The inventory lists each such entry with its opaque run, field, time and reason.
  Environment use and wait timers give no count.

- `check_run` copies are one `created` and one `completed` for each job record, and other Apps' check runs of the sampled heads weighted by the frame size H over the sampled heads S.
  An empty frame is a labelled model without division.
  A frame with no sampled head is unknown and a cause.
  A check run with neither `started_at` nor `completed_at` is a cause rather than a zero.

- `workflow_run` `requested` is the first attempt's `created_at` alone.
  Each attempt has its own `in_progress` at `run_started_at` and, when completed, `completed` at `updated_at`, from the run list and the earlier attempts' own records.

A run whose jobs or attempt read failed contributes nothing, including pages read before the failure.
A run created before the window with deliveries inside it is named when a state's discovery start would leave it out.

Every axis has its total, 7-day mean rate, peak UTC hour, busiest minute, daily and hourly counts, and its rate in the busiest UTC clock hour of all CI deliveries together.
Each repository has the same statistics by axis and component.
Each component has separate count and timing marks, its basis and its source.
`delivery_basis` says what no count is: a recorded delivery.
Every deployment or status refusal is listed by repository with its HTTP status, cause, message, accepted-permissions header and answer sequence.
Its call is in the private map.

Body sizes are MODEL.
Each body is GitHub's example payload pinned at octokit/webhooks `aa80c24a3f55354465b8b1438d33dd5602956d0d`, embedded from `testdata/captured/octokit/`.
Its event object is replaced by the collected record and its `repository` object by the run list's own object.
Queued and waiting job records drop their steps.
`workflow_run` `in_progress` uses the requested example with its action changed, marked derived.
`RebuildPayload` constructs those actual raw bytes; `payloadSize` keeps the allocation-light length-only path.
Both preserve integer identifiers.
`compactJSON` only removes JSON whitespace and controls escaping; it is not the compact CI encoder.

Raw stored sizes use the common full topic `notifications.ci.<sanitized-owner>.<sanitized-repository>.<kind>.<record-id>.<action>`.
The routing id is the original integer `id` of that kind's record.
The modelled header is only `Nats-Msg-Id`, using `ForwardMsgID("github." + GUID, subject)` and a 36-character GUID.
Its NATS header block is `71 + len(subject)` bytes.
Stored bytes are record bytes plus subject bytes plus header bytes, excluding JetStream overhead and the harness fill header.
The same framing must apply to later compact records; `framing.version` pins this basis.
`distinct_subjects` counts distinct full topics with positive represented mass, not repository/kind pairs.

The existing unweighted `sizes` n/mean/p50/p99/max retain their sample meanings and nearest-rank rule.
`stored_size_distributions` separately names all nine actions and all three kind aggregates.
Its `{size_bytes, messages}` bins are positive, sorted and unique by size; weights are represented counts, including fractional models.
Ordinary jobs and runs carry weight 1 at their own action time; other-App checks carry their repository's H/S.
Collected Actions checks represent that repository/action's Actions-copy population at M/S, or the pinned example carries the full mass when no representative exists.
Their own action timestamps do not select the represented job-copy population; final-state/action representation remains MODEL.
Actual representative records remain counted as sources even for a zero represented population, without emitting zero-weight bins.
Approval-only waiting and other missing samples use their named template for the full remaining component mass.
No pooled count is added.
Each repository/component reconciles mass to its count before numeric bins merge, within `1e-9 * max(1, sum(abs(weights)))` for floating-point accumulation only.
`populations` states the actual source-record count separately from represented mass; templates are zero collected records.
The kind source-record count deduplicates records reused for several actions.
Weighted mean is `sum(size * messages) / sum(messages)`; weighted p50 is the smallest size reaching half the positive mass.
An empty population has empty parts and null statistics, never a positive population of zero-byte messages.
An unreadable repository leaves these explicit empty entries and retains its incompleteness cause.
`omissions` also names timer-only waiting, uncounted `check_run.requested_action`/`rerequested` actions and other-App history outside the retained SHA frame.
These populations are unknown, not invented zeros; they bound any later storage projection.
The sole raw `retained_72h.bytes` interpretation is the kind's 7-day mean rate times 259,200 seconds times its weighted raw mean.
This is one logical stream copy present on each replica, not a measurement of internal JetStream allocation.

Distribution and source-evidence parts use compressed JSONL, a conservative 20 MiB uncompressed split target and a 25 MiB compressed hard artifact limit.
Each ordered reference binds relative path, compressed byte length, row count and raw-file SHA-256.
Readers stream and verify every part, cross-part ordering, uniqueness, weighted statistics and mass.
Markdown shows weighted means and resolvable links, not full bins.
Content-addressed raw files remain immutable when a later calibration writes a separately named distribution.

Each metric's `used_inputs` contains stable id references.
`evidence.used_inputs` defines each logical use once, including its mark, count/timing/size uses, derived input references and direct source count.
`evidence.input_sources` points to bounded parts that store each exact source part/hash/answer/opaque-record identity once with all its logical-use edges.
Used model-zero and out-of-window dependencies remain present even without positive bins; unused catalogue models do not affect unrelated marks.
`Inventory.ResolveInputs`, `WalkInputEvidence` and `WalkStoredSizeDistribution` are the shared reader interfaces.
Archival inputs without the extension remain readable for their prior numerical uses; missing extension data is not zero or proof that a model was unused.
Projection requires re-summarization from the same saved uploaded parts and previous private key when its required distribution/use/framing evidence is absent.

The sweep's values are copied from `sweep-readings.json` of the same window with their sources, commands and marks.
A reading whose failed sweeps' requests are not failed sweeps × 300, or that names another cap, is a cause.
Project and service values in a command are replaced by placeholders.
`-sweep-hour` adds a reading of the combined busiest hour.

The inventory is COMPLETE only when no cause is named.
Causes include a population that is not one complete deployed `github_installation_list` answer, a missing or malformed `-producer-proof`, and a missing state.
They also include an unfinished window, answers beyond the uploaded frontier, unreadable repositories, failed required reads, omitted runs, missing attempt records, lost check-run history and a missing or incomplete sweep reading.
An INCOMPLETE inventory says it supports no enablement, and the first line of `ci-inventory.md` names every cause code.
The producer proof records the operator's reads of the producer check's pass at the producer's merge commit and of the deployed image's digest, source and revision labels.
The collector checks only the record's shape and never repeats those reads.

## The private 72-hour projection

```sh
ci-jobs projection -dir "$dir" \
  -inventory "$inventory_dir/ci-inventory.json" \
  -private "$inventory_dir/ci-inventory-private.json" \
  -compact-inputs "$input_dir/compact-inputs.json" \
  -out "$fresh_projection_dir"
```

The command writes `ci-projection.json`, `ci-projection.md`, compact distribution parts and the private original-record stream and execution evidence.
The output directory must be fresh and is made private (`0700`, files `0600`).
An interrupted pass leaves diagnostic files but no final projection.
Do not use a previous output directory to fill a missing proof.
The command makes no post, upload or GitHub request.
Artifact encoders are freshly fetched by `dispatch api` inside the gate; `-dispatch` selects that executable, not an alternative trusted artifact file.

`compact-inputs.json` has schema `ci-projection-inputs-v1`.
Its `inventory` and `private` members each contain `reference`, integer `version` and `file_sha256`.
The private map must bind the exact inventory bytes, not a rendered document or an unversioned latest path.
Its `evidence` member is `{path, identity}`, where `identity` has the same immutable artifact/version/file-hash form.
That private index has schema `ci-projection-evidence-v1`, the same `inventory` and `private` identities, and `files` entries `{root, path, identity}`.
The root is `inventory` for distribution/use-evidence files beside the inventory, or `collection` for `population.json`, the pinned states and raw parts under `-dir`.
List every referenced inventory file and every pinned state and source part.
Paths inside bindings stay relative to their manifest directory.
No key or credential belongs in a public fixture or shared build input.

The input manifest's `kinds` array contains exactly `workflow_job`, `check_run` and `workflow_run`, each with an ordered `candidates` id array, a fallback `cause` and `waiting_issue`.
An empty candidate array is an explicit absence of a supplied format, not a numeric compact value.
Its `candidates` array defines those ids:

- An encoder has `id` and `source: {kind: "encoder", encoder: ...}`.
  The encoder names a tagged `revision`: either `{kind: "artifact", artifact: {reference, version, file_sha256}}` or `{kind: "commit", commit: {repository, commit, module, package}}`.
  `format` and `source` each name a `member` and its `sha256`.
  An artifact also names `manifest`, the member linking source and format.
  `driver` names its repository `path`, full source `commit` and `file_sha256`.
  Omit `driver_file` for the embedded same-package candidate driver; otherwise it names a manifest-relative file whose bytes must match the driver identity.

- A field-list candidate has `source: {kind: "field-list", field_list: {document, version, transformation_commit}}`, a hash-bound `document: {path, identity}`, and `transformation`, a commit-held encoder-gate adapter at that exact transformation commit.
  The document's schema is `ci-compact-field-list-v1`; `kinds` maps each covered kind to its nonempty field-path list.
  The transformation must produce the gate's ordinary per-input outcome lines.
  This is a producer field list, never the privacy scrubber's allow-list.
  Field-list results are always MODEL.

The gate compares the whole artifact-version file hash, then the format member, source/format links and driver hash, before any build, conformance, execution or cache lookup.
The inner source hash cannot replace the artifact-file hash.
The embedded companion calls the candidate's unchanged projection and Envelope assembly with standard JSON escaping.
It first reproduces every pinned conformance row, then encodes the private stream through `TestEncodeInputs`.
It never launches the candidate's original hard-coded collector or `main`.
The stage log records fetch, comparisons, conformance and execution, with build/runtime argv, toolchain, source/driver/binary hashes and per-kind outcomes.
Integrity or conformance failure is fatal and cannot be hidden by a field-list fallback.
A valid unsupported or non-running source is an explicit ineligible probe before the next source is considered.
One failed record makes that kind unusable; no partial numeric distribution survives.

Selection is per kind: the first covering/running encoder, then the first covering/running versioned field-list transformation, otherwise `not known`.
Some actual records may represent a larger counted population as a named M/S MODEL.
The stream names original integer ids, exact source part/hash/answer/record identities, repository identity, action, framing and component weights.
A template is not a collected record.
A kind with no actual record has unknown compact size and retained bytes even when its raw template model is numeric.
Unknown compact output contains only status, cause, waiting issue and probes, without numeric or null size/retention fields.

Compact bins use each actual output's final Envelope bytes plus the common full subject and `71 + len(subject)` header block.
Line weights and represented M/S shares reconcile by repository/component/action before merging bins by size.
Actual distinct source-record counts remain separate from message mass and input-line counts.
Raw statistics and retained bytes come from the inventory's weighted distribution, not from sample n or quantiles.
Counts use the sum of a kind's seven-day `mean_per_second` values times 259,200; expected counts are not rounded.
Ten-times values are exactly ten times their one-times values.
The projection checks the authoritative raw `retained_72h` total rather than giving that field a second interpretation.
An empty raw kind has empty bins, null statistics with provenance and zero retained values.
A positive population without size evidence fails.

Every metric carries units, a mark, actual-input ids, a basis and a lower-bound flag.
Used MODEL zeros and modelled time/window/weight/framing/representation inputs propagate even when there is no positive bin.
Unused catalogue defaults do not taint unrelated metrics.
Missing repositories resolve through the pinned private map; an unresolved name is stated as unknown.
Omitted runs, incomplete installations, unproven population, unsampled/deleted history, timer-only waiting and uncounted check actions remain named coverage boundaries.
Counted approval waiting, Actions copies and other Apps' checks are not dropped.
Affected counts and retained totals are lower bounds.
Sweep writes and requests remain separate from CI-stream messages.
These bytes describe one logical stream copy present at each replica, not JetStream internal allocation or a capacity pass.

Optional `deployed_format` evidence has state `none`, `hash-unavailable` with a build, or `observed` with build, byte source, read command/time and format SHA-256.
Only an observed equal format hash and all actually used inputs MEASURED permit an encoder size marked MEASURED.
An honest MODEL needs no deployment read and does not wait for deployment.
Reconstructed records, synthetic framing and representative weights remain MODEL after successful encoding.
Commit/OCI metadata identifies a build, not its format hash.

Optional `stream_directory` and `cache_directory` retain hash-bound progress outside a fresh output directory for bounded passes.
A paused stream reports the directory to retain; repeat with that `stream_directory` and a new `-out`.
A partial encoder pass likewise requires its unchanged stream and cache.
Every invocation still refetches and checks the artifact and format before reusing completed work.
Computation identity includes the driver, stream, full framing and used-input marks.

`-timeout` bounds the whole invocation, its subprocesses included, and defaults to `165s`.
`-budget` is the time after which the stream pass and each encoder gate pause; by default the stream pass pauses after 100 seconds and the gate after 150 seconds.
Both take a Go duration; a zero, negative or unparsable value is a usage error (exit 2).
A stream or gate larger than one bounded invocation can run in one invocation with both raised: `-budget` above the time each pass needs, and `-timeout` above the stream pass, the gate and the work around them together.
Each later invocation still re-reads the finished stream before the gate.

The stream directory holds the manifest `ci-encoder-input.json` (schema `ci-encoder-input-v2`) and the stream's parts, each split between complete lines at about 20 MiB of plain JSONL.
A closed part is gzip-compressed JSONL, `ci-encoder-input-<nnnnn>-<sha256>.jsonl.gz`, named by the SHA-256 of its compressed bytes.
Its bytes are compressed deterministically from the plain part, at gzip level 1 with an empty header, so a stream written with pauses has the same parts as one written in one pass.
The open part `ci-encoder-input-open.jsonl` stays plain until it closes, so a resumed pass continues it at the byte its progress records.
A stream directory or manifest of the earlier plain format is refused, never resumed or read.
The gate decompresses each part into its execution directory, passes that plain file to `TestEncodeInputs` as `CI_ENCODER_INPUT` and removes it once the driver's output is checked.

Both the writer and `ReadProjection` validate `testdata/ci-projection-v1.schema.json`.
`ReadProjection` also hashes every private evidence file the projection lists and each copy of its pinned inputs.
For a controlled comparison, `-check <projection-json>` runs the same fresh source workflow, then checks counts, raw/known compact arithmetic, source eligibility, provenance, coverage and replacement identity.
This is not the fresh agent's independent recomputation.
Semantic controls keep a valid wire shape so a parser refusal cannot stand in for the intended numeric/provenance failure.
Wrong artifact and inner-format hashes stop at their respective comparison with no encoder start, including with prior numeric cache evidence.

The short Markdown contains summaries and immutable input/evidence/predecessor links, never full bins.
`files` lists the files the projection publishes, each under a content-addressed artifact slug and version 1.
The output's copies of the pinned inventory (`ci-inventory.json`), private map (`ci-inventory-private.json`) and evidence index (`input-evidence-index.json`) are not listed again.
Each is already published under the identity the projection names in `inventory`, `private` or `evidence_index`, and `ReadProjection` checks the copy against that identity's `file_sha256`.
So an inventory above 25 MiB, which Dispatch keeps gzipped under its own identity, needs no second artifact.
Before posting, upload every file to the exact immutable identity that `ci-projection.json` lists, and upload the JSON under the identity linked by the post.
Those links are publication destinations until the upload succeeds, not a claim that the command uploaded them.
Use the final uploaded inventory after collection terminates, preserving INCOMPLETE status where appropriate.
A later adopted inventory version requires a full replacement JSON and post even if every figure is unchanged.
Pass `predecessor: {identity, post}` in the same input manifest, use this command again, and reply through the same receiver with the predecessor and new immutable inputs.
Arithmetic and provenance checks still run on a metadata-only replacement.
Do not silently update old artifact bytes or claim that an old projection names a new inventory version.

## Verification

```sh
ci-jobs verify -inventory "$out/ci-inventory.json" \
  -private "$out/ci-inventory-private.json" -dir "$dir" \
  -sweep "$sweep_dir/sweep-readings.json" -producer-proof "$proof" \
  -reread "$dir/ci-reread-$installation-$day.json"
```

`verify` rebuilds the inventory from the same evidence with the private map's key and names every difference.
It checks the population against its own source lines and every installation's repository-list answers.
It replays each state's uploaded parts and compares the saved cursor with the replay.
It names a COMPLETE mark beside any cause the evidence holds, a cause the document omits, and a count, mark, source, refusal, waiting entry, size or sweep value that differs.
It also reconstructs weighted H/S, representative and full-template mass, compares canonical source identities/use edges and checks every distribution file.
It also holds the document's own sweep values to the rule: the cap is 300, the failed sweeps' requests are failed sweeps × 300, and the redelivery-request axis is the summary upper end plus that model.
Each `-reread` result must agree within 5%.
It prints one `FAIL <code>: <detail>` line for each failed condition and exits 1, or prints `PASS` and exits 0.
A local pass does not replace the live reads of the external producer proof.

## One-day re-read

```sh
agent-secrets GITHUB_READ --target "$owner" \
  --reason "$issue: $owner ci-jobs reread, compare one day with the inventory" -- \
  "$TMPDIR/ci-jobs" reread -dir "$dir" -installation "$installation" \
  -day 2026-12-02 -repo "$owner/$repository" \
  -inventory "$out/ci-inventory.json" -private "$out/ci-inventory-private.json"
```

A re-read is a paced collection of one UTC day of the inventory's window for the named repositories of one installation.
Its discovery starts 65 days before that day.
It reads environments, runs, jobs, attempts, approvals, deployments and statuses with the collection's own rules, but no heads or check runs.
It keeps `ci-reread-state-<installation>.json` and `ci-reread-<installation>-<n>.tar.gz` parts in the collection directory.
It shares that installation's request-charge ledger and recovery wait, so run it between the installation's batches, never beside them.
An excluded repository is refused before any read.
Like `collect`, it exits 10 with `next_at` until its reads are settled.
Then it counts the day by the inventory's rules, writes `ci-reread-<installation>-<day>.json`, and exits 0 when every count is within 5% of the inventory's, or 1 otherwise.
A zero inventory count agrees only with zero.
The other-App check-run estimate is a sample of all retained history and is not read again.

## The synthetic collection

`testdata/synthetic-collection/` is the collector's own population, state and parts over the synthetic world of `synthetic_test.go`, with its sweep reading and producer proof.
`go test ./loadtest/cijobs/ -run '^TestTheSyntheticCollectionFixtureIsTheCollectorsOwnRun$' -update` rewrites it.
Without `-update`, the test fails when the files no longer summarize to what a fresh run does.
The command-line tests summarize it, verify the result and refuse a corrupted count.
Biome does not read `testdata/captured/` or `testdata/synthetic-collection/` (`biome.json`): most captures are HTTP responses, a status line and headers before the JSON body, and both keep the bytes they were captured or written with.

## Scrubbing fixtures

```sh
ci-jobs scrub -kind <kind> -in <raw-file> -out <scrubbed-file>
```

Kinds are `environments`, `deployments`, `deployment-statuses`, `approvals`, `installation-repositories`, `github`, `daemon-log`, `logging-json`, `prometheus` and `monitoring`.
GitHub kinds take the full HTTP status/header/body shape.
Other kinds take their writer's JSON or JSON-line output.
Unknown kinds and malformed input fail before output is written.
Names, ids, URLs, SHAs and branches become deterministic placeholders while parsed fields and joins are retained.
Production infrastructure labels and unrelated payload fields are dropped.
`testdata/captured/README.md` records each capture and explicitly identifies derived fixtures.
The pinned public webhook examples retain their original bytes and use the documented public-example allow-list.
The privacy test scans every capture and includes negative controls.
All unit tests use local fixtures, fake transports or a local proxy, injected clocks and temporary directories; they need no credentials or external network.
