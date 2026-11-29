# COPIES of two files of #4902's plan guidance change, at its head `ef2a447ab588`

`architect-common.md` and `plan.md` here are copies, byte for byte, of
`packages/daemon/internal/prompts/go/architect-common.md` and
`skills/legion-architect/references/plan.md` at the change's head
`ef2a447ab5888a14d0dac1aa0cf36d6139727696`, the commit of branch `legion/INFRA-4115` that changes
two of the three sentences that commit `c1dc35d990d1` added to the owner's paragraph on the choice
of an agent, and the `plan_task` example of `plan.md` (lines 16-24). The commit after the head
takes those two sentences and that example into these copies and into form E's two drop texts, as
`b700abb20d11`, the commit before the head, took the three sentences into this directory's
`architect-common.md` and into E's drop text of that paragraph. The pull request of
`legion/INFRA-4115` carries the change since #4902 closed. This directory's name is #4902's, whose
change it holds. The files are
fixtures of the owner-walk manifests of every form (`owner-walk-head.txt` for A, B and C,
`owner-walk-D.txt` for D and `owner-walk-E.txt` for E), not guidance: do not edit them.
`../patches/README.md` names the commits, their blobs, their sha256 and the command that extracts
them.

The manifests depend on the exact bytes of the originals. A change to
`skills/legion-architect/references/plan.md` lines 16-24 (the task block's example, whose sentences
E drops) or lines 86-88 ("Reading how plans went"), or to
`packages/daemon/internal/prompts/go/architect-common.md` lines 1-9 (the hunk of D's patch, which
holds the change's paragraph that names `dispatch plans` and the choice paragraph E drops), needs
a refresh of each of these that holds the changed bytes or their blob: the texts of `../drops/`,
`../patches/owner-walk-D.patch`, this directory's `plan.md` and `architect-common.md`, the patch's
sha256, the blob list and the drop table of `../patches/README.md`, and `PR_4902_FILES` of
`../../rig.test.ts`. Every form's manifest takes `../drops/owner-walk-plans-read.txt` out, so it
must occur once in `plan.md`; E's manifest takes its two drop texts out, so each must occur once in
its file; and D's patch must apply to `architect-common.md`.
