# Verification

:::check{#k1 surface="cli" run="bun test ./index/compaction.test.ts" when="before_merge" negative_control="compact() that keeps every tombstone: the test of a tombstone older than the window fails."}
The fast tests pass, the test of a tombstone older than the window among them.
:::
