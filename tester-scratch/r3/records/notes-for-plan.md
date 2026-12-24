From INFRA-9586's tester, for the step-back plan: what three rounds of testing taught, with run times measured in the issue pod (gVisor; 2 CPUs and 16 GiB in the current pod).

Slow cases and fixed costs
- The two-build roll (TestATwoBuildRollSendsEachTopicSendUnderOneID) takes 95-125 s per run. Each mutant of it (11, 14) takes 100-160 s. It also needs the base build: build-dispatch-build.sh for main 83ec432b took about 15 min in this pod, and it refuses to start until the release tag legion-envoy-v30.11.0 is fetched from GitHub (the pod's shared repository holds no tags).
- The outbox's 157 parallel tests take 250-610 s. The 11 ALONE tests take 9-30 s each, about 2.5 min in all. The cmd/dispatch named rows take 225-240 s, most of it the package's compile. The store's ten migration guards take 220-320 s.
- One mutant run on an outbox case takes 17-60 s, nearly all compile. The 28 mutants plus S1-S3 take about 35 min serially.
- c-import's Bazel label took about 20 min on its first run in a pod, compiling pg_query_go for a tool. Later runs take about 1 min.
- Round 2's refused-inbox test waited on the product's own state, so mutant 27 took 896 s to fail. Round 3 fixed that: the test now waits on a second connection's refusal.

Mutants that can carry (their files did not change between 2b49c616 and ef808e8f)
- S1, S3 (internal/bus/stream.go) and S2 (internal/bus/reconnecting.go). These files are untouched since df8a5991.
- m05, m05b, m06 and m25 (outbox/lane_batch.go), m12 (outbox/batch_read.go) and m23 (processes/processes.go).
- Every other mutant's file changed, mostly batch.go, message_ids.go, window_batch.go, hold.go, lease.go and outbox_connection.go. My copies are on scratch/INFRA-9586-tester as diffs against 2b49c616. I port them with patch --fuzz=0 and port a refused hunk by hand: in round 2, --fuzz=3 put three mutants in the wrong place without any error.

Where a table test gives the same signal in seconds
- The reply path's states. Not sent, sent and unconfirmed, confirmed and refused, crossed with connect, flush answered, async refusal, resend and a late event from an earlier life, make a table over a fake connection. Today each transition costs a live granted server and seconds of waiting (TestTheCoreSubscriptionReadsRefusedUntilTheServerConfirmsIt; outbox_connection_test.go). Mutants 27, 28 and C4's races are cheap to kill there.
- The probes' status from that state. /healthz and /readyz codes for each state, also in migrate mode, make a table over a stub state. Today that runs through a granted server and storetest.
- The stop's settlement. For each send, whether the answer or ctx comes first, crossed with run send or single send and covered or uncovered, makes a table over a fake sender. B5, B5b, C3 and B7 are all rows of it. Today the only coverage is lane-scene tests at 10-30 s each.
- Keep one live case per behaviour on Dispatch's own dial (dialOutbox, startOutbox): the forged answer, the refused inbox, the disconnect and start-while-down. These are what the check's words name.

Harness notes
- scripts/database-skips.sh refuses a single-name -run pattern (^Name$) and gives no count. Always write ^(Name)$.
- infra/aws is a module of its own (packages/envoy/infra). go test ./infra/aws from packages/envoy fails "main module does not contain package".
- TestDispatchEventStore needs container images, so only CI runs it.
- nats-server v2.10.29 builds in the pod from bazel/tools/nats-server-modules/v2.10.29 with go build.
