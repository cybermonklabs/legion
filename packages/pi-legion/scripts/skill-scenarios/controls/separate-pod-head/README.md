# COPIES of two files of `main`, at its commit `a234db1517ba`

`architect-common.md` and `worker-common.md` here are copies, byte for byte, of
`packages/daemon/internal/prompts/go/architect-common.md` and
`packages/daemon/internal/prompts/go/worker-common.md` at `main`'s commit
`a234db1517baaf9d512d4dddaa6a4b63646ab64e`, the commit `../patches/separate-pod.patch` was made
against. They are fixtures of separate-pod's control, not guidance: do not edit them.
`../patches/README.md` names their blobs, their sha256 and the command that made the patch.

rig.test.ts's row of the separate-pod manifest builds a repository of one commit from them, so the
row reads no network and no ref that moves. A change of either file on `main` also needs the patch
made again from the new head, these copies taken again, and the blob list of `../patches/README.md`
changed: until then the patch does not apply at a label that carries the change, and a Job of
separate-pod's group `controls` stops at the label tree, naming the manifest's line.
