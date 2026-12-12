# Legacy-subject reading chain

`legacy-subjects-chain.sh` (packages/envoy/scripts) rewrites this document after each reading, from the readings it reads back from this issue: each reading's record, `legacy-subjects-reading-<n>.json`, and the gate's complete output with its start and end times, `legacy-subjects-reading-<n>.txt`. A reading counted missing, an `UNKNOWN` pair and an old-form name each restart the clean interval, which starts only at a reading at or after the final producer release.

- Final producer release: 2026-12-01T00:00:00Z
- Clean interval: from reading 2, started 2026-12-02T10:00:00Z, to reading 3, started 2026-12-02T22:00:00Z: 0 days 12 h clean
- Verdict: not seven clean days

| Reading | Started | Ended | Gate | Pair | Interval | Files |
| --- | --- | --- | --- | --- | --- | --- |
| 1 | 2026-11-30T10:00:00Z | 2026-11-30T10:04:00Z | FIRST READING (exit 4) | first reading | before the final release | [record](dispatch://INFRA-8590/artifact/chain-capture-test-json), [output](dispatch://INFRA-8590/artifact/chain-capture-test-txt) |
| 2 | none | none | none | missing: not on the issue | restarts | none |
| 3 | 2026-12-02T10:00:00Z | 2026-12-02T10:04:00Z | GATE OPEN (exit 0) | clean | starts | [record](dispatch://INFRA-8590/artifact/chain-capture-test-json), [output](dispatch://INFRA-8590/artifact/chain-capture-test-txt) |
| 4 | 2026-12-03T10:00:00Z | 2026-12-03T10:04:00Z | GATE OPEN (exit 0) | clean | clean | [record](dispatch://INFRA-8590/artifact/chain-capture-test-json), [output](dispatch://INFRA-8590/artifact/chain-capture-test-txt) |
