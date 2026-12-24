# Run-or-carry at 57e7ed017a0dfa120d32ee8966097bf7b9694489 (spec v39, Verification v34)

Head: merge of main 2bb25204 into 888dfacb (ef589f51), then 57e7ed01 (the joint findings at 888dfacb and the F2 ruling).

The tester's last recorded results are at 03eb879a against Verification v29. The runs at 8bccd2c9 (v33) and 888dfacb (v34, preview) were not recorded, and their control logs were lost with the pod. So no check has a qualifying prior pass under V34's words.

| check | decision | reason |
|---|---|---|
| c-guard | RUN | no qualifying prior pass under V34; its words changed v29 -> v34; its test file changed in 57e7ed01 (S7, S8) |
| c-senders-skip | RUN | no qualifying prior pass under V34; words changed; outbox tests rewritten and split, intents.go changed; main's store.ExecLockWait in relay_message_intent.go |
| c-message-replay | RUN | no qualifying prior pass under V34; words changed v29 -> v33; its test file changed in 57e7ed01 |
| c-no-route-closes | RUN | its words changed v29 -> v33; main's merge changed routes/router.go (84 lines) and router_test.go |
| c-edge-frames | RUN | no qualifying prior pass under V34; words changed; main's merge reaches cmd/listener |
| c-guard-deployed | not this phase | after_merge |

Carries: none.

Independent check (RunCarryH4, 2026-12-24): none wrongly marked, none missing, every reason true. Extra reasons it found: main changed api/sight.go (c-guard names the sight gate), outbox/publisher.go (c-senders-skip), edgeFrameVerdict in cmd/listener/edge_frames.go (c-edge-frames). c-message-replay's and c-no-route-closes's words last changed at v31.
