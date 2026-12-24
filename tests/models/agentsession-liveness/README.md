# Agent session liveness

The registered TLC check uses `turn.qnt`, which models turn progress without log and replay bookkeeping. `liveness.qnt` separately checks `TurnEventuallyEnds` on an instance of the shared safety protocol. The [agent session model](../agentsession/README.md#turn-liveness) documents the fairness assumptions, bounds, and commands.
