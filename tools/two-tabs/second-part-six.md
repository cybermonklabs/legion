Reviewer-4, 12:01Z (10ef9b0c): six findings of the last deep review, for the second pull request. Envoy only. The architect decided that none holds #17019. All by reading, none run: each test red first. Lines at 82ea9f21, packages/proof-editor/src/pending-sync.ts unless named.
1. An edit that fits is refused (:425-427). A recovery copy that holds a refused edit loses all its deletions, also that of an independent replacement.
   Test: tabs A and B hold the too large X and Y; B also T, which replaces a long text by one of the same length. Both get the refusal of X. Open a page, refuse Y, open again. Check each message it sends, in order: none may make the text longer by T. Extend pending-sync.test.ts:3305.
   Repair: leave in the copy each deletion that an edit outside the refused ones also carries.
2. Apply on a recovery copy that is still too large says nothing (:1299-1304, KeptEdits.tsx:392, ProofDocument.tsx:1203). Outcome is dropped 0; both pages speak only above 0.
   Test: apply a recovery copy that stands alone in the list and refuse it. The page must say not saved, why, and where kept. pending-sync.test.ts:2587 expects outcome(0, true) today.
3. A refused edit is saved later without Apply (:1202-1225). Another tab's recovery copy still carries an edit that the first tab set apart.
   Test: steps of pending-sync.test.ts:2559 to 2584, then let the server take everything. Nothing of the second edit may be sent.
4. A late refusal sets apart an edit that was just applied (:1210-1236). Apply stores the same content under a new key; the older refusal finds it by content.
   Test: two tabs hold one edit, the first sets it apart. Apply it in a third tab, only then let the second handle its refusal. The applied edit must still be sent; the outcome counts one edit, not two.
5. The page of kept edits goes on saying "It is kept in this browser" (KeptEdits.tsx:400-408).
   Test: after a refusal there, report a count of no kept edit, as another tab's Discard does. The sentence must go.
6. "It could not be kept in this browser" although it is (:1288). A failed read of the store counts as zero.
   Test: another tab has set the edit apart, and parkedOf fails once. The page must not say that the edit is lost.
