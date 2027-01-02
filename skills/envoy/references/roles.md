# How a role claim lives

## Recover a claim

- **Resume from the shell.** A claim names the session and the process that made it.
  `omp --resume` attempts to reclaim the role its transcript records, even after the reaper removes the old session's row.
- **Switch transcripts.** In Oh My Pi, `/fork`, `/branch`, `/handoff` and other switches that carry the transcript attempt to move the role to the new ID.
  Its `/new` and `/resume` load an unrelated transcript and carry no role.
  In Claude Code, each change of session in a terminal, including `/clear` and `/resume`, attempts to move the role to the new ID.
- **Read the holder state.** A holder past the live window is `unresponsive`. That alone does not release its role or prevent a soft claim under the rules below.
  For claim-release rules, see **Whether a session is live** in `skill://envoy`.
- **Automatic reclaim.** The listener grants a soft claim only in these cases:
  - The role is unheld, or its holder is not `live` and no liveness renewal reserves its claim.
    `envoy_role_get` reports a reservation and its expiry.
  - The holder is the session this one continues, such as a fork's parent. Their client instance IDs name the same process, or either session has no client instance ID.
  - The role is held under this session's own ID, by the same process or by one that has neither registered nor renewed its liveness within the live window.

  Any other holder that is `live` or reserved keeps the role.
  The listener refuses the claim and names the holder. The resumed session holds no role.
  If another session holds it, Oh My Pi logs a warning, and Claude Code and Codex tell the agent.
- **After a soft-claim refusal.** The session keeps running and stays registered without the role.
  It claims again at each heartbeat if another process holds the role under this session's ID, and not if another agent's session holds it.
  Once the holder is no longer live, the Oh My Pi plugin tries to reclaim at the next session event, such as a switch or branch. The Claude Code and Codex plugins try again only on an explicit `envoy_role_set` claim.
- **Explicit claim.** `envoy_role_set` is last-claim-wins. Running it again for a role this session holds is harmless.
- **Change of role.** A session holds one role: once it has claimed another, it gives the older one back.
  A role that Legion gave stays: `envoy_role_set` then refuses any other role.

## Read a holder from a shell

Without Envoy tools, use this Bash command if the shell has `ENVOY_URL` and `ENVOY_TOKEN_FILE` set.
The `<(...)` keeps the token out of `curl`'s arguments.

```sh
curl -sS -H @<(printf 'Authorization: Bearer %s' "$(< "$ENVOY_TOKEN_FILE")") "$ENVOY_URL/v1/roles/<role>" | jq -c '{holder, holder_state, reason, error}'
```

A Legion pod's shell has that file only if its daemon gives its pods the listener's bearer token.
Without the file, the listener refuses the shell request. Use `envoy_role_get` in a session with Envoy tools.
