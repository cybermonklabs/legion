# Wait for a request or reuse a grant

## Read a decision without blocking

If your session must not block, pass `--wait 0s`.
Read the decision later with the form listed in `agent-secrets --help`.

## Rerun a command in the same session

Rerun the same command in the same session to reuse its live grant or join its pending request for the same names, `--ttl` and `--target`.
If you omit `--ttl`, a live grant that covers the default lifetime also serves.
A live grant takes priority over pending requests.

If the same session has a pending request for an overlapping name but a different set of names, lifetime or target, the command waits for that request's decision before it makes its own request.
