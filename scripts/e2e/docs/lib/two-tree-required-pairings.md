# lib/two-tree-required-pairings.py

```sh
python3 scripts/e2e/lib/two-tree-required-pairings.py pairings.json receipts.jsonl
```

The checker reads only these two files.
The inventory is a JSON object with a `promises` array, whose objects each name a nonempty `row`, the promised `server` and `client` builds, the `hosts` and the promise's `id` and `source`.
Rows identify the promised build and host: `server-ref:<ref>:omp|claude`, `plugins-ref:<ref>:omp|claude`, or `rollback:<ref>:omp|claude`.
A receipt is one JSON object per line, written by [late-completion.sh](../late-completion.md) or [completion-rollback.sh](../completion-rollback.md) after a row's assertions pass.

A receipt covers a promise when its `status` is `pass`, its `row` is the promise's, its `backend` is one of the promise's hosts, its server and client builds have the promised commit and contract, and its `resolutions` name the promise's `id` and `source` with a qualification.
A receipt of the same row for another build or window covers nothing.

The command returns 0 and prints `ok required-pairings` when every promise has a covering receipt and the inventory's `unresolved` list is empty.
It returns 1 when a promise has none, printing `FAIL required-pairings: no exact-build/window receipt for <row> promise <id>: <source>` for each, or when an unresolved entry stands, printing `UNKNOWN required-pairings: <what>: <why>` for each.
Unreadable files, malformed JSON and invalid inventory records return 2 with `FAIL required-pairings`.

Each row's run writes its receipt and judges no coverage, since one row cannot cover the inventory.
Run the checker once over the receipts of every row of the matrix.
