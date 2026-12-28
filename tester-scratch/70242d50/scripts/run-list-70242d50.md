# Run or carry at 70242d50 (cybermonklabs/legion#12926)

The head is 84a360d5, the repair of the KV key limits (71ae4144, the same bus files as #15475's a504ad61), one line of multiprocess_test.go (a /healthz without outbox_inbox is not ready), and a merge of main 7469342e, which holds #14935 (the old fallback copies out of the outbox). The tester's last whole round ran on 5678348a, a trial merge with #14935. From there to this head internal/dispatch/outbox and internal/dispatch/duty differ in one test helper (role_test.go) and BUILD files alone. Main adds two indexes on events, a read snapshot in store, changes to Dispatch's HTTP start, and #12747, which changes the rendered NATS grants.

| check | part | run or carry | why |
|---|---|---|---|
| c-burst | the pod test alone and in its group, 25 rounds a side, and its control | run | #14935 changed the send loop since the last rounds (504525e2, ea9f0187) |
| c-order | outbox 78, duty 90, cmd/dispatch 20 and the api process, natsgrant 3, main's own outbox tests, the two-process cases, the pool floor, the kill test | run | the schema, the server and the bus's key limits changed under them |
| c-order | the roll of two real builds, both ways, with main 7469342e | run | the other build is new |
| c-order | containment 2, infra/aws 3, infra/gcp 2 | run | the rendered grants changed |
| c-order | nats-server 2.10.29, through its label | run | with the import rule's job |
| c-order | bus windows and reply path 95, bus stream 10 | carry, from cdd39d0d and a504ad61 | internal/bus is a504ad61's; since cdd39d0d only kv.go, kv_leader_read.go and tests of KV keys and CI pulls differ |
| c-order | the planted faults | carry, from 5678348a for c21, c22, x01, x10, j01, k1 to k4, r1, r2, w1 and z1, else from the record at a508c79b | the functions they edit and the tests they must fail, compared function by function |
| c-order | a stop during a handover (z0), a copy that waits on its mention beside a lane's window | carry from 5678348a | the outbox is the same |
| c-import | the rule on the unedited checkout | run | the tree is another |
| c-import | its three planted imports | carry from a504ad61 | the rule and its BUILD file are the same |
