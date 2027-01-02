# c-new-baseline: every wrong word so far
1. way-back rows (agreed 14:03)
2. "No test was edited for this baseline, except rollbackFloorRelease in twobuild_step_test.go": false at 6efdefba4ec7. twobuild_recipient_order_test.go is edited for the floor too (the old test relied on an unset DISPATCH_RECIPIENTS_AT_COMMIT, whose default 107.0.0 changed).
3. "The log of coldmigration_test gives a count below the one at which it says that a new baseline is due": true today with no new baseline: 1,129,442 of 1,327,155 at 6efdefba4ec7 (20270102T143326Z-6efdefba4ec7-1dec, 441 migrations). Cannot fail. Want: also below the count of the same head without the new baseline.
4. gap: nothing looks at main after the merge (R4 last sentence).
OK: second cut differs only in the release line (20270102T140736Z-765a9d4c66d4-1ce0), sha below header 0de0f09eda7e; calibration control fails for its reason (20270102T142606Z-88a1d6137079-7e95); delete, old guard: 20270102T132018Z-04025642aa63-8ce9, 20270102T133010Z-72683037be88-c4b4; passing log is in the artifacts' test.log, not in the job log.
