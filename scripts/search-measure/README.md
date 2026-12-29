# Measuring Dispatch search

This directory builds a fixture the size of a Dispatch deployment and measures what search finds in the fixture or in the deployment itself.

By default, `run_search.py` sends `keywords_only=true`, as the command bar does after a keystroke.
This measures the keyword path without an embedding call, even if the server has an embedder.
With `--mode full`, the runner omits `keywords_only` so the server can search by keyword and meaning.
A server without an embedder runs the same keyword search in both modes and marks the results `degraded`.
Both runners also record an answer's `rerank_fallback` (`timed_out` or `failed`), which a server build that reranks search answers adds when reranking did not finish and the answer keeps the fused order.
The scorer counts each full-mode answer that carries it, printed as `rerank_fallback N` beside the `degraded` count.
The runners record an answer without the field as `null`, not as reranked: a reranked answer, a keyword-only search, an answer from a server with no reranker set and an answer from a build before the field all leave it out, so a count of 0 does not show that the answers were reranked.
Copy runs keep the field's value, and the version 3 answers that `score`, `gate` and `production` upload keep only whether the answer fell back.
From set version 3, both leave the field out where it was not recorded; a copy run of an older set keeps the saved answer as it is.

The measurement scripts harvest and measure the server through its read API, with `GET` and no other method.

## The scripts

`dispatch_read.py` is the read-only client the others share: `DISPATCH_URL`, read through the `dispatch proxy` socket `DISPATCH_PROXY_SOCKET` names or with the token in the file `DISPATCH_TOKEN_FILE` names, a retry for a transport error or a 5xx, and a pool that runs several reads at once.

`pg.py` is the psql the others read the fixture with: a statement's rows as JSON, one object per line.
It removes a URL password from the client's arguments and supplies it through the child's `PGPASSWORD`.
It refuses an authority-changing removal, malformed password syntax, an unsupported TLS password, or a supplied URL password beside a decoded `service` query parameter or any child `PGSERVICE`, even an empty one.
A service-file path alone selects no profile; without a URL password, the caller's credential and service environment remain unchanged.

`corpus.py` is the corpus files the others write and read back — `projects.json`, `issues.jsonl` and the rest — and the progress line they say on stderr.

`harvest.py` writes a corpus into a directory under `$TMPDIR`.

- It reads every project, every issue of every project, every document of every project and every issue's primary document, each document's latest markdown, and every issue's comments, asks and messages.
  It reads each project's issues in one unpaged `GET /api/v1/issues?project=`, so a write during the harvest cannot move an issue across a page and skip or repeat it.

- An issue's primary document is read from the issue's own artifact list, because `GET /api/v1/projects/{key}/artifacts` answers `and not is_primary` and leaves every spec out.

- `coverage.json` keeps the server's own item counts per kind, so a fixture can be compared with what it was harvested from; nothing else of that answer is kept, since its identity names a model service host.

`load_fixture.py` creates a database, migrates it and loads the corpus.

- The migration is this tree's own: `envoy-dispatch backfill-block-ids` calls `store.Migrate` before it does anything else, the same call the server makes at boot, so the fixture's schema is the schema the server being measured expects.

- The rows go in with `COPY`, which fires every row-level trigger, and the triggers fill every `search` vector.

- Only what search reads and what the schema requires is written: a constant actor stands in for each row's author, and thread links, deliveries, events and block indexes are not written at all.

- An ask is loaded as a question, whatever kind it has in production, because `asks.approval` carries a schema-checked shape the read API does not answer whole, and neither `kind` nor `approval` is read by `asks_search` or by any leg of the search query.

`build_cases.py` turns a set of measured cases into descriptors.

- A case's query is Dispatch's own text and this repository is public, so a committed case names the item its text comes from, the version, the character range, and the SHA-256 of what that range yields.

- `case_text.py` holds the one rule for reading a range back, so the hash a descriptor carries is the hash of what the runner will send.

- A case whose query is nobody's text — a title someone reworded to ask search the same question in other words — cannot be described at all, and `build_cases.py` counts it and leaves it out.
That is kind 2 of the three kinds the baseline measured, and it is not measured here: a paraphrase is written text no document holds, so it names no item, has no character range and leaves nothing to re-extract and hash, while the paraphrase itself names an issue's subject, which this public repository may not carry.
The 121 kind-2 cases were committed as descriptors once and refused on every run, each with `no side file holds this query`; they are gone from `cases.json`, and what this measurement reports is kind 1 and kind 3.

`run_search.py` runs the cases against a search route and writes one JSONL row per case.

- If `FIXTURE_DATABASE_URL` is set, the runner reads case texts from that database.
If it is unset, the runner reads case texts through the deployment's read API.
The runner checks each query against its descriptor's hash and refuses the case if the text has moved.

- Every row carries its mode.
Measured rows carry ranks, counts and times, not the query or the results' titles.

- `--workers 1`, one request at a time, is the latency measurement; more workers measure recall faster and say nothing about latency.

`analyze.py` is both the table a person reads and the check a later run has to pass.

- It prints recall at 1, 3, 10 and 20, MRR and "absent from the page", per case kind and over the kinds together, each beside the baseline the hybrid route measured on the same cases, and the run's latency.

- It also counts, for a sentence from an issue's own spec, how often the issue's document comes back while the issue does not, which is the defect this measurement was made for.

- Then it asserts the same floors in either mode, printing every rate with the n it was computed over, and exits non-zero naming each floor the run missed and by how much.
The floors are: kind 1 — R@1 at least 84%, R@3 at least 90%, R@20 at least 93%, absent from the top 50 at most 6%, and the document-without-the-issue defect exactly 0% at every depth; kind 3 — R@1 at least 79% and R@3 at least 83%.

- Each of those is set where the next harvest cannot cross it for a reason that is not the code, which is a lesson this tree paid for.
They were first read to a tenth of a point off one harvest of 4,369 issues; a harvest a day later, of 4,793, read kind 3's R@1 at 79.8% against a floor of 80.0%.
The same cases on that same fixture, served by the build of the day before, read 79.8% too, so what moved was the corpus rather than the search.
A floor a growing corpus steps over says nothing about a change, so each sits a whole point under the lower of the two harvests' readings, except where that reading is already a whole point clear.

- The `--serial` run must have the same mode as the main run.
For keyword-only runs, `analyze.py` checks that the median server `took_ms` is at most 100 ms and exits non-zero if it exceeds the budget.
It reports the 95th and 99th percentiles without a ceiling.
For full-search runs, it reports all three percentiles with the sample size and does not assert the keyword budget.
That median is not the command bar's own latency, and reading it as the bar's median reads the wrong measurement.
A case here is a whole sentence of 8 to 183 words, median 77 — a line someone wrote in a spec, an ask or a comment — where the bar type-aheads on the three or four words a person has typed so far, and a search costs more the more lexemes it carries.
What the bar's keystroke costs is below this, and this measurement does not say by how much.

- 100 ms is a bound two pods and two harvests agree on.
On one pod, against the 4,369-issue harvest, ten serial runs read 29, 30, 30, 31, 31, 31, 43, 44, 45 and 45 ms; on a second pod, against the 4,793-issue one, the same cases read 55, 63 and 69 ms, and the build of the day before read 65 ms on that same fixture.
It is nobody's target, so every run it was read off passes it by construction, and what it catches is the run after a change — an embedding call back in the keystroke path, which costs about a second, or a leg that stopped using its index.
The same cases read 77, 79, 82, 98 and 449 ms at the median while the page cache was cold and `issues_search` carried a pending list, which 100 ms refuses.

- The tail is reported rather than asserted because it is not this path's to hold.
Two of the 104 cases of the serial sample match 16,454 and 20,578 rows and cost seconds on every run whatever the search does, and those same ten runs read a 95th percentile anywhere between 428 and 613 ms, against 416 and 480 ms for two runs of the build before this change on the same database and the same cases.
A ceiling over that spread would fail at random, which is worse than no ceiling.

