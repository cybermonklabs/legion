# Stop tree model

`agentstop.qnt` models the atomic stop-tree and hold operations for a root `P`, children `C1` and `C2`, and grandchild `G`. A child can become idle and a later wake can make it active again. A wake reads its ancestors' stopping origins and inserts its holds in one transition. A stop captures the active tree and creates its requests and holds together. An origin's last completion releases its holds together.

Two root requests, `P1` and `P2`, and one person's request of `C1` may overlap. `delegated` records which outstanding child request an ancestor's stop reused. A child's completion acknowledges each request that reused that child request. A completion waits for the direct children of every request reusing it, including children reached by a later stop. `treeAtRequest` independently records the tree at each request, so omitting a descendant from the stop operation can be observed.

The six safety observations are `RootCompletesAfterTree`, `NoNewWorkWhileHeld`, `NoChildAfterRequest`, `AckNamesItsRequest`, `NoCompleteBeforeRecord`, and `NoHoldWithoutStop`. The three witnesses are `treeStoppedThenContinued`, `secondStopKeptTheHold`, and `idleRootWaitedForChild`. The driver may crash and resume while a session has work. These observations concern the tree protocol; the separate `agentsession` model covers a session's calls and process evidence.

`observeHolds` records an observation that does not affect admission in the model. The `hold-after-release` control makes the later wake use that stale observation, splitting the read and write that must be atomic.

The controls are `ack-before-complete`, `complete-unasked`, `create-child-while-stopping`, `tree-skips-a-descendant`, `release-by-request`, and `hold-after-release`; each changes one stop-tree decision and is checked against its corresponding safety observation.
