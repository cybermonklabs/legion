**Outcome:** The comparison of Dispatch's two Markdown copies is judged by a program that imports neither copy, so a change to a copy can no longer hide its own fault.

**Why:** `differential_gate_test.go` compared the two copies with `Equal` of `pmdoc`, which is one of the copies. INFRA-10563 compares them on new texts next, and INFRA-8402 needs a judge that stays when the Go reader goes.

**Change:**
- `gen/judge.ts` reads what each side made of each text, as JSON lines. It prints one line for each kind of fault, with the number of texts and the shortest one, and writes each fault to `report.jsonl`.
- Each fault at the head fails the run, and so does a text that the base stores and the head refuses. The fixed texts have no fault on `main` today.
- A missing answer is a fault of its own kind, and never passes: of the server, of `Parse`, of either editor, of the base's server, or a line too many. A run in which no text has a document from each reader fails too.
- What the two sides may differ in is taken off one side only. The empty cells of a short row are filled in the editor's reading, and comment marks are taken out of the document that a text was written from. What the server stores or reads back is compared as it is.
- `differential_test.go` only writes what the server reads and writes of each text. Each panic is in its line, with the step that it came from.
- `differential_gate_test.go` and `--rendering-reported` are gone. The two `rm -f` lines for that file stay, because an older base still has it.
- The texts are the same as before. New texts come with the next pull request.

**What replaces each line of the old comparison**

|Old `GATE` line|Now|
|---|---|
|regressions|`FOUND reading`, `FOUND Parse's reading`, `FOUND server's text`, `FOUND spacing`, `FOUND panic in <step>` or `NEW refused`, by what broke|
|misreads|`FOUND reading` or `FOUND server's text`|
|churn|`REPORTED the server writes otherwise than the base`. The label only reported it before, too|
|engine-tree regressions|`FOUND server's text` or `FOUND spacing`: the text that is judged is the server's text of the editor's document|
|engine-tree churn|the same `REPORTED` line as churn|
|head panics|`FOUND panic in <step>`|
|head panics in the gate's re-read of a refused write|`FOUND panic in write`: the dump keeps why the write was refused, so there is no second write|
|lost fixed points|`REPORTED the server no longer writes the text as it was sent`. The label only reported it before, too|
|newly refused by the writer|`FOUND refused for the server's own text`|
|newly refused|`NEW refused`, and `NEW refused by Parse` where `Parse` alone refuses it|
|engine readings Go's schema refuses|`FOUND server's schema`|
|display readings unlike the read-only engine's|`FOUND display`|
|version readings unlike the editing engine's|`FOUND version`|
|head loses a whole-image link|`FOUND picture's link`, also in a text that the server refuses|

Three things differ from before:
- **Less:** the server's text, `display` and `version` are judged only for texts that the server stores. It refuses 7 of the 449 fixed texts.
- **More:** the old comparison passed a text that the server writes wrong at the base and at the head. Now it fails.
- **By hand:** `differential.sh` failed on changed bytes when a person ran it, and only the label reported them. Now it reports them in both.

The judge also knows `NEW` and `HELD`, for a fault that the base lacks or has too, and its test covers them. No run reaches them yet: both sides are read with the head's editor, so a fault that a change of the editor makes would look old. The next pull request gives the base its own editor.

**Proven by:**
- `bash gen/differential.sh` with the server's dump of this head, against the base `6204760017589826d12a6093ddf14f083da8ae8e`: 449 texts, of which the server stores 442 and `Parse` reads 443, no fault, no changed byte, exit 0. `main` changed no Go file of `pmdoc` and no source of the editor since that base.
- A planted fault at this head, in the same run: the server drops the empty cells at the end of a table row. `FOUND reading`, `Parse's reading`, `server's text`, `display` and `version`, 2 texts each, exit 1. The judge of efc50e79c9 filled those rows on both sides. The three `REPORTED` lines count only texts without a fault, so they stay at 0 there.
- `bun test judge.test.ts`: 72 tests pass. Of the 70 rows that the repair had first, 33 fail with the judge of efc50e79c9. Each kind of fault has its own test, and so has each line of the table.
- Three planted faults at efc50e79c9, each on the same 449 texts, and each ends with exit 1:
  - The server's reader makes each heading level 1: 16 texts each under `reading`, `server's text`, `display` and `version`.
  - The editor makes each heading level 1: 16 texts each under `reading`, `display` and `version`.
  - The server's writer leaves out the backslash before a backtick, and panics at a `~` that starts a text: `panic in write` for 4 texts, `refused for the server's own text` for 1, `NEW refused` for 5.
- The two other programs that read `TestDifferentialDump` are `packages/proof-editor/scripts/parity-fuzz.ts` (`parse`, `write`) and `scripts/dispatch/display-read-census.ts` (`display`, `display_version`). The dump still writes these four fields for each text. `git grep -lE 'PMDOC_DIFF_|TestDifferentialDump'` at this head finds no other reader outside `pmdoc`.

**Not proven:** the comparison sees only what the fixed texts hold. None of them has a heading of level 4 to 6, so a first planted fault in those levels passed. The next pull request adds new texts. The comparison also counts an ask as stored that Dispatch refuses one layer higher, such as one with text after its options. No fixed text holds such an ask. The next pull request repairs this too, in `diffStore`.

## Verification

At aeec8ce39c1424aae43b827814ceb5367ff24307:

- `gofmt -l`, Biome and `tsgo` on the changed files: no finding.
- `gen:differential`, `gen:bun_test`, `gen:typecheck`, `gen:check` and `pmdoc_test_shard_1` on a GitHub runner: https://github.com/cybermonklabs/legion/actions/runs/53257140113

No changelog fragment: these are test files, and no release ships them.

Checks: `dispatch results --issue INFRA-10563` at aeec8ce39c1424aae43b827814ceb5367ff24307. No check of the issue applies to this branch.
