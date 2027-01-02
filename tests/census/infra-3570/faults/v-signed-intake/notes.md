# v-signed-intake

These rows run on infra-3570/f07-signed-intake-22225,
which starts from the head of pull request #22225
(the assigned pull is confirmed before a launch is saved).
The tests and their Bazel entries come from the check-cases branch.

## The story

- TestSignedPullWebhookDelayReplayAndRestart tells the story once per setting:
  the merge-window setting, then the setting with no window and no GitHub reader.
  Each setting runs the raw webhook body and the normalized event form
  on one issue, one task and one launch.
- The story first plants a provider read of the pull without a signed delivery.
  The launch is refused with 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE and saves no launch.
- Next, a signed event from the earlier repository that used the same name arrives.
  The test reads the stored row and compares its identity with that event.
  The launch is still refused with 503 and saves no launch.
- The test then pauses Dispatch's durable consumer on the notification stream
  and sends the current signed event through the listener.
  While the event waits, the stored row is unchanged, the launch is refused with 503,
  and no step asks GitHub for the pull.
- After the consumer resumes, the stored row and the binding carry
  the repository ID, pull ID, number and head of the current event.
- The same delivery sent again keeps its stream sequence.
  A late closed event from the earlier repository,
  a conflicting event under a new name and a Dispatch restart follow.
  After each step the test reads the stored row, the binding and the saved placement again
  and compares them with the same identity.

## Other rows

- ReusedSpelling gives the identity comparison a candidate with the current name, number and head
  and the earlier repository's IDs.
  The comparison must refuse it.
  The earlier repository's event alone does not let the launch bind.
- The bypass, omitted-consumer and signature rows stay as they were.

## Controls

- late-former-repository-event: an event from the earlier repository skips the event-time guard,
  so the late closed event replaces the stored identity.
  The story and ReusedSpelling fail where they read the stored row after that event.
- identity-by-spelling: the launch looks the assigned pull up by name and number only.
  With only the earlier repository's event stored, the launch takes that repository's IDs
  and answers 409 where it must still answer 503 and wait.
  The story and ReusedSpelling fail at that launch.
  ConflictingSignedIDsAtFreshLaunch fails because the launch binds although the stored events disagree.
- directly-inserted-row: a stored row without a signed event supplies the placement.
  The story fails where the cached provider read alone lets the launch bind,
  and the planted-row case fails the same way.
- launch-without-ids: the launch saves zero IDs.
  The story fails where it compares the first binding with the current event.
