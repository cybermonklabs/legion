# Pi Legion architecture

`@sjawhar/pi-legion` is the Oh My Pi plugin of the session that a person starts as a Legion project's controller, loaded beside `@sjawhar/pi-envoy`.
It claims the session as the controller, gives it the controller's skills and task agents, and, outside Legion's launcher, serves the `legion` tool.
Outside that session it gives a session only Legion's own skills.
It reaches pi-envoy only through the interface `packages/pi-shared/ARCHITECTURE.md` describes, with the rules both plugins follow.
`AGENTS.md` has the rules, and `README.md` the install and the release.

## Parts

- The entry: the controller's claim, the `legion` tool and the session's skills.
  The daemon client and the retry of a role claim are pi-shared's.

- `agents/`: the one set of task agents Legion's prompts dispatch, for every install.

- `preload/`: the Bun preload a microVM pod's worker shim names by path, so the agent's process is not dumpable before its own code runs and no command it runs can act as it through ptrace.
  The shim cannot set this itself, since an exec makes a process dumpable again.

## Invariants

- The entry refuses to run when no pi-envoy is loaded, the loaded one speaks another interface version, or the pre-split package is still installed: the controller claims through pi-envoy.

- Outside Legion's launcher, the `legion` tool is the controller's only agent-facing route to the daemon; operations that need a daemon grant mint it in-process.
  It answers only for the claimed controller, so a `task` subagent cannot use it.

- A process that Legion's launcher runs, which `ENVOY_LAUNCHER_SOCKET` marks, gets no `legion` tool.
  Its agent reaches the daemon through the `dispatch` and `legion controller` commands.

- A session's skills are its row of `packages/pi-shared/src/role-skills.json`, with no profile selection, and pi-shared's model-invocation policy applied.

- A prompt names a task agent only as `task(agent="<name>")` and a skill only as `skill://<name>`, the forms the daemon's boot gate checks (`skills/AGENTS.md`, "Links and names").

## Decisions

- The manifest declares no `omp.skills`, since Oh My Pi would then give every session every skill shipped here: `resources_discover` returns a private directory holding the row instead.

- The committed manifest declares no daemon API contract; the release writes one into `legion.daemonApiVersion` before it packs, so the boot gate refuses a plugin linked from a checkout.

## Build and deploy

`scripts/pi-plugin-prepack.sh`, shared with the other Oh My Pi plugins, bundles the entry into `dist/legion.js` with pi-shared, contracts and envoy-client inlined, and stages the Legion skills the role rows name; the tarball also carries the pinned community skill packages whole.
The release workflow (`.github/workflows/release.yaml`) publishes it to npm and tags `pi-legion-v<version>`, on a version line of its own, and a `legion` release goes out only once both plugins it links are on npm.
The operator's controller machine installs both plugins (`README.md`, "Installing both").

The scenario parsers build against each selected checkout's Go metadata, not the module layout of the checkout that supplies their templates.
The shared Go import materializer under `scripts/e2e/lib` changes only parsed import literals in scratch copies, so old served builds keep their dependency pins and API-specific glue while canonical templates stay unchanged.
Ask-route overlays are selected from the checkout's declarations in the legacy API, shared core or extracted asks packages.
Each form owns its anchor adapter; a partial or mixed declaration set is refused rather than built against another form.

## Where to start

- `extensions/legion.ts`

- `src/tools.ts`

## Component notes

- `.dispatch/architecture/pi-legion.md` at the repository root: the Oh My Pi Legion plugin.

- `.dispatch/architecture/skill-scenario-rig.md` at the repository root: the skill-scenario rig (`scripts/skill-scenarios`) and the test helpers (`test`).

- `.dispatch/architecture/skills.md` at the repository root: the skill catalogs and their distribution.
