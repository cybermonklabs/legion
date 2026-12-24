# INFRA-9372 tester scratch

The tester's harness for INFRA-9372's negative controls, kept off the issue's pod. This branch is not for merging.

- `ctl.py`: `CTL_HEAD=<sha> CTL_BUCKET=<build-io-bucket> python3 ctl.py stage|run|judge <batch> [ids]`. It stages one patch per mutation, runs each one alone at the head on a build Job (`$LEGION_REMOTE_TEST --sh`), and judges each control against the rows it names.
- `anchors.py SHA DIR`: checks that each mutation's anchor text occurs once at a commit.
- `*.controls.txt`: Verification v34's controls, numbered.
- `muts/`: the mutations, one entry or more per control (`k` c-guard, `t` c-senders-skip, `q` c-message-replay, `n` c-no-route-closes, `f` c-edge-frames).