- It was read against `issues.search` holding each issue's key, its title and its whole primary document, which migration `20261105145242_issues_search_spec` put there: 8.5 kB a row against 190 bytes before, and 36 MB of out-of-line values across the table.
A number read against a vector of a key and a title alone is not comparable with this one.

- It also assumes `issues_search` is carrying no backlog of pending entries.
A GIN index created with the default `fastupdate` batches new entries into a pending list that every scan of the index must read whole before it reads anything else; 1.8 MB of that list priced the index above a sequential scan of `issues`, and the issue arm then detoasted the whole table on every search (INFRA-1042).
Migration `20261108015800_issues_search_fastupdate` turns `fastupdate` off and empties the list, and `load_fixture.py` migrates a fixture before it copies a row into it, so the index a fixture writes into batches nothing.

- Without a `--serial` run, `analyze.py` still reports latency but does not assert a latency budget.

- The one thing to know about those floors: they are the numbers this tree measured, rounded to the whole point towards the bound, and nobody's target.
The run they were read off passes them by construction.
What makes them a check is the run after a change: a floor missed there is a regression, where without them the same regression prints as one more row of a table nobody diffed.

- The floors are aggregate, so a change to which items a query matches could still clear them; `TestSearchReadsAQueryAsPostgresReadsIt` and `TestSearchFindsWhatAQuerysOperatorsAdmit`, in `packages/envoy/internal/dispatch/api/`, pin directly how a query is read and what it matches.

- A run that measured too few cases of a kind is void: `analyze.py` says so and exits non-zero instead of reading as a pass.
The minimum is nine tenths of the committed descriptors of that kind — 250 of the 278 kind-1 cases, 391 of the 435 kind-3 ones.
A run refuses a case whose text has moved since the descriptors were built, and a few such refusals are normal (the run of 2026-11-05 refused one); a run that measured a handful measured a broken fixture, a half-loaded corpus or a server that stopped answering, and a handful of cases may never read as a pass.

`serial120.json` is the 120 case ids of the latency sample, so a latency run is the same sample every time.

## Scoring the labelled query set

`score_set.py` measures the relevance of Dispatch search results against a frozen labelled set.

- `read-set` validates a frozen set and reports its query counts and agreement with the second judge.
With `--show-prompt`, it checks that the selected set contains the query before reading the prompt or context.
It does not read the second-judge sample.

- `run` sends the set's queries to one Dispatch server in one search mode and saves the ranked answers.
Before searching, it checks the URL, bearer file, mode, pace, result limit, output path, and local set.
It retries a failed request once.
A final HTTP 5xx response counts as a failed search and the runner continues.
A final 4xx response, redirect, or transport error stops the run without writing an answer file.
The error gives the query ID and failure class and, when available, the HTTP status.
An HTTP 200 response with invalid JSON or no JSON object also stops the run and identifies the query.
`--limit N` collects from 1 to 50 results per query; the default is 50.
`--set-issue KEY` identifies a canonical set's owning issue for validation; the default is the reference set's issue.
From set version 3, local captures keep positional build labels and otherwise use `run-<mode>`, omit `--settings`, and save an unknown degradation reason or rerank fallback as a boolean and a nonnumeric server time as `null`.

- `score` grades saved answers and reports metrics and paired differences for the selected runs.

- `production` runs both search modes against production, saves the answers, and reports the comparison with the baseline.

- `outcome` compares saved answers with the baseline without sending searches.

- `gate` compares a change with `main` and records the verdict for both modes, or just the shared modes in a dry run.

- `gate-check` reads the change's first aimed classes and gate run count without scoring or writing a record.

`run` and `score` default to `--half all`.
With `--half tuning`, they validate the full canonical set through the same frozen-set reader, then select tuning queries in memory.
They leave the canonical header, class labels, hash rule, split bits and file unchanged.
An empty tuning selection is refused.
The runner still accepts stripped inputs with only `meta.version` and query `id`, `text` and `filters` in all-half mode.
It refuses tuning mode for stripped inputs, which have no authoritative half selection.
Canonical runner inputs are validated in all-half mode too.

Tuning scoring accepts either full answer files or tuning-only answer files against the original canonical set.
It removes known held-out lines from saved runs and baselines before validating answers, resolving items, building candidate pools or judging.
Unknown query IDs and missing tuning answers are still refused.
Both fresh and stored second-judge samples, agreement, per-query metrics and reports cover only tuning queries.
No held-out or whole-set metric groups or held-out failure counts are reported as computed in tuning mode.

All runs supplied to one tuning `score` command, including baseline modes, share one comparison pool through `quality_score.score_runs`.
The pool combines the stored items and every supplied run's top ten after the existing exclusions, using the newest grades for the selected judge.
`--compare` selects the printed paired difference; it does not limit the tuning pool.
All-half scoring keeps its existing pools: the `--compare` pair shares a pool, and other labels are scored separately.

`score`, `outcome`, `production`, and `gate` require at least one `--model-under-test`, including with `--no-judge`.
Repeat `--model-under-test MODEL` for each model under test.
If the run tests no model, pass `--model-under-test none`.
Do not combine `none` with a model name.
Neither judge can share a model family with a model under test or with the other judge.
Bedrock IDs can include a numeric version suffix and a region prefix of `us.`, `eu.`, or `apac.`.
Bedrock provider aliases use the same family table as bare model names, so `bedrock/qwen.qwen3-32b-v1:0` belongs to the Alibaba family.
Moonshot models use the `kimi` prefix or an explicit `moonshot/` route and follow the same family-separation checks.

Scoring defaults to the judge model and prompt document named in the set header.
Use `--judge-model MODEL` to select another model and `--judge-prompt NAME` to select a prompt document on the set's issue.
The run uses the set's pool grades only when its judge matches the set's model and prompt hash.
The prompt hash keeps the System and User blocks separate, so moving a line between them makes a new judge; on the reference issue the set's judge is `claude-opus-5-5` with the pinned hash.

The second judge defaults to the model in the stored sample.
If no stored sample exists, the command selects a default from a different family.
Use `--second-judge MODEL` to select a different second judge.
If the stored second judge shares the run judge's family, the command names both models and refuses the run.
Use `--second-judge` to name a judge from another family in that case.

Every scoring run reports linear weighted kappa and the number of pairs compared.
When the run uses the set's judge and the second judge matches the sample model, the command reuses only the selected pairs and grades from the stored sample.
If exclusions remove them all, it reports zero pairs without drawing replacements or reading the second judge's judgments.
Without a matching sample it draws up to 200 pool pairs with a fixed seed.
If the second judge matches the set's model and prompt hash, the command uses pool grades for that judge without a gateway call.
For other judges it uses their judgments document for the run's prompt.
Under `--no-judge`, kappa covers only pairs both judges graded, even if the second judge's document is missing or incomplete.
From version 3, offline failure reports cover both ranking candidates and the agreement sample.

All four scoring commands validate their set, judge selection, and scoring inputs before reading result items, writing artifacts, or searching.
They load the prompt for a Dispatch-backed set even with `--no-judge`.
On the reference issue, a run always reads its judge prompt from Dispatch, even with `--set-file`.
Local scoring with `--set-file` on a non-reference issue can skip the prompt.
For `score` or `outcome`, `--set-file` requires `--sample FILE`, and `--sample` requires `--set-file`.
With these options the command reads the sample from the file, not from Dispatch.
Each JSON Lines sample row has the fields `pair` (`"<qid>|<item>"`), `score` (an integer from 0 to 3), and `model` (the second judge).
A gate on a non-reference set can also skip the prompt if the set has no published prompt.
A scratch gate with neither a published prompt nor a stored sample reports `n/a over 0 pairs`.
Both exceptions require `--no-judge`, the set header's model and prompt name, and no `--judgments` file.
`--judgments` always needs the prompt to check the file's prompt hash.
When judging is on, they also check the gateway URL and token file.
`--judge-workers` must be at least 1, including with `--no-judge`.

