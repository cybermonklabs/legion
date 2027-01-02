# Agent session liveness

`liveness.qnt` is a temporal instance of the shared [agent session protocol](../agentsession/protocol.qnt). TLC checks `TurnEventuallyEnds` on it, under `//tests/models:formal_model_agentsession_liveness`. The [agent session model](../agentsession/README.md#turn-liveness) documents the fairness assumptions, bounds, and commands.
