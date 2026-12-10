# COPIES of two files of the plan guidance change, ported onto `force-march/int-base` `06e38f48`

`architect-common.md` and `plan.md` here are copies, byte for byte, of `packages/daemon/internal/prompts/go/architect-common.md` and `skills/legion-architect/references/plan.md` at the resolved port of approved head `e5f2c713310099832fbf73e2d2c3c138c355491b` onto `force-march/int-base` `06e38f48d289f54730819c0196fb348452cb72db`.
They record the two files at that port, which the owner-walk manifests of every form (`owner-walk-head.txt` for A, B and C, `owner-walk-D.txt` for D and `owner-walk-E.txt` for E) were made for.
`../../rig.test.ts` does not read them, and they are not guidance.
Do not edit them by hand: a refresh takes them again from a commit, as the last paragraph says.
`../patches/README.md` names the commits, their blobs, their sha256 and the command that extracts them.

The manifests apply to the label's own tree, never to these copies, and depend on the exact bytes of the originals there.
A change to `skills/legion-architect/references/plan.md` lines 16-25 (the task block's example, whose sentences E drops) or lines 95-97 ("Reading how plans went"), or to `packages/daemon/internal/prompts/go/architect-common.md` lines 5-13 (the hunk of D's patch, which holds the change's paragraph that names `dispatch plans` and the choice paragraph E drops), needs a refresh of each of these that holds the changed bytes or their blob: the texts of `../drops/`, `../patches/owner-walk-D.patch`, this directory's `plan.md` and `architect-common.md`, the patch's sha256, and the blob list and the drop table of `../patches/README.md`.
Every form's manifest takes `../drops/owner-walk-plans-read.txt` out, so it must occur once in `plan.md`; E's manifest takes its two drop texts out, so each must occur once in its file; and D's patch must apply to `architect-common.md`.

A refresh takes this directory's two files again from the commit that the patch is made again against, with the command that `../patches/README.md` names.
This file and `../patches/README.md` then name the commits that the new copies come from.
