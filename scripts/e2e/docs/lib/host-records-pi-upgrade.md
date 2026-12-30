# lib/host-records-pi-upgrade.ts

Oh My Pi takeover and rollback schedules for the [relay proof](../host-records-relay.md) and [pod proof](../host-records-pod-kind.md).
Each exported runner takes `PiScenarios` and an evidence directory.

`legacyTakeover` requires the exact packed base plugin.
The base really handles cards, person messages and commands, follows topics and writes its journal entries before the candidate resumes it.
Separate cases truncate a stopped journal after the base's pending command receipt, remove delivered-list entries while keeping the real card, and add a listed key without a line.
The candidate must retain shown messages and owed posts, report unknown command results without rerunning commands, and stop adding the base entry types.
A person's Retry of a message that the base showed stays hidden, and Dispatch must hold the reason as the error of that attempt.
A Retry in the other mode stays hidden too, and the person is [told exactly once](host-records-retry-in-the-other-mode.md).
A Retry of a message that the candidate showed must get no such reason.
A forged-before-upgrade case reuses predicted scratch Dispatch IDs as session mail and requires the later genuine event to show.

`returned` gives an Oh My Pi session to the shared [return schedule](host-records-return.md), with the packed base plugin.

`commandCut` gives an Oh My Pi session and a `!` command to the shared [cut command](host-records-cut-command.md), and also requires the packed base plugin.

`newOldNew` requires an immutable base image and pod placement.
It runs candidate, base and candidate against the same isolated SQL session, with new pods and disposable disks between starts.
Messages and follows from both builds must remain, an interrupted base command must not run again, and record-only follows must survive deletion of the listener's fixture interest row.
Raw journals, rows, command counts and captures are the evidence; the stopped-journal mutations are explicit fixture inputs.
