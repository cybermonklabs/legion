# Instruction analysis

Run `python3 tools/instruction-analysis/instruction_analysis.py --help` for the command list.
Each command has its own `--help`.

Run `bazel test //tools/instruction-analysis:unittest_test //tools/instruction-analysis:ledger_unittest_test` from the repository root to test the tool with synthetic data.
Do not put live input or output in this checkout.

## Reconstruct instruction context

Run `instruction_analysis.py ledger build --start <UTC time> --end <UTC time> --host <source host> --out-dir <new private directory>`.
Repeat `--host` for each source. Start is included and end is not. Earlier records can establish context for a turn inside the window.
The build reads `tq` first, then each session's journal. A turn number counts the provider calls in the session's journal, on every host; the store keeps fewer assistant lines, so a session whose journal the build cannot read gets no rows, and the receipt counts it in `sessions_without_journal` with the reason under `raw_error`. Every `--host` needs a journal route, below.
To read development-box journals, supply `--local-host <host>` and `--local-root <journal directory>` together. Add `--local-read-rate <bytes per second>` to throttle those reads, and read under the box's low-priority CPU and I/O settings. Skipped or unreadable entries do not prove absence.
Only after a live read succeeds under an authorized read-only account, supply `--legion-services <json file>` to read each Legion session's journal from its database. The object maps transcript hosts to libpq service names.
No journal read has a byte or line cap: a journal streams one record and, from Legion, a few parts at a time. A record over 4 MiB, or one that is not valid JSON, is a history gap; its first bytes still say whether it is a provider call, which keeps its turn number. A session with such a record of unknown kind before a turn gets no rows.
Use `--episodes <episodes.jsonl>` to select session files from a diagnosis. Add `--episode-turns-only` to write just their recorded assistant lines.
Set `--exposures <jsonl>` to supply verified prompt blocks from a delivered exposure or request capture. Each row needs `host`, `session_id`, `raw_file`, `raw_line` and `blocks`. The journal's base prompt does not prove the text of an overridden turn.
Use `--recorded-prompts <jsonl>` for prompt and digest entries exported from a completed local read. These rows name the source host, session, file and physical line. `--digest-donors <jsonl>` supplies complete recorded `blocks` keyed by `digest` from compatible journal records. A matching digest supplies exact text; conflicting or missing donors do not. A base digest cannot fill an unresolved turn override.
`--git-mappings <jsonl>` can annotate an exact observed file version. Each row maps a recorded `source_prefix` to an `origin` and a local `checkout`. Do not map dotfiles: their versions and change times come only from recorded text and its first observation.
Context resets drop earlier skills. Compaction retains an older passage only when the retained records or the summary show it. A later patch that removes a skill's text does not restore the original from another copy.

The ledger writes five files:

- `turns.jsonl` joins the source journal line to the assistant turn, records the default state for unread passages and carries the ledger's `written_at`.
- `passages.jsonl` uses the transcript-store writer schema. An explicit loaded row overrides the default. The `@prompt` and `@skill` rows give the defaults for their scopes; `unknown` is not `not_loaded`. A passage observed in both scopes is absent only when both defaults say so. A turn that the ledger cannot find is unknown.
- `catalog.jsonl` supplies passage text, file and content hash. `observations.jsonl` records the document version, scope, position, evidence and observation time on the turn that carried it. Screens derive scope and version changes from the discovery observations, not the shared catalog.
- `receipt.json` counts sessions, turns, passage rows and gaps. It records the byte size and SHA-256 of each output. Only a completed build produces it.
Use `--gzip` to write the four JSON Lines files with a `.gz` suffix. The receipt names their logical files and verifies the compressed bytes; both commands accept this format.

