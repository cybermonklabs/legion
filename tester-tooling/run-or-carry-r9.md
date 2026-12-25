# Run or carry at 764dd361 (Verification v8)

HEAD = 764dd361b073d05a2305bb67c622cdb7fcfa5517, which merges main 49023616 (3c7f71be) and then adds c41f6c89 and 764dd361.

| Check | Decision | Reason |
| --- | --- | --- |
| c-scope | run | BASE moved to main 49023616. Its last pass, at c973f072, was against another BASE, and both its outputs depend on BASE. |
| c-list | run | No pass recorded for it. 764dd361 changes siterecord and the store audit, which code_rules_vet and the tag query read. |
| c-rows | run | No pass recorded for it. The main merge reaches the topology packages. |
| c-apply-wait | run | No pass recorded for it. The main merge changes BASE's command.go, which its negative control builds. |
| c-owning | run | No pass recorded for it. The main merge carries the seven //packages/envoy/cmd/dispatch fixes the architect named. |
| c-switch | run | No pass recorded for it (finding 8, then T5-T7 at 5e3a670d). 764dd361 changes the audit rig and the recorder. |
| c-messages | run | No pass recorded for it. Same reason as c-switch. |
| c-release | not now | after_merge |

No check is carried, so no carry needs an independent reader's judgement.
