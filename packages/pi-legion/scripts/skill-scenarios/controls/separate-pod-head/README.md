# COPIES of two files of `main`, at its commit `ce5e30e7`

`architect-common.md` and `worker-common.md` here are copies, byte for byte, of `packages/daemon/internal/prompts/go/architect-common.md` and `packages/daemon/internal/prompts/go/worker-common.md` at `main`'s commit `ce5e30e7989318c62570aae89e738927e355656e`, the commit `../patches/separate-pod.patch` was made against.
rig.test.ts does not read them, and they are not guidance.
Do not edit them by hand: a refresh takes them again from a commit, as the next paragraph says.
`../patches/README.md` names their blobs, their sha256 and the command that made the patch.

separate-pod's control (`../separate-pod.txt`) takes the patch out of the label's own tree with `unpatch`, and reads no file here.
A change of either file on `main` needs the patch made again from the new head: until then the patch does not apply at a label that carries the change, and a Job of separate-pod's group `controls` stops at the label tree, naming the manifest's line.
The same refresh takes these copies again at the new head and changes the blob list of `../patches/README.md`.
This file and `../patches/README.md` then name that head's commit.
