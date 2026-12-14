# LINUX-3830's input file for the two-build writer witness, on #8766's head bd820770

The same input file as `../witness-inputs/` (the same 59 texts, the same seeds, byte for byte), with
`previous_writings` keyed by `bd820770ac4475b2a67483b2efa509722a8e97ec`, cybermonklabs/legion#8766's
head after it merged `main` and wrote canonical `-` list markers, and `current_writings` keyed by
`35c6abfc82f7a08a3c7faf0069d9d4bcd23008f2`, `legion/LINUX-3830` rebased onto it. The writings of the
same 26 inputs differ between the two commits, each by the blank line this change's writer keeps
after a sublist that ends in an empty item.

One builds-linux Job, `l3830-witness-inputs3`, run `20261214T014109Z-35c6abfc82f7-9866`, launched
at `35c6abfc`, made every file here with `witness-job.sh` (`WITNESS_PREVIOUS` unset, so the earlier
build is `bd820770`); `status.txt` logs each step's exit and `SHA256SUMS` lists each file. Archive
sha256 `80c78cc1b76d644a90b863973463be424b0f49286087ca56099594a4bfa5a2d5`, in the deployment's
storage, linked from LINUX-3830's Dispatch comment that names this commit.