To grade missing pairs, set the gateway URL with `--gateway-url` or `ANTHROPIC_BASE_URL`.
The command sends the pod's projected token from `/var/run/operator/token` to the gateway as its bearer and reads the file again for each call.
To read the token from a different file, pass its path to `--gateway-token-file`.
The command needs no key, so it needs no `agent-secrets`.
With `--no-judge`, the command scores known grades without calls to the gateway or writes of judgments.
Without access to the prompt, `--no-judge` requires the set header's model and prompt name.
This flag does not stop writes of answers or gate records.

The scoring commands cache item metadata and judge excerpts in `score-set-cache` under the system temporary directory, normally `$TMPDIR`.
Use `--cache` to choose a different directory.

```bash
python3 scripts/search-measure/score_set.py score --run trial=trial.jsonl.gz --model-under-test none
python3 scripts/search-measure/score_set.py outcome --later-full full.jsonl.gz \
  --later-keywords keywords.jsonl.gz --model-under-test none
python3 scripts/search-measure/score_set.py production --model-under-test none
python3 scripts/search-measure/score_set.py gate --issue ACME-2 --commit "$BUILD_COMMIT" --aim short \
  --main-full main-full.jsonl.gz --main-keywords main-keywords.jsonl.gz \
  --change-full change-full.jsonl.gz --change-keywords change-keywords.jsonl.gz --model-under-test none
```

The set's issue holds `set-v<N>.jsonl.gz`, `judge-prompt.md`, `baseline-answers.jsonl.gz`, and the second judge's sample `judge2-sample-v<N>.jsonl`.
When the commands have new judgments to save, they write a new version of `judgments-<model>-<prompt-hash>.jsonl` for that judge on the set's issue.
Every write to Dispatch uses the `dispatch` CLI, or the executable named by `DISPATCH_BIN`.

`run` saves answers only to the local path given by `--out`.
`score` uploads each `--run LABEL=PATH` as `answers-<label>.jsonl.gz` to the set's issue unless you pass `--no-save`.
In tuning mode it uploads only selected answer lines and marks the saved-run header `half: "tuning"`, without rewriting the input answer file.
In all-half mode it uploads all answer lines, with the protected fields described below from set version 3.
It does not upload the baseline.
Judgment uploads retain the complete authoritative history and original item keys, including judgments outside the selection. Reports use canonical keys, such as `issue:ACME-3` for `issue:acme-3`.
With `--no-save` it uploads nothing at all: the grades it pays the judge for are kept in `<cache>/judgments/<set issue>/` under the judgments file's own name instead of a new version of that file on the set's issue.
The next `--no-save` run with the same `--cache` reads them with the grades on the set's issue, so it asks the judge only for what is still ungraded; where both hold a grade for a pair, the issue's grade wins.
A run that saves, `gate`, `production` and `outcome` never read the kept grades.
When `score` uses a local set and uploads answers, it checks that the upload issue exists first.
`production` uploads `answers-production-full.jsonl.gz` and `answers-production-keywords_only.jsonl.gz` to the set's issue.
Before the first search, it checks the server URL, bearer file, pace, frozen set version, and baseline.
It saves each mode as soon as that mode finishes, before starting the next one.
`outcome` reads saved answers but does not upload them.
Answers uploads create new versions without a precondition token.

`gate` and its dry run validate the runs and check that the change issue exists before uploading any answers.
A dry run also checks that its record issue exists before uploading any answers.
Both commands grade and score the whole change and all steps before uploading the runs.
They upload the runs before saving the record.
They use `answers-gate-<change-key>-<side>-<mode>.jsonl.gz`, not the label in the saved run header.
The change key is the lowercase `--issue` key, or the lowercase `--record-issue` key in a dry run.
The side is `main`, `change`, or the step name, and the mode is `full` or `keywords_only`.
Steps share the whole change's `main` upload for each mode.
Repeating a gate for the same change creates new versions of the same artifacts for the sides and modes it scores.
Step names must use only ASCII letters, digits, underscores, dots, or hyphens.
The gate refuses the reserved step names `main` and `change` before any write.
The gate does not upload any runs if an input run has missing queries or an invalid final request status.
`gate` writes `search-gate-record.json` to the change's issue.
A dry run writes `search-gate-dry-run.json` to the issue named by `--record-issue` instead.

Each saved run and each baseline mode must have one answer line per query in the scored selection.
In all-half mode, `score`, `outcome`, and `gate` (including a dry run) refuse a run with missing or extra queries before reading result items.
Tuning scoring requires exact coverage after known held-out lines are removed; it never drops an ID merely because its hash is held out.
`production` checks both baseline modes for missing or extra queries before searching.
They print the offending query IDs to stderr, exit non-zero, and report no scores or verdict.
A saved run's last request for each query must be HTTP 200 or 5xx.
Otherwise, the reader refuses the run and reports each affected query ID with its last status or transport error class.
Version 3 comparison reports and public records accept checked values through one writer.
It refuses arbitrary descriptions, raw record keys and values, nonfinite numbers, malformed commits and prompt hashes, and unknown judge models.
Builds use their positions in the original spec, and comparison steps and custom cases files use their input positions.
The writer names valid tuning query IDs and uses markers for held-out, unknown, and invalid IDs.
Refused and unjudged tuning pairs retain their attribution, and reports omit the stored free-form reasons.
`read-set --show-prompt` reports only the prompt hash for an allowed v3 tuning query and refuses a held-out query.
The worker emits checked status and coordinate fields for search failures. Protected bootstrap failures report the phase and exit status.
Ranking files retain the data needed to reproduce a score, including the selected query IDs and ranked items. They have checked headers, omit raw labels, and are distinct from public summary records.
The scorer validates protected headers and ranked references before judging, including the answers excluded from a gate's scores.
A final HTTP 5xx with no successful request scores as an empty answer.
Each measure line gives the failed-query count for its group.
`score` and `gate` list failed tuning query IDs and give only the count for held-out queries.
For version 3 or later, `production` and `outcome` report held-out failures and retries by count. Older reports include individual failures.
If `--no-judge` refuses a run for missing grades, `Ungraded items` gives the total number of missing pairs.
`score` and `gate`, including a dry run, list only tuning pairs and give a count for any held-out pairs.
Version 3 and later name the judge on each tuning pair it refused or left unjudged.
`production` and `outcome` list all ungraded pairs.

For each compared mode, the gate reads the verdict once with failed queries scored as misses.
It reads the verdict again without any query that failed on either side.
The record keeps both readings, and the gate passes only if both pass in every compared mode.
From version 3, each reading fails if neither people's part has a paired held-out nDCG@10 score.
The class minimum is 20 scored held-out agent queries (the held-out queries of the class that no leave-out list removes), even if fewer have a paired nDCG@10.
The report and record show both the class size and the number of scored pairs.
The gate leaves out a query whose id or folded text matches a query in a source set or a scored wording in a source cases file.
From set version 3, the required sources are `INFRA-4896`'s frozen set version 2 and `INFRA-8556/ruling-search-cases.json@1`.
The copy runner checks both sources and the surviving held-out queries before starting the comparison Job.
The scorer checks the sources again before preparing candidates and refuses a missing source or a pinned cases file with invalid rows or a count other than 104 scored wordings.
The repeatable options `--leave-out-set-version N` and `--leave-out-cases ISSUE/FILE@VERSION` add exclusion sources.
Versions 1 and 2 use an empty list unless the caller names a source.
The cases reader skips controls and numbers each scored case's wordings `<case id>.1`, `.2`, and so on.
Folding is Unicode NFKC, then case folding, then removing every character of the Unicode categories P (punctuation) and S (symbols, such as a backtick, `$`, `+` or `|`), then making each run of white space one space, with none at either end.
It computes the list when it runs; the set's rows carry no mark.
A left-out query counts in no paired difference, class size, failed-query count or lost first hit.
From set version 3, excluded queries also contribute no candidate pairs, judge calls, `degraded` or `rerank_fallback` counts or agreement totals.
The ranked answer artifacts retain the full saved runs.
Before it judges, uploads or writes anything, the gate refuses `--leave-out-set-version` of the version it scores, and a list that leaves no held-out query to score.
From set version 3, at least one held-out query from part (b) or (c) must remain after exclusions.
For those sets, the gate and dry run require every whole-change run header to carry the same commit SHA as `--commit`.
Set the header when capturing change answers with `score_set.py run --commit`.
The gate prints, and the record keeps under `numbers.leave_out`, the sources, the number of queries left out, and the scored held-out queries: their number in each part and a sha256, both read before any nDCG or failed-query filter.
Reports and saved gate records label custom cases files and comparison steps by their position in the input.
The sha256 is of the scored held-out ids sorted by code point and joined by a line feed, with no line feed after the last, encoded as UTF-8.
From set version 3, the gate prints the left-out and scored tuning ids before metric and failed-query filters.
For held-out queries, it prints only the counts and checksum.

