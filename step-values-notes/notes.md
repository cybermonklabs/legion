# step-values, pull request 20252: where things stand

- Head `065311455e179b527f2a48b2558a5c247f216bc5` merges main `d9b6809d`.
- Finished runs: store set `legion-rt-j5pkv` (90 of 90, at `0d9e3904`), API part `legion-rt-n8mk7` (74 of 74, at `0d9e3904`), web files `legion-rt-k4n7w` (120 of 120, at `0d9e3904`), API set `legion-rt-ptcb9` (262 of 264, at `f4ae16b6`).
- Open runs: store, cmd/dispatch, inbox and asof at `06531145` (`post6.sh`). The slow test alone: `legion-rt-cbkf6` at main `25088415`, then at `f4ae16b6` (`tbhead.sh`).
- A log of a run is `gs://theorem-build-io/out/legion/<run>/pod.log`.
- The next merge of main (`merge7.sh <main commit>`) is pushed only after the reviewer's approval.
- After the runs: results to the architect and the reviewer, then the body (`body.v17.md` is published).
- `scratch/INFRA-10507-daemon-step` and the four `scratch/INFRA-10507-step-values-*` branches stay until the task `daemon-step` is merged.
