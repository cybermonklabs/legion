# COPIES of two files of #4902's plan guidance change, at its head, the merge of `main` `8e961beb11c1` into `caac8d029844`

`architect-common.md` and `plan.md` here are copies, byte for byte, of
`packages/daemon/internal/prompts/go/architect-common.md` and
`skills/legion-architect/references/plan.md` at the change's head, the commit of branch
`legion/INFRA-4115` that merges `main` `8e961beb11c1` into `caac8d029844`. The files are fixtures
of the owner-walk manifests of every form (`owner-walk-head.txt` for A, B and C, `owner-walk-D.txt`
for D and `owner-walk-E.txt` for E), not guidance: do not edit them.
`../patches/README.md` names the commits, their blobs, their sha256 and the command that extracts
them.

The manifests depend on the exact bytes of the originals. A change to
`skills/legion-architect/references/plan.md` lines 16-25 (the task block's example, whose sentences
E drops) or lines 95-97 ("Reading how plans went"), or to
`packages/daemon/internal/prompts/go/architect-common.md` lines 5-13 (the hunk of D's patch, which
holds the change's paragraph that names `dispatch plans` and the choice paragraph E drops), needs
a refresh of each of these that holds the changed bytes or their blob: the texts of `../drops/`,
`../patches/owner-walk-D.patch`, this directory's `plan.md` and `architect-common.md`, the patch's
sha256, the blob list and the drop table of `../patches/README.md`, and `PR_4902_FILES` of
`../../rig.test.ts`. Every form's manifest takes `../drops/owner-walk-plans-read.txt` out, so it
must occur once in `plan.md`; E's manifest takes its two drop texts out, so each must occur once in
its file; and D's patch must apply to `architect-common.md`.