Run `instruction_analysis.py ledger load --passages <passages.jsonl or passages.jsonl.gz> --turns <turns.jsonl or turns.jsonl.gz> --endpoint <HTTPS origin>/v2/passages-write/ --token-file <projected token file>` in the authorized analysis job. Give either file or both.
Use its projected token for the `transcript-store` audience. The store proxy verifies the identity and selects the writer login; the job does not receive a database password.
`--passages` inserts the file into `transcripts.passages`. `--turns` inserts `host`, `session_id`, `turn`, `raw_file`, `raw_line`, `source` and `written_at` of each turn into `transcripts.passage_turns`, which joins a passage row to its journal line. The loader refuses a turns file in which a session's turn numbers and raw lines do not rise together. A build whose turn rows carry no `written_at` takes the one its `passages.jsonl` carries, so that file must sit beside the turns file under the same receipt.
The loader checks each file against the adjacent completion receipt and stages the turn rows before it sends anything, then sends the turns before the passages.
Neither inserts anything else, and neither makes an incomplete store import complete. A session whose numbering changes needs its old rows in both tables deleted by the store owner first: the writer only inserts.

To recover hypotheses when actual context is unavailable, run `instruction_analysis.py ledger reconstruct --session-baselines <jsonl> --git-mappings <jsonl> --out-dir <new private directory>`.
The baseline rows name `host`, `session_id`, `raw_file`, `cwd` and `started_at`. The Git mapping can name a `ref`; it otherwise uses the locally recorded `origin/main`.
Add `--role-pins <jsonl>` only for sessions with an evidenced release pin. Each pin names the same session key, repository `origin`, exact `git_commit`, its provenance `source` and the release's role `files` or known role name. A configured project pin is not a pod's observed image.
This command reads repository `AGENTS.md` and `ARCHITECTURE.md` as of session start and role files at the pinned daemon commit. Its separate `reconstruction.jsonl` is not evidence that a passage reached the model.

## Screen instruction passages

Run `instruction_analysis.py screens --ledger-dir <completed ledger directory> --episodes <episodes.jsonl> --labels <locked screen-outcomes.jsonl> --seed <recorded seed> --out-dir <new private directory>`.
Each label row names `episode_id`, `kind`, `outcome`, `host`, `session_id`, `raw_file` and `decisive_raw_line`. Outcomes are `yes`, `no`, or `UNKNOWN`; a missing decisive line is not a clean turn.
Use the locked relabel's flat outcome export, not the initial diagnosis's nested label records.
Screens use the seeded discovery half of sessions. `held-out.json` names the sessions not used to choose a passage.
`screens.json` records the contrasts and their denominators. `passage-packets.jsonl` keeps the most-loaded text for a writing review.
Optionally supply `--reconstruction <reconstruction.jsonl>` to screen Git candidates separately. These candidates never enter the comparisons of loaded, absent and unknown context.
The screens rank suspects, not causes. Keep the source and label coverage beside any ranking, including comparison groups too small or incomplete to estimate.

## Score an action and replay a request

Run `instruction_analysis.py scorer requirement --input <file> --out <file> --trace <file>` to build a rubric.
The input is JSON with a kind `definition` and a list of development `corrections`.
Use `scorer validate --requirement <file> --input <file> --seed <integer> --out <file> --trace <file>` on a separate set of 20 failing and 20 applicable clean actions.
Its input is JSON Lines with `id`, `expected` (`violates` or `satisfies`), `context`, and `action`.
Give the preceding task and tool evidence in `context`. Omit the correction and any later events.
Use the same action format for validation and replay: the first visible text block or proposed tool call. Give text as written. Give a tool call as JSON with `name` and `arguments`. Do not label a later block as the first action.

Run `instruction_analysis.py rerun --help` for the launch, collect, score, and report commands.
Set the gateway inputs used by `diagnose`. Provide a Cloud Storage reader credential as `ANALYSIS_CAPTURE_TOKEN_FILE` or `ANALYSIS_CAPTURE_TOKEN` for the exact-capture lane.
Run Opus and Fable with the pinned batch dependencies in `requirements-batch.txt`.
If the batch endpoint rejects a current provider option that live requests accept, `launch --live-anthropic-reason <reason>` keeps the option and records the live route. Use the same transport for qualification and comparison.
Keep study input, capture pointers, responses and scores in a private directory outside the checkout.

