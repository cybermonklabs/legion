# role-profile-tmux.sh

- `role-profile-tmux.sh`

  every role's first model request carries the current prompts, skill row, canonical task agents and tools.
  Five projects cover plain repository role files, overlay, replace, absent files and this checkout's own `.legion/roles/*.md`.
  The controller reads its default repository's `.omp/skills/` and `.claude/skills/`, including their reference files.
  The implementer runs Claude Code and every other role runs Oh My Pi.
  The driver boots the whole daemon beside its own NATS and Envoy listener, using a caller-supplied PostgreSQL.
  Every model and GitHub API is a stand-in.
  Each negative control has a required failure.

```sh
LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  LEGION_OMP_PATH=/opt/omp/bin/omp bash scripts/e2e/role-profile-tmux.sh
bash scripts/e2e/role-profile-tmux.sh --control <control>
bash scripts/e2e/role-profile-tmux.sh --typed-repository-roles
bash scripts/e2e/role-profile-tmux.sh --control typed-part-omitted
```

The proof reads each role's first model request, including its prompt, skills, canonical task agents and tools.
Every project uses the same current catalog.
No project file selects a role profile.
Each new launch records `rebuilt` in its immutable `claim_launches` row.
The operator's claim listing and the root architect's state answer must report that value too.

The driver is `TestEveryRoleSendsTheFirstRequestItsRoleProfileSelectsLive` in `packages/daemon/internal/daemon/role_profile_live_test.go`, built with `-tags e2e`.
`role_profile_repository_live_test.go` holds its repository-file and skill reads.
[`lib/live-daemon-proof.sh`](./lib/live-daemon-proof.md#liblive-daemon-proofsh) starts the run's NATS server and requires the driver's own `--- PASS` line.
Before the driver starts this checkout's Envoy listener, it provisions the operator-managed buckets on the run's NATS server through `testbuild.ProvisionFixtureBuckets`, which runs this checkout's `fixturebuckets`.
`role-profile-kind.sh` runs the same driver on the Sandbox runtime.
Under `role-profile-kind.sh` it provisions that server at loopback, since `fixturebuckets` refuses any other address, while the pods reach the server at its bridge address.
The script builds that command beside the listener, or takes it from `LIVE_RIG_PREBUILT`, and passes the directory through `LEGION_E2E_PREBUILT_ENVOY`, so the driver compiles neither command.

`--typed-repository-roles` runs `TestRepositoryRolesSendTheirTypedPartsInTheFirstRequestLive` in `role_profile_repository_live_test.go`.
The GitHub stand-in serves six role files with custom names.
The driver reads them with the daemon's repository role reader and seeds one plan per role.
It releases each real Oh My Pi launch and reads the first model request.
Synthetic fixture markers show the order of the pod, typed, repository and common instructions.
A `design` role and a role with a deployment-added type get the pod, repository and common instructions.

The daemon boots five times through the function that `legion start` calls:

- `rebuilt`: role files with no front matter, and controller skills with reference files.

- `rebuilt-replace`: role files with `mode: replace`.

- `rebuilt-overlay`: role files with `mode: overlay`.

- `rebuilt-no-role-files`: no repository role file or skill.
  This leg reads the controller and child architect, holding every other start.

- `rebuilt-legion-role-files`: this checkout's own `.legion/roles/*.md`, with no repository skill.
  This leg reads every launch, including the tester and the merger.

Each leg seeds a root in planning, a child architect whose launch an earlier daemon left unfinished, and children for each phase worker.
The full legs launch nine roles: controller, root and child architects, planner, implementer, tester, reviewer, merger and retro worker.
The implementer runs Claude Code through `worker_backends`, and every other role runs Oh My Pi.
The driver releases one held start at a time, reads its first request, then stops it through the operator's API.
Every model request reaches the driver's Anthropic stand-in and is saved whole.
The GitHub stand-in serves real Git trees and blobs from each scratch repository copy.
Plain, overlay and replace copies have one role file per role, plus a skill under each repository skill directory.
Each skill has its own marked reference file.
The clone that each workspace runs contains none of these stand-in files.

| Check | What it reads |
| --- | --- |
| `<leg>-boot` | The configuration loads and the daemon serves. |
| `<leg>-…-sends-its-first-request` | Each released launch sends a request with tools. |
| `rebuilt-the-controller-hears-another-session-as-its-profile-says` | The controller receives a peer's message sent to its session and a person's message. |
| `rebuilt-the-architect-dispatches-the-package-simplification-persona` | The normal architect reads `ce-simplify-code`, its dispatch instructions and its complete package-owned Code Reuse Reviewer persona, then dispatches that actual read result to the offered generic `task` agent, whose own model request must contain the complete brief. |
| `rebuilt-the-reviewer-loads-the-structure-audit-through-its-own-tool` | The reviewer's own read returns the hidden structure-audit skill. |
| `<leg>-each-prompt-is-the-selected-composition` | The actual request contains the role, backend, repository file, addressing and deployment instructions. |
| `<leg>-each-role-holds-its-repository-role-file` | The daemon's preamble and the role file without front matter appear after Legion's role text and before the launch addressing. An absent file adds neither. |
| `rebuilt-the-controller-is-offered-its-default-repositorys-skills-and-reads-each-reference` | The controller sees both repository skills and reads each marked reference. |
| `<leg>-each-role-lists-its-selected-skills` | Visible Legion and community skills match the role's row. |
| `<leg>-each-role-offers-its-selected-task-agents` | OMP and Claude offer every canonical ID and description from pi-legion's unchanged source catalog, and generated omissions cannot reduce the required Claude set. |
| `<leg>-no-role-offers-ask-or-holds-a-start-text-its-profile-drops` | No request offers `ask` or `AskUserQuestion` or holds community start text, and each has dispatch-first text. |
| `rebuilt-replace-each-role-holds-its-file-in-place-of-legions-role-text` | Replace keeps the shared parts and both architects' root goal-check instructions, with the first message and tools unchanged. |
| `rebuilt-overlay-each-launch-is-the-launch-with-no-front-matter` | Explicit overlay and plain files produce the same prompt, skills and tools. |
| `every-other-source-gives-each-launch-the-same-skills` | Other plugins, repository discovery and harness skills stay visible. |
| `no-deployment-file-or-setting-names-the-repository-role-files` | Repository files load without a deployment pointer, and a planted pointer is detected. |
| `the-start-text-and-ask-reads-see-what-a-control-holds` | Ordinary Oh My Pi sessions expose the community start text and native `ask` tool that role launches omit. |
| `a-session-with-pi-legion-removed-offers-no-canonical-agent` | After the daemon roles and ordinary controls stop, native `plugin uninstall` removes pi-legion from the isolated profile and the proof deletes its unpacked target; then a fresh ordinary session in an empty scratch cwd retains pi-envoy, offers `task`, and offers none of the unchanged canonical IDs or descriptions. |

The controls below change one behavior or instruction of the normal proof.

| Control | Change | Required failure |
| --- | --- | --- |
| `hidden-skill` | Removes the structure audit from the reviewer's catalog. | `rebuilt-the-reviewer-loads-the-structure-audit-through-its-own-tool` |
| `skill-without-reference` | Serves repository skills without their reference files. | `rebuilt-the-controller-is-offered-its-default-repositorys-skills-and-reads-each-reference` |
| `legion-role-file-omitted` | Omits Legion's repository role files from GitHub's file answers without changing the expected files. | `rebuilt-legion-role-files-each-prompt-is-the-selected-composition` |
| `legion-tester-launch-omitted` | Does not start the tester in the leg that reads Legion's own repository files. | `rebuilt-legion-role-files-covers-every-launch` |
| `wrong-composition` | Gives the tester the merger's composition in the launch path, not the expectation composer. | `rebuilt-each-prompt-is-the-selected-composition` |
| `unread-role-file` | Stops `specs.repositoryRole` from reading a repository role file. | `rebuilt-each-role-holds-its-repository-role-file` |
| `role-file-first` | Places the repository file before Legion's role text. | `rebuilt-each-role-holds-its-repository-role-file` |
| `precedence-reversed` | Reverses the repository precedence instruction in place and captures the prompt. | An independent reader finds that the instruction gives Legion's built-in text precedence. |
| `guidance-in-generic-prompt` | Adds the scratch repository's architect marker to the built-in architect prompt without touching the repository file. | `repository-layer-generic-has-no-fixture-guidance` |
| `replace-keeps-role-text` | Keeps the whole role text under replace. | `rebuilt-replace-each-role-holds-its-file-in-place-of-legions-role-text` |
| `replace-drops-the-shared-parts` | Drops the pod part from replace composition, and with it the handoff rule. | `rebuilt-replace-each-role-holds-its-file-in-place-of-legions-role-text` |
| `replace-drops-the-architect-operations-part` | Drops the root goal-check instructions in architect replacement launches, and fails no other check. | `rebuilt-replace-each-role-holds-its-file-in-place-of-legions-role-text` |
| `overlay-differs` | Parses overlay as replace. | `rebuilt-overlay-each-launch-is-the-launch-with-no-front-matter` |
| `unread-controller-skills` | Stops reading the controller's repository skills. | `rebuilt-the-controller-is-offered-its-default-repositorys-skills-and-reads-each-reference` |
| `unfiltered-community-skills` | Exposes both complete community skill roots instead of the role's row. | `rebuilt-each-role-lists-its-selected-skills` |
| `typed-part-omitted` | Omits the typed part from plan-step composition. | All six roles send a first request. The planning, implementation, testing and review requests each lack their typed part. The design and deployment-added types pass. |

The `unfiltered-community-skills` control installs a scratch-built plugin but reads expectations from the unchanged checkout.
No community extension runs.
The script requires a nonzero driver result for controls with a driver failure.
For `typed-part-omitted`, it checks the six requests and their failures in `report.json`.
For controls with a named driver failure, it checks for the named `FAIL` line.

`precedence-reversed` requires the driver to pass all placement checks.
For this control, give an independent reader the repository preambles captured in the first model requests from the normal run and the reversed run without naming the run each came from.
Ask which layer applies when both layers give different instructions about the repository's work, and whether repository guidance can change the task, handoff, or Legion operations.
The normal preamble gives the repository guidance precedence over built-in role guidance and preserves those three exceptions.
The reversed preamble fails that semantic check.
The script's successful capture records placement, and the reader's verdict records meaning.
No comparison with an old prompt system runs.

The package-removal observation runs in the normal tmux proof, not as a daemon role or a separately mutated driver.
It records the native plugin listings before and after removal, native uninstall output, installed-link and unpacked-target absence, the retained pi-envoy path and the actual fresh request in `package-removal.json`.
No disabled-agent setting, alternate catalog, agent filter or `--no-extensions` causes the absence.
Startup failure, no model request, or a request without `task` fails the observation; none counts as agent absence.
The normal daemon-role launches remain the canonical positives on both harnesses.

The simplification observation checks the pinned skill's actual persona interface, not a nonexistent simplification task-agent ID.
It uses the existing stand-in and the normal architect's own read and task tools, with one unconditional package persona as the interface witness.
`report.json` records `simplificationPersona.reads` (source paths and digests, actual read-result requests and complete-content flags), the captured generic dispatch and result, and `subagentRequest` with `subagentReceivedCompleteBrief`.
The dispatched brief comes from the launched process's successful complete persona read, not a prompt fabricated from an expected fixture.
The read of the package source alone, a successful dispatch response alone, or a parent echo cannot pass: the generic subagent must send its own actual request containing that complete brief.
This is deterministic interface evidence, not a review judgment, pressure test or full simplification run.

For off-pod compilation, set `LIVE_RIG_PREBUILT` to binaries built from the same checkout, including its working-copy edits.
The bundle contains `envoy-listener`, `fixturebuckets`, `legion`, `driver` and `driver-<control>` for each mutating control.
Missing selected binaries refuse the run, with no local-build fallback.
The script still installs the plugins and pinned Claude Code, then runs the native launches.
In source-build mode the script builds the listener and `fixturebuckets`; in prebuilt mode it requires and stages both from the bundle.
Both modes pass the staged binary directory to the driver through `LEGION_E2E_PREBUILT_ENVOY`.

Build the bundle from the repository root in a build Job:

```sh
root=$PWD
bundle=$(mktemp -d "${TMPDIR:?}/role-profile-tmux-bundle.XXXXXXXX")
go -C "$root/packages/envoy" build -o "$bundle/envoy-listener" ./cmd/listener || exit 1
go -C "$root/packages/envoy" build $("$root/packages/envoy/scripts/nats-server-stamp.sh") -o "$bundle/fixturebuckets" ./internal/testnats/cmd/fixturebuckets || exit 1
go -C "$root/packages/daemon" build -o "$bundle/legion" ./cmd/legion || exit 1
go -C "$root/packages/daemon" build -o "$bundle/legiond" ./cmd/legiond || exit 1
go -C "$root/packages/daemon" test -c $("$root/packages/envoy/scripts/nats-server-stamp.sh") -tags e2e -o "$bundle/driver" ./internal/daemon || exit 1
. "$root/scripts/e2e/lib/role-profile-controls.sh"
note() { printf '   %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
tree=$(mktemp -d "${TMPDIR:?}/role-profile-tmux-controls.XXXXXXXX") || exit 1
copy_control_tree "$root" "$tree"
for control in wrong-composition unread-role-file role-file-first precedence-reversed guidance-in-generic-prompt replace-keeps-role-text \
  replace-drops-the-shared-parts replace-drops-the-architect-operations-part overlay-differs unread-controller-skills unfiltered-community-skills typed-part-omitted; do
  build_control_driver "$root" "$tree" "$control" "$bundle/driver-$control"
done
rm -rf "$tree"
printf 'Bundle: %s\n' "$bundle"
```

Run the proof and every control on the proof host with that `LIVE_RIG_PREBUILT` bundle.
The host needs amd64 Linux, Go, Git, jj 0.38 or later, Bun, npm, jq, awk, tar, Python 3 and tmux.
`lib/build-tmux.sh` builds tmux under `TMPDIR` when it is absent.
`LEGION_TEST_PG_DSN` names loopback PostgreSQL.
`LEGION_OMP_PATH` defaults to `/opt/omp/bin/omp`.
`LEGION_E2E_CLAUDE_CODE_PIN` defaults to `/opt/legion/claude-code`, whose pinned release installs under `TMPDIR`.
`LEGION_E2E_REPOSITORY` defaults to `octocat/Hello-World`.
No model route or secret is required.

`ROLE_PROFILE_TMUX_EVIDENCE_DIR` keeps transcripts, build logs, `proof.log`, captured requests, per-leg configuration and daemon logs, scratch repository copies and `report.json`.
It also keeps pane output and the directory of any Claude Code launch that sent no first request.
The normal tmux run also keeps `package-removal.json` and `control-pi-legion-package-removed.log`; the normal architect's `simplificationPersona` fields refer to its read, dispatch and generic-subagent request captures.
The run removes its scratch directories and kills processes carrying `LEGION_E2E_RUN` on exit.
