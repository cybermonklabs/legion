**Outcome:** The comparison of Dispatch's two Markdown copies is judged by a program that imports neither copy, so a change to a copy can no longer hide its own fault.

**Why:** `differential_gate_test.go` compared the two copies with `Equal` of `pmdoc`, which is one of the copies. INFRA-10563 compares them on new texts next, and INFRA-8402 needs a judge that stays when the Go reader goes.

**Change:**
- `gen/judge.ts` reads what each side made of each text, as JSON lines. It prints one line for each kind of fault, with the number of texts and the shortest one, and writes each fault to `report.jsonl`.
- Each fault at the head fails the run, and so does a text that the base stores and the head refuses. The fixed texts have no fault on `main` today. A run that judged no text fails too.
- `differential_test.go` only writes what the server reads and writes of each text. Each panic is in its line, with the step that it came from.
- `differential_gate_test.go` and `--rendering-reported` are gone. The two `rm -f` lines for that file stay, because an older base still has it.
- The texts are the same as before. New texts come with the next pull request.

**What replaces each line of the old comparison**

|Old `GATE` line|Now|
|---|---|
|regressions|`FOUND reading`, `FOUND server's text`, `FOUND spacing`, `FOUND panic in <step>` or `NEW refused`, by what broke|
|misreads|`FOUND reading` or `FOUND server's text`|
|churn|`REPORTED the server writes otherwise than the base`. The label only reported it before, too|
|engine-tree regressions|`FOUND server's text` or `FOUND spacing`: the text that is judged is the server's text of the editor's document|
|engine-tree churn|the same `REPORTED` line as churn|
|head panics|`FOUND panic in <step>`|
|head panics in the gate's re-read of a refused write|`FOUND panic in write`: the dump keeps why the write was refused, so there is no second write|
|lost fixed points|`REPORTED the server no longer writes the text as it was sent`. The label only reported it before, too|
|newly refused by the writer|`FOUND refused for the server's own text`|
|newly refused|`NEW refused`|
|engine readings Go's schema refuses|`FOUND server's schema`|
|display readings unlike the read-only engine's|`FOUND display`|
|version readings unlike the editing engine's|`FOUND version`|
|head loses a whole-image link|`FOUND picture's link`|

Two things differ from before:
- **Less:** the server's text, `display` and `version` are judged only for texts that the server stores. It refuses 7 of the 449 fixed texts.
- **More:** the old comparison passed a text that the server writes wrong at the base and at the head. Now it fails.

The judge also knows `NEW` and `HELD`, for a fault that the base lacks or has too, and its test covers them. No run reaches them yet: both sides are read with the head's editor, so a fault that a change of the editor makes would look old. The next pull request gives the base its own editor.

**Proven by:**
- `bash gen/differential.sh --base 6204760017589826d12a6093ddf14f083da8ae8e` at the parent commit 65a80ad7db of the merge: 449 texts, of which the server stores 442, no fault, no changed byte, exit 0. `main` changed no Go file of `pmdoc` and no source of the editor since that base.
- Three planted faults, each in a run of `differential.sh` on the same 449 texts against the same base, and each ends with exit 1:
  - The server's reader makes each heading level 1: 16 texts each under `reading`, `server's text`, `display` and `version`.
  - The editor makes each heading level 1: 16 texts each under `reading`, `display` and `version`.
  - The server's writer leaves out the backslash before a backtick, and panics at a `~` that starts a text: `panic in write` for 4 texts, `refused for the server's own text` for 1, `NEW refused` for 5.
- `bun test judge.test.ts`: 43 tests pass. Each kind of fault has its own test, and so has each line of the table.
- The two other programs that read `TestDifferentialDump` are `packages/proof-editor/scripts/parity-fuzz.ts` (`parse`, `write`) and `scripts/dispatch/display-read-census.ts` (`display`, `display_version`). The dump still writes these four fields for each text. `git grep -lE 'PMDOC_DIFF_|TestDifferentialDump'` at this head finds no other reader outside `pmdoc`.

- On a build machine, `bazel test` at 360afcff7a, the first commit of this branch: `gen:differential` passes in 11.5 s, `gen:bun_test` in 0.6 s and `gen:typecheck` in 1.7 s.

**Not proven:**
- `pmdoc_test` and `gen:differential` at this head, on a build machine: under way, and the result goes here.
- The comparison sees only what the fixed texts hold. None of them has a heading of level 4 to 6, so a first planted fault in those levels passed. The next pull request adds new texts.

## Verification

At efc50e79c9eafe78734c17cfdcd69ea2a39bec05:

- `gofmt -l` and Biome on the changed files: no finding.

No changelog fragment: these are test files, and no release ships them.

Checks: `dispatch results --issue INFRA-10563` at efc50e79c9eafe78734c17cfdcd69ea2a39bec05. No check of the issue applies to this branch.
