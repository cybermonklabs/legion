**Outcome:** each list and each count of links reads one table, `text_links`, each save writes the links of its text there alone, and a passage is cut from the text when a list is read. So a link stands once for the server, and no list waits for a job that stores passages.

**Why:** a link stood in up to two of four tables and in the facts of the graph, and two copies can differ (INFRA-10504). #21870 filled `text_links` beside them. This change moves the reads and the writes over, and keeps the old tables right for the build before.

**Change:**
- A save looks up its links in `text_links` and writes only the ones that it adds, drops or dates.
- Triggers on `text_links` write the same change into `refs`, `block_refs`, `comment_block_refs`, `ask_block_refs` and the facts, in the same transaction. So a server of the build before reads right, in the roll and after a rollback.
- `dispatch migrate` ends the copy that #21870 began: it builds each text that is still open. `/readyz` names `pass text-links-copy` until that is done. Once this build serves alone, the daily comparison begins again.
- The API names a part of a question, a part of a comment and a finding of a lens `block`. Before, some answers said `ask_block`, `comment_block` or `lens_block`.
- The job that stored passages is gone, with its lease.

**Proven by:**
- `TestBothBuildsSaveTheSameTextsInTurn`: a server of each build saves the same texts in turn, also while `dispatch migrate` runs, and the comparison finds nothing.
- `TestTextLinksWriter` and `TestTextLinksWriterOfADocument`: each kind of text and each change of its links.
- `TestTheWorkOfAWriteGrowsWithItsListsAlone`: no write of links reads more than its own links, also with statistics that are wrong or missing.
- The largest document, 208,650 links, on the build cluster (one run with every step right, three for most of them): the job marks the text and builds it in its next round, 213 steps in 8.3 s, the longest 0.06 s. `dispatch migrate` builds it in 15.9 s. A comparison takes 6 to 14 s, and finds nothing after each of them. With a tenth of the links taken out it finds the text, and the repair in `backfills.md` mends it.
- A save of a text that is still open builds it first. On the cluster, three runs each: 0.1 s for 2,500 links, 0.5 s for 10,000, 1.2 to 1.3 s for 25,000, 2.6 to 2.7 s for 50,000 and 5.8 to 6.4 s for 100,000. So about 55,000 links pass the limit of 3 s.
- A save with the triggers from new to old and without them, on the cluster, one run each. With 25,740 links: a new issue 5.0 s and 2.0 s, a new comment 2.7 s and 1.3 s, every link of a comment edited 3.7 s and 1.8 s. With 208,650 links: 40.9 s and 13.6 s, 25.0 s and 11.0 s, 33.2 s and 14.6 s. An upload of a document of that size takes 1.0 s and 1.2 s, and the longest wait for its lock in the pass after it was 2.9 s.

**Not proven:**
- No run on a copy of production's database.
- In the roll, and after a rollback, the comparison of the build before takes the new kind names for differences. The comparison of this build takes those marks away.
- In the roll, a page of one build that reads a server of the other can leave a finding out of "Referenced by", or call it "Artifact".
- The comparison of one text with 208,650 links that differs holds the lock of that text for 2.7 s. A larger one could pass the limit of 3 s.
- A row of `block_refs` that names no node, which only a release from before the graph wrote, keeps none and has no fact. `text_links` holds the link, so this build lists it.
- The trigger leaves `block_refs.to_types` empty. The build before reads it only in a row that names no node, which this release writes only for a block whose address is over 1,024 bytes, or whose node does not stand yet. After a rollback such a block's pointer to a block of a wrong type would be listed.
