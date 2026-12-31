# Instruction analysis

Run `python3 tools/instruction-analysis/instruction_analysis.py --help` for the command list.
Each command has its own `--help`.

Run `bazel test //tools/instruction-analysis:unittest_test //tools/instruction-analysis:ledger_unittest_test` from the repository root to test the tool with synthetic data.
Do not put live input or output in this checkout.

## Reconstruct instruction context

Run `instruction_analysis.py ledger build --start <UTC time> --end <UTC time> --host <source host> --out-dir <new private directory>`.
Repeat `--host` for each source. Start is included and end is not.
Every `--host` needs a journal route, below.
To read development-box journals, supply `--local-host <host>` and `--local-root <journal directory>` together. Add `--local-read-rate <bytes per second>` to throttle those reads, and read under the box's low-priority CPU and I/O settings. Skipped or unreadable entries do not prove absence.
Only after a live read succeeds under an authorized read-only account, supply `--legion-services <json file>` to read each Legion session's journal from its database. The object maps transcript hosts to libpq service names.

Run `instruction_analysis.py ledger load --passages <passages.jsonl or passages.jsonl.gz> --turns <turns.jsonl or turns.jsonl.gz> --endpoint <HTTPS origin>/v2/passages-write/ --token-file <projected token file>` in the authorized analysis job. Give either file or both.
The loader checks each file against the adjacent completion receipt and stages the turn rows before it sends anything, then sends the turns before the passages.

To recover hypotheses when actual context is unavailable, run `instruction_analysis.py ledger reconstruct --session-baselines <jsonl> --git-mappings <jsonl> --out-dir <new private directory>`.

## Screen instruction passages

Run `instruction_analysis.py screens --ledger-dir <completed ledger directory> --episodes <episodes.jsonl> --labels <locked screen-outcomes.jsonl> --seed <recorded seed> --out-dir <new private directory>`.

## Score an action and replay a request

Run `instruction_analysis.py scorer requirement --input <file> --out <file> --trace <file>` to build a rubric.
Use `scorer validate --requirement <file> --input <file> --seed <integer> --out <file> --trace <file>` on a separate set of 20 failing and 20 applicable clean actions.

Run `instruction_analysis.py rerun --help` for the launch, collect, score, and report commands.
Run Opus and Fable with the pinned batch dependencies in `requirements-batch.txt`.
To test the native reader with synthetic journals, run `python3 -m unittest native_replay_test` from this directory. Set `NATIVE_REPLAY_OMP_ROOT` and `NATIVE_REPLAY_BUN` to the checkout and executable to exercise native parsing and schema conversion.

## Validate clarity measures

Run `clarity fit --input <tuning.jsonl> --terms <terms.json> --out <lock.json>` on twenty failing and twenty clean actions.
Use `clarity validate --input <held-out.jsonl> --lock <lock.json> --out <report.json>` on a separate panel.

Run `pairwise prepare --cases <cases.jsonl> --model <id> --seed <integer> --requests <requests.jsonl> --key <key.jsonl>` with independently verified original and repaired answers.
Submit only the request rows with `ReviewGateway.create_batch(list(read_rows(requests_path)))`. Save the resulting batch ID privately. Do not submit again to check progress. Keep the key out of model input.
After `gateway.batch_status(batch_id)` returns `ended`, save the bound replies with `write_rows(replies_path, collect(gateway, batch_id, read_rows(requests_path), read_rows(key_path)))`. Import `collect` from `pairwise_measure`, `read_rows` and `write_rows` from `sources`, and construct the gateway with `ReviewGateway.from_environment(trace_path)`.
Run `pairwise report --requests <requests.jsonl> --key <key.jsonl> --replies <replies.jsonl>` to print the validation in JSON.

## Check claims against tool results

Run `instruction_analysis.py claims --start <UTC time> --end <UTC time> --transcript-store <events.jsonl> --legion-postgres <events.jsonl> --words <words.jsonl> --out-dir <new directory>`.
The start time is included and the end time is not.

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

## Export a weekly review packet

Install Inspect AI in the export environment (matching the version used by the review page).
Run `export` with the finished diagnosis directory, a UTC Monday and the batch's saved seed:

```sh
python3 tools/instruction-analysis/instruction_analysis.py export \
  --input "$ANALYSIS_OUTPUT" --output "$REVIEW_PACKET" --receipt "$REVIEW_RECEIPT" \
  --dataset review-week --week-start 2026-01-05 --seed 42
```

The output is a new `.eval` file. Publish it to the review page's log prefix.

## Review a frozen session sample

Record the seed before reading any outcomes. Keep the run directory private:
it holds the fixed sample, original citation rows, decisions, and request receipts.

```sh
python3 instruction_analysis.py review-unseen sample --directory "$RUN" \
  --start "$START" --end "$END" --seed "$SEED" --census "$CENSUS"/census-*.jsonl
python3 instruction_analysis.py review-unseen prepare --directory "$RUN" --limit 20
python3 instruction_analysis.py review-unseen run --directory "$RUN" --mode live --limit 20
python3 instruction_analysis.py review-unseen report --directory "$RUN" --limit 20
```

Set the transcript-store configuration and the analysis gateway URL and identity before
running the review.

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

After the live process exits, run in the same directory with `--mode batch` and the SDK
environment. The first call submits the remaining stages. Later calls retrieve and collect
that batch. The run will not submit another batch while a request is unresolved.
