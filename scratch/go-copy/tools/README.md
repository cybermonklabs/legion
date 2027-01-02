# Probe of both copies, INFRA-10563

`run.sh <checkout> <page|headless> <in.jsonl> <out.jsonl>` reads and writes each text of `<in.jsonl>` (`{"id", "md"}`) with both copies of `<checkout>`, whose node_modules are installed. `page` writes with the page's own editor (about 35 ms for each text), `headless` with the headless engine.
It adds `zz_probe_test.go.txt` to the Go build through an overlay, so it changes no file of the checkout. `PROBE_BINARY=<file>` keeps the built Go test for the next run.

`python3 judge.py <out.jsonl>` counts the differences. `python3 judge.py <head.jsonl> <base.jsonl>` also names each text that was alike at the base and that is read or written otherwise at the head.

- `causes.jsonl`: the shortest texts of each cause. At `3e0f77b897b1` each differs in `page` mode.
- `texts-of-2-january-that-differ.jsonl`: the 4,730 texts of the archive `two-copies-2027-01-02.tar.gz`.
- `sample-of-2-january.jsonl`: 6,450 of the 113,587 texts that the archive's `gen.ts` makes from `89b2467defcb`.
- `trial-repairs.patch`: trial repairs on `3e0f77b897b1`, for evidence. It is no product code: it has no tests and poor names, and `zz-writer.ts` reaches into `state.safe`.
- `shrink.py <side> <rows.jsonl> <out.json> <seeds> <rounds>`: made the shortest texts. It needs the planner's directory layout.

## On another pod

Both archives are on INFRA-10563 in Dispatch: this one, and `texts-of-2-january.tar.xz` with all 113,587 texts that `gen.ts` makes from `89b2467defcb` (six files, each line `{"id", "md"}`). Get them with `dispatch doc-read --issue INFRA-10563 --artifact <name>`, which names the route that serves the bytes.
For the trial repairs: make a clone at `3e0f77b897b1`, run its install, and `git apply trial-repairs.patch`.