From set version 3, each row carries `asked_at` (a real UTC time such as `2026-12-01T10:00:00Z`) and `source` (where the query was read from, not blank), and the header carries `judge_prompt_hash`, the 12 lowercase hex digits of `quality_judge.JudgePrompt.hash` that the judgments of its pool carry.

`gate` and `outcome` print the `degraded` and `rerank_fallback` counts and judge agreement for each side in each mode.
Agreement gives the number of opened or named items graded 2 or 3, out of the number graded.
The gate stores these counts with the whole-change and step comparisons.

The judge records a `content_filter` response as a refusal and never asks the same model and prompt for that pair again.
A refusal counts as grade 0 in the ranking and the pool.
The run counts refusals and lists refused pairs under the same naming rule as failed searches.
A malformed answer is retried once.
If the answer is still malformed, or no read gives the item text, the pair stays unjudged.
It stays at its rank with grade 0 in all scores and can be retried in a later run.
The run counts and names unjudged pairs under the same rules as refused pairs.

## Candidate result hooks

Python callers of `quality_run.run_set` can pass the keyword-only `result_hook=quality_rerank.measurement_hook(candidate, model=..., deployment=..., timeout_ms=...)`.
The default is `None`; the command-line actions do not select or call a candidate.
The runner calls a hook only for a successful, nonempty full-search response, before removing result text.
Keyword-only responses, empty results and failed attempts never call the hook.

The adapter calls `candidate(query, project, documents)`, with the search text and explicit project filter (`None` when absent) as ephemeral inputs.
Each document contains exactly `position`, `kind`, `owner_key`, `owner_title`, `document_name` and `snippet`.
Positions start at zero.
Issue-owned hits use `owner.key` and `owner.title`; an issue document uses `artifact.name`, and a standalone document uses `owner.name`.
Absent issue fields are empty strings, with no legacy issue-title fallback or extra reads.
The candidate receives no result IDs, raw response object, caller context or judge context.

The candidate returns a list of positions or `quality_rerank.CandidateAnswer(positions, usage, request_count, http_status)`.
Omitted hits follow in their original order.
An empty list keeps the fused order; a malformed container, duplicate, out-of-bounds position, boolean or other noninteger records `invalid_order` and keeps the whole fused order.
`usage` saves only finite nonnegative `billed_units`, `input_tokens`, `output_tokens`, `total_tokens` and `search_units`.
Other usage fields are excluded.
The hook takes the billed unit's name as explicit `billing_unit` metadata.
Bare lists and raised exceptions have unknown usage and request count, not invented zero usage.
Malformed numeric evidence records `invalid_response`; malformed positions and late answers still retain valid usage evidence.

The hook returns `(results, receipt)` to the runner; a custom hook with no measurement receipt returns `(results, None)`.
The runner maps positions back to the original hits, preserves identity, owner, score and block ID, then saves each hit through its existing text-free result serializer.
It stores the receipt under that search request's `candidate` member, through the same `write_saved_run` and `read_saved_run` path as the ranked answers.
Each receipt keeps model, deployment, capture timeout, observed wall time, outcome, a fixed safe error class, HTTP status/class, censoring, usage, request count and the applied positions.
Exception messages, bodies, type names, URLs, credentials and candidate payloads are never copied into a receipt.
Model, deployment and billing unit are caller-supplied metadata identifiers, not values extracted from an endpoint.
Query text, project call inputs, titles, snippets, searcher context and judge context are not saved.
With no hook, the saved-run shape is unchanged.
Saved request times still describe only the search request; the nested candidate receipt times the candidate call separately.

The callback owns its transport timeout enforcement.
The hook records the explicit capture bound and keeps fused order on a callback timeout, a return at or beyond the bound, HTTP failure, other transport error or candidate exception.
It does not interrupt a synchronous callback or register any provider client.

`search_receipt(record)` selects only `id`, `embedder`, `text_version`, every step's `name`/`us`/`outcome`, `total_us`, `embed_us`, `less_embed_us`, `pipeline_version`, `status` and `http_status` from the existing search-record read shape.
A caller can attach that result as a request's `search_record` member before saving the run.
Private record fields, including words, callers, filters, results and opened hits, are excluded.
The selector performs no network, item or database read.
Receipt retrieval and correlation through a qualified runner are not implemented here; the selector and synthetic fixtures do not qualify a real copy response.

`timing_summary(run)` reads saved candidate receipts and reports outcome counts, capture bounds and censoring.
Its p95 uses successful uncapped observed times and the shared sorted-input nearest-rank helper, `analyze.percentile`.
The helper interprets percentile fractions as decimal values and selects a sample without interpolation.
The summary reports `complete: false` and `p95_ms: null` if any attempt was censored or no successful uncapped sample exists.
Such a run is not a completed timing measurement.

`replay_timeout(run, timeout_ms)` returns a separate in-memory saved run, never calls a candidate, and refuses a timeout above any capture bound or a second replay.
Calls at or beyond the selected timeout use fused order; other failed calls retain fused order.
The original positions reconstruct fused order without scores or item reads.
Each receipt retains its measured outcome, observed time, HTTP status, usage and request count, with the applied timeout and outcome under `replay`.
The result uses the existing saved-run writer and reader.
A later selection caller must apply this replay before comparing saved tuning outcomes.

`quality_gate.tuning_skipped_classes(query_set, raw_paired)` and `quality_gate.tuning_verdict(query_set, effective_paired, aimed=())` are separate pure calculations over prepared paired `nDCG@10` estimates.
Their query set must come from the canonical `read_set` validator, or that set's tuning selection.
Both select tuning rows before reading their stored class labels; neither reclassifies text or reads held-out estimates.
The caller first applies any timeout replay, then scores the raw candidate against fused answers with the existing `quality_score.score_runs` shared pool and newest grades, and computes `paired_differences`.
`tuning_skipped_classes` returns only classes with at least 20 part (a) tuning queries and a raw paired interval upper end strictly below 0.
The minimum uses the canonical class size, not the number of defined metric pairs; other parts and held-out rows do not count.
Smaller classes, missing estimates, and upper ends equal to or above 0 keep reranking.
The caller keeps this chosen skip list separately, restores those classes' saved answers to fused order, and rescores the effective setup with `score_runs` and `paired_differences` before asking for its verdict.
Rescoring must retain the same shared pool and newest grades, including the raw candidate's pool contributions; class estimates cannot be used to invent a corrected aggregate mean.
Only `tuning_verdict` makes the pass/fail decision, from the effective setup's recomputed estimates.
It reuses `mode_numbers` for the agent mean at least 0, agent interval lower end strictly above -0.05, no eligible agent-class confident loss, and no confident loss in either people's part.
It neither chooses nor returns skipped classes, so nonnegative effective class estimates do not erase the caller's chosen skip list.
Class readings expose `tuning_size`; the held-out gate's default readings and ledger remain unchanged.
Neither helper runs scoring, judges items, selects a model or timeout, writes a gate record, or establishes a measured quality result.
Live resource placement and real scoring remain separate prerequisites.

