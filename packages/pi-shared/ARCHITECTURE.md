# Pi Shared architecture

`@legion/pi-shared` is a private workspace package, never published, that both Oh My Pi plugins compile in: `@sjawhar/pi-envoy` and `@sjawhar/pi-legion`.
claude-envoy's bundles inline it too.
`AGENTS.md` says how to work in it.

## Components

- `src/interface.ts`: the in-process interface between the two plugins.

- The Legion modules that pi-legion and claude-envoy's MCP server both run:
  the daemon client, the claim boot, the `legion` tool's phase ops and the phase reminder.

- `src/role-skills.json` is the only role skill catalog: each role's skills, and the Legion skills pi-legion ships.
  `src/role-skills.ts` reads it, and holds the one model-invocation policy (`MODEL_INVOKED`): the community skills whose release keeps them for a person's command, whose `disable-model-invocation` line pi-legion's collections and claude-envoy's build both drop from a row's copy.

- `src/accept-user-turn.ts`: the one way a person's message from Dispatch becomes the user's own turn, which every host runs.

- `src/agent-stream.ts`: the session's side of Dispatch's live view of an agent.

- `test/`: the harness for each plugin's real Oh My Pi tests, the mock host's agent registry, and the skills guard.

- `src/daemon-client.ts` owns the plugin's reader of the daemon's answers.
  It reads every response through `@legion/contracts/legion-api` schemas; the Go daemon owns the answer shape.

- `src/legion-claim-core.ts` registers the session with the daemon and claims the Envoy role using the daemon-minted token.
  `src/claim-first-turn-bound.ts` bounds that deferred claim: the session's first turn or 30 seconds by default, whichever comes first.

- `src/wake-context.ts` consumes the daemon's durable context inbox through `POST /legion/v1/claims/context`.
  The claim boot starts it after recording the capability, without waiting for a read or a journal write before `claims/ready`.
  Hosts provide `saveWakeContext` and the claim's stop signal.
  Each save must journal the stable context ID idempotently and resolve only after the durable write succeeds.
  The consumer acknowledges only saved IDs, retries failed reads, writes and acknowledgements, and aborts its request or five-second wait when the claim stops.
  An older daemon that does not serve the route stops the consumer without an active prompt fallback.
  Hosts restore the journal into later model requests without starting or steering a turn.
  Hosts without the callback leave context unsaved in the daemon until a plugin refresh or deployment supplies support.

- `src/jj-attribution.ts` adds the session and role commit trailers through the pane's jj overlay, with the deployment's `Dispatch:` trailer where configured; roles do not write those trailers themselves.

## Dependency rules

- Code both plugins need goes here.
  Neither plugin's shipped code imports the other's (`test/cross-imports.ts` is the check).

- The Legion modules here read no host type, so each harness stays a thin adapter over them.

## The interface between the plugins

- Each plugin bundles its own copy of `src/interface.ts`, so nothing in it is shared by import: the one object lives on `globalThis` under a `Symbol.for` key that both copies compute.

- pi-envoy publishes into it from its factory (`publishEnvoyPluginInterface`); pi-legion reads it at `session_start` (`readEnvoyPluginInterface`) and refuses to run when it is absent or at another version.

- `ENVOY_PLUGIN_INTERFACE_VERSION` says which shape a copy expects, and the daemon's boot gate (`packages/daemon/internal/daemon/bootgate.go`) refuses a pair of plugins whose versions differ.

- Store only process-wide state on the interface, never a function bound to one extension instance:
  Oh My Pi re-binds every extension factory for each in-process `task` subagent.

## Component notes

- `.dispatch/architecture/pi-shared.md` at the repository root: the Oh My Pi plugin interface and the modules both entries inline.

- `.dispatch/architecture/dispatch-agent-conversations.md`: the live view of an agent, whose session side is `src/agent-stream.ts`.
