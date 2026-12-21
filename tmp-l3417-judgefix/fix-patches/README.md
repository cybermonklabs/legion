# Fix patches for the judge of sweep 39

## What these patches are
- **The file.** Each patch applies to `packages/proof-editor/tests/structural-carry-collab.test.ts` as it stands in sweep 39's commit. A byte-for-byte copy of that file is `versions/final39.ts` beside this directory, and the sweep commit holds it as `tmp-l3417-judgefix/versions/final39.ts`.
- **What a fix patch does.** It reverts one fix of the audit (audit-a1). The sweep runs it as a pass, and lists every line that fix moves. It is also a control: the pinned rows named below must fail under it.
- **How to apply one.** `bun apply.ts <file> <patch>`. A patch is pairs of a needle and its replacement. Each needle must stand in the file exactly once; otherwise `apply.ts` stops.
- **Reading the table.** The "Rows it must fail" column holds `bun test -t` patterns. "none" means no pinned row exercises the fix, so only the sweep pass measures it.
- **Last check.** `pod-check.txt` is the last run of each fix patch on its rows, in the pod.

## Fix patches

| Patch | The fix it reverts | Rows it must fail |
|---|---|---|
| fix-A.patch | A: an unnamed item stands in for a lost letter only in that letter's look, and is judged as that letter | `an item the record names no letter of stands in` |
| fix-B1.patch | B1: no spare netting extras against losses | `a name read more often than the record allows` |
| fix-B2.patch | B2: the thirteenth case counts once per name, characters only; the unnamed path counts no deleted letters | `the thirteenth case lets a character`, `seed 1288 reads` |
| fix-B3.patch | B3: groups come from the head and the no-edit run; the comeback counts by name, where main reads it | `a letter the record deletes comes back once` |
| fix-late.patch | The late delete, a case of its own | `which Carol deleted and whose delete reached` |
| fix-C1.patch | C1: main is always played | none |
| fix-C2.patch | C2: Alice's later letters are no copy items | `a letter Alice typed after her structural edit`, `seed 1439, with`, `seed 1006 reads` |
| fix-C3.patch | C3: the record's look does not pass a letter a format change or move touched | `touched keeps its look against the run` |
| fix-C4.patch | C4: main's read takes an item main lacks only right before the next item main holds | `an item main lacks is taken into main` |
| fix-C5.patch | C5: the no-marker reading only as at main | `under the no-marker reading a hard break` |
| fix-D1.patch | D1: the stated places are bounded and labelled, and tried only where needed | `a hard break Bob.s page carries stands`, `seed 118 reads` |
| fix-D2.patch | D2: the third-writer order is covered pair by pair | `whichever of the pair.s items the comparison names` |
| fix-D3.patch | D3: the swap walk takes the whole block, in its order | `stands there only before the whole gap` |
| fix-D4.patch | D4: the fourth case's rest and its copy | `the fourth case.s rest after its copy is the typist` |
| fix-D5.patch | D5: the carried items beside rewritten letters must be carried and keep their order | `the carried items in their own order: y and z` |
| fix-E.patch | E: the eighth-case pairs are read from the record | `an eighth-case pair neither of whose`, `seed 1166 reads` |
| fix-G.patch | G: the third-writer family's bound | `seed 37, with a third writer`, `a carry that does nothing blocks`, `seed 736 Carol` |
| fix-S1.patch | S1: labels from main's read (the family's worse-than-main label, an order finding's label from its pairs) | `seed 587 loses`, `seed 1238 loses`, `seed 1001 reads`, `seed 1166 reads`, `reads the order pair`, `seeds 977, 1249`, `seed 235 reads` |
| fix-S2.patch | S2: the rewrite record is checked by writer too | `seed 70, with nothing before the answer, reads the letters` |
| fix-S3.patch | S3: a swap run must be carried | none |
| fix-S10.patch | S10: one label for the comeback's own order and look | none |

## Rule-off patches

A rule-off patch takes one rule away at more than one site. The sweep runs each as a pass, and lists every line that only that rule lets stand.

| Patch | The rule it takes away |
|---|---|
| off-stretchruns.patch | A stretch equal to the stretch beside it, as a run, in order and looks |
| off-copymain.patch | Copy items judged against main, in order and looks |
| off-either.patch | The either-order exception, both ways |
| off-standins.patch | An unnamed item standing in for a lost or unread letter |

## Control patch

| Patch | What it takes away | Rows it must fail |
|---|---|---|
| control-split-order.patch | Copy items judged against main, in the order only | `the copy.s letters main keeps stand` |

## Where the full lists are
`passes-b12.txt` and `controls-b12.txt`, beside this directory, list every pass and control of sweep 39:
- single-site switches as `needle<TAB>replacement`;
- patches as `@name`.
