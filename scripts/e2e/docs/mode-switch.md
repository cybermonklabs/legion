# mode-switch.sh

```sh
export LEGION_OMP_PATH=/opt/omp/bin/omp LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable
evidence=$(mktemp -d "${TMPDIR:-/tmp}/mode-switch-evidence.XXXXXXXX")
MODE_SWITCH_EVIDENCE_DIR="$evidence/check" bash scripts/e2e/mode-switch.sh
MODE_SWITCH_EVIDENCE_DIR="$evidence/no-owning-notice" bash scripts/e2e/mode-switch.sh --control no-owning-notice
MODE_SWITCH_EVIDENCE_DIR="$evidence/no-owning-mode" bash scripts/e2e/mode-switch.sh --control no-owning-mode
```

Each run ends with `CAPTURED (<arm>)` and exits 0 when it captured its texts, not when the text check passed.
The person or agent who runs `c-mode-switch` inspects the three directories beside each other; no model reader judges text, and every architect's acts run on the driver's stand-in.
The driver is `TestTheArchitectIsToldWhenItOwnsTheWorkLive` (`internal/daemon/mode_switch_live_test.go`).
It runs the daemon on the rig ([`RIG.md`](../../../packages/daemon/internal/daemon/RIG.md), [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh)) in the world `internal/daemon/architect_world_live_test.go` makes.
That world is scratch repositories behind a GitHub stand-in, which also serves a file at a commit, the read of `.legion/roles/<role>.md`.
Each root issue's working directory is a clone of its repository.
Its scratch Dispatch is the daemon's and every pane's, and delivers through the rig's listener.
Its person signs in through `dev-oidc-issuer`, and every act of theirs carries that session's cookie.

The run keeps each text whole:

- `design-approved-notice.txt`, the notice's reason, and `design-approved-notice.json`, the envelope as the listener stored it, after the first root's architect gives its plan and the person approves that root's spec.

- `resume-task.txt`, the task that stands for the notice after a person approves the second root's spec while that root, whose architect gave no plan and asked them a question, waits on them.

- `child-architect-prompt.md`, the child architect's composed prompt after the first root releases it.

The two controls capture the same files from a scratch copy carrying one mutation (`mode-switch/mutate.py`):
`no-owning-notice` removes the workflow's owning-the-work message from the notice and resume task; `no-owning-mode` removes the mode from the architect texts.
The files and `report.json` identify what was captured; neither a successful capture nor the rig's own capture-run `PASS` is a verdict on those texts.
[`lib/architect-checks.sh`](../lib/architect-checks.sh) runs the arm and makes the scratch copy.
`MODE_SWITCH_PREBUILT` (or `LIVE_RIG_PREBUILT`) names binaries built from the same checkout: `driver`, `legion`, `dispatch`, `dev-oidc-issuer`, `envoy-listener`, `grants.json`, and `driver.<control>` for each mutated build.
