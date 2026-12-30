# lib/results-many-heads-consumed.ts

The [many-heads driver](../results-many-heads.md) loads this observer into each packaged `dispatch` process with `BUN_OPTIONS=--preload=<absolute path>`.
`RESULTS_MANY_HEADS_LOGICAL_READ` names the CLI invocation, and `RESULTS_MANY_HEADS_CONSUMED_FILE` names its append-only JSONL receipt file.
Both are required.

The observer adds the logical-read id to requests in `x-results-logical-read`.
The capturing proxy records it, removes it before forwarding, and puts the physical exchange number in `x-results-exchange` on results and checks responses.

A successful whole-body `Response.text()`, `Response.json()` or `Response.arrayBuffer()` read appends the logical-read id, exchange number, status, byte count and SHA-256 of the consumed content.
No body, credential or printed output goes in a receipt.
A failed or cancelled body read appends nothing.
The client's returned value, request signal and deadline are unchanged.

The hedged Dispatch client consumes attempt streams before it selects a response and calls `text()` only on the selected response.
Its reconstruction preserves response headers, so the selected response keeps the proxy's exchange number.
The driver also records a receipt for its direct v2 read.
The judge requires the receipt, captured response bytes and exact server access line to agree; it never treats a complete proxy response alone as proof that the client consumed it.

The behavioral controls run with `bazel test --config=ci //scripts:bun_test_results_many_heads_receipts`.
They cover a cancelled loser, a consumed wrong answer beside a correct one, missing and conflicting receipts, wrong exchange or logical-read ids, missing or ambiguous server requests, mismatched bytes or printed JSON, a late logical invocation and concurrent reads.
