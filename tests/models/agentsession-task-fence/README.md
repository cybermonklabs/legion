# Agent-session task fence

A parent driver starts at lease epoch 1 and keeps that epoch when it pauses. Its lease can expire and a replacement can take epoch 2. The old driver can still attempt child creation and task delivery after that takeover. These are separate actions because either write can be in flight when the lease changes.

| Model | Harness |
| --- | --- |
| `oldEpoch`, `parent` | The old driver's lease epoch and the parent's current lease row. An attempt does not refresh the writer's epoch. |
| `child`, `task` | Separate durable receipts. Each records the writer's epoch and the parent's lease at commit. A missing receipt has writer epoch zero. |
| `oldCreate`, `oldDeliver` | The old driver's two task writes, whether it is still current or has been replaced. |
| `recover` | The new driver can deliver to a recorded child; it cannot create one. A successful delivery is not replaced by a retry. |

`FencedTaskWrites` checks the committed receipts: each comes from the live parent epoch, and a task receipt implies a child exists. `staleCreateTest` and `staleDeliveryTest` reach the old driver's attempts after takeover and require the corresponding receipt to stay absent. The delivery scenario also checks recovery and a retry. `expiredCreateTest` checks lease expiry before takeover.

The `stale-task-writer` patch removes the epoch comparison from both write actions without changing the property. The two takeover tests then commit stale receipts and fail. The manifest's continuous-integration leg checks the scripted runs and the fault, and proves the state invariant with Apalache. The model checks epoch admission and recovery; the PostgreSQL tests check that the lease-row lock makes the admission and the write one transaction.
