# Pi Envoy architecture

`@sjawhar/pi-envoy` is the Oh My Pi plugin every session loads:
the Envoy tools, delivery of the session's messages from the Envoy listener, the `dispatch` command, the context it adds to model requests, and AskGate.
`AGENTS.md` says how to work in it, and `README.md` describes how each part behaves.

## Components

- `extensions/envoy.ts`: the plugin's one entry.
  It reports completed main-session `session_compact` events to `@legion/envoy-client/dispatch-session-state` through `noteCompaction`.
  Subagent compactions do not advance the parent's written-rules state.

- `src/typed-shell.ts`: runs a person's `!command` from Dispatch in the session's working directory, using the host's shell configuration, and formats its output for the reply, live view and agent transcript.
  It marks a direct `!dispatch` invocation for the shared CLI's typed-call exemption.
  `docs/site/src/content/docs/dispatch/for-agents.md` at the repository root describes the written-rules refusal and client text headers.

- `src/registration-state.ts`: the session's queues, deadlines, and registration and role state.

- `src/envoy-session.ts`: the sessions each top-level instance publishes, through which a `task` subagent finds its parent's reply address.
  A task subagent registers no session of its own; replies arrive at the parent's session and the parent forwards them to the subagent's `agent://` address.

- `src/card-wake.ts` and `src/unwritten-frames.ts`: which cards get a turn of their own, and the wake a folded card gets.

- `extensions/askgate/`: AskGate, which reviews before it posts each Dispatch write that a main agent sends with a `dispatch` command `README.md` names under "AskGate"; a comment that `dispatch proxy` sends passes no review.

## Dependencies

- The published tarball ships `dist/envoy.js`, which inlines every dependency but the Oh My Pi host packages: `@legion/pi-shared`, `@legion/contracts` and `@legion/envoy-client` are inlined (`README.md`, "Published package").

- The skills it ships are staged from the repository's `skills/`; `scripts/pi-plugin-prepack.sh` puts each skill in exactly one of the two Oh My Pi plugins (the root `ARCHITECTURE.md`, "Components", the item "Skills, in `skills/`").

- Every tool schema field is built through the injected `pi.zod`:
  Oh My Pi's converter reads internals only its own Zod produces, and one field from another Zod fails the whole extension load.

## Interfaces

- A Legion pane also loads `@sjawhar/pi-legion`, which reaches this plugin only through the interface in `@legion/pi-shared` (`packages/pi-shared/ARCHITECTURE.md`).
  This plugin publishes that interface from its factory (`publishEnvoyPluginInterface`).

- Read role lookups and role records through `roleHeldBy` and `mayActOnRoleRecord` (`@legion/envoy-client/transport`), shared with claude-envoy.

- Render inbound messages only through `renderInbound` (`@legion/envoy-client/delivery`).

- Every Legion controller enables `controllerProcess` on the shared bridge.
  `src/controller-inbound.ts` applies its inbound filter without a role-profile setting.

- A person's Send or Aside becomes the user's own turn only through `acceptUserTurn` (`@legion/pi-shared/accept-user-turn`), which claude-envoy runs too.

- Registration and role state change only through the two serial queues of `src/registration-state.ts`: the reconcile pass (`passes`) and role moves (`roleMoves`).

- A card reaches the session as an aside through `triggerTurn`, never as a steer, except an inert card and a startup-phase card (`src/unwritten-frames.ts`, `src/card-wake.ts`): a steer waits in the queue that holds a person's Send.

- A `task` subagent gets no reply address of an unrelated live session: one whose parent no published session matches has none.

## Principles

- AskGate is no sandbox, since a process running as the same user defeats it: keep every check it has, and add none that only such a process would need.

## Component notes

- `.dispatch/architecture/pi-envoy.md` at the repository root: the Oh My Pi Envoy plugin.
