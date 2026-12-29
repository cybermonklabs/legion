All 60 case readings at `e0d4e12dc9b4d9915b5d2eaf6c79a59937847f5d` were under 30 s. The case-cap clock subtracts recorded wait from elapsed time. The maximum on that clock was 15.674 s. The maximum elapsed time before subtracting wait was 15.674 s. Each run packed eight uncached launcher shards and Bazel exited 0. The case-cap records and XML verdicts verify the 20 targeted cases. GitHub marked 3 jobs failed because whole-run certification rejected skips outside the measured cases. The Bazel test step succeeded in each run. [52615956524](https://github.com/cybermonklabs/legion/actions/runs/52615956524) · [52615956161](https://github.com/cybermonklabs/legion/actions/runs/52615956161) · [52615956244](https://github.com/cybermonklabs/legion/actions/runs/52615956244)

| Launcher case | Run 1 packed (s) | Run 2 packed (s) | Run 3 packed (s) |
|---|---:|---:|---:|
| `TestAMicroVMDeleterDeletesWhatTheSweepListsWithoutAProcOfItsOwn` | 5.328 | 4.674 | 6.695 |
| `TestAReviewerRoleInitWhosePreparationFailsEndsItsProcessesBeforeItReturns` | 7.763 | 7.421 | 5.978 |
| `TestASubdirectorySwappedForALinkWhileARemovalRecursesReachesNoOtherRolesFiles` | 11.647 | 15.121 | 13.557 |
| `TestPGDiskACheckAfterAResetCutAtItsRenameDeletesTheOldClusterAndServesAnEmptyOne` | 4.931 | 7.421 | 6.130 |
| `TestPGDiskACheckThatCannotReadTheDiskLogsAndEnsures` | 0.008 | 0.013 | 0.007 |
| `TestPGDiskAResetCutByItsBoundLeavesNoProcessAndTheNextCheckServesAnEmptyCluster` | 5.898 | 5.379 | 9.387 |
| `TestPGDiskAResetCutDuringItsInitdbLeavesNoClusterAndTheNextCheckServesAnEmptyOne` | 2.210 | 4.581 | 2.989 |
| `TestPGDiskAResetMovesNothingAProcessStillHolds` | 7.544 | 9.659 | 8.292 |
| `TestPGDiskAResetSendsNoStopToAProcessOfAnotherMountNamespace` | 3.541 | 1.654 | 2.062 |
| `TestPGDiskAResetWaitsForNoProcessOfAnotherMountNamespace` | 5.399 | 1.748 | 4.309 |
| `TestPGDiskAResetWaitsForTheStartLock` | 10.132 | 9.438 | 11.408 |
| `TestPGDiskAResetWhoseListIsCutByItsTimeLimitStillResetsAndSaysTheListFailed` | 3.582 | 5.186 | 4.139 |
| `TestPGDiskAtOrOverTheFloorChangesNothing` | 4.549 | 3.729 | 4.968 |
| `TestPGDiskTheLoopChecksTheDiskAtOnceAndAtEveryTick` | 0.034 | 0.058 | 0.035 |
| `TestPGDiskTheResetLineLeavesOutNoDatabaseLargerThanOneItNames` | 4.677 | 6.800 | 7.925 |
| `TestPGDiskTheResetLineNamesTheTwentyLargestDatabasesAndCountsTheRest` | 3.821 | 2.102 | 1.998 |
| `TestPGDiskTheResetLineReplacesANewlineInADatabaseName` | 1.576 | 4.467 | 2.946 |
| `TestPGDiskUnderTheFloorResetsAServerThatAnswersAndNamesWhatItHeld` | 6.455 | 8.467 | 15.674 |
| `TestPGDiskUnderTheFloorResetsAServerThatDoesNotAnswer` | 3.009 | 3.828 | 9.840 |
| `TestPGDiskUnixSocketIgnoresCompetingLoopbackServer` | 3.439 | 2.964 | 1.666 |
