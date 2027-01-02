main: 2
target 11.2: TestArchitectCleanupRetriesPastCachedStopRefusals has no row in this check's map; chose //packages/daemon/internal/runtime/sandbox:sandbox_test
OPEN 10: T6 stays green with (a) below() sparing the run's commands and (b) endScopeLocked returning nil while a command is held; the stop's group kill or a later end still ends the command's writer; no other test tried
