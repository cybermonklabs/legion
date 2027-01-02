# Route controls

Each patch breaks one rule of `route`, or one rule of `internal/visible` or `internal/copyrules` that `route` relies on.
Apply it to a private repository copy with `patch --batch --forward --fuzz=0 -p1`, then run `go test ./internal/fanout/route/` from `packages/envoy`.
The faults of a message's id, of its body and of the word `too_large` are those of `internal/copyform`.
Each identity control must fail in `TestMessageIDs`, at the row named below; the release source contains no fault switch.

`copy-id-per-mailbox.patch` gives each copy main's per-mailbox copy id in place of the message's id.
`two copies of one message, of two kinds, give one id` must fail.

`one-tag.patch` hashes markers under the message rule's tag.
`the message rule and the marker rule give two ids for equal fields` must fail.

`gap-id-from-write-time.patch` hashes the time of the write into a gap's id.
`a gap written again gets the same id` must fail.

`gap-without-session.patch`, `gap-without-reason.patch`, `gap-without-since.patch`, `gap-without-log-id.patch`, `gap-without-change.patch`, `gap-without-last-lost.patch`, `gap-without-log-seq.patch` and `gap-without-log-time.patch` each leave one field out of a gap's id.
`two sessions' gaps`, `two reasons`, `two since values`, `one last lost number under two log identities`, `two stays`, `a last lost number present and absent`, `two missing copies` and `one missing number that the log stored at two times` must fail, in that order.

`removed-without-session.patch`, `removed-without-project.patch` and `removed-without-write-id.patch` each leave one field out of a project_removed word's id.
`two sessions' words`, `two projects` and `two removing entries` must fail, in that order.

`removed-time-not-entry.patch` hashes the word's time in place of its entry's write id, and `removed-entry-number.patch` its entry's log identity and number.
`a project_removed word written back under a new log identity, number and time` and `route's project_removed word, from its entry's write id alone` must fail for each.

`uncut-body-stored.patch` decides the kind by the recipient's cut and stores the original body.
`TestACopyIsStoredWithoutTheTextItQuotesOfAnotherProject` must fail: the copy of a session without the quoted project holds that project's text.

`listener-fields-kept.patch` takes from `internal/visible` the step that leaves out what Dispatch's event holds for its servers alone: the project of each changed reference and the truncated projects.
`TestACopyHoldsNothingThatDispatchStoresForItsServersAlone` must fail.

`daemon-called-forged.patch` judges the daemon's agent input by the table of sources, which has no row for it.
`TestForgedMessagesGetNoCopy` must fail: the daemon's own message gets no copy.

`envoy-report-called-forged.patch` judges what Envoy writes for no session, such as a wake report, by the same table, which has no row for it.
`TestTheSourceCheckPassesWhatEnvoyWritesForNoSession` must fail at `a wake report`.

`envoy-source-passes-everywhere.patch` lets each message that states Envoy as its source pass, whoever it reaches.
The same test must fail at `a rate report stated as Envoy's` and at `an instruction stated as Envoy's`.

`dispatch-lane-not-copied.patch` drops Dispatch's direct recipient, while `dispatch-lane-by-interest.patch` routes that lane by interest and does not count it as closed.
`TestDispatchLaneNamesOnlyItsDirectRecipient` must fail for each, including when another session follows `notifications.dispatch.>`.

`direct-lane-dropped-notice.patch`, `direct-lane-dropped-merge-state.patch` and `direct-lane-dropped-broker-wake.patch` each drop the direct recipient of one lane.
`TestTheOtherSessionLanesGoOnceToTheNamedSessionByTheListThatCounts` must fail for each, at that lane.

`dispatch-lane-no-chain.patch` sends Dispatch's direct mail only to the named session instead of following its replacement chain.
`TestDispatchLaneFollowsTheChainAtTheLogPlace` must fail after the handover while the earlier mail still reaches the original session.

`dispatch-lane-chain-by-named-rights.patch` judges Dispatch's direct mail by the rights of the replaced session that the message names.
`TestDispatchLaneGoesByTheRightsAtTheEndOfTheChain` must fail after the handover: the project form reaches the session at the end of the chain, whose own rights do not permit the project.

