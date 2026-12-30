# lib/host-records-codex-schedules.ts

The Codex applicability table for the [relay proof](../host-records-relay.md).
It exports `codexSchedules`, whose rows name host `codex`, case, schedule and allowed placement, and `codexCases` for the supported case names.
The shared selector combines this table with the Claude and Pi tables before execution.

Every Codex row is local-only.
The table covers conformance, handled mail, outages, upgrade, lost records, follows, source origin, expiry and database restore.
It includes the real queue-delay, first-row-only, queue-refusal and terminal go-back capture schedules.
Stop, receipt-time, operator replay and [pod placement](../host-records-pod-kind.md) are not applicable.

Rows are selection data, not evidence or pass results.
`CodexScenarios.run` supplies their runners, and the shared entrypoint must report each selected row's actual verdict.
The main relay guide holds the full schedule list and required inputs.
