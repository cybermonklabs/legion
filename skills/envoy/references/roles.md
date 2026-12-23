# How a role claim lives

Read this before publishing to a role without a known live holder, or when a publish is kept or fails.
Read it when a role you held is gone after a resume, fork or restart, when `envoy_role_set` is refused, or when you need a shell lookup without Envoy tools.

## Recover a claim

- **Resume from the shell.** A claim belongs to the session, not the process.
  `omp --resume` claims the role its transcript records, even after the reaper removes the old session's row.
- **Switch transcripts.** `/fork`, `/branch`, `/handoff` and other switches that carry the transcript move the previous session's role to the new ID.
  `/new` and `/resume` load an unrelated transcript and carry no role.
- **Read the holder state.** A holder past the live window reads `unresponsive` and keeps its role.
  It is not dead: leave the session in place and take nothing from it.
  For claim-release rules, see **Whether a session is live** in `skill://envoy`.
- **Automatic reclaim.** The listener grants a soft claim only in these cases:
  - The role is unheld or its holder is not `live`.
  - The holder is the session this one continues (a fork's parent), and either no other client instance runs it live or one of the two has no client instance ID.

  Any other `live` holder keeps the role.
  The listener refuses the claim and names the holder. The resumed session logs a warning and holds no role.
- **After refusal.** The session keeps running and stays registered without the role. It does not claim again at each heartbeat.
  Once the holder is no longer live, the Oh My Pi plugin claims at its next session event; the Claude Code channel claims at an explicit claim.
  Read `envoy_role_get` for the current holder.
- **Explicit claim.** Only `envoy_role_set` is last-claim-wins. Running it again for a role this session holds is harmless.
  If another plugin holds subscriptions that depend on your current role, `envoy_role_set` refuses a move to another role and names those subscriptions.

## Read a role publish result

If no live session holds the role, Envoy keeps the message for one hour (`kept_until`) and hands it to the next session that holds the role live.
A kept answer does not release the claim: an `unresponsive` holder keeps its role.

## Read a holder from a shell

When no Envoy tools are available, use this Bash command where `ENVOY_TOKEN_FILE` is set.
The `<(...)` keeps the token out of `curl`'s arguments.

```sh
curl -sS -H @<(printf 'Authorization: Bearer %s' "$(< "$ENVOY_TOKEN_FILE")") "$ENVOY_URL/v1/roles/<role>" | jq -c '{holder, holder_state, reason, error}'
```

A Legion pod's shell has that file only where its daemon hands its pods the listener's bearer.
Without the file, the listener refuses the call; use `envoy_role_get`.
