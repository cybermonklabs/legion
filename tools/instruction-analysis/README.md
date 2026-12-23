# Instruction analysis

Run `python3 tools/instruction-analysis/instruction_analysis.py --help` for the command list.
Each command has its own `--help`.

Run `bazel test //tools/instruction-analysis:unittest_test` from the repository root to test the tool with synthetic data.
Do not put live input or output in this checkout.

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
| `ANALYSIS_PAGE_LABELS`, `ANALYSIS_LABEL_IDENTITY` | Optional label store and the signed-in reviewer whose labels count. Other reviewers do not count as the owner. |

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
  --input "$ANALYSIS_OUTPUT" --output "$REVIEW_PACKET" \
  --dataset review-week --week-start 2026-01-05 --seed 42
```

The output is a new `.eval` file. Publish it to the review page's log prefix.
The sample covers up to 20 distinct classified episodes; an episode can have more than one proposed kind.
Each review case keeps the classifier's case ID and proposal revision.
Each exported turn shows its source line, so reviewers can find the evidence cited by the classifier.
Export fails rather than silently withholding evidence that the credential filter cannot scan.

Use `diagnose --phase finish --page-labels "$LABEL_STORE" --counted-identity "$REVIEWER"` to apply signed reviews.
A disagreement removes the matching proposal from the reported counts; it does not overwrite classifier evidence.
Reviews of older revisions and other identities do not change the counts.
Two disagreements on distinct cases of the same kind in a UTC week mark its definition for reopening in the report and run receipt.
