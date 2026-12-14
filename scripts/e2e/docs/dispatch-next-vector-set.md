# dispatch-next-vector-set.sh

```sh
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  bash scripts/e2e/dispatch-next-vector-set.sh [--base-commit <rev>] [--capture]
# → "dispatch next vector set e2e: PASS in <n>s", exit 0
```

The live proof of RC4 of INFRA-5538: a next vector set of another size and text version, configured beside the current one while an older build of Dispatch still serves, fills, search moves to it by itself once it is whole, the closing setup answers from it with nothing embedded again, and only then is the old set dropped.
It runs two real `envoy-dispatch` binaries against one loopback PostgreSQL, on [`lib/two-builds.sh`](lib/two-builds.md#libtwo-buildssh): the base build, from main at the branch point (`git merge-base HEAD origin/main`, or `--base-commit`), and the build of this checkout.
Both embed through `loadgen stub-embed` (`packages/envoy/loadtest/stubembed.go`), which stands in for Azure AI Foundry with three deployments: `embed-v-4-0` for the current embedder at 1,536 floats and text version 1, `embed-next` for the next one at 1,024 and text version 2, and `embed-probe` for the probe.
It needs what `two-builds.sh` needs — `go`, `bun`, `curl`, `psql`, `git`, `tar`, `openssl` and `python3`, a full checkout, and a database that already holds `vector` — and no container or model service, so it runs in a Legion pod; a CI checkout is shallow and holds no base commit, so `.github/e2e-scripts.json` lists it under `elsewhere`.
Its ports are `NEXT_VECTOR_SET_BASE_PORT` (19091), `NEXT_VECTOR_SET_HEAD_PORT` (19092), `NEXT_VECTOR_SET_ENVOY_PORT` (19093) and `NEXT_VECTOR_SET_STUB_PORT` (19094).
A run in a Legion pod, with both builds already in the Go cache, passed in 926 s; ten minutes of it are the closing build's wait for its coverage recheck (`identityRecheckInterval`), the one step that drops a set, which no test setting shortens.

The search answer names no vector set until INFRA-5536's search record, so the proof reads which set a search read three ways.
The stub's `GET /calls` counts the query batches of each deployment, and a search's one query goes to the embedder of the set its snapshot reads.
The query is a message's window text as one set holds it (`embeddings.text_snapshot` at text version 1, `embedding_set_rows.text_snapshot` at text version 2), and since the stub's vector of a text is a hash of it, only the set holding that exact text answers the message with its `block_id`, which the meaning leg alone sets.
The target is a message because a search of the present finds a message by meaning, through the meaning leg of the set its snapshot reads, while it finds a comment or a document by its words alone (`packages/envoy/cmd/dispatch/README.md`, "A search of the present finds comments and documents only by their words, and ranks them with the meaning of their own windows").
And the move is read from the coverage answer's `last_move` and from `embedding_set_moves`.
A search before the move is judged only between two coverage answers that carry no `last_move`.

While the base build serves, a set of the new store gets no window: its windows come from this build's window arm alone, in the block index's leased pass, which one process runs in each 30 s period of the epoch, the one whose tick comes first in it.
Where that is the base build, this build logs `leased pass skipped lease=block-index` at its tick, so the marks in `embedding_windows_owed` wait and the next set holds its issues' rows alone.
In a deployment the next embedder is configured once the roll of this build has ended; here the proof reads the next set filling while the base build serves, then stops the base build and reads the move that follows.
A process ticks at its boot and a period after each tick, so the proof starts the base build at the head of a period and this build about 18 s into one, reads both builds' first ticks from their logs, and judges the marks and the new store's rows over the periods the base build's log shows it ran the pass, failing where this build's log shows it ran one.

Each item below names a check, then what it holds.

- `seed`

  through the base build: a project, two issues, a document on an issue and a project document, a comment, an ask and a message on an issue, and a comment and an ask on the project document, every kind embedded in the current set

- `probe-not-filled`

  this build, with a current embedder whose set is new, answers `GET /api/v1/search/coverage` 503 `SEARCH_COVERAGE_NOT_FILLED`, the answer a copy run reads as "not yet"; the probe stops, and its set is dropped at the end

- `next-set-filling`

  this build, with the current embedder and the next one (`DISPATCH_NEXT_*`), answers the coverage route with `next` not filled and no `last_move`, and a search reads the current set

- `live-writes`

  writes through both builds while both serve

- `base-serves`

  over the base build's passes after those writes, every mark the next set was owed stays and the writes add more, the next set is not filled and no move is recorded

- `base-pass`

  the base build, restarted at the head of a period, runs its coverage pass, whose identity steps drop every vector of another identity in `embeddings`, and no row count of `embedding_sets`, `embedding_set_rows`, `embedding_windows_owed` or `embedding_set_counts` falls across it

- `base-leaves`

  the base build stops

- `move`

  each search embeds its query through `embed-v-4-0` and finds the message by its text version 1 text until `last_move` appears, which records the move from the current set to the next one with nothing lacking, and the next set holds every item of every kind the current set holds

- `after-move`

  each search embeds its query through `embed-next` and finds the message by its text version 2 text, which names the message's issue, and not by the text version 1 text

- `closing-setup`

  this build, restarted with the current embedder set to the moved set's values and no next embedder, answers its first search from the moved set and its coverage answer for that set with no `next`, and embeds nothing again: the stub counts no passage batch more and no row of the moved set has a newer `embedded_at`

- `old-set-dropped`

  the closing build's coverage recheck, ten minutes after its boot (`identityRecheckInterval`), drops the old set, which empties `embeddings`, and the probe's set, keeping both catalog rows; search still answers from the moved set, and nothing is embedded again

`--capture` writes the three coverage answers the run read into `packages/envoy/internal/dispatch/api/testdata/`: `search_coverage_next_set_filling.json`, `search_coverage_with_next_set.json` and `search_coverage_set_not_filled.json`.
`packages/envoy/loadtest/seedfinish_test.go` and `scripts/dispatch/__tests__/meaning-search-check.test.ts` decode them.
