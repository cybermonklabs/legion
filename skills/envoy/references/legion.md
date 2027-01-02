# Envoy in a Legion pane

## Claims

- **Let the plugin claim the role.** The plugin uses a daemon-minted token.
  After the daemon confirms readiness, the plugin claims once the first turn has started or the timer expires, whichever comes first.
  The timer starts at that confirmation and defaults to 30 seconds (`packages/pi-shared/src/legion-claim-core.ts` in cybermonklabs/legion).
  Do not call `envoy_role_set` or subscribe to your role topic yourself.
- **Token inputs.** The `roleToken` helper of `@legion/contracts` in cybermonklabs/legion builds the token from the project token, the issue key and the role.
  Do not build it from an issue number or title.
- **Keep the claim lifecycle with Legion.** In Oh My Pi, the last claim wins. In Claude Code and Codex, Envoy refuses the claim while another live session holds the role.
  Legion keeps the role assigned across parking and worker re-creation and through the issue's linger after close (`linger_hours`).

## Publish results

Unless it answers with an error, Envoy stores your publish to a role, whether or not a session holds the role now. Do not repeat a stored message, and do not add a second subscriber for it.

| Result | Meaning |
| --- | --- |
| `published …` with a holder, or with nothing more | The message is stored. A named holder is running and gets it. |
| `Envoy kept it for the role` | No live session holds the role. The message waits up to 72 hours for the holder to return or for the next one. Envoy wakes the role, except where Legion suspended its holder. |
| An error | Read its text: it says whether the message may be stored. |

- **Message that ends unread.** Envoy sends your session a notice that names it. Send it again only if it still matters.
- **The daemon's own notices.** Envoy keeps a daemon's notice only for a holder that is running or that Legion suspended, and refuses it otherwise.
  The daemon decides by itself when to send a refused notice again and when to start the agent.
- **A woken agent.** The role message can arrive before the daemon's task message. Its `at` says when Envoy took it.
