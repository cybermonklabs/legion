# v-together (and v-together-combined): fault controls

Each patch below is for v-together; the rows of v-together-combined name the same patch. Nothing was struck and no fault stays green.

- 1: mutant 1.patch; a check's start waits while another claim of the issue is in its turn, so the default test and review on two agents take turns.
- 2: mutant 2.patch, on TestTaskFailureRoundCapturesOnlyConfirmedChecks (the list guessed T4, which has no return); Dispatch grants the return after the first finding while the owed check has not reported.
- 3: mutant 3.patch; the default graph gives acceptance only the last check as its need.
- 4: mutant 4.patch; "connected" is read as a launch whose execution model the daemon recorded after the agent answered; a round that counts only those loses the confirmed check. TestAFailedRoundTakesNoLateCheckerAndUnrelatedChecksDoNotHoldIt fails too.
- 5: mutant 5.patch; every take of a check on the failed input joins the round, confirmed or not. TestTaskFailureRoundCapturesOnlyConfirmedChecks fails too.
- 5 and 7 fail at the same membership assertion with the same Expect; the extra member differs (the unconfirmed take for 5, the unrelated check for 7), and the failure line names both.
- 6: mutant 6.patch; the launch rule no longer refuses a check whose input a failed round holds, so the late check confirms a launch into the round. TestTaskFailureRoundCapturesOnlyConfirmedChecks fails too.
- 7: mutant 7.patch; the round takes a confirmed check that attests any input, so a check of unrelated work holds it.
- 8: mutant 8.patch, case `exit`; a frozen member whose launch ended cannot confirm its next launch. The `release` case stays green.
- 9: mutant 9.patch; the open round holds the released member's task like an outside check, so its retake is refused. TestARoundMemberRestartsOnlyAfterItsLaunchEndsAndItsOldLaunchCannotPass/release fails too.
- 10: mutant 10.patch; a member whose task the plan cancelled is no longer excused, so the round refuses the return.
- 11: mutant 11.patch; the cancelled member's attempt stays current, so its cancellation stands as a pass.
- 12: existing case `TestARoundMemberRestartsOnlyAfterItsLaunchEndsAndItsOldLaunchCannotPass/release` plants the released launch's late pass and sees it kept as history; control_case row, no patch.
- 13: mutant 13.patch; each task of one agent key gets its own worker, so the review launches while the test of the same key is in its turn.
- 14: mutant 14.patch; a failing checker report during the CI repair opens another attempt of the work beside the live fix. TestTheChecksAfterACIRepairRoundRunOnTheRepairedRevision fails too, at its return count after the tester's failure.
- 15: mutant 15.patch, on TestTheChecksAfterACIRepairRoundRunOnTheRepairedRevision (the list guessed T6, which stays green: its review reports before the fix); the round stops holding its input once the fix reports, so it finishes before the review's report.
