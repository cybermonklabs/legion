Each named test has its "--- PASS" line in the stored log, and no test failed or was skipped. This pull request changes one test of the daemon, so these are the tests of `main` at `3ee19fdfd8`.

- TestACloseLeavesNoDocumentWithWorkOwed, and the same through the state route
- TestACloseLeavesNoDocumentWithWorkOwedWhenADocumentFailsToOpen, and the same through the state route
- TestTheEventsOfADocumentUploadedDuringAClose
- TestAReopenMovesTheApprovalsOfItsDocuments, and the same through the state route
- TestRepairMovesARequestThatStayedOpenToTheVersionOfItsClosedIssue
- TestAReopenReadsOnlyTheVersionsThatItNeeds
- TestACloseShowsHowTheQuestionsOfARebuiltDocumentEnded
- TestTheSourcesOfACopyAreTheQuestionsOfItsIssuesOtherDocuments

The lists of events in these tests are the issue's own. The project's order is not among them: that it follows each save is held by the tests of the plan, as the Verification document says.
