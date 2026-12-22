# plugin-resend-single-node.sh

The v-silence-sweep check of dispatch://INFRA-3570 on one machine: the Legion plugin asks the
daemon for its agent's task (`POST /legion/v1/claims/task`), the daemon sends no task because an
agent is silent, and a daemon with the plugin contract floor gives an agent on an older plugin its
task at boot.

## What runs

| Part | From |
|---|---|
| Postgres | the repository's CI image, a container of the run's own on tmpfs |
| NATS, buckets, Envoy listener | `packages/envoy/deploy/compose/single-node.compose.yml`, its own compose project and ports; the listener image at `--envoy-image-tag` |
| Dispatch | `envoy-dispatch` of the B0 tree with `-tags testhooks`, header identity, `dev-oidc-issuer` as its identity at the listener, the fake secrets broker for the daemon's token |
| GitHub | `packages/daemon/internal/githubtest/cmd/standin` in its own process: one repository over a bare git repository; the daemon reads it through `LEGION_STAGE_GITHUB_API`, each pane's `gh` through `githubtest/cmd/ghshim`, each `git` through `url.<bare>.insteadOf` |
| Daemons | `legion start` of B0 and of B2, both built with `-tags legion_stagefault`, one after the other on one store, state directory and kept port; the tmux panes outlive each daemon |
| Agents | real Oh My Pi panes on the model `--model` names through the providers of `--models` |

The fault seam (`packages/daemon/internal/stagefault`) reads `faults.json` of the run at each
decision: it drops the first task delivery of named plan tasks, and pins named plan tasks to an Oh
My Pi profile.

## Profiles

| Profile | Plugins | Used by |
|---|---|---|
| b0 | B0 tree's pi-envoy and pi-legion, packed as a release packs them | B0's boot gate and launches |
| b2 | B2 tree's pair | B2's boot gate and launches |
| noask | b0's pair with the plugin's task read and its reminders removed from `phase-reminder.ts`: it never asks, never reminds, reports no next reminder | the control agents x-silent and y-noask (pinned) |
| older | the released pair `--older` names (npm), contract below the claim-task entry | the older-plugin agent z-old (pinned) |

## Cases, controls first

| Verdict | Issue, daemon | Required |
|---|---|---|
| wrong-tgt | X, B0 | a drop of a task no plan has leaves x-wrong's first task to reach its agent |
| control-B | X, B0 (silence 6 min) | FAILS: x-silent, on noask (silent: no ask, no reminder, no reported wake), gets its task from the old silence sweep with no ask |
| control-C | Z, B0 restarted | FAILS: z-old (older plugin, task dropped) still has no task after B0 boots again |
| case-C | Z, B2 | B2's boot gives z-old its task on the current plugin; Z holds its slot (a start needs it), unlike Y, which y-wait's wait released |
| case-A | Y, B2 | y-drop's plugin asks, the daemon answers its step's resume task (D4) although y-wait's wait released Y's slot, and the same session takes the task |
| control-A | Y, B2 | FAILS: y-noask, which never asks, has no task past the former silence deadline |
| case-B | Y, B2 | no task because of silence; y-wait has one prompt of its task until the time its wait named |

The plugin's first timer is `LEGION_STALL_RESUME_MS`, which each daemon passes from its own
environment to the panes it launches: the run sets 20 minutes while issue Y's agents launch under
B0, so they first ask under B2.

## Evidence

`<work>/evidence`: `progress.log`, `verdicts.txt`, `logs/` (each service and daemon), `captures/`
(a snapshot of the claims, held deliveries, prompts and faults at each step; the receipts, the
seam's lines and every silence line of the daemons; the stand-in's requests and branches).
`--evidence-copy DIR` copies it to `DIR/<run id>` at the end.
