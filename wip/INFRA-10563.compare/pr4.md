**Outcome:** A change that makes the page's editor or Dispatch's server write a document wrong now fails in its own pull request, also for a document that only a page can make.

**Why:** The comparison judged what both sides read, and the Markdown that the server writes. Nothing judged the Markdown that the editor writes, so a save could change a word or a mark and every test still passed. New texts also met a known cause only by chance. INFRA-10563.

**Change:**
- `editor-writes.ts` writes each document with the editor, and both sides read that text back. A document that does not come back is the fault `editor's text`. The same holds for the server's text.
- The headless engine writes every text. The page's own editor writes one text in twenty and each page document. Where the two do not write the same text, the fault is `page's own text`.
- `page-documents.ts` makes documents that a page can hold and that no Markdown gives, such as bold that ends in a space. A kept one is a `.json` file in `testdata/diffcorpus`, and the first is `literal-signs-beside-two-lists.json`.
- `markdown-forms.ts` gives each known cause a form of its own, so each run draws each of them.
- A run that fails prints the shortest text of each fault, which it finds in up to four rounds, and the command that keeps that text or document as a fixed one.
- `compare-writers.ts`, `writers-report.ts`, `writers-span-marks.ts` and `gen/renderblocks` are gone. `scripts/e2e/dispatch-task-form-rows.sh` runs `differential.sh` in their place.

**Proven by:**
@@PROVEN@@

**Not proven:** the page's own editor writes a sample, because it takes more time for a text than the headless engine does. So a fault that only the page has, in a form that is rare, can pass one run. Page documents have no answer for `Parse`, for the display or for a stored version, since each of these starts from a text.

## Verification

At @@HEAD@@:

@@VERIFY@@

No changelog fragment: these are test files and CI, and no release ships them.

Checks: `dispatch results --issue INFRA-10563` at @@HEAD@@. No check of the issue applies to this branch.
