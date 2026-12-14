# LINUX-3830's input file for the two-build writer witness

`witness-inputs.json` is LINUX-3830's input file for LINUX-3425's two-build writer witness
(`packages/envoy/cmd/dispatch/twobuild_writer_transition_test.go`, build tag `twobuild`, named by
`DISPATCH_WRITER_TRANSITION_INPUTS`), in the schema LINUX-3425's implementer published.

- `change_marker` is `lists-after-indented-code.md`, a base name no build's `pmdoc/testdata/corpus`
  holds, and `admitted` is empty: no failure is admitted.
- The 59 inputs are the texts of `packages/proof-editor/tests/zz-write-probe-texts.json` on
  `legion/LINUX-3830.switch-probe` (blob `b790e8d4ab374e605e54c2356c7cb83ce9861641`): the 9
  placements after indented code, the upstream pull request's two rows, the same shapes with no
  code, the texts written with the blank line, and their tight forms.
- Each `seed` is the tree `pmdoc.Parse` reads from the text at `legion/LINUX-3830`
  `5771479b0c9868863071470989eee8a37bec2601`, as `Node.JSON()` writes it, with every block id
  removed but one fixed id `<name>-<n>` on each typed block, which both browser writers need; the
  12 inputs holding a typed block carry it by design. `expected` is the seed.
- `previous_writings` holds both browser writers' Markdown of each seed at the one-engine switch
  `bae678444b3bae5c58ffe899e1e2f0f544bdbfa0`, and `current_writings` at `5771479b`, each writing
  the seed as a room delivers it (null attributes take their schema defaults). The writings of 26
  inputs differ between the two commits: each is the blank line this change's writer keeps after a
  sublist that ends in an empty item.

One builds-linux Job, `l3830-witness-inputs2`, run `20261213T235902Z-5771479b0c98-55d2`, launched
at `5771479b`, made every file here with `witness-job.sh`; `status.txt` logs each step's exit and
`SHA256SUMS` lists each file. Archive sha256
`f222898fcf8e69446d4311575e46ea9c412c0c475daf854ebf190c97c07cc767`, in the deployment's storage,
linked from LINUX-3830's Dispatch comment that names this commit.