`cost_summary(run, usage_source=..., price=..., volume=...)` uses actual `usage.billed_units` across every measured attempt, including failed, timed-out and replayed calls.
`usage_source` identifies the saved measurement; `price` supplies `model`, `deployment`, `unit`, `usd`, `units` and `source`.
The model, deployment and billing unit must match the receipts.
`volume` supplies measured eligible candidate invocations as `calls`, the observation window in `window_s`, and `source`.
Those calls are candidate invocations, not HTTP requests; a receipt's reported request count can include several HTTP requests.
The cost per invocation is measured billed units times the supplied unit price, divided by measured attempts.
Window and daily costs scale that value by the supplied calls and window; neither price nor daily traffic has a default.
Unknown billing or request counts remain counted and make the estimate incomplete; partial costs are lower bounds.
Timeout replay never removes billed units or requests.

`capture(transport, model=..., deployment=..., timeout_ms=...)` records a callback returning `(http_status, decoded_body)`.
The callback owns authentication, transport and decoding.
The recorder keeps status/class, timing, safe failure class, model/deployment and nested JSON types only, with no object keys or scalar values.
Type-only evidence cannot qualify a provider response parser.
There is no provider registry, provider parser, capture CLI request, model selection or gate logic in this interface.

## Candidates for part (c)

`quality_candidates.py` reads people's command bar searches from `GET /api/v2/search-records`, requesting each UTC day as one 24-hour window.
Each day is read page by page from the last item read (`after`), as the route asks a reader of a day to.
It keeps a record only when `caller_kind` is `user`, `source` is a search route rather than `answerer`, and `opened_hits` names at least one item (`kind` and `id`), in either the keystroke or full tier.
Hits that name only a rank give no item, duplicate opened items are dropped in first-open order, and records whose opened hits name no item are counted apart and left out.
Each kept record becomes a row in the query set's query format: `id` is the search record's id, `part` is `"c"`, `text` is `words` as written, `cut` is `words_cut`, `class` comes from the newest frozen set's `class_rule`, `caller` is `"person"`, `held_out` comes from the set's fixed hash, `unreadable` is `[]`, and `opened` lists the opened item keys.
Candidate rows carry no `pool` and no grade.
In `filters`, `number_project` stays only on a search whose words are a bare issue number above 0 and that names no project filter, because there it picks the project whose issue of that number leads the results; on every other search it narrows nothing and is removed.
When the remaining filters name one project (`projects` with one key and `project_count` equal to 1), those two members become `"project": <key>`, and every other member stays as recorded.
`score_set.py`'s runner accepts only `project` in `filters` today (`check_search_query` in `quality_run.py`) and refuses a query with any other filter, so a row carrying `number_project`, several `projects`, `status`, `author`, `since`, `until`, `kinds` or `as_of` is handled or dropped when a set version takes it.
Before any read, the command refuses `--to` earlier than `--from` and refuses a last day whose end plus two minutes is later than now (UTC), so searches that take up to 30 seconds to store their records are not missed.
Each run writes a new version of `set-part-c-candidates.jsonl` on the set's issue holding only that run's days, or uploads nothing and exits 0 when no row is kept.
The set reader never reads `set-part-c-candidates.jsonl` as a set: its name is no `set-v<N>.jsonl.gz`, and its rows carry no `pool`.

```bash
python3 scripts/search-measure/quality_candidates.py --from 2026-11-30 --to 2026-12-02
```

## The copy run

Run `copy_run.py` from a clean checkout whose commit is the head of a branch on `origin`.
Run the command on the worker that holds the evaluation account.

A session whose Dispatch token comes from the credential broker runs the command under `dispatch proxy --socket "$(mktemp -d)/socket" -- <command>`, which `copy_run.py run --help` names.
Use `--estimate` to print the same admission calculation without contacting Kubernetes.

```bash
python3 scripts/search-measure/copy_run.py run --profile "$PROFILE" --spec "$SPEC" --estimate
python3 scripts/search-measure/copy_run.py run --profile "$PROFILE" --spec "$SPEC" \
  --manager-kubeconfig "$MANAGER_KUBECONFIG" \
  --session "$PI_SESSION_ID" --title "Search copy comparison"
python3 scripts/search-measure/copy_run.py check-log --log "$RAW_LOG"
```

Without `--session`, the command uses `PI_SESSION_ID`, then `DISPATCH_SESSION_ID`.
The command uses `--manager-kubeconfig` for the server dry run and to create, read, and delete the Job on the build manager.
The command sets the pod template annotation named by the profile's `placement_annotation_key` to its `cluster` value.
The command waits while the Job is suspended in the build manager's queue.
If a manager read keeps failing, the command waits about a minute across retries, then refuses with the read and kubectl's last error line.
Before reading pods or logs, it checks that the manager's assigned worker matches both the profile and this pod's worker name from the metadata server.
It refuses the run if the names differ or the metadata read fails.
Pod and live log reads use this pod's in-cluster `kubectl`.
If the pod is gone, the command reads only that worker's logs from Cloud Logging.
It prints the Job name and the path of the raw log under `TMPDIR` for ordinary runs. Protected comparisons display a Job fingerprint and the generated log basename.
It deletes the Job after following the log, including on failure or interrupt.
`check-log` checks frame checksums, sequence numbers, and the final frame count without contacting Kubernetes.
It prints record counts and checked failure coordinates when available.
For a refused set run, the Job logs the build, mode, and refusal (query ID and failure class or status), with no other runner output.
The Job logs each build's `/healthz` status, commits, and schema version in a `healthz` frame and requires HTTP 200 and matching commits.

### Profile

Use an operator-controlled JSON profile. Keep it outside this repository.
`copy_run_profile.schema.json` defines all required keys.
The command refuses duplicate keys in the profile.
[`copy_run_profile.example.json`](copy_run_profile.example.json) is a complete example with neutral values.
Use `--profile FILE` for a local copy or `--profile-artifact ISSUE/SLUG@vNUMBER` for a specific Dispatch version.
The run record includes the local file's path and SHA-256, or the artifact reference and version.

- `namespace`, `job_name_prefix`, and the digest-pinned `image` identify the Job and its image.
- `cluster` names the worker that holds the evaluation account. Use a Kubernetes name of at most 63 characters.
- `placement_annotation_key` must match the build manager's configured pod-template annotation key exactly.
  Use lowercase ASCII and a name of at most 63 characters, with an optional DNS subdomain prefix of at most 253 characters followed by `/`.
  The key must differ from `session_title_annotation`.
- `class_selector_key`, `classes.long`, `classes.long_ondemand`, `runtime_class`, and `storage_class` select the nodes, runtime, and scratch disk.
- `labels` and `pod_labels` are string maps for the Job and pod template.
  A value of `{session}` becomes the caller's session ID.
  `session_title_annotation` names the title annotation on both objects.
- `bucket` and `export_prefix` locate the export.
- `google_account` is the Google service account email that the metadata server must return for an export run.
- `gateway.audience` and `gateway.url` configure the gateway.
  `gateway.pod_labels` adds pod labels only when the run needs a gateway token.
- `azure.tenant_id`, `azure.client_id`, and `azure.endpoint` are available to the run spec.
  `azure.token_audience` and `azure.token_path` set the projected Azure token's audience and file path.
  A relative path starts under `/var/run/secrets/azure/tokens`.
- `cloud_logging_project` locates logs when the pod is gone.

A run on the export or one that calls a model service uses `service_account`.
A seeded run without model access, or a probe without model access, uses `no_identity_service_account`.
The operator must configure that account without credential grants. It must differ from `service_account`.
An Azure build receives a projected token.
The command never uses the `default` account or creates a Secret or ConfigMap.

