# Index compaction drops old tombstones

## Goal

Compaction of the blob index drops each tombstone that is older than the retention window, so that the index of a busy store stops growing without bound.

## Requirements

:::requirement{#r1}
**R1.** `compact()` drops each tombstone older than `retentionMs` (7 days by default), and keeps every live entry and every tombstone inside the window. From: the issue.
:::