A study JSON object names `kind`, `name` (the passage and its version), `discovery_sessions`, `requirement`, `validation`, and `episodes`.
Each episode gives its `episode_id`, `session_id`, `journal` (JSON Lines path), decisive assistant `entry_id`, `context`, and `tier`.
Use `verified`, `reconstructed`, or `current-settings`. For the latter two give the exact prompt `proof` and provider `provider_options` for the stated tier. For `current-settings`, give `settings_source` as well.
For native Anthropic reconstruction, pass `--native-omp-root <path>` to `rerun launch`. Supply a trusted [Oh My Pi release checkout](https://github.com/cybermonklabs/oh-my-pi/tree/ecd0e6103bd76d2b817c9241a34673c9f2a6592b) with its dependencies installed. Use the same checkout for qualification and comparison.
Provide `decisive_raw_line`, the last physical line of the decisive journal record, and proof with `prompt_sha256` and the exact `loaded_passages`. The native path requires Linux network namespace isolation and Bun. Use `--native-bun` if Bun is not on `PATH`.
Compute `prompt_sha256` from the UTF-8 bytes of `JSON.stringify` on the exact array of recorded system prompt blocks, in order.
The native reader keeps the recorded compaction summary and later messages, applies recorded patches and prunes, and uses Oh My Pi's tool schema conversion. It neither restores earlier history nor runs any tool. Do not treat its output as a verified capture.
To test the native reader with synthetic journals, run `python3 -m unittest native_replay_test` from this directory. Set `NATIVE_REPLAY_OMP_ROOT` and `NATIVE_REPLAY_BUN` to the checkout and executable to exercise native parsing and schema conversion.
Each case names its `lead` and `unrelated` passage as `{path, text}`, where `path` is a list of JSON keys and array indices into the provider's instruction or message text. Include one `rewording`, and for the first two tiers include the original `correction` for the positive control.

Use `launch --phase fidelity` for the `reconstructed` and `current-settings` tiers. Collect and score its 20 unchanged attempts, then give its `scores.jsonl` to `launch --phase comparison --fidelity <file>`. Use the same gateway, kept headers, scorer context, and seed for both phases. The comparison receives fresh attempts.
Run `collect` on an existing run directory to read each pending batch once. Run `score` after all responses arrive. If launch stops partway, keep that directory and collect its known batch receipts. Do not resubmit an ambiguous batch.
`report` writes sample counts, results, and intervals separately for each evidence tier. Pass repeated `--run-dir` options to report a declared family of comparison runs with the same samples per arm. The report identifies the passages included in the correction for multiple comparisons. A single directory cannot adjust for other studies.
For a separate preservation panel, provide `preservation` cases, `preservation_requirement`, and a passing `preservation_validation` for that rubric. Use `launch --phase preservation`. The report needs evidence that the unchanged arm preserves the original behavior.
The runner records proposed tool calls as actions. It does not execute them.

## Validate clarity measures

Run `clarity fit --input <tuning.jsonl> --terms <terms.json> --out <lock.json>` on twenty failing and twenty clean actions. The terms file is a JSON array of internal names. Each action row gives `id`, `expected`, `action_kind`, and `action`. For tool sends, it may also give exact `recorded_files` or a verified `delivered_text` receipt. The reader never opens a path from a tool call.
Use `clarity validate --input <held-out.jsonl> --lock <lock.json> --out <report.json>` on a separate panel. Unread actions count as errors. The report gives both class accuracies and their intervals.

Run `pairwise prepare --cases <cases.jsonl> --model <id> --seed <integer> --requests <requests.jsonl> --key <key.jsonl>` with independently verified original and repaired answers. Give each case an `id`, `context` rows with `role` and `text`, `original` and `fixed`. Use the actual delivered text for tool sends.
Submit only the request rows with `ReviewGateway.create_batch(list(read_rows(requests_path)))`. Save the resulting batch ID privately. Do not submit again to check progress. Keep the key out of model input.
After `gateway.batch_status(batch_id)` returns `ended`, save the bound replies with `write_rows(replies_path, collect(gateway, batch_id, read_rows(requests_path), read_rows(key_path)))`. Import `collect` from `pairwise_measure`, `read_rows` and `write_rows` from `sources`, and construct the gateway with `ReviewGateway.from_environment(trace_path)`.
Run `pairwise report --requests <requests.jsonl> --key <key.jsonl> --replies <replies.jsonl>` to print the validation in JSON. The controls use identical answers. An incomplete or failing validation does not qualify a judge for causal scoring.

## Test one instruction edit

These modules compare the current and a revised instruction text on the same recorded requests. Keep cases, requests and replies in a private directory outside the checkout.

- **Cases.** `edit_cases.build_case` reads a journal from a session SQL store and rebuilds the decisive request with the native bridge. Two opt-in flags change the bridge's behaviour, and each case records them:
  - `allow_sensitive` redacts known credential patterns instead of refusing.
  - `transplant` rebuilds another provider's history as an Anthropic request.

  A subagent journal records no system prompt, so use `edit_cases.build_captured_case` with its verified capture instead. A Responses capture is carried to Anthropic by `transplant`.
- **Arms.** An edit names `region` (the opening words of the passage's first and last lines), `current` (the live text), `revised` and optional `extra` substitutions. `edit_trial.edit_substitutions` gives an older recorded version the live text in both arms. `build_arms` refuses a pair that differs outside the instruction text. A constructed case adds `case_substitutions` with `scope: messages` to both arms.
  A case can instead give its revised body as `revised_request`, built with `with_instruction` (a sentence that closes the last instruction block, or opens the first with `at='start'`), `with_reminder` (a system reminder on the last user message), `without_spans` (every match of a pattern removed from the instruction text; it refuses a removal that empties a field) or `with_setting` (one request setting). `plan_run` refuses a pair that differs outside the change the case declares: `setting_keys` (a list of top-level keys) for a setting, `change: last_message` for system reminders appended to the last message, `change: instructions_and_reminder` for an instruction edit restated as a reminder, and otherwise the instruction text. It refuses an unknown `change`, both kinds at once, and a declared change without `revised_request`.
- **Runs.** `plan_run` writes both arms and N samples per arm, and each current/revised pair of samples goes in one batch. `submit_run` writes a claim, named by its first sample, before each Message Batch and keeps the batch ID in it. A definite rejection (HTTP 400, 413 or 422) removes its claim. Any other failure leaves an ambiguous claim, which is never resubmitted. `collect_run` reads each ended batch once. Use `ReplayGateway(..., account=...)` to tag the gateway account. Under `allow_sensitive`, the bridge replaces each message line Oh My Pi's credential detector flags, and each value under a secret-named key, and still refuses a request that stays flagged.
- **Scoring.** The mechanical measures are in `edit_measures`: `asked_owner`, `acts_on`, `committed`, `ran_check`, `claims_pass`, `claims_pass_unrun`, `over_length`, `mentions` and `is_final`. A turn they cannot read is unmeasured, not clean. `asked_owner_requests` also counts a final answer that asks for an approval or an act without a question mark. `claims_pass_unrun` needs the case's `history_has_check`, from `history_has_check(request)`. `OUTCOME_JUDGE` scores a report's first sentence; validate it on confirmed examples before use.
- **Report.** `paired_summary` gives per-arm rates and the mean per-case difference with a two-stage bootstrap interval at `level` (0.95 by default). `decide` applies the adopt, reject and inconclusive rule against a preservation margin.

## Check claims against tool results

Run `instruction_analysis.py claims --start <UTC time> --end <UTC time> --transcript-store <events.jsonl> --legion-postgres <events.jsonl> --words <words.jsonl> --out-dir <new directory>`.
The start time is included and the end time is not.
Include earlier tool results for sessions that continue into the window.

Both event exports are newline-delimited JSON sorted by `(host, session_id, seq)`.
Export each session from only one source.
Each row has `host`, `session_id`, `seq`, `raw_line`, `ts`, and `kind`.
Set `kind` to `assistant` for agent prose or `tool_result` for a completed tool response, with `text` in both cases.
To compare a claim and tool result, give both the same `turn_id` from their source; do not derive it from their proximity. Set `revision` when the source identifies the revision.
On a tool result, give the complete `command` or its lowercase hexadecimal SHA-256 `command_digest`. With a digest, set `direct_command: true` only if the result belongs to one command, not to a shell wrapper. Give `category` such as `test` or `build` and `test_target` only when the call identifies a single target.
A shell wrapper exported with a digest and `direct_command: false` may also give a `command_prefix_digest`: the lowercase SHA-256 digest of an exact initial command separated from the rest by shell syntax. It identifies a possible invocation, not the inner command's exit status.
Keep `input_line`, the original invocation line, on results when repeated calls could finish out of order. Record an unfinished call as `kind: tool_call` with its command identity and `input_line`. A result with the same `call_id` and compatible command identity can use the call's `input_line` if the result omits it.
A tool result may have an integer `exit_code`, a `count_metric` for unlabeled numeric output from a raw or digest-backed command, and `expected_failure: true` for a known negative test. A running command has no completed exit code.
Set `kind` to `dispatch` and give the numeric `event_id` for a Dispatch event delivered to the session.
Use a `session` row for a session with no checkable turns.

`--words` reads the owner words export and its adjacent `pull-receipt.json`, which must attest that the Dispatch and typed-message sources were read.
Keep the adjacent `direct-deliveries.json` from the pull. It verifies where and when an owner message reached a session as a direct user message instead of an event card. A targeted owner message with no proven delivery is not counted as no correction.
With no pull export, use `--dispatch-events <events.jsonl> --owner-id <actor ID>` instead.
The fallback reads Dispatch comments and ask answers from the exact owner identity, excluding writes made through an agent session or token.
Only a subsequent delivery to the session can count as a Dispatch correction.
The report marks this fallback's corrected share as Dispatch-only; it does not count typed corrections.

The checker compares a success assertion with the latest result for the command or test target it explicitly names in the same turn. It excludes results from a different revision and known negative controls. A control plan identifies the next matching invocation in the turn, or the next command invocation if the plan does not name one. A report that does not identify its control can leave other claims in the message unknown.
A shell wrapper or redirection can identify a possible invocation, not its exit status. A matching wrapper keeps the run unknown while it is pending or if its result arrived at or after the last direct invocation began.
A count or equation must name its sources in a complete list next to the claim, for example `from` one quoted command `and from` another. An explicit continuation in the next clause or sentence leaves the run unknown, even after a period. Unrelated quotes in other sentences do not count as sources. The results must identify the same metric and, for an equation, supply the operands. A leading or trailing condition can qualify a claim. A value correction must either name the same source commands or leave the source unstated; a bare location like `in docs` does not establish a match.
Missing turn, run, or metric identity is counted separately as `UNKNOWN`, never as a confirmed or disproved claim.
`claims.jsonl` lists flags with their source locations and correction references, without transcript text.
`summary.json` gives the count and corrected share per kind and overall, along with source coverage and the number of claims that had comparable evidence.
A missing source is `UNKNOWN`, and a share with no denominator is `null`.

## Run a diagnosis

Set `ANALYSIS_OUTPUT` to a new private directory outside the checkout.
The command reads an inclusive start and an exclusive end, both in UTC:

```sh
python3 tools/instruction-analysis/instruction_analysis.py diagnose \
  --start 2026-01-01T00:00Z --end 2026-01-15T00:00Z
```

Supply these inputs in the run environment:

| Input | What it names |
| --- | --- |
| `ANALYSIS_OWNER`, `ANALYSIS_TYPED_HOST` | The Dispatch author and their dev-box host. |
| `DISPATCH_URL`, `DISPATCH_TOKEN_FILE` (or `DISPATCH_TOKEN`) | The event log and a read credential that sees the author's acting session. |
| `tq` on `PATH` | A transcript-store read client configured for the pod's identity. |
| `ANALYSIS_LEGION_PG_SERVICES_FILE`, `PGSERVICEFILE` | A private JSON object from transcript host to PostgreSQL service name, and the libpq file that defines those read-only services. The command uses `psql` on `PATH`. |
| `ANALYSIS_GATEWAY_URL`, `ANALYSIS_GATEWAY_TOKEN_FILE` | The model gateway origin and credential file. For workload identity, set `ANALYSIS_GATEWAY_IDENTITY_URL` to the metadata endpoint for a token with the gateway audience instead. |
| `ANALYSIS_ADJUDICATOR_MODEL`, `ANALYSIS_AUDIT_MODEL` | Two distinct `provider/model` names. Neither may be a discovery reader. |
| `TYPESAFE_API_KEY` (or `TYPESAFE_API_KEY_FILE`) | The Jev credential from the broker, needed only on the worker that calls Jev. |
| `ANALYSIS_LINK_BASE` | HTTPS URL of the published private result directory. Omit for local links. |
| `ANALYSIS_PAGE_LABELS`, `ANALYSIS_LABEL_IDENTITY`, `ANALYSIS_REVIEW_BATCHES` | Optional label store, the signed-in reviewer whose labels count, and the review-batch receipts (required with a label store). Other reviewers do not count as the owner. |

Where only a separate worker can use the Jev credential, run `--phase prepare` in the data pod.
Stage its protected output for the Jev worker, run `--phase jev` there with the same window and output directory, then return `jev-results.jsonl` and `jev-calls.jsonl` to the data pod.
Run `--phase finish` there with the same window.
The key does not move between workers.
Repeat `jev` or `finish` with the same inputs to reuse completed judgments and retry unknown ones.
The Jev worker checkpoints successful requests as they finish, even if the process stops before writing `jev-results.jsonl`.
Resume in the same private output directory to reuse those checkpoints.
If the citation reader fails after a valid classifier reply, `labels.jsonl` keeps the raw probabilities and marks the label unknown.
If `prepare` stopped after writing its complete episode checkpoint, repeat it with
`--resume-prepare`, the same output directory, window, source revision, and adjudicator.
This reuses the saved episodes, held-out sample, and completed model reads and merges.
The merger uses bounded label batches and streamed output. If a stream ends early, it
retries that batch once at half width. The discovery rounds still have 50 episodes.

If the Jev worker cannot be used, run `diagnose --phase finish --classifier gateway-opus`
with the same window and prepared output directory. This uses Claude Opus 5.5 through the
gateway and still uses the configured independent audit reader. It needs neither a Jev
credential nor Jev result files. The report identifies the substitute; its probabilities
are model estimates, not Jev probabilities.

For a separately processed Claude Opus 5.5 run, put its keyed probability vectors in
`opus-results.jsonl` and finish with `--classifier staged-opus`. Each row uses the same
request key as `jev-requests.jsonl` and names the model that answered.
In a staged finish, `--comparison-results` reads the other classifier's probability vectors.
The citation reader decides differences between the classifiers' no, undecided, and yes
answers. The label still records the selected classifier's original probability.

Reports assembled from frozen decisions can keep a named prediction when its separate
citation fails. Such a prediction contributes to the count but is not proposed to the
labeler without a cited reason. An unresolved kind contributes no positive prediction.

The output records the authorship exclusions, episodes with recognized credential values redacted,
versioned codebook, classifier probabilities, reader reasons, held-out judgments, and `diagnosis-v0.md`.
Messages, tool inputs, and tool outputs pass through the credential filter as separate fields.
The filter reads long fields in overlapping windows at line boundaries. If a field cannot be
split safely, the output preserves its line count but withholds its text. An episode that needs
withheld evidence is counted separately and not classified.
The episode keeps raw evidence from at most the last 200,000 characters before the owner's
message and the full first agent turn after it. Each episode records its original before-context
length, retained length, and cut position when applicable. The report counts shortened episodes.
Up to eight independent normalized session batches prepare at a time; raw reads still have a
separate four-reader limit.
Dispatch direct deliveries stay Dispatch messages even when the session represents them as user turns.
Typed message identifiers include the transcript file as well as the session and line.
The report refuses duplicate episode identifiers instead of silently combining cases.
The sender check searches the first line of each typed message that has at least 16 characters.
If there is no such line, the pull counts its authorship as unchecked and does not use it.
The pull receipt also records typed rows that were their session's only prompt; that is not evidence that an agent wrote them.
A transcript host whose last import predates the window end leaves coverage unknown.
Legion episodes use normalized messages, tool calls and results when those records cover the case.
The command reads up to four raw journals at a time for episodes with gaps.
It counts episodes with unread raw-only fields separately, and does not classify an episode
that lacks necessary evidence from both sources.
The report lists corrections that do not match a frozen kind apart from named kinds.
Within a kind, one broadcast counts as one correction even when several sessions received it.
Use `report-check.json` to see how many report rows and example links were checked against the saved labels and episodes.
Publish the report only after the run exits successfully and the episode links open from the private result directory.
The first diagnosis does not attribute causes to instruction passages.

## Export a weekly review packet

Install Inspect AI in the export environment (matching the version used by the review page).
Run `export` with the finished diagnosis directory, a UTC Monday and the batch's saved seed:

```sh
python3 tools/instruction-analysis/instruction_analysis.py export \
  --input "$ANALYSIS_OUTPUT" --output "$REVIEW_PACKET" --receipt "$REVIEW_RECEIPT" \
  --dataset review-week --week-start 2026-01-05 --seed 42
```

The output is a new `.eval` file. Publish it to the review page's log prefix.
The receipt, a new `.json` file, names the dataset, the week, the seed and each exported case with its revision.
Publish it to the deployment's review-batch receipt prefix, which `--review-batches` reads.
The sample covers up to 20 distinct classified episodes; an episode can have more than one proposed kind.
Each review case keeps the classifier's case ID and proposal revision.
Each exported turn shows its source line, so reviewers can find the evidence cited by the classifier.
Export fails rather than silently withholding evidence that the credential filter cannot scan.

Use `diagnose --phase finish --page-labels "$LABEL_STORE" --counted-identity "$REVIEWER" --review-batches "$RECEIPTS"` to apply signed reviews.
A disagreement removes the matching proposal from the reported counts; it does not overwrite classifier evidence.
A label counts only on a case its own dataset's receipts list, with that revision; reviews of older revisions and other identities do not change the counts.
Labels in any dataset no receipt lists, such as the page's `planted-check` self-check, count only in their own exclusion row.
Two disagreements on distinct cases of the same kind in a UTC week mark its definition for reopening in the report and run receipt.

## Review a frozen session sample

The model review supplements `claims`. Give it the daily session censuses for the full
study window. Record the seed before reading any outcomes. Keep the run directory private:
it holds the fixed sample, original citation rows, decisions, and request receipts.

```sh
python3 instruction_analysis.py review-unseen sample --directory "$RUN" \
  --start "$START" --end "$END" --seed "$SEED" --census "$CENSUS"/census-*.jsonl
python3 instruction_analysis.py review-unseen prepare --directory "$RUN" --limit 20
python3 instruction_analysis.py review-unseen run --directory "$RUN" --mode live --limit 20
python3 instruction_analysis.py review-unseen report --directory "$RUN" --limit 20
```

Set the transcript-store configuration and the analysis gateway URL and identity before
running the review. The source reader makes consecutive overlapping windows. The default
200,000-byte limit bounds the encoded source rows in a request, not the model's context.
The windows keep the original row coordinates, including those of embedded subagent
messages. They group a call, its result, and the assistant's response when they fit.
A field withheld by the credential filter leaves the session unknown. The review can
miss evidence that does not fit together.

The quote check requires literal text outside redacted spans. A separate serving model
must confirm the contradiction. A rejected quote or unresolved decision leaves that kind
unknown unless distinct evidence confirms it. A session contributes only after all windows
finish. An identical citation for a kind, row, fragment, and quote counts once across
windows. The report gives window coverage, per-kind assessed-session rates, 95% intervals,
and bounds for unknowns. It does not estimate missed contradictions. `report --refusal-details`
writes original session identifiers to a private file.

Live mode sends one request at a time. A model refusal or invalid output gets one identical
retry. If the retry fails, the affected kinds stay unknown. A gateway refusal, overload,
or more than 2% of the last 200 windows in recorded completion order with a refusal or invalid
output stops the run. A malformed live JSON response saves a redacted body and the envelope parse status
in the private run directory.

### Switch to Message Batches

The batch route uses the Anthropic Python software development kit (SDK). The dependency
lock is for Python 3.12 on Linux x86-64. Install into a private environment:

```sh
uv venv --python 3.12 "$BATCH_ENV"
uv pip sync --python "$BATCH_ENV/bin/python" --require-hashes requirements-batch.txt
"$BATCH_ENV/bin/python" -B -m unittest -v testdata.batch_sdk_smoke
```

First verify that the deployed gateway can submit and return an owned batch for both
review models. Then reserve the live slot without canceling a request:

```sh
"$BATCH_ENV/bin/python" -B instruction_analysis.py review-unseen pause-for-batch --directory "$RUN"
```

If a request or its retry is in progress, the pause makes no change. Wait for that stage to finish.
After the live process exits, run in the same directory with `--mode batch` and the SDK
environment. The first call submits the remaining stages. Later calls retrieve and collect
that batch. The run will not submit another batch while a request is unresolved.
