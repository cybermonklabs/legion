# lib/controller-rig.sh

What the scripts on the rig and the scripts that build a negative control's driver from a scratch copy of the checkout do alike:
[`lib/architect-checks.sh`](../../lib/architect-checks.sh) around [`lib/live-rig.sh`](./live-rig.md#liblive-rigsh)'s run, and [`role-prompt-rule.sh`](../role-prompt-rule.md#role-prompt-rulesh) and [`lib/role-profile-controls.sh`](../../lib/role-profile-controls.sh) for a control's scratch copy.
Each sources it once `root` names the checkout, and defines `say` before it calls `controller_rig_omp_binary`.

```sh
. "$root/scripts/e2e/lib/controller-rig.sh"     # sourced, never run
controller_rig_omp_binary          # before the rig's run
( controller_rig_unset_session; controller_rig_prebuilt "$prebuilt" "$checkout"; …; live_rig_proof … )
controller_rig_scratch_copy DIR [PATH…]     # a control's scratch copy
```

`controller_rig_omp_binary`: an issue pod's `/opt/omp/bin/omp` is the agent-session wrapper script, with Oh My Pi's binary beside it as `omp.real`.
The rig reads the binary's embedded natives (`testbin.OMPHome`), which a script has none of, and a pane runs no recorded-id session, so where `LEGION_OMP_PATH` is such a wrapper the function exports it as the `omp.real` beside it and says so.
[`role-profile-tmux.sh`](../role-profile-tmux.md#role-profile-tmuxsh) keeps a rule of its own, `<path>.real` beside any wrapper.

`controller_rig_unset_session` unsets the session's own Legion variables (`LEGION_BOOT_TOKEN_FILE`, `LEGION_DAEMON_URL`, `LEGION_GENERATION`, `LEGION_ISSUE`, `LEGION_PROJECT`, `LEGION_ROLE`, `LEGION_STATE_DIR`, `LEGION_TREE`, `LEGION_WORKSPACE` and `LEGION_WORKSPACE_RECREATED`), which name the pod's own daemon and issue, which the driver must not reach; each script calls it in the subshell of its rig's run.

`controller_rig_prebuilt PREBUILT CHECKOUT`, in the subshell of the rig's run: where `PREBUILT` names a build Job's directory, the run takes the driver, `legion` and Dispatch from it (`LIVE_RIG_PREBUILT`, `LEGION_E2E_LEGION_BINARY`, `LEGION_E2E_PREBUILT_ENVOY`; that Dispatch must be built with `-tags testhooks`, which `internal/testbuild` checks), and the driver is told its checkout (`LEGION_E2E_CHECKOUT_ROOT`).
The nats-server is `require_nats_server`'s, in `lib/nats-server.sh` (described under [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh)): `LEGION_E2E_NATS_BIN` where the caller set it, else the one `packages/envoy` links, built for the run;
an empty `PREBUILT` changes nothing.

`controller_rig_scratch_copy DIR [PATH…]` copies the checkout's working tree as it stands, or only the `PATH`s of it, into `DIR`, with no `.git`, no `.jj` (a second working copy of a jj workspace) and no `node_modules`;
the caller installs the copy's packages where it needs them and lays its mutation over the copy.
