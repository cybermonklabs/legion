**Outcome:** A change that makes Dispatch's server and the editor read a text in two ways now fails in its own pull request, also where no fixed text shows it.

**Why:** The comparison ran on 449 fixed texts, which both sides already read alike. INFRA-10563 found 30 causes that none of these texts shows. The comparison also read both sides with the head's editor, so a change to the editor could hide its own fault.

**Change:**
- `new-texts.ts` makes 400 new texts for each run: mixed blocks, deep nests, lines that go on a paragraph, emphasis beside emoji and punctuation, and changed fixed texts. Its seed is a digest of the base's two builds. So each push of a pull request draws the same texts, and a result stays in the cache.
- Each side is read with its own editor. Bazel builds the base's editor from the base's files, and takes the base's own packages where its lockfile or its patches differ.
- A fault that the base does not have fails, and its line starts with `NEW`. A fault that the base has too passes, and its line starts with `HELD`. CI shows each such line as a warning on the pull request.
- The new small label `gen:differential_against_base` makes this comparison on each pull request that changes one of the two copies or what they are built from. The medium label `gen:differential` now reads `main` alone. It reports and does not fail, until `main` has no such fault.
- A text that Dispatch refuses for what its ask holds now counts as refused. Before, the comparison stored it.
- `parity-fuzz.ts` pins the packages that it compares with. An open version range had brought a newer one, and with it 8 differences that no change of ours made.

**Proven by:**
@@PROVEN@@

**Not proven:** the comparison reads what both copies read, and the server's text read back by both. What the editor writes is not compared yet: that is the next pull request. 400 texts do not show each of the 30 causes in each run: the next pull request gives each cause a form of its own.

## Verification

At @@HEAD@@:

@@VERIFY@@

No changelog fragment: these are test files and CI, and no release ships them.

Checks: `dispatch results --issue INFRA-10563` at @@HEAD@@. No check of the issue applies to this branch.
