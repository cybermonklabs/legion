main: 1
2: EXISTING_CASE: the control subtest of TestARetryQueuedBeforeAStopTakesNoWorkAfterTheResume removes the stop's fence and shows the old start launching; a supervise-only mutant (stopHeldStart always nil) left every mapped test green, because the store launch check and the generation check also refuse the old start.
5: 5.patch also leaves LEGION-524 (the open grandchild beneath the closed intermediate, a tree root of its own) alive; fault 6 has its own patch, which omits only the grandchild's shutdown.
7: 7.patch also fails TestAFormerParentsStopDoesNotTakeWorkThatMovedOutBeforeTheStop/moved_out_before_the_stop; the row names the T4 case only.
8: the product has no path where a source's stop reaches the outside team's grant, so 8.patch adds code in one place (the outside release hook) that closes that grant; the test names the stray release request.
