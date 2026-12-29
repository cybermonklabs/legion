# Listing the reference route's replay keys

`TestReferenceDrawListsTheRunsKeys` lists the planned keys and caller forms for `GET /api/v1/issues/{key}/references` without opening a database or sending requests.
It uses this checkout's replay planner and draw functions, so use the rig qualified for the designated replay, not an unrelated checkout.
No production-copy key distribution or timing is recorded here.

From `packages/envoy/loadtest`, give the designated run's exact inputs and an output file outside the checkout:

```sh
LOADTEST_REFERENCE_DRAW_MIX='<run mix JSON>' \
LOADTEST_REFERENCE_DRAW_COPY='<run copy.json>' \
LOADTEST_REFERENCE_DRAW_SEED='<run rng-seed>' \
LOADTEST_REFERENCE_DRAW_HOUR='<run mix-hour>' \
LOADTEST_REFERENCE_DRAW_OUT='<external output JSON>' \
  go test -count=1 -v -run '^TestReferenceDrawListsTheRunsKeys$' .
```

The seed and hour have no defaults.
The seed accepts the same unsigned integer syntax as the replay flag.
For a run with `-mix-change`, set `LOADTEST_REFERENCE_DRAW_CHANGES` to the same values, one per line.
`LOADTEST_REFERENCE_DRAW_KEYS` adds comma-separated keys to the report, even when the draw sends them no calls.
`LOADTEST_REFERENCE_DRAW_SHAPES` optionally names a JSON array of `{key, bucket, size}` for source keys within the copy's project spans.

The output records input hashes, the seed, caller/query/trees/conditional forms, top/rest/remapped shares, every source key and replica key, collisions, and shape buckets with their largest key.
An absent shape is reported as unshaped, not assigned an invented bucket.
A route with a correlated key, a per-call query, or an unsupported hole is refused rather than approximated.
The largest issue-read answer sizes from `copy.json` are not reference-route answer sizes.

The neighboring `mix_reference_draw_*.json` files are synthetic fixtures, not a measured copy.
Their tests compare the listing with 400,000 calls through the actual replay draw, including a remapped top key, replica shares and caller forms:

```sh
go test -count=1 -run '^TestReferenceDraw(ListsTheSameKeysForOneSeed|SeedMovesOnlyTheLongTail|SharesAddUpToTheRoutesCalls|AgreesWithTheReplaysDraw|RefusesARunWithNoSeed)$' .
```

The lister needs no token plaintext.
Use the designated replay's credential metadata separately when resolving the measurement harness's readers.
