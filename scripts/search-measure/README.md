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

A gate run compares a change with today's search on the recorded searches before people get the change: by a request header in production, or by two Dispatch servers over one copy of production's database.
`run --commit` takes the commit that the server's `/healthz` names.
It saves the server's address and reads `/healthz` directly before its first search and directly after its last.
Before that first `/healthz` read it reads the search coverage, which Dispatch answers only to a credential that sees every project and is no restricted member's, and it refuses the run if Dispatch refuses that read.
Once any project is private, Dispatch lists the record of a search that names no project only to such a credential or to the session that made the search, so with another credential the run would be refused only after its last search.
So a restricted member's credential is refused before the first search too, also where it sees every project.
Dispatch stores each search's record after its answer and gives up after 30 s, so the run reads the records once, 30 s after its last search.
Then it reads the search coverage again, and saves the two `/healthz` reads and this last coverage read with each answer's `search_id`.
It refuses a run when either `/healthz` read names another commit, when an answered search has no search record (it names the query's row), when its searches carry more than one `pipeline_version`, when the coverage names no `total`, or when an item may have lacked a current vector since before its first search.
Dispatch gives that age in whole seconds rounded down, so the run counts it from the moment it asked for the coverage, one second longer.

`--mark MODE:KIND=VALUE` names what a search record of one mode shows when the change is at work: a shape that ends in a value (`full:shape-ends=+vectors`) or a step of that name (`full:step=rerank`).
`--mark` is repeatable.
The gate refuses when no query of the change's side shows a mark at work, or when a query of the main side does.
A mode without a mark needs `--no-mark REASON`, which the gate prints and its record keeps.
Where no header turns the change on, build two servers, one without and one with the change, each stamped with its own commit (`-ldflags "-X main.buildCommit=<commit>"`; without it `/healthz` names no commit).
Both builds must serve `GET /api/internal/search-coverage` and `GET /api/internal/search-records`, which a run with `--commit` reads: it is refused when its server does not.
Run them one at a time over one fresh copy of production's database, the one without the change first, each with `packages/envoy/scripts/serve-dispatch.sh`: it runs the server's `migrate` before the server, and the change may hold a migration that the other side must not read.
Start each with production's embedder settings, with `DISPATCH_NATS_DISABLED=1`, and without production's GitHub App key (`DISPATCH_APP_PEM_B64`) and push key (`DISPATCH_PUSH_VAPID_KEY`), so that it writes nothing to GitHub and pushes nothing to people's devices.
Make one run of each mode on each server with `--commit` and a `--bearer-file` that holds a token of the copy that sees every project and is no restricted member's; without it the searches go through `dispatch proxy` to `DISPATCH_URL`, and the session's credential must see every project and must not be a restricted member's.
`DISPATCH_URL` stays production, because the gate reads the set, the grades and the item texts there, so the copy keeps production's item ids.
Give the gate `--commit` with the commit of the change's build, and a `--mark` for what the change shows in the records, or `--no-mark`; a mode without a mark needs two sides with different `pipeline_version` values, which builds of different commits give.

The gate prints the records found on each side in each mode, and the time between the runs.
The gate removes from both sides each item created after the first run began and each deleted item (`deleted_at`, or a read that answers 410 `ARTIFACT_DELETED`); a read that answers 410 with any other code stops the gate.
A dry run prints each finding and is not refused for them.

### Run sheet for a gate run

Run each step from the checkout root in one shell of an agent session.
Each command that reads Dispatch runs under `dispatch proxy`, which uses the session's broker token, so set `DISPATCH_TOKEN_BROKER=1` and define the function below.
The broker token must see every project and must not be a restricted member's; otherwise step 4 refuses each mode.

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

`on` runs the vector arms of issues and asks.
To measure those of comments and documents too, set the value `all` in `HEADER`.

`MODELS` names each model that the searches under test use, one `--model-under-test` for each, and the gate refuses a judge or a second judge of the same family as one of them.
Production's full search uses its embedder, which step 4 prints as `Embedder: azure:…/embed-v-4-0`; if step 4 prints another model after the last `/`, set `MODELS` again with that model before step 5.
The reranker's model is `cohere/rerank-v4.0-pro`, or `cohere/rerank-v4.0-fast` if production reranks with Fast.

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
   A mode asks each of the 472 queries twice at one search a second, about 25 minutes, then reads the search records 30 s after its last search.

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
   A search that answered 5xx and was asked again has no search record, so `472 of 473` is also well.
   On the change's side the mark must work in most full searches; if it works in none, production ignores the header and the gate will refuse the runs.
   If a mode is refused because a record is missing, or because a read of the records or of the coverage failed, run that mode again; if it is refused because the credential does not see every project or is a restricted member's, run it again with one that sees every project and is no restricted member's; if `/healthz` names another commit than step 2, start again at step 2.

5. Dry-run the gate, then run it.
   The gate grades with the judge, through the model gateway that `--gateway-url` names, each item in a run's first ten that the set has no grade for.
   `ANTHROPIC_BASE_URL` is not set in agent pods, so name the gateway.
   To keep the text of some items from every model, give `--left-out-items FILE` to every step that may grade: the gate, `outcome` and `score`.
   FILE holds one item key per line, such as `issue:INFRA-1` or `doc:<uuid>`: the items whose text may not go out, or whose issue's title or primary document may not, from a read-only check of the database that takes the ids of every hit of the runs and every item of the set.
   Give also `--asked-items ASKED`, the keys of every item that the check was asked about: an item that is not in ASKED counts as listed, since nothing says that its text may go out.
   The document of a listed ask is found from the ask's record, so the list also names the document of a listed ask that Dispatch no longer answers.
   Since the list names the hits of the runs, make it after the runs: `production` reads it before its searches, so save its runs with `run` and grade them with `outcome` or `score` instead.
   The judge then reads and sends no text of a listed item, nor of an item whose text would carry a listed one: a document, comment, ask or message on a listed issue, a comment, ask or message on a listed document, a document that holds a listed ask, and an issue whose primary document is listed or holds a listed ask.
   With a list, the judge reads each text again instead of taking the text that an earlier run kept in `--cache`, and an item that Dispatch no longer answers gets no text.
   An item that is not listed goes out whole, with the title of its issue, so the list names every item whose text may not go out; it does not cover a query's own text and saved context, which every prompt carries.
   Each pair of a withheld item that has no grade yet stays ungraded, `left out by rule`, and scores as a miss at its rank, as an item that Dispatch no longer holds does; a pair that the set or an earlier run already graded keeps its grade, since that sends no text.
   The judge's report then has a line `left out by rule: N pairs, M items listed`, where N counts as its unjudged pairs do, once for each judge.
   Such an item is not one of the deleted items or the items that answer 404.
   A later step without the list grades these pairs, so give the list to each step.
   The dry run and the gate each write to Dispatch with `dispatch artifact`: the new grades and the four runs go to the set's issue, INFRA-4896, and the record goes to `$RECORD_ISSUE` for the dry run and to `$CHANGE_ISSUE` for the gate.
   To keep the reads of production low, give the gate and `outcome` `--read-pace SECONDS`: they then read Dispatch one request at a time, and start each request (and each try again after a 5xx, or after an error answer whose body was cut short) at least SECONDS after they started the one before, the reads of the items the judge grades included.
   In one gate or `outcome` process, each item path is read once for both sides and both modes, also when Dispatch answers it with 403, 404 or 410 `ARTIFACT_DELETED`: the item's record, the issue or document it belongs to, and the text of a document or of an issue's primary document, with `include=text`, or `include=text,blocks` for a hit that names a block.
   After any other failure nothing is kept, so a later step that needs the item reads it again.
   The gate also reads the change issue and the record issue to check that they exist, so one that is also read as an item, or as the issue an item belongs to, is read once more.
   Every read of an issue asks `exclude=artifacts`, since no step uses the `artifacts` member of an issue answer: an item's issue read and the existence check then cost Dispatch the issue's row and its links, and the walk of the reference set's issues also reads their children.
   Each new gate process reads the items' records again to see whether an item is gone; `outcome` takes the metadata from `--cache` where an earlier process left it, and `--cache` also keeps the judge text.

   ```bash
   GATE=(--commit "$PRODUCTION_COMMIT" "${AIMS[@]}" --main-full main-full.jsonl.gz --main-keywords main-keywords_only.jsonl.gz
     --change-full change-full.jsonl.gz --change-keywords change-keywords_only.jsonl.gz
     --mark "$MARK" --no-mark "$REASON" "${MODELS[@]}" --gateway-url "$GATEWAY_URL" --left-out-items left-out-items.txt)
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
   Then run the gate: `proxied python3 scripts/search-measure/score_set.py gate --issue "$CHANGE_ISSUE" "${GATE[@]}"`.
   It reuses the dry run's grades and prints last `Gate verdict: pass` or `Gate verdict: fail`.

### Timing a request header

`score_set.py paired-times` measures the time that a request header adds to a search, such as `Dispatch-Reranker: on`.
It asks each query of the set in two rounds, and in each round twice, one request directly after the other: once without the header (the off arm) and once with it (the on arm).
In round 1 the on arm goes first when the first byte of the SHA-256 of the query's id is odd; round 2 asks the other arm first, so that a cache the first request warms favours neither arm.
Round 2 starts after round 1 has asked every query.
The client sends one request at a time, each `--gap` seconds (6 unless set) or more after the answer before it, or after it gave up on that answer.
A request whose client time ran out may still run on the server while the next one starts.
The run never asks a search again, but it may try a `/healthz` read up to 5 times.
`--client-timeout` (60 s unless set) is longer than the bounds of the server (15 s for the search statement, 1 s for its fallback and less than 15 s for the reranker), so a client timeout means that Dispatch did not answer within them.
`--stop-on-failures` stops the run at the first request after which 3 or more of the last 20 requests failed.
A request fails when it gets no search answer with status 200: another status such as 401 or 503, a client timeout, a connection error, a fault of `dispatch proxy` or an invalid answer.
The run writes the request it stops at, prints its summary and exits 1.
It also exits 1 after its summary when an arm has no answer with status 200, with or without `--stop-on-failures`.
`--query-ids FILE` asks only the queries that FILE names, one id on each line, in the set's order.
`--commit` refuses the run before its first search when `/healthz` names another commit or cannot be read, and the run exits 1 after its summary when that is so after the last search.

With `proxied` and the set file of the run sheet above:

```bash
proxied python3 scripts/search-measure/score_set.py paired-times --set set.jsonl.gz --url "$DISPATCH_URL" \
  --half tuning --query-ids query-ids.txt --mode full --limit 20 --commit "$PRODUCTION_COMMIT" \
  --paired-header Dispatch-Reranker=on --stop-on-failures --out times.jsonl
```

`--out` must name a new file in a directory that exists.
Its first line holds the run's settings, each next line one request, and its last line the end of the run and, if the run stopped early, why.
The run writes each line when its answer arrives, so a run cut short keeps the requests it made, and the summary of its file says that it was cut short.
A request line holds:

- `search`, the query's id in the set, `arm` (`on` or `off`), `round` (1 or 2) and `order` (1 or 2 within its pair);

- `at`, when the request started, `wall_ms`, the client's time from the request to the whole answer, and `took_ms`, the time that Dispatch reports;

- `status`, the HTTP status, or null for a request with no search answer, whose `error` is `timeout` for a client timeout, `invalid answer` for an answer with status 200 that is not a search answer, and the proxy's code, such as `PROXY_TRADE_REFUSED`, for a fault of `dispatch proxy`;

- `rerank_fallback`, `timed_out` or `failed` when the reranker did not order the page;

- `degraded`, the reason that Dispatch gives for an answer that leaves out a part of the search, such as `meaning_timeout`, or null;

- `search_record`, the `search_id` of the answer, the id of the search's record;

- `chars`, the length of the query's text in characters, and `keys_alone`, whether the text is written as issue keys alone, such as `ACME-1 ACME-2`;

- `results`, the kind and the id of the answer's first 20 results, in order.

The file holds no text of a query or of an item.

At the end the run prints a summary, and `paired-times-summary --times FILE` prints it again from the file.
Lines before it say when the run was cut short, when it stopped early, and when the server's commit changed or could not be read after the last request.
Times count answers with status 200 alone.
For each arm the summary gives the median and the p95 of the wall time, and the counts of 5xx, of 503, of client timeouts and of other failures.
It also gives, for each arm, how many of its answers with status 200 were degraded, and how many for each reason: a degraded answer is no failure, and the run may exit 0 with every answer degraded.
A query's difference is the mean, over the rounds whose two requests both answered 200, of on minus off.
The summary gives the median and the p95 of these differences, each with a 95% bootstrap interval over queries (2,000 resamples with the seed `--seed`, 7 unless set), and the share of answered on-requests whose reranker fell back.
It gives all of this for all queries, for the queries written as issue keys alone apart, as a control, and for the other queries by the length of their text: 1 to 12, 13 to 24, 25 to 48, and 49 or more characters.
Dispatch leaves a search of issue keys alone in its own order, so that on and off should not differ, only when each key names a project that exists and that the caller can read.
The reranker sends the text with each document it scores, and the keyword half of search reads each word, so the time may grow with the length.
The edges double, so that each bucket holds a share of the set's agent queries, most of which are 13 to 48 characters long.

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
  packages/envoy/scripts/serve-dispatch.sh "$TMPDIR/envoy-dispatch"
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
Those commands are `run_search.py --url "$DISPATCH_URL"` with no `--token`, as here, `harvest.py` and `quality_candidates.py`, and `score_set.py`'s `read-set`, `score`, `outcome`, `gate` and `gate-check`, `run` and `paired-times` with `--url "$DISPATCH_URL"` and no `--bearer-file`, and `production` with no `DISPATCH_TOKEN_FILE`.
The proxy sends no `/healthz`, which Dispatch answers without a credential, so `run` and `paired-times` read it straight from `DISPATCH_URL`.
`analyze.py` and `score_set.py paired-times-summary` read no Dispatch and need none.
Once any project is private, `quality_candidates.py` gets from `GET /api/internal/search-records` only the records of searches that name projects its credential sees, and the credential's own searches, unless that credential sees every project: a session's own are those that session made, and a personal token has none.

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
