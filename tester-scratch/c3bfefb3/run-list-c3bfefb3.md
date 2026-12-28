# Run or carry at c3bfefb3, the next head of #12926, Verification v50, spec v38

Commit `c3bfefb3d8a4f2c78c11fdea9db286d9fa247882`, tree `207eec603f8cc825f4059238895ba4cb69d46e41`, after `78f76d80`:
- `07f3e889` merges main `d635cf48` (publish denies on every issued NATS grant, #13997).
- `a699c553` runs the grant tests on the issued grants (`natsgrant.FamilyDeny`).
- `33913a41` merges main `956c17e6` (Dispatch's roles #6931; per-session forms and forwards that name their origin #12833). Settled by hand in product code: startup_message_bus.go, startup_outbox.go, startup_state.go, bus/nats.go, outbox/plan_chains.go, outbox/batch.go.
- `c3bfefb3` adds two tests, sharpens two, and changes documents.

| Check | Decision | Why |
|---|---|---|
| c-burst: pod test and its window of 1 | run | Main changed the publisher and the bus client that it goes through |
| c-stream: ten cases, S1 to S3, the 2.10 row | run | stream.go changed on main |
| c-import with its three controls | run | It reads the imports of every Go file |
| c-order: every named case (303 with c-stream's), main's tests of a session's form, and the api-process test | run | The outbox, the bus client, the grants and Dispatch's start changed |
| c-order: controls 1 to 31, and mine x01, x10, y4, y5 | run | By function only 10, x01 and x10 changed, but every case goes through planChains, publishBatch or the start, and those changed |
| New controls: r1 (every role opens the outbox's connection), r2 (a session's form falls in the owner's lane) | run | The two faults this merge could have made |
| c-order: the two-build roll and control 27 | run | The base's build is now main 956c17e6 |
| c-order: the old server | run | The bus client changed |
| Whole-Dispatch cases; real programs: kill, pause, NATS restarts, start without NATS, without the variable, and the roles together and apart | run | Dispatch's start changed |
| My other controls (x02 to x09, x11 to x15, y1 to y3) and the slow-machine run | carry from 7d289647, 0f3a777d and 78f76d80 | They serve no sentence of v50; their functions and tests did not change |
| c-stream: the real listeners (main's makes the stream, the head's takes it over) | run | Main changed the subjects of the listener's stream |

An independent reader (ListC3bf) challenged this list. Added on its word:
- c-order: the grant withdrawn while a scan is in flight, then a reconnect. My own case, five times, with a control that it can fail: sending that ignores the refusal (q1). Three other faults do not make it fail, since a reconnect loses the held answers and each lane then stops by itself.
- The split-role render of gcp:Dispatch with ownReplyInbox: each entry gets ENVOY_MACHINE_ID.
- Main's TestAProcessAtEveryFloorDoesItsWork: a whole process with every pool at its floor.
- The roles drive again, with the exit status of each process, and with its API messages on an issue of their own: in the first run they got 500, since the drive writes events to the first issue's rows directly and its counter falls behind.
My own controls that it named (x02 to x07, x09) are cited for no result at this head.
