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
