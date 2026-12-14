# LINUX-3830's input file for the two-build writer witness, at f33fb75c

The same 59 inputs as `witness-inputs-bd820770/`, made by the same scripts at the current build
`f33fb75ca8fa347987befe13a466c7394148d9d9` (legion/LINUX-3830), with the earlier build
`bd820770ac4475b2a67483b2efa509722a8e97ec` (#8766's head).

Every seed and every earlier writing is byte-identical to `witness-inputs-bd820770/`. The current
writings differ in four inputs, `footnote`, `footnote-nocode`, `blank-footnote` and
`blank-nofence-footnote`: f33fb75c writes the blank line after the sublist that ends in an empty
item inside a footnote definition, which 35c6abfc wrote tight. 30 inputs are written differently
by the two builds.

`witness-inputs.json` is the input file; `status.txt` logs each step's exit, and `SHA256SUMS`
lists every file. The Job's archive stays in the deployment's storage, linked from LINUX-3830's
Dispatch comment.
