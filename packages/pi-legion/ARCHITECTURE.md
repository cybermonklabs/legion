# Pi Legion architecture

`@sjawhar/pi-legion` is the Oh My Pi plugin a Legion pane loads beside `@sjawhar/pi-envoy`;
outside a Legion pane or the operator's controller its entry gives the session only Legion's own skills.
`AGENTS.md` says how to work in it, and `README.md` describes the install and the release.

## Components

- `extensions/legion.ts`: the entry, whose Oh My Pi hooks drive the shared phase machine.

- `src/`: the entry's lifecycle modules, among them the claim (`claim-session.ts`), the controller's claim (`controller-session.ts`) and the turn outcomes it reports to the daemon (`turn-outcome.ts`).

- `agents/`: the canonical task agents Legion's prompts dispatch, shared by ordinary installs and daemon launches.

## Dependencies

- The daemon client, the claim boot, the `legion` tool's phase ops and the phase reminder live in `@legion/pi-shared` (`packages/pi-shared/ARCHITECTURE.md`), shared with claude-envoy.

- The published tarball ships `dist/legion.js`, which inlines every package it imports but the Oh My Pi host packages: `@legion/pi-shared`, `@legion/contracts` and `@legion/envoy-client` are inlined (`README.md`, "Published package").
  The pinned community skill packages, `superpowers` and `compound-engineering`, ship whole under `node_modules/` (`bundledDependencies` in `package.json`).

- Every tool schema field is built through the injected `pi.zod` (`toolSchema` in `src/tools.ts`):
  Oh My Pi's converter reads internals only its own Zod produces, and one field from another Zod fails the whole extension load.

## Interfaces

- The Envoy messaging and Dispatch tools a session uses are pi-envoy's, and this plugin reaches them only through the interface pi-envoy publishes (`packages/pi-shared/src/interface.ts`).
  In a Legion session the entry refuses to run when no pi-envoy is loaded, when the loaded one speaks another interface version, or when the pre-split package is still installed beside it (`envoyPluginRefusal` in `extensions/legion.ts`).

- Both plugins release from one commit, with one version, and the daemon's boot gate (`packages/daemon/internal/daemon/bootgate.go`) refuses a pair whose interface versions differ.

- Every Legion session gets its row from `packages/pi-shared/src/role-skills.json`, with no profile selection.
  A selected skill that pi-shared's model-invocation policy names (`modelInvoked`) is a private directory of the row's collection, whose `SKILL.md` drops the release's `disable-model-invocation` line and whose other entries link to the release's (`src/role-skills.ts`), so Oh My Pi lists it to the role.
  The controller also gets its default repository's skills through registration because it works no checkout.
  `src/repository-skills.ts` writes those files, including references, into a private directory.
  `resources_discover` returns that directory beside the role's row.
  Both controller launch forms enable the inbound filter and notice read-back.

- Legion's role prompts name the task agents of `agents/` and the Legion skills; `skills/AGENTS.md`, "Links and names", says how a prompt names them, which the daemon's boot gate checks.

- The `legion` tool is a role's only agent-facing route to the daemon, including the controller's grant-bearing actions.
  The entry answers only for a claimed role session or the claimed controller; task subagents hold neither and cannot use the tool (`extensions/legion.ts`).

- Claim capability permits ordinary turn, reminder and watchdog handling before ready returns.
  Only a returned `kind: "ready"` boot installs the resume reminder, capability/activity intervals, lease-marked contact schedule and active Legion tool.
  Startup-handler expiry does not cancel boot; an exit-only Oh My Pi postmortem callback cancels the claim and stops its contact schedule at actual host shutdown, including RPC SIGTERM without `session_shutdown`.
  Controller health, registration and supervised ready each wait in startup mode, and only supervised ready starts the controller's contact schedule.
  The operator controller retains its registration authority without supervised-ready state or lease reporting.

- Retried writes use the actual Oh My Pi tool-call id and the same attempt signal for grant and write.
  Handoff report work receives cancellation without counting as daemon-wait time.
  Turn outcomes, escalation and detached stopped-watch reports keep a finite one-hour daemon-wait budget.

- The daemon-launched controller's role owns its configured Slack-channel interests, so they follow its claim across relaunches rather than depend on an `envoy_subscribe` call (`src/controller-session.ts`, `src/slack-channels.ts`).

## Component notes

- `.dispatch/architecture/pi-legion.md` at the repository root: the Oh My Pi Legion plugin.

- `.dispatch/architecture/skills.md` at the repository root: the skill catalogs and their distribution.
