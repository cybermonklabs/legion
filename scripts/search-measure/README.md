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
  --change-full change-full.jsonl.gz --change-keywords change-keywords.jsonl.gz \
  --no-mark "the change leaves no sign in the search records" --model-under-test none
```

A gate run scores runs of production.
`run --commit` takes the commit that production's `/healthz` names.
It saves the server's address and reads `/healthz` directly before its first search and directly after its last.
Dispatch stores each search's record in the background within 30 s and does not try again, so the run reads the records 30 s after its last search, and once more 10 s later if an answered search has none.
Then it reads the search coverage, and saves those reads with each answer's `search_id`.
It refuses a run when either `/healthz` read names another commit, when two searches carry one `search_id`, when an answered search has no search record at the second read (it names the query's row), when its searches carry more than one `pipeline_version`, when the coverage names no `total`, or when an item has lacked a current vector since before its first search.

Where a request header turns the change on, one run answers both sides: each query without and with the header, one directly after the other, the side asked first alternating from query to query.
`--pace` holds between any two searches of both sides.

```bash
for mode in full keywords_only; do
  python3 scripts/search-measure/score_set.py run --set set.jsonl.gz --url "$DISPATCH_URL" \
    --bearer-file "$DISPATCH_TOKEN_FILE" --mode "$mode" --pace 1 --commit "$PRODUCTION_COMMIT" \
    --label main --out "main-$mode.jsonl.gz" \
    --paired-header Dispatch-Meaning-Vector-Arms=on --paired-label change --paired-out "change-$mode.jsonl.gz" \
    --mark full:shape-ends=+vectors
done
python3 scripts/search-measure/score_set.py gate --issue ACME-2 --commit "$PRODUCTION_COMMIT" --aim short \
  --main-full main-full.jsonl.gz --main-keywords main-keywords_only.jsonl.gz \
  --change-full change-full.jsonl.gz --change-keywords change-keywords_only.jsonl.gz \
  --mark full:shape-ends=+vectors --no-mark "the vector arms do not run in keyword-only searches" \
  --model-under-test embed-v-4-0
