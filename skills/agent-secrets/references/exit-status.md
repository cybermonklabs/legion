# What the exit status means

The grant line is `agent-secrets: <names> from <source>` on standard error. `<source>` names the broker and store.
After that line, read the exit status as the command's own.
If `agent-secrets: exec <command>: …` follows the grant line, the client could not start the command and exits 1.

Without the grant line, read the status as the client's:

| Status | Meaning |
|---|---|
| 1 | The message names a refusal or failure. See [Status 1](#status-1) for named cases. |
| 2 | Usage error: no `AGENT_SECRETS_URL`, missing `--`, refused `--target`, a removed GitHub flag (the message names its replacement), or a broker too old to confirm `--target`. Nothing ran. |
| 75 | `--wait` ran out before a decision on this request or on an already pending request for one of its names that the command waits on. Nothing ran. The message gives the command that reads the decision. |
| 77 | The broker denied the request. The message gives the reason if the broker recorded one. See [Status 77](#status-77) for when to ask again. |

## Status 1

| Message | Meaning and action |
|---|---|
| `UNKNOWN_SECRET` | Final. Do not ask again or try a name of your own. |
| `PENDING_VALUE` | The owner is storing the value now. Ask again in a few minutes. |
| `REQUEST_PENDING` | A pending request from this session overlaps a secret in this request. The message shows the pending request's session and reason. `agent-secrets request` stops. The use form waits for that request to end before asking for its own grant. |
| `PENDING_REQUEST_LIMIT` | This enrollment already has 16 pending requests for one requested secret across its sessions. The command does not wait on any of them. Use `agent-secrets self` to see them. Ask again after one is decided. |

## Status 77

| Message | Action |
|---|---|
| `ask again with --reason` | Ask again with `--reason`. |
| `requester-group-unread` | Ask again later. |
| Any other denial | Final. Ask for none of the request's secrets again, and try no name of your own. |
