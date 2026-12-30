# Measuring Dispatch search

This directory builds a fixture the size of a Dispatch deployment and measures what search finds in the fixture or in the deployment itself.

## Scoring the labelled query set

`score_set.py` measures the relevance of Dispatch search results against a frozen labelled set.

To grade missing pairs, set the gateway URL with `--gateway-url` or `ANTHROPIC_BASE_URL`.

```bash
python3 scripts/search-measure/score_set.py score --run trial=trial.jsonl.gz --model-under-test none
python3 scripts/search-measure/score_set.py outcome --later-full full.jsonl.gz \
  --later-keywords keywords.jsonl.gz --model-under-test none
python3 scripts/search-measure/score_set.py production --model-under-test none
python3 scripts/search-measure/score_set.py gate --issue ACME-2 --commit "$BUILD_COMMIT" --aim short \
  --main-full main-full.jsonl.gz --main-keywords main-keywords.jsonl.gz \
  --change-full change-full.jsonl.gz --change-keywords change-keywords.jsonl.gz --model-under-test none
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

It prints the Job name and the path of the raw log under `TMPDIR` for ordinary runs. Protected comparisons display a Job fingerprint and the generated log basename.

### Profile

Use an operator-controlled JSON profile. Keep it outside this repository.
`copy_run_profile.schema.json` defines all required keys.
[`copy_run_profile.example.json`](copy_run_profile.example.json) is a complete example with neutral values.
Use `--profile FILE` for a local copy or `--profile-artifact ISSUE/SLUG@vNUMBER` for a specific Dispatch version.

### Run spec

The spec is JSON.
Values can use `${profile.<dotted key>}` and `${env.<NAME>}`.
Use `${env.<NAME>}` to supply non-secret settings only.
The command leaves these placeholders for the Job:
`{url}`, `{database_url}`, `{token_file}`, `{binary}`, `{tree}`, `{main_tree}`, `{out}`,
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
The set's issue must contain the judge prompt document.
Set `ANTHROPIC_BASE_URL` in the environment where you run the command.
The judge check reads the pod's projected token from `/var/run/operator/token`.

Each `scripts` entry requires a repository-relative `path`.
Optional fields are a string array `args`, a boolean `starts_server`, and an object `files`.

## A run, end to end

```bash
(cd packages/envoy && go build -o "$TMPDIR/envoy-dispatch" ./cmd/dispatch)
python3 scripts/search-measure/harvest.py --out "$TMPDIR/corpus" --workers 24
python3 scripts/search-measure/load_fixture.py --corpus "$TMPDIR/corpus" \
  --database searchfix --dsn "$LEGION_TEST_PG_DSN" --server "$TMPDIR/envoy-dispatch"
```

Then serve the fixture with no embedder.

```bash
env -u AWS_REGION -u AWS_DEFAULT_REGION -u AWS_CONFIG_FILE -u AWS_PROFILE \
  DATABASE_URL="postgres://…/searchfix" DISPATCH_AGENT_TOKEN=fixture-token \
  DISPATCH_NATS_DISABLED=1 DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT=8799 \
  DISPATCH_SERVER_URL=http://127.0.0.1:8799 DISPATCH_SIGNING_KEY=fixture-key \
  "$TMPDIR/envoy-dispatch"
```

Build the cases once against the corpus, then run them.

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

## A run against a deployment

Set `DISPATCH_URL` to the deployment's URL and `DISPATCH_TOKEN_FILE` to the path of a file that contains its bearer token.
Where the session's Dispatch credential is the broker's (`DISPATCH_TOKEN_BROKER=1`), there is no token file: run each command whose client names no token under `dispatch proxy --socket "$(mktemp -d)/socket" -- <command>`, and its reads of `DISPATCH_URL` go through the proxy with the session's broker token.
Those commands are `run_search.py --url "$DISPATCH_URL"` with no `--token`, as here, `harvest.py`, `quality_candidates.py`, `copy_run.py run` and `keyword-agreement`, and `score_set.py`'s `read-set`, `score`, `outcome`, `gate` and `gate-check`.
`score_set.py run` still needs `--bearer-file`, and `score_set.py production` still needs `DISPATCH_TOKEN_FILE`; `analyze.py` reads no Dispatch and needs none.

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