`dispatch-lane-no-project-dropped.patch` drops the form with no project, and `dispatch-lane-ignores-scope.patch` bypasses the scope judgement for the project form.
`TestDispatchLaneGoesByTheRightsOfTheListThatCounts` must fail for each: one session's older list permits the project and its newer list, with another context, does not, and one judge decides both forms and an ordinary project copy.
The form with no project goes once to the context of the list that counts; the project form goes once to the older context, and nowhere under the newer list.

## Mail under a name of the old delivery

Each of these must fail in `TestMailUnderANameOfTheOldDelivery`, at the row named.

`handed-over-mail-dropped.patch` drops a message whose first name is another one: `handed over without a project`.
`first-name-ignored.patch` judges by the name in the log alone: `handed over with a private first name`.
`missing-first-name-as-none.patch` takes a first name that nobody can tell for none: `handed over without a first name`.
`first-name-left-out.patch` leaves the first name out of the copy: `handed over without a project`.
`role-copy-copied.patch` copies a role's message that its mailbox holds too: `role message that its mailbox holds too`.
`role-by-text.patch` leaves out each message whose text names a role: `role message without its first name`.
`unplaced-text-shown.patch` shows a text whose project cannot be read: `direct message with an unknown field`.

## Messages of which no copy can be made

`first-name-unchecked.patch` makes a copy with a first name that the header of a copy cannot hold.
`TestAMessageOfWhichNoCopyCanBeMadeIsDropped` must fail at both of its rows about a first name.

## Messages whose project nobody can tell

`unplaced-uncounted.patch` counts such a message only where a session gets it.
`TestAMessageOfNoKnownProjectIsCountedOnceWhereNobodyGetsIt` must fail: both of its followers have fewer rights, and nobody gets it.

## Private projects and the list of them

`private-subject-unmatched.patch` compares follows with the name in the log, and `private-parts-unchecked.patch` does not count an event that its private name does not fit.
`TestAnEventOnAPrivateProjectsOwnName` must fail for each.
`private-public-form-only.patch` compares follows with one public name of the event.
`TestAPrivateEventIsMatchedUnderEachOfItsPublicNames` must fail at `any issue`: a follow with a wildcard for the issue fits only the name without the project.
`private-source-by-log-name.patch` checks a source against the private name, where no source stands.
`TestTheSourceCheckGoesByThePublicName` must fail.
`private-waits-for-list.patch` lets the event of a private name wait for the list of private projects.
`TestAnEventOnAPrivateProjectsOwnName` must fail at `right while the list is unread`.
`slack-public-without-synced.patch` and `synced-absent-as-empty.patch` take a list without `synced` for a whole one, the first for Slack and the second for the mail of a project.
`TestSlackAndProjectMailWaitForTheListOfPrivateProjects` must fail for each.

## Lanes, kinds, sources and topics

`closed-lane-followed.patch` lets a follow reach a closed lane.
`TestNoFollowReachesAClosedLane` must fail.
`wildcard-covers-lanes.patch` looks for followers of another session's direct mail.
`TestAWideFollowOverAnotherSessionsLaneBringsNoneOfItsMail` must fail.
`kind-by-wildcard.patch` lets a wildcard take the GitHub events that only a follow of their kind takes.
`TestTopicsMatchByNATSWildcards` must fail.
`list-topic-word-for-word.patch` compares a list's topic only in the spelling in which the list writes it.
The same test must fail at each row whose two names differ in the project alone.
`waiting-list-dropped-by-anothers.patch` drops a session's list that counts from a later number when another session's entry stands at that number.
`TestAWaitingListCountsWhateverTheMessageAtItsNumberIs` must fail at `another session's list`.
`source-check-ignored.patch` checks no source, and `TestForgedMessagesGetNoCopy` must fail.
`source-by-stored-name.patch` checks it against the name in the log.
`TestTheSourceIsCheckedAgainstTheFirstName` must fail: an event of Dispatch that a listener handed over is refused.
`compare-every-subject.patch` compares the topic of a text with its subject also where a program stores a copy for a recipient, `topic-word-for-word.patch` takes two names of one agent for two agents, and `route-by-envelope.patch` looks for followers of the text's topic.
`TestRoleAndAgentNamesCompareByWhomTheyName` must fail for each.

`moved-back-not-woken.patch` names a session to wake only where it has no entry in force, and not where it was moved back.
`TestAMessageForASessionWithoutAListNamesWhomToWake/moved_back` must fail.
