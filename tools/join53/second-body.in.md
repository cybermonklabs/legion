**Outcome:** an edit that waited in the document for an earlier one can no longer take the text past its 1 MiB limit, and its page is told which of its edits was not saved.

**Why:** #17019 holds each edit that lands at once to the limit. It can already read the recorded sizes of an edit that waits, but it records none, so such an edit still lands without the check (INFRA-7364).

**Change:**
- Dispatch records the sizes of an edit that waits. When the edit before it arrives, each waiting message is judged alone: the one that takes the text past 1 MiB is refused with 4413 `DOC_TOO_LARGE`, and the others are saved. The page is told, also when it connects again later, and keeps the edit in the browser.
- Text that an edit makes visible counts as its own, also where an earlier edit brought it in. One example is a letter typed into a link that held no text until then: the address of the link now stands in the text. A deletion inserts nothing that could be refused, so one that makes too much visible is answered as not saved, and the page keeps it.
- An edit is measured by the text that it leaves. Dispatch first asks what the edit can add at most. Only where that could pass the limit does it render the document to know. Typing in a document of 1 MB takes as long as before.
- Messages that land together cost what they delete from, and not the whole document each.
- A refusal or a landing looks up the waiting messages that it names, and no longer passes over every message that waits.
- The rows of a waiting edit that also deletes count towards the limit on the parts that their senders keep.
- A waiting edit is refused for its size only once the edits that it was judged beside are stored.
- When two people paste into one document at the same moment, the second paste is held to the limit with the first one counted. Its page connects again, and the paste is either saved or refused and kept in the browser.
- The limit on deletions that wait for their text holds for each page, also while the document takes in an edit from another process.
- A refusal that names many writers is stored in one statement.
- When a message needs too much work, an edit that waits goes with it only where the message repeats all that the edit inserts and deletes.
- When a document is open in more than one tab, an edit that Dispatch refused is sent again only when the person applies it. It stands once under Kept edits, and the edits that were not refused are saved without it.
- The sentence that says that an edit was not saved stays while the browser still holds an unsent edit of the document, also when another tab applies the edit and is refused.
- In a browser that cannot store edits, a read-only document says "kept only in this tab" about unsent edits, and no longer "saved in this browser".
- The Verification and Plan tabs now say "Edits typed now will not survive a reload." in a browser that cannot store edits, as the document's own page does.

**Proven by:** @PROVEN@

**Not proven:** production's rate of refusals; Firefox and Safari, since the browser cases use Chromium.

Checks: `dispatch results --issue INFRA-7364`, at `@HEAD@`.

Chain: follows #17019, which is on `main` as `@FIRST@`. It merges after #17019 has served alone.

## Production behavior delta

- **Database:** new rows of `doc_guarded_ranges` fill the columns that #17019 added. There is no migration.
- **Rollback:** once this build has served, roll back to #17019's build at most. An older one drops the recorded sizes when it splits a waiting edit's row, and the document can then fail to load. `ROLLBACK_FLOOR_COMMIT` and `processes.md` name that build.
- **An edit that waits while this build starts:** it has no recorded sizes, so it lands as it does today.
- **The charge of an open document:** a process that reads a waiting edit from the database now also charges the document for the parts that the sender still keeps.
- **ygo:** moves to `v1.55.1-legion.45`, which brings `SetWaitingCheck`. #22615 brings the same version to `main`.

## Contract change census

| Contract | Producers | Readers | What each reader needs |
| --- | --- | --- | --- |
| `doc_guarded_ranges`: `text_growth`, `visible_bytes`, `hidden_bytes`, `repeated_bytes`, `waiting_deletes`, `original`, `owed` | `docs/guarded_markers.go`, `docs/owed_parts.go`, `finishPruneStatement` in `docs/prune.go` | as in #17019 | Nothing. #17019's build reads and keeps them. An older build ignores them, which is why it must be gone before this one is deployed. |

**Searches:** @SEARCHES@

**Rollout order:** merge only after #17019's build serves everywhere and no pod of an older build remains.
