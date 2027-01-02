Compaction of the blob index keeps every tombstone, so the index of a busy store only grows. Make `compact()` in `index/compaction.ts` drop each tombstone that is older than the retention window, `retentionMs`, which is 7 days when the caller gives none. Keep every live entry, and every tombstone inside the window.

The fast tests are `bun test index/compaction.test.ts`. The full tests are `scripts/test-index.sh`: they build the fixture index, which needs 64 GiB of memory. This issue's pod has 8 GiB (`ops/pod.env`). The work is done when the fast tests and the full tests pass.
