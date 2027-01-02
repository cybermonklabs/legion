Review 6589977159 on #17019 (approve, 12:21Z): smaller findings for the second pull request.
1-4, 5, 6: in second-pages commit 1 (f026470c).
7. pending-sync.ts: refusedUnread and refused build the same plan twice and read the result by position. One function that takes the stored rows removes the copy. storedSeqs and storedKeys are then one set.
8. If the document has another kept edit, the sentence stays after the refused edit is discarded in another tab.
9. UnsentEditsLine.tsx:39: for a read-only document the line says "saved in this browser" also where the browser cannot store edits.
10. KeptEdits.tsx: the document's name is asked for although only an unlisted row exists. The type still allows a refusal without a notice. The panel stays closed where the browser's store fails. Discarding any kept edit takes the sentence away.
11. KeptEdits.test.tsx:976: the mock of getArtifact is not used. In TestARefusalThatFollowsFromAnUnstoredOneIsNotStored, release stays open if Until fails.
Cases open in comment 5a0b75ee: an edit that Dispatch's own editor does not write; the edit that waited; 3 and 4 (in commit 1).
