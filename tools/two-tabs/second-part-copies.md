Second part: two refused edits from two tabs give two entries (architect fa66c69e, 2 January). Not started.
Cause (read, not tested): each refused() stores a recovery row with the whole document without the refused edit. That row still holds the other tab's edit. When the server refuses that one too, planRefusal finds the recovery row tainted and parks it whole (recoveryParks), beside the ordinary row that already keeps the edit.
Idea: park a recovery row only if it holds refused content that no row set apart holds. For that, refused() also reads the document's rows that are set apart already (kept in the store by another tab), adds their deletions to `removed`, and drops a recovery row whose refused structs are all in them. A recovery row with content that only it holds still stays under Kept edits.
Tests: tester-3's two-tab probe (4 or 5 entries for 2 edits), the two tests of 92b88b58, and a deletion that only the recovery row holds.
Also open (reviewer-4): the words stay when the document has another kept edit.

## Tester-3, 11:49Z (ccb55a4d), for the second part if small
After a refused Apply in another tab, the open document keeps the link to the edit but loses the sentence with the reason (run 53290067063; at 3049876b it stayed). Apply takes the edit out of the kept ones for a moment, so the rule of 82ea9f21 in ProofDocument.tsx onPending sees kept === 0. Not a hold for #17019.
Body text: "The page on every tab" names e2e/edit-size.e2e.ts, which covers Spec and Verification; Plan is covered by tester-3's run 53290061995.

## Reviewer-4, 11:57Z (ac8ccbd3), for the second part
- packages/proof-editor/ARCHITECTURE.md:70 and packages/dispatch/ARCHITECTURE.md:27 say that only a later saved edit ends the size notice; since 82ea9f21 a count of no kept edit ends it too.
- onPending's `keptInTab === 0` rests on a wrong reason: pending-edits.ts `read` adds memory rows to the count, so an edit kept only in this tab is counted. The words can stay after such an edit is discarded. Checked in the source, 11:58Z. The control 53289435790 was red without the exception: find out what that test shows before removing it.

## Reviewer-4, 12:00Z (8c5c868b), deep review 602f7f0d..82ea9f21, by reading only; the architect decides on 1 and on the silent Apply
1. pending-sync.ts:425-427: an edit that fits can be refused. Two tabs, both with two edits that are too large, one with a third that replaces a long text by one of the same length. The repair takes the third edit's deletion out of the recovery copy, so the page sends the new text first. Repair: take out only the deletions that no edit outside the refused ones also carries. The test with the third edit must be red before that.
2. A refused edit can be saved later without Apply, from another tab's recovery copy, once the document is shorter.
3. Apply on a recovery copy that is still too large says nothing (KeptEdits.tsx:392: the outcome counts no dropped edit).
4. A late refusal in one tab can set apart an edit that the person just applied in another.
5. The page of kept edits keeps "It is kept in this browser" after another tab discards the edit.
6. pending-sync.ts:1288: one failed read of the store makes the page say that an edit could not be kept although it is.
