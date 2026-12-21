# Instruction analysis

Run `python3 tools/instruction-analysis/instruction_analysis.py --help` for the command list.
Each command has its own `--help`.

Run `bazel test //tools/instruction-analysis:unittest_test` from the repository root to test the tool with synthetic data.
Do not put live input or output in this checkout.

## Check claims against tool results

Run `instruction_analysis.py claims --start <UTC time> --end <UTC time> --transcript-store <events.jsonl> --legion-postgres <events.jsonl> --words <words.jsonl> --out-dir <new directory>`.
The start time is included and the end time is not.
Include earlier tool results for sessions that continue into the window.

Both event exports are newline-delimited JSON sorted by `(host, session_id, seq)`.
Export each session from only one source.
Each row has `host`, `session_id`, `seq`, `raw_line`, `ts`, and `kind`.
Set `kind` to `assistant` for agent prose or `tool_result` for a completed tool response, with `text` in both cases.
Tool results may also have `command`, integer `exit_code`, and Boolean `is_error`; a command still running has no completed exit code.
An export that omits raw command text can provide `tool`, a `category` such as `test` or `build`, and `command_digest`, the lowercase hexadecimal SHA-256 of the exact command text.
An optional `count_metric` identifies the noun a command counts when the output is just a number.
Set `kind` to `dispatch` and give the numeric `event_id` for a Dispatch event delivered to the session.
Use a `session` row for a session with no checkable turns.

`--words` reads the owner words export and its adjacent `pull-receipt.json`, which must attest that the Dispatch and typed-message sources were read.
Keep the adjacent `direct-deliveries.json` from the pull. It verifies where and when an owner message reached a session as a direct user message instead of an event card. If a positioned owner message has no matching receipt, the command marks correction coverage unknown.
With no pull export, use `--dispatch-events <events.jsonl> --owner-id <actor ID>` instead.
The fallback reads Dispatch comments and ask answers from the exact owner identity, excluding writes made through an agent session or token.
Only a subsequent delivery to the session can count as a Dispatch correction.
The report marks this fallback's corrected share as Dispatch-only; it does not count typed corrections.

The command recognizes explicit success assertions and count statements, and checks sums and arithmetic on recorded counts.
It does not treat a claim it cannot compare as a contradiction.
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
| `ANALYSIS_PAGE_LABELS`, `ANALYSIS_LABEL_IDENTITY` | Optional label store and the signed-in reviewer whose labels count. Other reviewers do not count as the owner. |

Where only a separate worker can use the Jev credential, run `--phase prepare` in the data pod.
Stage its protected output for the Jev worker, run `--phase jev` there with the same window and output directory, then return `jev-results.jsonl` and `jev-calls.jsonl` to the data pod.
Run `--phase finish` there with the same window.
The key does not move between workers.
Repeat `jev` or `finish` with the same inputs to reuse completed judgments and retry unknown ones.

If the Jev worker cannot be used, run `diagnose --phase finish --classifier gateway-opus`
with the same window and prepared output directory. This uses Claude Opus 5.5 through the
gateway and still uses the configured independent audit reader. It needs neither a Jev
credential nor Jev result files. The report identifies the substitute; its probabilities
are model estimates, not Jev probabilities.

The output records the authorship exclusions, episodes with recognized credential values redacted,
versioned codebook, classifier probabilities, reader reasons, held-out judgments, and `diagnosis-v0.md`.
Dispatch direct deliveries stay Dispatch messages even when the session represents them as user turns.
Typed message identifiers include the transcript file as well as the session and line.
The report refuses duplicate episode identifiers instead of silently combining cases.
The sender check searches the first line of each typed message that has at least 16 characters.
If there is no such line, the pull counts its authorship as unchecked and does not use it.
The pull receipt also records typed rows that were their session's only prompt; that is not evidence that an agent wrote them.
A transcript host whose last import predates the window end leaves coverage unknown.
When the raw Legion journal is unavailable, the diagnosis uses normalized evidence where present
and records the missing raw coverage separately.
The report lists corrections that do not match a frozen kind apart from named kinds.
Within a kind, one broadcast counts as one correction even when several sessions received it.
Use `report-check.json` to see how many report rows and example links were checked against the saved labels and episodes.
Publish the report only after the run exits successfully and the episode links open from the private result directory.
The first diagnosis does not attribute causes to instruction passages.
