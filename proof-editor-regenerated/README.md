# Full editor suite after regeneration

Effective input: `f33fb75ca8fa347987befe13a466c7394148d9d9` plus `../h10-capture-metadata/input-overlay.patch` (SHA-256 `3daf10a7205893dd2d3a21e952a49a8a077c25f91508f1a61ed9ababff835038`).
This is not an exact-head CI run of the later pushed candidate.
The pushed candidate adds only Gazelle's Go test-list metadata to this tree, as the H10 record shows.

The full `bun run test` in `packages/proof-editor` exited 1: 5,388 tests passed and 20 failed out of 5,408 across 121 files.
After removing their elapsed durations, the 20 failing test names equal the predecessor run's 20 names: no name was added or removed.
The earlier candidate's additional stale-fixture failure is gone; the live editor matches all 242 fixture readings.
This comparison does not turn the 20 failures into passes or establish the absence of defects within those failing tests.

`manifest.json` pins every output in the archive and the failure-name comparison.
The archive remains in deployment storage, linked from LINUX-3830's Dispatch record.