### Run spec

The spec is JSON.
Values can use `${profile.<dotted key>}` and `${env.<NAME>}`.
Use `${env.<NAME>}` to supply non-secret settings only.
The command leaves these placeholders for the Job:
`{url}`, `{database_url}`, `{token_file}`, `{binary}`, `{tree}`, `{out}`,
`{gateway_token_file}`, `{cache_endpoint}`, and `{azure_token_file}`.

| Field | Value |
| --- | --- |
| `source` | `{"kind":"export","night":null}` for the newest whole night, or use a `YYYY-MM-DD` night; its restore leaves `search_items` empty, so do not measure keyword search on it. Use `{"kind":"seeded","scale":0.01}` for a seeded database or `{"kind":"probe"}` for a probe without builds. |
| `record_issue` | Issue key for the run record. |
| `rates_issue` | Issue holding the newest `embedder-rates.json` and `copy-run-times.json`. Required for export runs. A seeded run without it uses the default restore time and has no measured rates. |
| `set` | `{"issue":"ACME-1","version":null}` picks the newest frozen set. An integer selects that set version. Omit this field or use `null` for a run without a set. Set `"half":"tuning"` for candidate measurement. |
| `models_under_test` | List of model names under test. Required when `set` is not `null`, and not allowed otherwise. Use `["none"]` if the run tests no model. |
| `judge_model`, `second_judge` | Required for tuning-only candidate measurement and for a gate or dry run on set version 3 or later. Use `openai/gpt-6.2-sol` when `models_under_test` includes Claude and `claude-opus-5-5` otherwise. Use `kimi-k3.1-pro` as the second judge for both. |
| `builds` | List of objects with `name`, `commit`, `rows`, `mark`, `production_model`, and `scripts`. Defaults to `[]`. |
| `cache` | `null` or `{"mode":"cache","upstreams":[URL, ...]}`. Use `passthrough` to count calls without caching. |
| `gateway_token` | `null` or `{"period_seconds":1200}`. A build row with `{gateway_token_file}` also requests the token writer. The period defaults to 1,200 seconds. |
| `test` | Test-only settings such as `no_textsearch`, `omit_table`, `token_source`, `rate_items_per_minute`, and `unmatched_embedder`. Defaults to `{}`. Export runs cannot set test settings. |
| `deadline_seconds` | Optional probe-only integer from 1 to 43,200. Sets the Job and pod deadlines. |
| `probe` | Optional object. `action` is `check` (the default), `oom`, or `deadline`. `memory_limit` sets the probe's memory request and limit, for example `"512Mi"`. |
| `gate` | Optional `{"issue":"ACME-3","aim":["short"],"main":"main","change":"change","steps":{"ranking":"step-1"}}`. Use `baseline_commit` to pin the comparison's baseline to a full commit SHA. The named `main` build's resolved commit must match that pin, or the current main tip when the pin is omitted. |
| `dry_run` | Optional comparison with the same fields as `gate`. It writes its aims and verdict to `record_issue` without counting a gate run. |

For runs with a set, the command runs the scorer's judge check before it contacts Kubernetes.
When a comparison specifies its judges, the same model names go to preflight and the scorer.
For runs that use the defaults, the second judge comes from the sample or the scorer's default when there is no sample.
The two judges must be from different model families, and neither family may match a model under test.
The set's issue must contain the judge prompt document.
Set `ANTHROPIC_BASE_URL` in the environment where you run the command.
The judge check reads the pod's projected token from `/var/run/operator/token`.

The command uploads each build's answers to the set's issue under the run-unique names in the run record.
A gate or dry run also saves the answers it compares as `answers-gate-<change-key>-<side>-<mode>.jsonl.gz`.
The gate uses the lowercase `issue` key.
A dry run uses the lowercase `record_issue` key.
Step names may contain only letters `A–Z` and `a–z`, digits `0–9`, underscores, dots, and hyphens.
The names `main` and `change` are reserved.

Use `main`, `head`, or a 40-hex SHA for each build's `commit`.
`main` means the current head of `origin`'s `main` branch.
`head` means the tool commit.
`rows` is a string-to-string map of environment settings.
`mark` and `production_model` default to `false`.
Set `production_model` for builds with production's model.
These builds run first, with the `main` commit first among them.
Other builds run in groups by embedder identity and embedded text version, in order of first appearance.
A marked build embeds the whole database again.
Before reading coverage for a build that has the counts loop (migration `20261124011834`), the Job waits for that server's log to report `coverage counts recounted`, or `coverage counts filled` for an older build with that loop.
A switched server no longer runs that legacy recount. The Job also accepts a false `search_upkeep_kept_triggers_stand()` probe with `search_upkeep_state.marking` true and `activated_at` nonnull, then waits for the coverage API to report every item current.
A prepared schema whose probe is still true must finish the legacy recount, even if its permanent switch record has a row.
A build from before the counts loop answers coverage from live rows and is read at once.
Restores and vector rewrites disable triggers and empty the counts, so a report read before that first count ends can look complete while holding too few items.
A build that still runs Dispatch's ten retired one-time fills (`git merge-base --is-ancestor fd07553d <commit>` exits 1) does not start or become ready on a copy whose schema holds migration `20261228100954_drop_finished_fill_tables`.
A copy from before that migration holds most of the fills as unfinished, so such a build runs them again while it answers, and a comparison with it can be wrong.
On a copy that you serve yourself, measure such a build only once the query under Migrations in `docs/site/src/content/docs/dispatch/running-dispatch.md` answers `0`; the Job does not wait for it.
Each `scripts` entry requires a repository-relative `path`.
Optional fields are a string array `args`, a boolean `starts_server`, and an object `files`.
The command checks the script in the commit of its own build.
Named scripts receive the copy's database URL in `DATABASE_URL` and `DISPATCH_BENCH_DATABASE_URL`.
A named script can run `bun` at the version pinned by `.bun-version` in the tool tree.
The Job checks the binary's SHA-256 digest against `.github/ci-tools.yaml` before installing it.
Use `{main_tree}` in a script argument to pass the worktree for the run's `main` commit.

`files` maps environment variable names to local file paths, for example `{"DISPATCH_SEARCH_QUERIES": "/tmp/queries.txt"}`.
Relative paths start from the directory where you run the command.
Names must match `[A-Z][A-Z0-9_]*`. They cannot name credentials or variables the Job provides.
Each path must name a readable regular file of at most 262,144 bytes.
Together, the encoded set and file parts must fit in 1,000,000 characters of environment values.
The Job sets each variable to the staged file's path for that script only.

Do not include anything more private than the set's query texts. Every submitter in `builds` can read the Job spec that carries these files.
The Job frames the script's stdout and stderr as usual. Do not print the file's contents.

To compare search latency on one copy, add this entry to the `head` build's `scripts` list:

```json
{
  "path": "packages/envoy/scripts/search-latency-compare.sh",
  "args": ["{main_tree}"]
}
```

The Job checks out `main` for the script even if no build serves `main`.
The script alternates the benchmark between `main` and `head` on the same database.
The Job records the script's output and exit status.

For a build using `{cache_endpoint}`, `cache_upstream` selects a zero-based index in `cache.upstreams`.
The default is `0`, so two builds can share the first upstream.

