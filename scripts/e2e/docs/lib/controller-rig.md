# lib/controller-rig.sh

What the scripts that build a negative control's driver from a scratch copy of the checkout do alike:
[`controller-inbound-rig.sh`](../controller-inbound-rig.md#controller-inbound-rigsh) and [`controller-feeds.sh`](../controller-feeds.md#controller-feedssh) for their whole rig and controls,
and [`role-prompt-rule.sh`](../role-prompt-rule.md#role-prompt-rulesh) for a control's scratch copy.
Each sources it once `root` names the checkout, and defines `say` before it calls `controller_rig_omp_binary`.

```sh
. "$root/scripts/e2e/lib/controller-rig.sh"     # sourced, never run
controller_rig_omp_binary          # before the rig's run
( controller_rig_unset_session; controller_rig_prebuilt "$prebuilt" "$checkout"; …; live_rig_proof … )
controller_rig_scratch_copy DIR [PATH…]     # a control's scratch copy
controller_rig_control SLUG CONTROL EVIDENCE EVIDENCE_VAR MUTATE TEST SCRIPT [ARG…]     # one whole control
```

`controller_rig_omp_binary`: an issue pod's `/opt/omp/bin/omp` is the agent-session wrapper script, with Oh My Pi's binary beside it as `omp.real`.
The rig reads the binary's embedded natives (`testbin.OMPHome`), which a script has none of, and a pane runs no recorded-id session, so where `LEGION_OMP_PATH` is such a wrapper the function exports it as the `omp.real` beside it and says so.
[`role-profile-tmux.sh`](../role-profile-tmux.md#role-profile-tmuxsh) keeps a rule of its own, `<path>.real` beside any wrapper.

`controller_rig_unset_session` unsets the session's own Legion variables (`LEGION_BOOT_TOKEN_FILE`, `LEGION_DAEMON_URL`, `LEGION_GENERATION`, `LEGION_ISSUE`, `LEGION_PROJECT`, `LEGION_ROLE`, `LEGION_STATE_DIR`, `LEGION_TREE`, `LEGION_WORKSPACE` and `LEGION_WORKSPACE_RECREATED`), which name the pod's own daemon and issue, which the driver must not reach; each script calls it in the subshell of its rig's run.

`controller_rig_prebuilt PREBUILT CHECKOUT`, in the subshell of the rig's run: where `PREBUILT` names a build Job's directory, the run takes the driver, `legion` with the `legiond` beside it, and Dispatch from it (`LIVE_RIG_PREBUILT`, `LEGION_E2E_LEGION_BINARY`, `LEGION_E2E_PREBUILT_ENVOY`; that Dispatch must be built with `-tags testhooks`, which `internal/testbuild` checks), and the driver is told its checkout (`LEGION_E2E_CHECKOUT_ROOT`).
The nats-server is `require_nats_server`'s, in `lib/nats-server.sh` (described under [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh)): `LEGION_E2E_NATS_BIN` where the caller set it, else the one `packages/envoy` links, built for the run;
an empty `PREBUILT` changes nothing.

`controller_rig_scratch_copy DIR [PATH…]` copies the checkout's working tree as it stands, or only the `PATH`s of it, into `DIR`, omitting Git and Jujutsu metadata, installed dependencies and the local CodeGraph index;
the caller installs the copy's packages where it needs them and lays its mutation over the copy.

`controller_rig_control SLUG CONTROL EVIDENCE EVIDENCE_VAR MUTATE TEST SCRIPT [ARG…]` runs one negative control, in the caller's subshell or as the script's last step, so that the two controller drivers cannot drift apart:

1. It refuses with exit 2 a set `LIVE_RIG_PREBUILT`, since a control builds its driver from the changed sources, and an evidence directory that already holds `proof.log` or `mutation.diff`. `EVIDENCE` empty takes a fresh `SLUG-CONTROL-evidence.*` directory under `TMPDIR`.
2. It copies the checkout into a `SLUG-control.*` directory under `TMPDIR` (`controller_rig_scratch_copy`), which an EXIT trap removes, and runs `MUTATE SOURCE DIFF CONTROL`, a function of the caller's that changes the copy and writes its diff to `DIFF`, `mutation.diff` in the evidence directory. Where `MUTATE` fails, it changes nothing: the run prints its reason, then `control could not be applied`, and exits 2, not 1, since a control that ran nothing says nothing of the proof.
3. It installs the copy's packages (`install.log`) and runs `bash SOURCE/SCRIPT ARG…` with `GOWORK`, `LEGION_E2E_LEGION_BINARY` and `LEGION_E2E_PREBUILT_ENVOY` unset, `GIT_CEILING_DIRECTORIES` at the copy, `LIVE_RIG_CHECKOUT_GIT` at the checkout, `LIVE_RIG_SOURCE_REVISION` at the checkout's `HEAD` where it has `.git`, and `EVIDENCE_VAR` at the evidence directory; its output goes to `control.log` too.
4. It exits 1, naming what it missed, unless that run exited 1, failed at its `proof` check with the driver's exit 1, printed `TEST`'s own `--- FAIL` line in `proof.log`, and tore down cleanly (`ok teardown`, and no failed sweep).

It leaves the evidence directory in `controller_rig_evidence`, for the caller's own checks of `proof.log`.
