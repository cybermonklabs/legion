**Outcome:** each list and each count of links reads one table, `text_links`, each save writes the links of its text there alone, and a passage is cut from the text when a list is read. So a link stands once for the server, and no list waits for a job that stores passages.

**Why:** a link stood in up to two of four tables and in the facts of the graph, and two copies can differ (INFRA-10504). #21870 filled `text_links` beside them. This change moves the reads and the writes over, and keeps the old tables right for the build before.

**Change:**
- A save looks up its links in `text_links` and writes only the ones that it adds, drops or dates.
- The two newest readers moved over too: the search for an issue key (`refs/closure.go`) and the page of a node (`refs/node_edges.go`).
- Triggers on `text_links` write the same change into `refs`, `block_refs`, `comment_block_refs`, `ask_block_refs` and the facts, in the same transaction. So a server of the build before reads right, in the roll and after a rollback.
- `dispatch migrate` ends the copy that #21870 began: it builds each text that is still open. `/readyz` names `pass text-links-copy` until that is done. Once this build serves alone, the jobs of `text_links` and of `text_editions` each begin their daily comparison anew, and the next release waits for both.
- The API names a part of a question, a part of a comment and a finding of a lens `block`. Before, some answers said `ask_block`, `comment_block` or `lens_block`.
- The job that stored passages is gone, with its lease.

**Proven by:**
- `TestBothBuildsSaveTheSameTextsInTurn`: a server of each build saves the same texts in turn, also while `dispatch migrate` runs, and the comparison finds nothing.
- `TestTheBuildBeforeReadsALinkThatHasNoPosition`: a document that records no event, such as one of a session, gives its links no position. The build before reads them too. Without the two lines of the trigger that the test is about, it reads none.
- `TestNoStatementNamesAnOldLinkTable` reads the server's code, and `TestOnlyKnownFunctionsNameAnOldLinkTable` the functions, views and policies of the database. Only the copy job, its comparison, `dispatch migrate`, the lists of rights, the triggers and three functions that keep messages and comments alike name an old table. So a new reader of one fails here, not when the next release drops them.
- `TestTextLinksWriter` and `TestTextLinksWriterOfADocument`: each kind of text and each change of its links.
- `TestTheWorkOfAWriteGrowsWithItsListsAlone`: no write of links reads more than its own links, also with statistics that are wrong or missing.
- The largest document, 208,650 links, on the build cluster (one run with every step right, three for most of them): the job marks the text and builds it in its next round, 213 steps in 8.3 s, the longest 0.06 s. `dispatch migrate` builds it in 15.9 s. A comparison takes 6 to 14 s, and finds nothing after each of them. With a tenth of the links taken out it finds the text, and the repair in `backfills.md` mends it.
- A save of a text that is still open builds it first. On the cluster, three runs each: 0.1 s for 2,500 links, 0.5 s for 10,000, 1.2 to 1.3 s for 25,000, 2.6 to 2.7 s for 50,000 and 5.8 to 6.4 s for 100,000. So about 55,000 links pass the limit of 3 s.
- What the triggers from new to old cost a save: see the table under "Verification". The longest statement of a save is the one that gives the links their event. For a new issue with 208,650 links it took at most 26.5 s of its limit of 150 s, for a comment 13.6 s of 30 s.

**Not proven:**
- No run on a copy of production's database.
- In the roll, and after a rollback, the comparison of the build before takes the new kind names for differences. The comparison of this build takes those marks away.
- In the roll, a page of one build that reads a server of the other can leave a finding out of "Referenced by", or call it "Artifact".
- The comparison of one text with 208,650 links that differs holds the lock of that text for 2.7 s. A larger one could pass the limit of 3 s.
- A row of `block_refs` that names no node, which only a release from before the graph wrote, keeps none and has no fact. `text_links` holds the link, so this build lists it.
- The trigger leaves `block_refs.to_types` empty. The build before reads it only in a row that names no node, which this release writes only for a link that has no position, for a block whose address is over 1,024 bytes, or for one whose node does not stand yet. After a rollback such a block's pointer to a block of a wrong type would be listed.
- `text_links` has the key columns `project_key`, `owner` and `parties`. They stay empty, as in #21870, and no policy reads them. So the key fill gets no case for the links here: INFRA-10020 adds the stamp, the fill and the policy together.

