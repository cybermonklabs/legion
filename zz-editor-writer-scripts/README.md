Scripts of INFRA-10563's task `editor-writer`. This branch is not for a pull request.

- `run-all.sh <commit> <tag>`: writes all texts at the merge base and at the commit in one remote Job, and judges them. `bundle.ref` names the texts in storage.
- `probe.sh <in.jsonl> <out-prefix>`, then `show.py kit <out-prefix>.rows`: what both readers make of a few texts. It needs `pmdoc.test`, built with the overlay that `bundle/both.sh` shows.
- `grid.ts`, `gridcmp.py`: breaks in code before each kind of line, base against head.
- `commit.py`, `commit2.py`: a commit without a scan of the working copy.
