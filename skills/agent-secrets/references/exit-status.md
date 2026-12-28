# What the exit status means

The grant line is `agent-secrets: <names> from <source>` on standard error.
After that line, read the exit status as the command's own.
If `agent-secrets: exec <command>: …` follows the grant line, the client could not start the command and exits 1.

## Status 1

| Message | Meaning and action |
|---|---|
| `UNKNOWN_SECRET` | Final. Do not ask again or try a name of your own. |
| `PENDING_VALUE` | The owner is storing the value now. Ask again in a few minutes. |
| `REQUEST_PENDING` | A pending request from this session overlaps a secret in this request. `agent-secrets request` stops. The use form waits for that request to end before asking for its own grant. |
| `PENDING_REQUEST_LIMIT` | This enrollment already has 16 pending requests for one requested secret across its sessions. The command does not wait on any of them. Use `agent-secrets self` to see them. Ask again after one is decided. |

## Status 77

| Message | Action |
|---|---|
| `ask again with --reason` | Ask again with `--reason`. |
| `requester-group-unread` | Ask again later. |
| Any other denial | Final. Ask for none of the request's secrets again, and try no name of your own. |