A seeded source can select its seed binary with `seed_commit` (`main`, `head`, or a 40-hex SHA).
Omit it to seed with the tool commit.
Before serving any build on a seeded database (including `round_trip.prepare_vectors`), the Job refuses a seed whose `schema_migrations` lacks a retired-fill creating migration that a build under test holds; omit `seed_commit` or use `head`, `main`, or a commit that holds those migrations.
`"plan_check": true` migrates the empty database first, counts the rows of every table, runs the seed binary's `--plan` with no database, and counts again, then seeds; the Job frames the plan and both counts (`cp-seed-plan`).
It needs a seed binary that has `--plan`, which the tool commit has.
The tool commit's migrations run first and drop the tables of the retired fills, so a `seed_commit` there must be `legion-envoy-v54.0.0` or later: the seed of `legion-envoy-v51.8.5` still writes to one of them.
Add `"round_trip": {}` to dump the seed's tables that `packages/envoy/scripts/corpus-copy-tables.txt` lists, an optional one only where the seed's schema has it, and restore them before serving the builds.
If the seed's schema has `search_upkeep_switched`, one strict `pg_dump` invocation writes `embeddings`, `embedding_queue` and `search_upkeep_switched` to `embeddings.sql.gz`, even if the record is empty. Without that table it dumps `embeddings` alone.
After physical removal, `round_trip` omits `embedding_issue_sources` only when the live source has a true permanent switch record, the queue and none of the five legacy embeddings retry/dead columns.
The restore requires that same positive shape in the combined COPY file before accepting that missing file.
The restore uses migration files from the run's `main` commit, so use `"seed_commit": "main"` to dump that schema.
The following options apply only inside a seeded source's `round_trip` object:

- `"prepare_vectors": true` serves the first build on the seed until coverage is current, then stops it before dumping.
- `"delete_parents": [{"table":"issues","id":"ACME-1"}]` removes the named parent before the dump without deleting its children.
  The table can be `issues`, `asks`, or `comments`.
- `"omit_version": 23` removes that schema migration version from the dump.
  The Job reports versions after restoration and after each build boots.

An export source with `"list_only": true` lists the bucket without restoring it.
Use it to recover the end inventory when a copy Job ends early.

### Restore checks

Run the standalone restore target:

```bash
bazel test //scripts/search-measure:unittest_corpus_test --test_output=all
```

`unittest_corpus_test` runs separate unsharded `small`/`short` targets, including real `CopyJob.round_trip` dump-and-restore cases.
Each target keeps the 60-second budget.
The target starts its own PostgreSQL 18 server and runs the shipped `corpus-copy.sh` through `CopyJob.restore`.
Its migration tree copies only production migrations before `20261229073104`, then adds explicit scratch fixtures for the permanent record, the switched compatibility probe and physical removal.
Those cases do not read later production migrations or require them to exist.
The separate `unittest_corpus_membership_repair_test` adds the real `20261229174720` repair migration to that fixture tree.
It loads owners before a server starts and round-trips completed source repair state, requiring fresh unfinished repair progress at the destination.
The cases retain waiting text, retry/dead state and the permanent record across restore and identity reset; distinguish legacy from queue-authoritative coverage; refuse split or incomplete dumps; and check legacy bucket ordering.
The removal cases also rewrite identity with the old coverage tables absent and round-trip the contracted source through real `pg_dump`.
Migration replay can recreate retired objects, so those assertions distinguish replay from the later identity change on an already retired database.
Bazel supplies `dispatch-migrate`, PostgreSQL 18 with pgvector and pg_textsearch, `jq`, the restore script/table list, the compressed dump fixtures and the migration files.
A missing migration binary fails under Bazel and CI rather than skipping.
The ordinary `copy` tests separately cover the copy runner.

The real-server proofs are separate targets, and `--list` does not name them:

```bash
bazel test //scripts/search-measure:unittest_corpus_server_test --test_output=all
```

They use no schema fixture: each restores with this tree's own migrations and starts this tree's production `envoy-dispatch` with the local dev embedder.
With the binaries already built, run them from the repository root:

```bash
PGBIN=/absolute/path/to/postgresql18/bin \
SEARCH_MEASURE_TEST_DISPATCH_MIGRATE=/absolute/path/to/dispatch-migrate \
SEARCH_MEASURE_TEST_DISPATCH=/absolute/path/to/envoy-dispatch \
  bash scripts/search-measure/unittest.test.sh corpus-server
```

Each proof restores a combined dump with an old issue vector and newer waiting issue text, preserves the queue through the real identity reset, and then starts the server.
It runs the real `CopyJob.coverage` stage and requires the exact coverage counts, the stored text, hash, model and vector, and an empty queue.

- `switched` also waits for the old recount log line alone on the live server.
  That wait must time out without making a coverage request, and the real stage must then succeed again.
- `removed_live` first lets the server itself remove the older upkeep, and requires the catalog to hold none of it before the identity reset and after the coverage stage.
- `removed_dump` takes the real `pg_dump` of such a database and restores it.
  The restore replays the migrations, so the copy holds the older upkeep again.
  The first server started on the copy activates and is covered; the second removes the older upkeep, and coverage must still be exact.

A server removes the older upkeep only after activation: it tries once it serves, and then each minute.
So the removal proofs mark the restored source as activated before they start its first server, and start a second server on the restored copy.
They do not test the one-minute retry.
The tests shorten only the copy Job's own pause between coverage reads.
They are not evidence that the producer's exported snapshot is coherent.
Producer and restore integration must separately exercise the actual exporter output: every allowlisted table shares one snapshot, `embeddings.sql.gz` groups the queue and permanent record only when that snapshot has the record table, and `schema_migrations.sql.gz` is uploaded last.

### Refusals before Kubernetes

The command refuses invalid profiles and specs, missing substitution values, a dirty working copy, and an unadvertised tool commit.
The command reads `record_issue` and `rates_issue` directly and refuses a missing issue, because Dispatch returns an empty artifact list for it.
It refuses a missing script and names its build commit.
A build with `DISPATCH_DEV_SIGNIN=1` cannot run a script marked `starts_server`.
An export run cannot use the dev embedder or set test settings.
Only a probe can override the deadline.
The command refuses Bedrock, including a build that leaves the embedder unset without selecting the dev embedder.

The command refuses these rows because the Job owns them:
`DATABASE_URL`, `DISPATCH_AGENT_TOKEN`, `DISPATCH_PORT`, `DISPATCH_LISTEN_HOST`,
`DISPATCH_LISTEN_FD`, `DISPATCH_SERVER_URL`, `HOME`, `DISPATCH_NATS_DISABLED`,
`DISPATCH_IDENTITY`, `DISPATCH_IDENTITY_HEADER_TRUSTED`, and `DISPATCH_SIGNING_KEY`.

It refuses these credential rows by name:
`DISPATCH_SIGNIN_CLIENT_SECRET`, `NATS_NKEY_SEED`, `NATS_NKEY_SEED_FILE`,
`NATS_SERVICE_TOKEN_FILE`, `ENVOY_TOKEN`, `ENVOY_ACCOUNT_TOKEN_FILE`,
`DISPATCH_APP_PEM_B64`, `DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE`,
`DISPATCH_AZURE_EMBED_KEY`, `DISPATCH_AZURE_EMBED_KEY_FILE`, and `DISPATCH_DEV_SIGNIN_SHARED_KEY`.
It also refuses names ending in `_KEY`, `_KEY_FILE`, `_SECRET`, `_PASSWORD`, `_PEM_B64`, `_TOKEN`, or `_TOKEN_FILE`.
There are three exceptions for files the Job provides:

- `DISPATCH_AZURE_FEDERATED_TOKEN_FILE` accepts only `{azure_token_file}`.
- `DISPATCH_CHAT_TOKEN_FILE` and `DISPATCH_RERANK_CHAT_TOKEN_FILE` accept only `{gateway_token_file}`.

Other rows pass through unchanged after substitution, including `DISPATCH_TEST_HOOKS=1` and `DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE`.
The Job builds the server of a commit with `-tags testhooks` when a build of that commit has a `DISPATCH_TEST_*` row.
The estimate refuses next-embedder rows, missing or invalid tokens-per-minute settings, and a whole embedding without a matching rate.
It also refuses a sum above 39,600 seconds.
A whole embedding with nonzero estimated time selects the on-demand class.
All other runs use the regular long class.

### Scoring and records

