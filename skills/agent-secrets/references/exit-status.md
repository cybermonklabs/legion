# What the exit status means

After a grant the client writes `agent-secrets: <names> from <source>` to stderr, and the status is then the command's own, unless a line `agent-secrets: exec <command>: …` follows it: then the status is 1. Without the grant line the status is the client's:

- **1**: a refusal or a failure that the message names.
  `UNKNOWN_SECRET` is final: do not ask again, and do not try a name of your own.
  `PENDING_VALUE` means its owner is storing the value now: ask again in a few minutes.
  `REQUEST_PENDING` names a waiting request for the same name, whatever its target, the session that made it and its reason. `agent-secrets request` stops on it; the use form waits on the request it names.
  Ask again once the request is decided. Cancel it only when the message says it belongs to this session. The broker refuses another session's cancel with `NOT_THIS_SESSION` and leaves the request pending.
- **2**: a usage error: no `AGENT_SECRETS_URL`, no `--`, a `--target` refused, or a removed GitHub flag (it names its replacement); or a broker too old to confirm `--target`. Nothing ran.
- **75**: the request, or the request already pending for one of its names that the command waits on, is still undecided when `--wait` runs out, and nothing ran. The message gives the command that reads it.
- **77**: the request was denied; the message gives the broker's reason when it recorded one. Final: ask for none of it again, and try no name of your own. The exceptions: on a message that says `ask again with --reason`, ask again with `--reason`; on `requester-group-unread`, ask again later.
