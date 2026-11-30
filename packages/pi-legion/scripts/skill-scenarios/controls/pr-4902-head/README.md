# COPIES of two files of #4902's plan guidance change, at its head `e22f8494dbf6`

`architect-common.md` and `plan.md` here are copies, byte for byte, of
`packages/daemon/internal/prompts/go/architect-common.md` and
`skills/legion-architect/references/plan.md` at the change's head
`e22f8494dbf6cd00adf30ab0162320322575e434`, the commit of branch `legion/INFRA-4115` that merges
`main` `cafc84bebac1` into `58823cf99b2a`. `main`'s #6426, which this merge brought in, changed
one sentence of each file: one of the base's paragraph on the choice of an agent in
`architect-common.md` (line 4 at the base), whose words the merge takes into the change's
paragraph (line 6 at the head), and these copies and form E's drop text of that paragraph take
them too; and one of a bullet of `plan.md`, outside the change's lines (line 25 at the base, 32
at the head). The merge `58823cf99b2a` merges `main` `535f64ce5325` into `4bc38640de74`:
`main`'s #6297 and #6410, which it brought in, change neither file. The merge `42755fbd74db`
before `4bc38640de74` merges `main` `8d354c25fb1e` into `bdb4587cce42`. `main`'s #6386, which
this merge brought in, changes no prompt or skill. The merge `f9c72136be0f` before `bdb4587cce42`
merges `main` `36267ca7f326` into `55f7449e7400`. `main`'s #6133 changed the `phase-finished`
paragraph of `architect-common.md` and added its `owner-step` paragraph, both outside the
change's lines, and this merge brought them in.
The merge `f199155b05f9` before `55f7449e7400` merges `main` `9504b010a246` into `da4b657fc9a2`.
`main`'s #6207, #6233, #6192 and #6353 changed the
`phase-finished` and `checks-red` paragraphs of `architect-common.md` and its paragraph "The
remedy on that third case, …", and #6353, #6244 and #5879 added the paragraph "Never wait for,
watch or poll CI or a pull request …" and the `merge-window` and `claim-write-refused`
paragraphs, all outside the change's lines, and this merge brought them in. The merge
`3d4007105cbe` before `da4b657fc9a2` merges `main` `3201a5781bc9` into `02c271b83abe`. `main`'s
#6198 changed the `children-first` paragraph of `architect-common.md` outside the change's
lines, and this merge brought it in. Commit
`639918356d03`, the commit after `99526a60ac79`, changes one sentence of the owner's paragraph on
the choice of an agent and the parenthesis of the `plan_task` example of `plan.md` (lines 19-20),
and the commit after it, `02c271b83abe`, takes them into these copies and into form E's two drop
texts. The merge `c56e8876f4e3` before `639918356d03` merges `main` `b32d942f993b` into
`faae0adc9683`. `main`'s #6153 changed two paragraphs of `architect-common.md` outside the
change's lines, and this merge brought them in.
Commit `ef2a447ab588` changes two of the three sentences that commit `c1dc35d990d1` added to the
owner's paragraph on the choice of an agent, and the `plan_task` example of `plan.md` (lines
16-24). The commit after it, `faae0adc9683`, takes those two sentences and that example into
these copies and into form E's two drop texts, as `b700abb20d11`, the commit before `ef2a447ab588`,
took the three sentences into this directory's `architect-common.md` and into E's drop text of
that paragraph.
The pull request of `legion/INFRA-4115` carries the change since #4902 closed. This directory's
name is #4902's, whose change it holds. The files are
fixtures of the owner-walk manifests of every form (`owner-walk-head.txt` for A, B and C,
`owner-walk-D.txt` for D and `owner-walk-E.txt` for E), not guidance: do not edit them.
`../patches/README.md` names the commits, their blobs, their sha256 and the command that extracts
them.

The manifests depend on the exact bytes of the originals. A change to
`skills/legion-architect/references/plan.md` lines 16-25 (the task block's example, whose sentences
E drops) or lines 87-89 ("Reading how plans went"), or to
`packages/daemon/internal/prompts/go/architect-common.md` lines 1-9 (the hunk of D's patch, which
holds the change's paragraph that names `dispatch plans` and the choice paragraph E drops), needs
a refresh of each of these that holds the changed bytes or their blob: the texts of `../drops/`,
`../patches/owner-walk-D.patch`, this directory's `plan.md` and `architect-common.md`, the patch's
sha256, the blob list and the drop table of `../patches/README.md`, and `PR_4902_FILES` of
`../../rig.test.ts`. Every form's manifest takes `../drops/owner-walk-plans-read.txt` out, so it
must occur once in `plan.md`; E's manifest takes its two drop texts out, so each must occur once in
its file; and D's patch must apply to `architect-common.md`.