For either comparison, `main` and `change` name builds. They default to the build names `main` and `change`.
The main build must serve the run's `main` commit.
Each optional `steps` entry maps a comparison label to another build name.
A gate uses the reference set issue's newest frozen set.
A dry run also accepts the newest frozen set on a scratch issue.
Its `issue` defaults to `record_issue` if it runs alone, or the change's issue if it shares a gate run's Job.
When both comparisons share a Job, the gate records its verdict before the dry run starts scoring.
A scorer that exits successfully without the matching terminal verdict fails the comparison.

After the Job, the command rebuilds both saved runs for each build under `TMPDIR`.
It refuses a run that is missing a query or a mode.
On a seeded run it passes the framed item text to `score_set.py` in a temporary file.
For candidate measurement, `set.half: tuning` selects queries before the Job receives them and gives the scorer `--half tuning` with both judges and every model under test. Gate and dry-run specs use `set.half: all` or omit the half.
Without either comparison, it prints the scores, including nDCG@10, for both modes of each build.
A gate or dry run on set version 3 or later prints a `Tuning judgment: ` JSON line for each refused or unjudged tuning pair with valid identifiers.
Each line carries `result`, `judge`, `query_id`, and `item_key`.
Saved answers go to the set's issue and carry checked item identifiers and ranks.
In protected comparisons, `block_sha256` preserves block identity for matching without retaining the user-supplied block ID.
The judge matches that digest against the document's blocks or, if Dispatch cannot supply the document, the seeded excerpts for that document.
The worker saves each distinct matched passage under its block digest, separately from the document opening. A missing match stays unjudged.
Protected comparison uploads keep supported query IDs verbatim. A malformed ID from an existing saved answer becomes a `query-sha256:` reference. The scorer resolves it against the selected set when reading the upload.

The command prints the name of the JSON run record on `record_issue`.
The record includes the Job manifest, estimate, builds and their `healthz` frames, coverage, step times, script results, restore report, and resources.
For a protected comparison the `placement` record fingerprints the Workload and cluster. The pod template records only the worker fingerprint as `metadata.annotations.requested_worker`, not the deployment's annotation key or value.
Other runs retain the Workload and cluster names and replace each encoded set or file part in the manifest with its SHA-256.
For each file, the record lists the build, script, variable, byte size, and SHA-256 digest, not the file contents.
The bucket report lists new object generations other than scheduled export files.
Without both inventories, the list of unexpected objects is `null`, not empty.
Only an export restore writes a version of `copy-run-times.json` on `rates_issue`.

### Keyword agreement

Download the run record and the newest `answers-production-keywords_only.jsonl.gz` version from the set's issue.
Run:

```bash
python3 scripts/search-measure/copy_run.py keyword-agreement \
  --record "$RUN_RECORD" --production-run "$PRODUCTION_KEYWORDS"
```

The command compares the two top-10 item sets for each query, without regard to rank.
It excludes hits for rows the restore deleted or items Dispatch says were created or changed after the cutoff.
The cutoff is the earlier of the export night at 02:00 UTC and the production run's start.
It reports removed hits, queries without two successful answers, and items for which it could not read a time.
For a projected v3 comparison receipt, keep the worker log under `TMPDIR` until this check runs.
Pass `--copy-log "$TMPDIR/<raw-log-name>"` using the filename printed by that copy run.
The command reads the complete, owner-only log locally and verifies that its run ID, baseline, export night, rankings and restore deletions match the receipt.
The command prints aggregate results. With `--copy-log`, it exits 1 if fewer than 90% of the queries agree.

## A run, end to end

```bash
cd packages/envoy && go build -o "$TMPDIR/envoy-dispatch" ./cmd/dispatch
python3 scripts/search-measure/harvest.py --out "$TMPDIR/corpus" --workers 24
python3 scripts/search-measure/load_fixture.py --corpus "$TMPDIR/corpus" \
  --database searchfix --dsn "$LEGION_TEST_PG_DSN" --server "$TMPDIR/envoy-dispatch"
```

Then serve the fixture with no embedder.
With no AWS region reaching the process, `embed.NewBedrock` fails, the server logs `meaning search unavailable`, and `s.deps.Embedder` is nil, which is the branch `runKeywordOnlyDegraded` serves:

```bash
env -u AWS_REGION -u AWS_DEFAULT_REGION -u AWS_CONFIG_FILE -u AWS_PROFILE \
  DATABASE_URL="postgres://…/searchfix" DISPATCH_AGENT_TOKEN=fixture-token \
  DISPATCH_NATS_DISABLED=1 DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT=8799 \
  DISPATCH_SERVER_URL=http://127.0.0.1:8799 DISPATCH_SIGNING_KEY=fixture-key \
  "$TMPDIR/envoy-dispatch"
```

Build the cases once against the corpus, then run them.
`run_search.py` reads the fixture's database URL from `FIXTURE_DATABASE_URL`, never from its command line, which every process on the machine can read:

```bash
python3 scripts/search-measure/build_cases.py --corpus "$TMPDIR/corpus" \
  --cases "$TMPDIR/cases_all.json" --out scripts/search-measure/cases.json
export FIXTURE_DATABASE_URL="postgres://…/searchfix"
python3 scripts/search-measure/run_search.py --cases scripts/search-measure/cases.json \
  --url http://127.0.0.1:8799 --token fixture-token \
  --workers 8 --out "$TMPDIR/out-all.jsonl"
python3 scripts/search-measure/run_search.py --cases scripts/search-measure/cases.json \
  --url http://127.0.0.1:8799 --token fixture-token \
  --only scripts/search-measure/serial120.json \
  --workers 1 --out "$TMPDIR/out-serial.jsonl"
python3 scripts/search-measure/analyze.py "$TMPDIR/out-all.jsonl" --serial "$TMPDIR/out-serial.jsonl"
```

`cases.json` is the descriptor set as it was built against a harvest of 2026-11-05: 278 kind-1 descriptors and 435 kind-3 ones.
A case whose sentence its document no longer holds is refused by the runner and counted, which is how a later harvest says what has moved under it.

## A run against a deployment

Set `DISPATCH_URL` to the deployment's URL and `DISPATCH_TOKEN_FILE` to the path of a file that contains its bearer token.
Where the session's Dispatch credential is the broker's (`DISPATCH_TOKEN_BROKER=1`), there is no token file: run each command whose client names no token under `dispatch proxy --socket "$(mktemp -d)/socket" -- <command>`, and its reads of `DISPATCH_URL` go through the proxy with the session's broker token.
Those commands are `run_search.py --url "$DISPATCH_URL"` with no `--token`, as here, `harvest.py`, `quality_candidates.py`, `copy_run.py run` and `keyword-agreement`, and `score_set.py`'s `read-set`, `score`, `outcome`, `gate` and `gate-check`.
`score_set.py run` still needs `--bearer-file`, and `score_set.py production` still needs `DISPATCH_TOKEN_FILE`; `analyze.py` reads no Dispatch and needs none.
A command given an explicit `--url` with a token keeps the bearer, and so does one given a `--url` other than `DISPATCH_URL`, since the proxy sends only to the session's Dispatch.
Use one worker and leave at least one second between search starts to limit load on the deployment's shared database.
Each run is serial, so pass its output as both the main and serial input to `analyze.py`.

```bash
export DISPATCH_TOKEN_FILE=/path/to/dispatch-token
unset FIXTURE_DATABASE_URL
python3 scripts/search-measure/run_search.py --cases scripts/search-measure/cases.json \
  --url "$DISPATCH_URL" --workers 1 --pace 1 --mode full --out "$TMPDIR/full.jsonl"
python3 scripts/search-measure/run_search.py --cases scripts/search-measure/cases.json \
  --url "$DISPATCH_URL" --workers 1 --pace 1 --out "$TMPDIR/keywords.jsonl"
python3 scripts/search-measure/analyze.py "$TMPDIR/full.jsonl" --serial "$TMPDIR/full.jsonl"
python3 scripts/search-measure/analyze.py "$TMPDIR/keywords.jsonl" --serial "$TMPDIR/keywords.jsonl"
```
