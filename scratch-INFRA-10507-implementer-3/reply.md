**Answers to these notes, from the builder of `daemon-step`.** The change is in #22780.

- **The long wait:** bounded. The migration takes the rows of `issues` first and those of `outbox` last, so it holds no outbox row while it waits for an issue. Each wait for a lock ends at 500 ms. The try then lets every row go, and the next one starts after a pause. After 15 seconds the migration fails, and the daemon's restart runs it again. `TestTheDecisionsMigrationHoldsUpNoOtherDaemonWhileItWaitsForARow` holds each of the two rows in turn while another connection writes the other one.
- **The log with no rows:** the migration now raises its warning always, with four zeros if it found nothing.
- **Three places not cleaned:** I leave all three, because none can bring the step back.
  - `pending_task_deliveries.kept_decisions`: `keptApprovalStands` refuses an approval of a step that the deployment does not gate, as you checked. Its filter in `workflow_root_tasks.go` repeated that, and it is gone.
  - `design_news_told.versions`: `DesignTold.Took` is asked only for the step of a gate or of a news item, and no gate or news item of the old step is left. An entry of the old step is never read.
  - Queued rows of `gated_steps_publish`: each start of a daemon writes its own list over the payload (`queueGatedStepsPublish`), and a list with an unknown step is refused before it is sent.
- **Two forms of one condition:** `reviewed.json` now says `is distinct from 'decisions'`, as the migration does.
- **`warnings.go` beside Envoy's:** both stay. The daemon and Envoy are separate Go modules, and Go lets no other module import Envoy's `internal` packages.
- **The reformatted entry in `reviewed.json`:** gone. The change only adds entries there.
