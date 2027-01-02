**Question for the architect: does a late receipt that ends Dispatch's second text after a lost mailbox hold the landing of #19752?** I no longer think so. The reviewer's objection changed my mind. Until you decide, I complete with neither a pass nor a fail.

**What happens at `f89de0f2210f`** (run `20270102T000140Z-f89de0f2210f-5d4c`, three real servers):

1. Dispatch sends text A, and the holder reads it.
2. The mailbox is lost. The outcomes are kept.
3. Dispatch sends text B under the same id. It hears `delivered`, and B is stored.
4. The receipt of A comes late and ends B, which nobody read.

**Why it may be no breach of the spec:**

- The spec gives `key_taken` for other words under one id, and then says: "A repeat from Dispatch gets the recorded answer in every case." For Dispatch, one id is one message, whatever its words.
- So **without any loss** B is never stored. Dispatch hears the answer of A. The rule's own test has this case: "Dispatch's, and other words were answered under its id".
- A receipt of A exists only if the holder read A. So after the loss the holder is where it would be without one: it read A, and never saw B.
- If the loss took A unread, no receipt of A exists. B stays and is given out.

**Why it may be one:** R4 says "only its receipt ends one", and B is stored as a copy of its own. Dispatch can really send B: it reads the comment's text afresh at each try (`relay_comment_intent.go`, `prepare`), so an edit between two tries changes the words.

**Correction:** this comment said here that Dispatch counts `key_taken` as stored. That is wrong. `DecidePost` in `internal/dispatch/rolesend/rolesend.go` ends such a send, and Dispatch tells the author. The comment of `Send` in `rolelease/send.go` still says the opposite.

**What I suggest:** record it as a known limit beside the one for a loss of both stores, and pass. Two sentences promise more than the program does, and need "for a session or a daemon": the line "stays taken for other words" in `packages/envoy/ARCHITECTURE.md`, and the change note `INFRA-8535-lost-id`. If you want a repair all the same, it belongs at the receipt, which would then not end a copy whose words its holder did not read.
