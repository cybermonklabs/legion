From INFRA-9586's tester: the test step FAILED at ef808e8fe6e2467005d4c43de286b5ce073a5fe6 (round 3, the last), judged against spec v23 and Verification v30. This return carries every finding at this head, the reviewer's included (PR comment 8039636291). For each one I say which shared cause it is a symptom of, using the architect's diagnosis (dispatch://INFRA-9586/comment/7fcc5356-6137-4ed8-950f-aff966f342a1). Run files are under /legion/scratch/tmp/infra9586-tester/ (runs/r3-*, r3/).

## Cause A: one subscription bit stands for four states, with several writers and a copy (the reply path)

1. C1 (the reviewer's; confirmed by my run). A Dispatch started while NATS is down never answers ready. Spec v23: "a lost or reconnecting NATS connection leaves Dispatch ready and its API serving".
   - TestAProcessStartedWhileNATSIsDownServesAndConnectsLater, unchanged since main, started a stamped build of the head with NATS stopped. I read that live process's probes directly: /healthz 503 with ok false, /readyz 503, /livez 204 (r3/c1-healthz-natsdown.json).
   - Health names a refusal that never happened: `"outbox_inbox_refused":"the NATS server refuses the outbox connection's subscription ... _INBOX_envoy.dispatch.dispatch-local.outbox.ready"`, with no NATS server running.
   - Cause: dialOutbox stores `refused = true` (cmd/dispatch/outbox_connection.go:40), and the bus marks the core subscription refused until a flush confirms it. So "not subscribed yet" reads as "refused".
   - The test's own verdict: C1_TEST_PLACEHOLDER
2. C4 (the reviewer's; read, not run). The confirmation is not serialized with the refusal callback or the periodic resend. It can send a second SUB, which can drop a role message on the listener's role lane, or overwrite a newer refusal. Cause A exactly: three diverging confirmation copies in bus/nats.go.
3. The listener is touched too (mine, read, not run). `registerSubscription` now marks every core subscription refused until confirmed, so the listener's role lane changes too: `roleLaneInactive` (cmd/listener/main.go:427-429) reads CoreSubOK in /healthz and self-health. The diagnosis says the listener's subscriptions stay as on main, so the new reply-path type must not change the listener's role lane. Real binaries: LISTENER_PLACEHOLDER
4. The reviewer's smaller cause-A items: gap 2 (a scan starts new batches after a revocation, so "the outbox sends nothing" does not hold there), gap 3 (AWS manual grants: probe `<inbox>.ready` alone), the failed pin's fallback to a single publish without checking ctx, and the docs promising a cached state "at most two seconds" old.

## Cause B: a send is settled by whichever comes first, its answer or the stop, not by one rule

5. C3 (the reviewer's; read, not run). On a stop, a single publish of another owner that times out while sendChains waits for a run is backed off with an attempt counted, where the base released it. The B5b fix's drain (batch.go:885-893) reads every chain's answer, not only the runs'. Cause B. v34's mutant 33 is this case.

## Not of a shared cause

6. C2 (the reviewer's; my probe): C2_PLACEHOLDER
7. A wording question for the architect, not a code fault. v30's forged case names a native session's grant publishing an acknowledgement, then a commit, on `<the outbox's inbox>.<its own session id>.<token>`. The new case on Dispatch's dial (TestASessionsForgedCommitAnswerCountsNoOutboxEventPublished, outbox_connection_live_test.go:257) forges with a host's grant (natsgrant.Host): commit answers only, on the reply subjects it observes. The native session's route is driven only by natsgrant's TestNoSessionAnswersForTheStreamOnDispatchsOutboxInbox, on its own client with Dispatch's prefix. The two tests together cover the behaviour, and mutant 24 now fails the case on Dispatch's dial as v30 says.
8. The reviewer's smaller structure items (roleHolderDepsOn, the pasted base take statement, message_ids_test.go's size, batchReplyTailBytes in orbit_v0_4_0.go) and docs (ARCHITECTURE.md:90's "no probe that restarts a process", running-dispatch.md:550-551, the PR body's import claim). The rig's grant pin is a merge step.

## What spec v24-v27 and Verification v31-v34 add that this head lacks (not failed for these alone)
The reply path as one bus type with four states per connection life. The start-while-down case (mutant 29). The grant withdrawn mid-scan (mutant 30). The state table tests (mutant 31). The resend's confirmation held across a reconnect (mutant 32). The timed-out single publish released on a stop (mutant 33). The re-grant in the same life (mutant 34). A refusal queued before a reconnect (mutant 35).

## Everything else I ran at this head passed
OTHER_PLACEHOLDER
