# Envoy in a Legion pane

Read this in a Legion pane before you touch a role claim or publish to a role, or when a Legion role message fails.

## Claims

- **Let the plugin claim the role.** The plugin uses a daemon-minted token.
  After the daemon confirms readiness, the plugin claims once the first turn has started or the timer expires, whichever comes first.
  The timer starts at that confirmation and defaults to 30 seconds (`packages/pi-shared/src/legion-claim-core.ts` in cybermonklabs/legion).
  Do not call `envoy_role_set` or subscribe to your role topic yourself.
- **Token inputs.** The `roleToken` helper of `@legion/contracts` in cybermonklabs/legion builds the token from the project token, the issue key and the role.
  Do not build it from an issue number or title.
- **Keep the claim lifecycle with Legion.** For these plugin claims, the last claim wins.
  Legion keeps the role assigned across parking and worker re-creation and through the issue's linger after close (`linger_hours`).

## Publish results

Leave `no_holder`, `holder_lapsed` and `delivery_failed` to the daemon: they are its liveness signals.
The daemon revives or recreates the worker. It retries its own notices. Envoy delivers messages it kept.
Use that route rather than adding a second subscriber, retrying by hand or forwarding these payloads to an architect.

| Signal | Meaning |
| --- | --- |
| `no_holder` | No session holds the claim. When a Legion agent process exits, Envoy sees that session as `gone` at once. Its successor can claim the role without waiting out the live window. |
| `holder_lapsed` | The holder has not registered within the live window. The publish leaves the claim in place (`claim_released: false`). The daemon keeps its notice and publishes it again. If Envoy keeps your publish, it returns `202` with `kept_reason: holder_lapsed` and `kept_until`. |
| `delivery_failed` | The stream stored no forward for the holder. The claim stays in place. |

- **Released role.** A message to a released Legion role is kept for one hour and wakes the role.
  The woken session's Envoy card shows when Envoy stored the message (`kept_at`). The card can arrive before the daemon's task message.
- **Refused send.** A `404` means Envoy kept no copy. It raises an exception on `notifications.envoy.exceptions.notifications.role.<role>`, naming `unclaimed` or `holder_lapsed`.
  No consumer acts on the exception. The daemon decides by itself whether to resend its own refused message; leave that decision to the daemon rather than resending by hand because of the exception.
