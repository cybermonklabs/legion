# Agent-session task fence

A parent driver starts at lease epoch 1 and keeps that epoch when it pauses. Its lease can expire and a replacement can take epoch 2. The old driver can still attempt child creation and task delivery after that takeover. These are separate actions because either write can be in flight when the lease changes.

| Model | Harness |
| --- | --- |
| `oldEpoch`, `parent` | The old driver's lease epoch and the parent's current lease row. An attempt does not refresh the writer's epoch. |
| `child`, `task` | Separate durable receipts. Each records the writer's epoch and the parent's lease when the write was admitted; the write commits before any later takeover. A missing receipt has writer epoch zero. |
| `oldCreate`, `oldDeliver` | The old driver's two task writes, whether it is still current or has been replaced. |
| `recover` | The new driver can deliver to a recorded child; it cannot create one. A successful delivery is not replaced by a retry. |

`FencedTaskWrites` checks the committed receipts: each was admitted under the live parent epoch, and a task receipt implies a child exists. `staleCreateTest` and `staleDeliveryTest` reach the old driver's attempts after takeover and check the property. `staleCreateLeavesNoChildTest` checks that a stale create leaves no child, and `recoveryAfterTakeoverTest` checks delivery of a missing task. `deliveredTaskNotReplacedTest` checks that a retry in epoch 2 preserves a receipt from epoch 1. `expiredCreateTest` checks lease expiry before takeover.

The `stale-task-writer` patch removes the epoch comparison from both write actions without changing the property. The two fault-listed tests then commit stale receipts and fail on the property. The manifest's continuous-integration leg checks the scripted runs and the fault, and proves the state invariant with Apalache. The model checks epoch admission and recovery; the PostgreSQL tests check that the lease-row lock makes the admission and the write one transaction.
