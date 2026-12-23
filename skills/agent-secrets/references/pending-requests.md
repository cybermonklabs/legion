# Wait for a request or reuse a grant

## Read a decision without blocking

If the run exits 75 without the grant line, nothing ran. Use the command in the message to read the pending request's status.
`agent-secrets --help` lists that form.

## Rerun a command in the same session

To reuse a live grant or join a pending request, run the command in the same session.
The broker matches the names, `--ttl` and `--target`, not the command or reason.
If you omit `--ttl`, a live grant can also serve if its remaining lifetime covers the default.
A matching live grant takes priority over a matching pending request.

If a pending request in this session shares a name but differs in names, lifetime or target, the command waits for it to end.
If that request ends within `--wait`, the command asks for its own grant. A denial, expiry or cancellation also ends the earlier request.
If `--wait` runs out first, the client exits 75. It makes no new request and does not run `<command>`.