## For the reviewer

- **The slow save of a very large text is accepted** ([decision](dispatch://INFRA-10504/comment/b8f0f216-3051-4b8e-867f-4ec49cefa539)): the triggers stay as they are until the release that drops the old tables.
- **The old names stay** in the old tables, the facts, `graph_ties` and the node registry. They are translated at two places alone: where `text_links` is read or written, and in the API.
- **Lock order:** only the holder of a text's lock writes the facts of its links. So the trigger may write them before the event is appended.
- **Two migrations run SQL from text.** Each of the five statements was read for `migrationsReadByHand`, and none writes a projected table. The guard now takes a function of the database too when its body stands word for word in a migration that was read so.

## Contract change census

Searches: `git grep -nE 'ask_block|comment_block|lens_block'` and `git grep -nE '\b(refs|block_refs|comment_block_refs|ask_block_refs)\b'` over the whole repository.

|Contract|Producer|Reader|
|---|---|---|
|`kind` of a part of a question, a part of a comment or a finding in the API: now `block`|the server's lists of links and node reads (`refs/text_links_names.go`)|`packages/dispatch/web/src/features/refs/referenced-by-kinds.ts` reads `block`, and knows a finding by the `lens/` that its address begins with; `packages/contracts` states the one name, and `dispatch-api-history-absent.ts` reads an older answer. No reader in `pi-envoy`, `pi-legion`, `claude-envoy`, `pi-shared` or the daemon names an old kind. An address keeps its form, so a request that names a node does not change|
|`text_links`|each save (`refs/text_links_write.go`)|the lists and counts of links, `graph_ties`, `dispatch census --store`|
|`refs`, `block_refs`, `comment_block_refs`, `ask_block_refs` and the facts of the links|the triggers `text_links_back_*` of `20270102080002`; for a part with a decision `20270102080003`|a server of the build before. This build reads none of the four tables|
|`table_copies`, `table_copy_open`|`dispatch migrate`, the triggers, the daily comparison|the same; `/readyz` names `pass text-links-copy` until each text is built; an operator, as `backfills.md` says|
|the lease `reference excerpt reconciliation`, `store.ConnectionsPerProcess` (one lower)|none: the loop is gone|`dispatchConnectionsPerPod` of the infra component changes with it|

Rollout: `dispatch migrate` runs before the new servers serve, as in each release. No other order. A rollback is an image rollback: the build before reads the four tables, which the triggers keep right.

## Verification

**Saves with the triggers from new to old, and without them.** Measured at the server's API on the build cluster with an empty database beside them. "Rounds" are runs of the same save in turn with and without.

|Save|Links|With|Without|Rounds|
|---|---|---|---|---|
|document, 1 of 100 links changed|100|34.1 ms (median)|32.5 ms|84 and 96 saves|
|document, 50 of 100 links changed|100|88.6 ms (median)|63.6 ms|84 and 96 saves|
|new comment|1,600|0.22 to 0.28 s|0.12 to 0.18 s|6|
|every link of a comment edited|1,600|0.25 to 0.35 s|0.12 to 0.15 s|6|
|new issue|7,500|1.6 to 1.7 s|0.7 to 0.8 s|6|
|new comment|25,740|2.7 s|1.3 s|1|
|every link of a comment edited|25,740|3.7 s|1.8 s|1|
|new issue|25,740|5.0 s|2.0 s|1|
|new comment|208,650|25.0 to 26.2 s|11.0 s|4 and 1|
|every link of a comment edited|208,650|33.2 to 34.2 s|14.6 s|4 and 1|
|new issue|208,650|40.9 to 45.4 s|13.6 s|4 and 1|
|upload of a document|208,650|1.0 s|1.2 s|1|

The index of an uploaded document runs in a pass after the save. The longest wait for the document's lock in that pass was 2.9 s.

**Suites**, on the build cluster: SUITES

Checks: `dispatch results --issue INFRA-10504` at HEAD.
