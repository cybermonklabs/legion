- TestSignedPullWebhookDelayReplayAndRestart is the one story for this check.
  It runs the merge-window setting first, then the setting with no window and no GitHub reader.
  Each setting runs the raw webhook body and the normalized event form on one issue and one task.
- The story holds Dispatch's durable consumer on the notification stream while the listener keeps the current event.
  A launch before any event and a launch while the event waits are both refused and write no launch.
  After the consumer resumes, the test reads the stored row without a time filter, then binds.
- The same delivery sent again keeps its stream sequence.
  A late closed event from the earlier repository with the same name, a conflicting event under a new name and a Dispatch restart follow.
  After each step the test reads the stored row, the binding and the saved placement again and compares them with the same identity.
  In the merge-window setting no step reads the pull from GitHub.
- The reused-name case reads the stored row without the current event's time.
  It also gives the identity comparison a candidate that has the current name, number and head with the earlier identifiers, and the comparison must refuse it.
- Open at base 549cb1b1: a tester assignment known by repository and number gets a binding with no repository or pull identifier, and a launch before evidence gets 409 RUN_REPORT_CONFLICT, not 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE.
  The earlier repository's event alone also lets that launch bind.
  The red assertions are on infra-3570/f07-signed-intake-scenario-waiting.
  The mapped rows that expect identifiers in the binding or 503 are red at this base for the same reason.
