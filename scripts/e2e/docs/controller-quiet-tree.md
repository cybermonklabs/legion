# controller-quiet-tree.sh

Run this proof in a Linux build Job with the inputs in [live-rig.sh](lib/live-rig.md).
The proof uses the checkout's listener, Dispatch server, Legion daemon and Oh My Pi plugins.
A scripted model answers three real sessions: a controller, a root architect and a worker.

The worker ends its turn without closing the task's step or publishing a new pull request head.
The proof reads `legion state --json` to confirm that the claim stopped moving for over two minutes.
The architect reads the claim through `read_record` when the real goal timer wakes it.
The goal-check document must name the open task, the recorded claim state and how long the worker has not moved.

- Run `bash scripts/e2e/controller-quiet-tree.sh --before` on the build that still sends the notice. The live controller must receive it.
- Run `bash scripts/e2e/controller-quiet-tree.sh` on the build that retires the notice. The live controller must receive no quiet-tree notice.
- Run `bash scripts/e2e/controller-quiet-tree.sh --missing-state` in a separate copy of the retirement build. The worker's state is removed from the record response. The test must fail at `goal-document-missing-stuck-task`.
- Restore the old producer and publisher in a separate copy of the retirement build. Run `bash scripts/e2e/controller-quiet-tree.sh`. The test must fail at `unexpected-quiet-tree-notice`.

Use a distinct `CONTROLLER_QUIET_TREE_EVIDENCE_DIR` for each run.
The driver saves the goal-check document and the stand-in's model requests there.
