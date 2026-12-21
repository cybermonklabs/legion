# mode-switch.sh

```sh
export LEGION_OMP_PATH=/opt/omp/bin/omp LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable
evidence=$(mktemp -d "${TMPDIR:-/tmp}/mode-switch-evidence.XXXXXXXX")
MODE_SWITCH_EVIDENCE_DIR="$evidence/check" bash scripts/e2e/mode-switch.sh
```

The run checks that a root starts work on owner design completion, that the child architect
launches after release, and that answering a separate root's ordinary question resumes its owner.
The driver is `TestTheArchitectIsToldWhenItOwnsTheWorkLive` (`internal/daemon/mode_switch_live_test.go`).
It runs the daemon on the rig ([`RIG.md`](../../../packages/daemon/internal/daemon/RIG.md), [`lib/live-rig.sh`](./lib/live-rig.md#liblive-rigsh)) in the world `internal/daemon/architect_world_live_test.go` makes.
That world is scratch repositories behind a GitHub stand-in, which also serves a file at a commit, the read of `.legion/roles/<role>.md`.
Each root issue's working directory is a clone of its repository.
Its scratch Dispatch is the daemon's and every pane's, and delivers through the rig's listener.
Its person signs in through `dev-oidc-issuer`, and every act of theirs carries that session's cookie.

The evidence keeps `resume-task.txt`, `child-architect-prompt.md` and `report.json`. It does not
grade the captured text. `MODE_SWITCH_PREBUILT` (or `LIVE_RIG_PREBUILT`) names binaries built from
the same checkout.
