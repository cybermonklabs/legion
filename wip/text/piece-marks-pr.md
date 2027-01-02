**Outcome:** In a document upload or edit, each inline mark past the fifth on one piece of text counts as an element towards the limit of 65,536. A comment, a message or a read for display refuses nothing: it shows a text past the same limit as it is written, and keeps every block and the formatting of all other texts.

**Why:** A write counted an inline mark once, whatever the number of pieces of text that it lies on, while the tree that it makes holds the mark on each piece (INFRA-8402).

**Change:**

- In a write, a piece of text with seven marks on it, such as the `x` in seven opened `<span data-proof="comment">`, counts two elements more than before. Past the limit, the answer is the refusal of today for too many elements, and its text names the new weight.
- Five marks are free, because bold, italic, strikethrough and code inside a link are five. Text with ordinary formatting counts as before.
- A field and a display count these marks apart from their other elements. The texts of one comment or document share the limit, in the order in which they stand. The first text past it is read as it is written, and a later one that still fits is drawn.
- The attributes of annotation spans on the pieces of text have a limit of the size of the one on link addresses, by the same rule.
- The marks that only a stored document holds, such as people's comments, count nothing. So a document with many comments on a paragraph can be sent back and edited. `MeasureDocument` and the read-back of an edit count as before.

**Proven by:** The tests, their controls and the Bazel targets under Verification, at the head named there.

**Not proven:** How many stored documents hold a text past the limit: they have not been counted. Such a document is still read, and a whole upload of it is refused only when its spans are written out in the Markdown that is sent.

Chain: on `infra-8402/open-marks` (#23483) at `@@BASE@@`. It uses that change's walk over open marks, and its rule for a text that is read as it is written. I retarget it to `main` when #23483 has merged.

`DisplayTreeVersion` goes from 14 to 15, with one more row in the golden corpus.

## Verification

Each run is a Job of the remote test runner (`$LEGION_REMOTE_TEST`) on the build cluster.

@@RUNS@@

Checks: `dispatch results --issue INFRA-8402` at `@@HEAD@@`.

## Contract change census

No request or response changes its form, and no refusal gets a new code.

|Producer or reader|What changes|
|---|---|
|uploads, replacements, block edits, inline edits, table rows (`boundedMarks` readers)|the count of elements, and the sentence of the refusal that names each weight|
|comments, messages, a reply's quote, a block's references, footnote labels, the split into blocks (`fieldReader`)|a text past the limit is read as it is written|
|every read for display (`ReadForDisplay`)|the same|
|`MeasureDocument`, a stored document, a version, the read-back of an edit|nothing|

The readers are those of `git grep -nE 'boundedMarks|plainPastMarks|plainPastMarkLimits' -- packages/envoy ':!*_test.go'`.

Rollout: the server alone.
