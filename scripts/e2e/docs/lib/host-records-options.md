# lib/host-records-options.ts

The CLI selection contract shared by the [relay driver](../host-records-relay.md) and [pod driver](../host-records-pod-kind.md).
It exports `Selection`, `Schedule`, host and placement types, the Claude schedule table, and the async `select` and `selectedSchedules` functions.

`select(args, placement)` accepts paired option names and values.
It refuses unknown or repeated options, missing values and selections with no applicable schedules.
Local hosts are `pi`, `claude` and `codex`; pod hosts are `pi` and `claude`.
An omitted host selects every applicable host, and an omitted case selects `all`.
`startup/keeper-message` applies only to local Claude and `startup/waiting-mail` only to local Oh My Pi; both are also in local `all` selections.
The dedicated `host-records-startup.sh` entrypoint fixes the case and placement.
`--evidence-dir` is required and resolved to an absolute path; the driver enforces directory isolation before execution.

`selectedSchedules(selection)` dynamically loads the Pi and Codex tables alongside the Claude table, filters by placement, host, case and schedule, and orders receipt measurements last.
A selected schedule whose row says `base` starts its session on the base release.
Locally it requires `--base` with an exact 40-character lowercase hexadecimal commit.
In a pod it requires `--base-image` with an immutable SHA-256 image digest, and so does a selected rollback.
`--claude-version` applies to local Claude only, and needs a [locked package](host-records-claude-version.md) of that version.
A row that says `claude` needs that version or a newer one: a whole case leaves it out on an older one, and naming it alone is refused.
An invalid selection or prerequisite is a `Refusal` of [host-records-runtime.ts](host-records-runtime.md), which the entrypoint maps to exit 2, so that it reads as no failed proof.
