# Run or carry at M1 7ad9d627 (fc300791 merged with main 9228d65c), #15475
| Check | Part | Decision | Reason |
|---|---|---|---|
| c-stream | the ten named cases of internal/bus and the two of internal/bus/legacycap | run at M1 (part g1) | main changes internal/bus: nats.go, denials.go, dispatch_requests.go |
| c-stream | the same ten with -race | carry from 63f960f3 (result 987895c0) | no change since in stream.go's functions, stream_batched.go, keeper.go, reconnecting.go; what changed in nats.go is how a stored publish is answered and refused, not who writes the stream |
| c-stream | three planted faults (in stream.go and reconnecting.go) | carry from 63f960f3 | the functions they edit and the cases that must fail are the same |
| c-stream | the drive of real listeners: takeover of the stream's config, rollback to main's build, operator mode | carry from 63f960f3 | main's change of the listener is the hand-over of a role's kept messages (role_handover.go), which the drive does not use |
| c-import | the rule, orbitimports_test | run at M1 (part r1) | it reads every Go file |
| c-import | three planted imports | carry from 63f960f3 (result 9d36aa6e) | the rule's file is the same |
