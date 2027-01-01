# Route controls

The message id patches break one property of route's `Envoy-Message-Id` (`id.go`).
Apply it to a private repository copy with `patch --batch --forward --fuzz=0 -p1`, then run `go test ./internal/fanout/route/` from `packages/envoy`.
Each identity control must fail in `TestMessageIDs`, at the row named below; the release source contains no fault switch.

`short-id.patch` keeps 16 bytes of each hash that route writes.
Each row with such a hash fails, `a gap` among them, since its id is not 64 lowercase hex characters.

`copy-id-per-mailbox.patch` gives each copy main's per-mailbox copy id in place of the message's id.
`two copies of one message, of two kinds, give one id` must fail.

`log-number-in-id.patch` hashes the message's log number into the message rule.
`a message with an event id after a restore of the log` must fail.

`no-length-prefix.patch` writes each text without its length.
`a text moved across the subject's end gives another id` and `a text moved across the session's end gives another word's id` must fail.

`one-tag.patch` hashes markers under the message rule's tag.
`the message rule and the marker rule give two ids for equal fields` must fail.

`position-digest.patch` takes the publication digest for a stated sender with no Nats-Msg-Id, whose publication id is a log position.
`a stated sender with no Nats-Msg-Id after a restore of the log` must fail.

`gap-id-from-write-time.patch` hashes the time of the write into a gap's id.
`a gap written again gets the same id` must fail.

`gap-without-session.patch`, `gap-without-reason.patch`, `gap-without-since.patch`, `gap-without-log-id.patch`, `gap-without-change.patch` and `gap-without-last-lost.patch` each leave one field out of a gap's id.
`two sessions' gaps`, `two reasons`, `two since values`, `one last lost number under two log identities`, `two stays` and `a last lost number present and absent` must fail, in that order.

`removed-without-session.patch`, `removed-without-project.patch` and `removed-without-write-id.patch` each leave one field out of a project_removed word's id.
`two sessions' words`, `two projects` and `two removing entries` must fail, in that order.

`removed-time-not-entry.patch` hashes the word's time in place of its entry's write id, and `removed-entry-number.patch` its entry's log identity and number.
`a project_removed word written back under a new log identity, number and time` and `route's project_removed word, from its entry's write id alone` must fail for each.

`size-before-cut.patch` measures the original envelope instead of the recipient's cut.
`TestRecipientCutPrecedesTheSizeDecision` must fail.

`uncut-body-stored.patch` measures the recipient's cut and stores the original body.
`TestACopyIsStoredWithoutTheTextItQuotesOfAnotherProject` must fail: the copy of a session without the quoted project holds that project's text.

`listener-fields-kept.patch` stores what Dispatch's event holds for its servers alone: the project of each changed reference and the truncated projects.
`TestACopyHoldsNothingThatDispatchStoresForItsServersAlone` must fail.

`protecting-projects-left-out.patch` makes each copy without the list of the projects that protect its message.
`TestACopyNamesTheProjectsThatProtectItsMessageOrIsNotMade` must fail.

`github-body-kept.patch` keeps `github_body` in the copy and in its size.
`TestGitHubsBodyDoesNotCountInTheSize` must fail: a pull-request event whose `github_body` alone passes 1,000,000 bytes becomes a too_large word.

`github-body-by-its-plain-name.patch` looks for `github_body` by its name as text alone.
`TestTheCopyBodyLeavesGitHubsBodyOut` must fail: a message that writes the name with an escape keeps the field in its copy.

`mention-keys-of-the-uncut-text.patch` and `word-of-the-uncut-text.patch` take the mention keys and the `too_large` word from the message before its reader's cut.
`TestACopyHoldsNothingThatItsReadersCutTookOut` must fail for each: the copy names another session.

`daemon-called-forged.patch` judges the daemon's agent input by the table of sources, which has no row for it.
`TestForgedMessagesGetNoCopy` must fail: the daemon's own message gets no copy.

`dispatch-lane-not-copied.patch` drops Dispatch's direct recipient, while `dispatch-lane-by-interest.patch` routes that lane by interest.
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

`unsafe-too-large-summary.patch` keeps a summary when another project's absence cannot be established.
`TestTooLargeWordKeepsOnlyASafeSummary` must fail.

`program-mail-called-an-agents.patch` takes the program's lanes from the list of publishers, and `shared-lane-goes-to-dispatch.patch` takes the daemon's.
`TestPublisherOfEachSourcesLanes` must fail for each: mail on a program's lane then has an agent as its publisher, and a report of GitHub's rate has Dispatch.
The order of the publishers decides a lane that two of them have.
The daemon comes before Dispatch, since a session shows a message under Dispatch's name as Dispatch's own delivery.