```

`--mark MODE:KIND=VALUE` names what a search record of one mode shows when the change is at work: a shape that ends in a value (`full:shape-ends=+vectors`) or a step of that name (`full:step=rerank`).
`--mark` is repeatable.
For each mark, the run and the gate count on each side the queries whose last answered search has a record that shows the mark at work, shows it with a fallback (a step outcome other than `ok` or `reranked`, a `fallback_reason`, or a `keyword_fallback` step), or shows no sign of it.
The gate refuses when no query of the change's side shows a mark at work, or when a query of the main side does.
It lists the change side's queries without the sign: tuning query IDs by name, held-out ones as a count.
Fallbacks stay in the scores.
Beside the verdict, the gate prints for each mark the held-out nDCG@10 paired difference over only the queries that both sides answered and whose change side shows the mark at work, with their number and the number that fell back; under 20 queries it is reported only.
So a change that mostly falls back is seen by its own number, while the verdict stays over all queries, as a person gets them.
A mode without a mark needs `--no-mark REASON`, which the gate prints and its record keeps.
The gate also refuses a mode without a mark when its two sides share a `pipeline_version`, or a side has none, so an ignored header or two runs of one build cannot pass on the reason alone.
A paired run is the exception: both of its sides come from one build by design, so a mode without a mark passes there when the other mode has a mark.
A paired gate whose two modes send different headers is refused.
Where no header turns the change on, make one run of each mode directly before the release and one directly after it, each with `--commit`, and give the gate a `--mark` for what the release changes in the records, or `--no-mark`, which then needs a release that changes the `pipeline_version`.

`gate` refuses runs that are not one gate's runs of production:

- a run without the reads above, or whose saved pace is not 1 s (`--pace 1`), step runs included;
- a run made against another server than the gate reads;
- runs of one mode that asked for different numbers of results (`--limit`);
- a run whose saved `/healthz` reads name another commit than the run's own;
- one file on two sides, or paired runs together with separate ones;
- paired sides with another header, the header sent on the wrong side, or another start time;
- an answered search without a record, or one `search_id` in two searches.

It prints the records found on each side in each mode, and the time between the runs.
The gate removes from both sides each item created after the first run began and each deleted item (`deleted_at`, or a read that answers 410).
An item that answers 404 keeps its place on both sides, since Dispatch also answers 404 to a reader who may not see the item's project; the gate counts these items, in a run's first ten and in the pools alone, and prints for each side how many stand in a query's first ten.
A document that was never written in and is then deleted also answers 404, so it stays as well; the count for each side shows when that can change a score.
It lists the items it keeps without a creation time.
Its record keeps these counts with the mark counts.
A dry run prints each finding and is not refused for them.

The gate reads each pooled item and each item in a run's first ten, six at a time.
On set version 3 (472 queries, 6,086 pooled items), a whole dry run took 82 s when run under `dispatch proxy --socket "$(mktemp -d)/socket" -- python3 scripts/search-measure/score_set.py gate ...`.
Through the `dispatch` command (`DISPATCH_SEARCH_CLI=1`) each read takes about 1.4 s, so the same reads take about 25 minutes.

### Run sheet for a gate run

Run each step from the checkout root in one shell of an agent session.
Each command that reads Dispatch runs under `dispatch proxy`, which uses the session's broker token, so set `DISPATCH_TOKEN_BROKER=1` and define:

```bash
export DISPATCH_TOKEN_BROKER=1
proxied() { dispatch proxy --socket "$(mktemp -d)/socket" -- "$@"; }
```

For the reranker, set:

```bash
HEADER=Dispatch-Reranker=on MARK=full:step=rerank REASON="keyword-only searches do not rerank"
MODELS=(--model-under-test embed-v-4-0 --model-under-test cohere/rerank-v4.0-pro)
```

For the vector arms of cybermonklabs/legion#10524, set:

```bash
HEADER=Dispatch-Meaning-Vector-Arms=on MARK=full:shape-ends=+vectors REASON="keyword-only searches run no vector arm"
MODELS=(--model-under-test embed-v-4-0)
```

`MODELS` names each model that the searches under test use, one `--model-under-test` for each, and the gate refuses a judge or a second judge of the same family as one of them.
Production's full search uses its embedder, which step 4 prints as `Embedder: azure:…/embed-v-4-0`; if step 4 prints another model after the last `/`, set `MODELS` again with that model before step 5.
The reranker's model is `cohere/rerank-v4.0-pro`, or `cohere/rerank-v4.0-fast` if production reranks with Fast.
`--model-under-test none` says that no model is under test, so the gate checks no judge against a model; it is for a search that uses no model, not for these gates.

Then set `CHANGE_ISSUE` to the change's issue, `RECORD_ISSUE` to the issue that keeps the dry run's record, `AIMS` to one `--aim` for each class of queries that the change aims at (`key`, `exact`, `question`, `long` or `short`), and `GATEWAY_URL` to the model gateway: in an agent pod, the `baseUrl` of the `anthropic` provider in the `models.yml` of the session's omp profile.
For example:

```bash
CHANGE_ISSUE=ACME-2 RECORD_ISSUE=ACME-3 AIMS=(--aim short --aim question)
```

1. Read the aimed classes that the gate keeps for the change, and its number of gate runs. The command writes nothing.

   ```bash
   proxied python3 scripts/search-measure/score_set.py gate-check --issue "$CHANGE_ISSUE" "${AIMS[@]}"
   ```

   Before the change's first gate run, it prints the classes of `AIMS` and no gate run:

   ```text
   First aimed classes: short, question
   Gate runs: 0
   ```

   After a gate run, it prints the classes of the change's first gate run and the number of gate runs so far.
   The gate scores the classes of the first gate run, whatever `--aim` names, so if they differ from `AIMS`, set `AIMS` to the classes printed; else the dry run of step 5 scores other classes than the gate.
   A dry run counts no gate run.

2. Read production's commit. `/healthz` needs no credential. The second command prints 40 hex digits.

   ```bash
   PRODUCTION_COMMIT=$(curl -fsS "$DISPATCH_URL/healthz" | python3 -c 'import json, sys; print(json.load(sys.stdin)["commit"])')
   echo "$PRODUCTION_COMMIT"
   ```

3. Save the frozen set, version 3. The command prints nothing.
   The gate scores the newest frozen version, so if a newer version is frozen, write its number in place of the `3`.

   ```bash
   proxied python3 -c 'import sys; sys.path.insert(0, "scripts/search-measure"); from quality_dispatch import SetArtifacts; sys.stdout.buffer.write(SetArtifacts("INFRA-4896").read_input(3, blind_gate=True)[0])' > set.jsonl.gz
   ```

4. Make the paired run of each mode, one directly after the other.
   A mode asks each of the 472 queries twice at one search a second, about 25 minutes, then reads the search records 30 s and 40 s after its last search.

   ```bash
   for mode in full keywords_only; do
     proxied python3 scripts/search-measure/score_set.py run --set set.jsonl.gz --url "$DISPATCH_URL" --mode "$mode" \
       --pace 1 --commit "$PRODUCTION_COMMIT" --label main --out "main-$mode.jsonl.gz" \
       --paired-header "$HEADER" --paired-label change --paired-out "change-$mode.jsonl.gz" --mark "$MARK" || break
   done
   ```

   When all is well, each mode prints `Search without the header: 25 of 472 queries, 0 with no 200 answer` and the same line with the header every 25 queries, then:

   ```text
   Embedder: azure:…
   Failed items: 0
   Searches with a search record, without the header: 472 of 472
   Mark full:step=rerank, without the header: worked 0, fell back 0, no sign 472
   Searches with a search record, with the header: 472 of 472
   Mark full:step=rerank, with the header: worked …, fell back 0, no sign …
   Queries answered on both sides: 472 of 472; with the same ranked items: …
   ```

   The mark lines name `$MARK`, and the keyword-only mode prints none.
   If the keyword-only mode ends with `Warning: every query answered on both sides gave the same ranked items with and without the header …`, that is well there, since a keyword-only search neither reranks nor runs a vector arm.
   A search that answered 5xx and was asked again has no search record, so `472 of 473` is also well.
   On the change's side the mark must work in most full searches; if it works in none, production ignores the header and the gate will refuse the runs.
   If a mode is refused because a record is missing, or because a read of the records or of the coverage failed, run that mode again; if `/healthz` names another commit than step 2, start again at step 2.

5. Dry-run the gate, then run it.
   The gate grades with the judge, through the model gateway that `--gateway-url` names, each item in a run's first ten that the set has no grade for.
   `ANTHROPIC_BASE_URL` is not set in agent pods, so name the gateway.
   The dry run and the gate each write to Dispatch with `dispatch artifact`: the new grades and the four runs go to the set's issue, INFRA-4896, and the record goes to `$RECORD_ISSUE` for the dry run and to `$CHANGE_ISSUE` for the gate.

   ```bash
   GATE=(--commit "$PRODUCTION_COMMIT" "${AIMS[@]}" --main-full main-full.jsonl.gz --main-keywords main-keywords_only.jsonl.gz
     --change-full change-full.jsonl.gz --change-keywords change-keywords_only.jsonl.gz
     --mark "$MARK" --no-mark "$REASON" "${MODELS[@]}" --gateway-url "$GATEWAY_URL")
   proxied python3 scripts/search-measure/score_set.py gate --dry-run --record-issue "$RECORD_ISSUE" --issue "$CHANGE_ISSUE" "${GATE[@]}"
   ```

   When all is well, the dry run prints these lines among others:

   ```text
   Judge claude-opus-5-5@…: … judge calls; 0 unjudged pairs; 0 refused pairs
   Answered searches with a search record, full: main 472 of 472, change 472 of 472
   Mark full:step=rerank, main: worked 0, fell back 0, no sign 472
   Mark full:step=rerank, change: worked …, fell back 0, no sign …
   Time between the runs, full: 0 s
   Answered searches with a search record, keywords_only: main 472 of 472, change 472 of 472
   Time between the runs, keywords_only: 0 s
   No mark: keyword-only searches do not rerank
   Pipeline versions: main 1, change 1, shared …
   Items removed: 0 created after the first run began, 0 deleted
   ```

   then the comparison of each mode, with no line that starts with `Dry run finding:`, and last `Dry run verdict: pass` or `Dry run verdict: fail`.
   The full mode's comparison also gives the difference over only the queries where the mark was at work, as `Held-out nDCG@10 paired difference where the mark full:step=rerank was at work: … queries at work, … fell back` and an `Agents` line; read it beside the verdict, which is over all queries.
   On 251 queries of production a dry run that made 976 judge calls took about 13 minutes in all, and one without new grades about 1 minute; the whole set needs about twice as many judge calls.
   Then run the gate: `proxied python3 scripts/search-measure/score_set.py gate --issue "$CHANGE_ISSUE" "${GATE[@]}"`.
   It reuses the dry run's grades and prints last `Gate verdict: pass` or `Gate verdict: fail`.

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
Those commands are `run_search.py --url "$DISPATCH_URL"` with no `--token`, as here, `harvest.py` and `quality_candidates.py`, and `score_set.py`'s `read-set`, `score`, `outcome`, `gate` and `gate-check`, `run --url "$DISPATCH_URL"` with no `--bearer-file`, and `production` with no `DISPATCH_TOKEN_FILE`.
The proxy sends no `/healthz`, which Dispatch answers without a credential, so `run` reads it straight from `DISPATCH_URL`.
`analyze.py` reads no Dispatch and needs none.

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
