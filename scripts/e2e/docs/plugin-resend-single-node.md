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
| noask0, noask2 | b0's and b2's pairs with the plugin's task read and its reminders removed from `phase-reminder.ts`: they never ask, never remind, report no next reminder | x-silent on B0 (noask0) and n on B2 (noask2), pinned; each speaks its own daemon's contract |
| older | the released pair `--older` names (npm), contract below the claim-task entry | the older-plugin agent z-old (pinned) |

## Cases, controls first

| Verdict | Issue, daemon | Required |
|---|---|---|
| wrong-tgt | X, B0 | a drop of a task no plan has leaves x-wrong's first task to reach its agent |
| control-B | X, B0 (silence 6 min) | FAILS: x-silent, on noask0 (silent: no ask, no reminder, no reported wake), gets its task from the old silence sweep with no ask |
| control-C | Z, B0 restarted | FAILS: z-old (older plugin, task dropped) still has no task after B0 boots again |
| case-C | Z, B2 after the swap | B2's boot gives z-old its task on the current plugin; Z holds its slot (a start needs it) |
| case-A | Y, opened on B2 | d's first work (d1) comes in its start prompt; its next work (d2, same key, same claim) is lost at every send (`lose_task`), so d sits between turns without it while the request is outstanding; d's plugin asks and is answered the stored request (D3, the lost delivery's id); d2 reaches the same session, no relaunch |
| control-A | Y, opened on B2 | FAILS: n (noask2, never asks), whose next work n2 is lost the same way, has no task past the former silence deadline. INVALID where n's launch was not pinned to noask2 (a pin names a keyed agent by `agent: key:n`, since its claim names no plan task at launch) or any ask of n's reached the daemon |
| case-B | W and Y, on B2 | no task because of silence (no silence line, no new start; the lost sends retry one delivery id each); w, which declared a wait in its next work (w2), has one prompt of w2 until a minute before the time its wait named |

Issues W and Y are opened after the swap, so their agents are B2's own launches: a daemon
relaunches a session whose plugin speaks another contract than its own, which B2 does to B0's
launches when the two builds' plugins differ (PR 2 raises the contract). An agent of a key
(`steps="implementer:d"`) works each task of its key in turn on one claim and one session; its
first task completes by a pull request on its branch and `handoff_complete`, and the plan its
architect registered then gives its claim the next task. W is an issue of its own because a
declared wait gives its issue's admission slot back and a step start waits for a slot.

## Evidence

`<work>/evidence`: `progress.log`, `verdicts.txt`, `logs/` (each service and daemon), `captures/`
(a snapshot of the claims, held deliveries, prompts and faults at each step; the receipts, the
seam's lines and every silence line of the daemons; the stand-in's requests and branches).
`--evidence-copy DIR` copies it to `DIR/<run id>` at the end.
