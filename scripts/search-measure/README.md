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
Those commands are `run_search.py --url "$DISPATCH_URL"` with no `--token`, as here, `harvest.py` and `quality_candidates.py`, and `score_set.py`'s `read-set`, `score`, `outcome`, `gate` and `gate-check`.
`score_set.py run` still needs `--bearer-file`, and `score_set.py production` still needs `DISPATCH_TOKEN_FILE`; `analyze.py` reads no Dispatch and needs none.
Once any project is private, `quality_candidates.py` gets from `GET /api/v2/search-records` only the records of searches that name projects its credential sees and the credential's own searches, unless that credential sees every project: where it lists projects, its own are those its session made, and where it lists none, those of the person it acts for.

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
