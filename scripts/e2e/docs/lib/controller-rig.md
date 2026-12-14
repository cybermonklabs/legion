# lib/controller-rig.sh

What the scripts on the rig and the scripts that build a negative control's driver from a scratch copy of the checkout do alike:
[`lib/architect-checks.sh`](../../lib/architect-checks.sh) around [`lib/live-rig.sh`](./live-rig.md#liblive-rigsh)'s run, and [`role-prompt-rule.sh`](../role-prompt-rule.md#role-prompt-rulesh) and [`stalled-work.sh`](../stalled-work.md#stalled-worksh) for a control's scratch copy, and [`conflict-accepting.sh`](../conflict-accepting.md) and [`blocker-merge.sh`](../blocker-merge.md#blocker-mergesh) for a control's driver.
Each sources it once `root` names the checkout, and defines `say` before it calls `controller_rig_omp_binary` or `controller_rig_control_driver`.

```sh
. "$root/scripts/e2e/lib/controller-rig.sh"     # sourced, never run
controller_rig_omp_binary          # before the rig's run
( controller_rig_unset_session; controller_rig_prebuilt "$prebuilt" "$checkout"; …; live_rig_proof … )
controller_rig_scratch_copy DIR [PATH…]     # a control's scratch copy
controller_rig_control_driver CONTROL COPY DRIVER EVIDENCE LOG     # a control's driver
```

`controller_rig_omp_binary`: an issue pod's `/opt/omp/bin/omp` is the agent-session wrapper script, with Oh My Pi's binary beside it as `omp.real`.
The rig reads the binary's embedded natives (`testbin.OMPHome`), which a script has none of, and a pane runs no recorded-id session, so where `LEGION_OMP_PATH` is such a wrapper the function exports it as the `omp.real` beside it and says so.
[`role-profile-tmux.sh`](../role-profile-tmux.md#role-profile-tmuxsh) keeps a rule of its own, `<path>.real` beside any wrapper.

`controller_rig_unset_session` unsets the session's own Legion variables (`LEGION_BOOT_TOKEN_FILE`, `LEGION_DAEMON_URL`, `LEGION_GENERATION`, `LEGION_ISSUE`, `LEGION_PROJECT`, `LEGION_ROLE`, `LEGION_STATE_DIR`, `LEGION_TREE`, `LEGION_WORKSPACE` and `LEGION_WORKSPACE_RECREATED`), which name the pod's own daemon and issue, which the driver must not reach; each script calls it in the subshell of its rig's run.

`controller_rig_prebuilt PREBUILT CHECKOUT`, in the subshell of the rig's run: where `PREBUILT` names a build Job's directory, the run takes the driver, `legion` and Dispatch from it (`LIVE_RIG_PREBUILT`, `LEGION_E2E_LEGION_BINARY`, `LEGION_E2E_PREBUILT_ENVOY`), and the driver is told its checkout (`LEGION_E2E_CHECKOUT_ROOT`) and its nats-server (`LEGION_E2E_NATS_BIN`, the one on `PATH` where unset);
an empty `PREBUILT` changes nothing.

`controller_rig_scratch_copy DIR [PATH…]` copies the checkout's working tree as it stands, or only the `PATH`s of it, into `DIR`, with no `.git`, no `.jj` (a second working copy of a jj workspace) and no `node_modules`;
the caller installs the copy's packages where it needs them and lays its mutation over the copy.

`controller_rig_control_driver CONTROL COPY DRIVER EVIDENCE LOG` builds `DRIVER`, the daemon package's `-tags e2e` test binary, from `COPY`, a scratch copy (`controller_rig_scratch_copy`) of `go.work`, `go.work.sum` and every module `go.work` uses, at the paths they have in the checkout, so the build takes the checkout's dependency versions, with `CONTROL`'s mutation laid over it by `scripts/e2e/scratch-world/mutate.mjs`.
It writes the mutation's diff of `packages/daemon/internal` to `EVIDENCE/mutation.diff` and appends the mutation's and the build's output to `LOG`.
A step that fails returns 1 once `say` has said which, and so does a mutation that changed no line, since a control's driver built without its change would run the proof unmutated.
