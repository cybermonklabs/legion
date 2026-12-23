# Envoy in a Legion pane

Read this in a Legion pane before you touch a role claim or publish to a role, or when a Legion role message fails.

## Claims

- **Let the plugin claim the role.** It uses a daemon-minted token at the first turn or at a bound (30 seconds by default), whichever comes first (`packages/pi-shared/src/legion-claim-core.ts` in cybermonklabs/legion).
  Do not call `envoy_role_set` or subscribe to your role topic yourself.
- **Token inputs.** The `roleToken` helper of `@legion/contracts` in cybermonklabs/legion builds the token from the project token, the issue key and the role.
  Do not build it from an issue number or title.
- **Keep the claim lifecycle with Legion.** Last claim wins. The claim survives parking and worker re-creation, and stays through the issue's linger after close (`linger_hours`).

## Publish results

Leave `no_holder`, `holder_lapsed` and `delivery_failed` to the daemon: they are its liveness signals.
The daemon revives or recreates the worker and delivers again.
Use that route rather than adding a second subscriber, retrying by hand or forwarding these payloads to an architect.

| Signal | Meaning |
| --- | --- |
| `no_holder` | No session holds the claim. A Legion role whose agent process exits is `gone` at once; its successor takes the role without waiting out the live window. |
| `holder_lapsed` | The holder has not registered within the live window. It keeps the role (`claim_released: false`) and nothing replaces it. The daemon holds its notice and publishes it again. Your publish is kept: `202` with `kept_reason: holder_lapsed` and `kept_until`. |
| `delivery_failed` | The stream stored no forward for the holder. The claim stays in place. |

- **Released role.** A message to a released Legion role is kept for one hour and wakes the role.
  The woken session receives an Envoy card with `kept_at`; it can arrive before the daemon's task.
- **Refused send.** A `404` on a role send also raises an exception on `notifications.envoy.exceptions.notifications.role.<role>`, naming `unclaimed` or `holder_lapsed`.
  No consumer acts on the exception. The daemon decides by itself whether to resend its own refused message; leave that decision to the daemon rather than resending by hand because of the exception.
