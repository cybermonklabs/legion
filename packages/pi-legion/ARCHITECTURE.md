# Pi Legion architecture

`@sjawhar/pi-legion` is the Oh My Pi plugin a Legion pane loads beside `@sjawhar/pi-envoy`;
outside a Legion pane or the operator's controller its entry gives the session only Legion's own skills.
`AGENTS.md` says how to work in it, and `README.md` describes the install and the release.

## Components

- `extensions/legion.ts`: the entry, whose Oh My Pi hooks drive the shared phase machine.

- `src/`: the entry's lifecycle modules, among them the claim (`claim-session.ts`), the controller's claim (`controller-session.ts`) and the turn outcomes it reports to the daemon (`turn-outcome.ts`).

- `agents/`: the task agents Legion's prompts dispatch, which both role profiles load but for the legacy-only ones that a rebuilt launch hides (`LEGACY_ONLY_AGENTS` in `packages/pi-shared/src/role-profile.ts`); `profiles/rebuilt/agents/` holds the rebuilt role profile's own, whose definition of a name replaces the one in `agents/`.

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

- The skills a Legion session gets follow `LEGION_ROLE_PROFILE`, which the daemon sends at launch: `rebuilt` gives the role's row of `packages/pi-shared/src/role-skills.json`, and omission or `legacy` gives the legacy catalog.
  The controller the daemon launches also gets the skills of its project's default repository, which its registration carries because it works no checkout where Oh My Pi would find them: `src/repository-skills.ts` writes them into a private directory, and `resources_discover` returns its `.omp/skills` and `.claude/skills` beside the role's row.

- Legion's role prompts name the task agents of `agents/` and the Legion skills; `skills/AGENTS.md`, "Links and names", says how a prompt names them, which the daemon's boot gate checks.

- The `legion` tool is a role's only agent-facing route to the daemon, including the controller's grant-bearing actions.
  The entry answers only for a claimed role session or the claimed controller; task subagents hold neither and cannot use the tool (`extensions/legion.ts`).

- The daemon-launched controller's role owns its configured Slack-channel interests, so they follow its claim across relaunches rather than depend on an `envoy_subscribe` call (`src/controller-session.ts`, `src/slack-channels.ts`).

## Component notes

- `.dispatch/architecture/pi-legion.md` at the repository root: the Oh My Pi Legion plugin.

- `.dispatch/architecture/skills.md` at the repository root: the skill catalogs and their distribution.
