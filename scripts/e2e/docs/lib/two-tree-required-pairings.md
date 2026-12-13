# lib/two-tree-required-pairings.py

```sh
python3 scripts/e2e/lib/two-tree-required-pairings.py pairings.json receipts.jsonl
```

The checker reads only these two files.
The inventory is a JSON object with a `promises` array, whose objects each name a nonempty `row`, the promised `server` and `client` builds, the `hosts`, the `expected_registration` and the promise's `id` and `source`.
Rows identify the promised build and host: `server-ref:<ref>:omp|claude`, `plugins-ref:<ref>:omp|claude`, or `rollback:<ref>:omp|claude`.
A receipt is one JSON object per line, written by [late-completion.sh](../late-completion.md) or [completion-rollback.sh](../completion-rollback.md) after a row's assertions pass.

A receipt covers a promise only when all of these hold:

- its `status` is `pass`, it names no control, its `row` is the promise's and its `backend` is one of the promise's hosts;

- its server and client builds have the promised commit and contract, and its `observations` (schema version 1) hold an executable the run actually ran at each of them;

- its observed events show the promise's expected registration: for `accept`, a `registration-outcome` whose fresh acceptance was observed; for `stale-refusal-relaunch`, a `stale-plugin-relaunch` from the promised client contract onto the promised server contract;

- its `resolutions` name the promise's `id` and `source` with a qualification.

A receipt of the same row for another build or window covers nothing, and neither does a receipt whose builds are only declared.
A promise whose expected registration is anything else, `unknown` among them, is never covered: no observation decides it.

The command returns 0 and prints `ok required-pairings` when every promise has a covering receipt and the inventory's `unresolved` list is empty.
It returns 1 otherwise, printing `FAIL required-pairings: no exact-build/window receipt for <row> promise <id>: <source>` for each uncovered promise, `UNKNOWN required-pairings:` for each promise no observation decides and for each unresolved entry.
Unreadable files, malformed JSON and invalid inventory records return 2 with `FAIL required-pairings`.

Each row's run writes its receipt and judges no coverage, since one row cannot cover the inventory.
Run the checker once over the receipts of every row of the matrix.
