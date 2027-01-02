**Outcome:** Dispatch reads a text's links again from one queue, `refs_forms_owed`, and no server drains, seeds or relays into the eight other queues any more.

**Why:** Each release that changed how a link is read added a queue, a drain, a seed and a lease of its own, and none of them went away. INFRA-10507 removes the forms and the small second records that nothing needs.

**Change:**

- One duty drains one queue. Each row has a `rule`, and a server lists, counts and deletes only the rows of a rule that it knows, so a later release can add a rule without a new queue.
- A document whose questions changed waits in `refs_forms_owed` too, as a row of the kind `scope`. Two trigger functions write that row into both `refs_forms_owed` and `refs_grammar_owed`, so the release before this one still finds it.
- The update copies each text that waits in an old queue into `refs_forms_owed`, and owes each text of a kind that the last seed did not finish. Where something waited, it logs how many rows it copied as a PostgreSQL warning.
- **For an operator of another installation:** where the last seed has not finished a kind of text, the update reads every text of that kind, and writes of texts wait until that read ends. Nobody has timed this. `select kind from refs_one_source_seed_cursor where done_at is null` names such kinds. Production has none: all four were done on 28 December, so the update reads none of its 1.2 million comments and 520,000 documents for this.
- Since #11493, each message is a comment with the same id. The update owes that comment too, for each message that waits in an old queue and for each one that the last seed had not reached, because nothing later hands a message's row over. The queue's lists and count leave out rows of messages, as `main` does in each old queue.
- Each migration that locks a table of texts or `refs_forms_owed` waits 250 ms at most for its lock, and the runner tries again after a pause. The ten migrations run one after the other, so one write can wait behind several of them. The longest write in the measurement took 1.6 s.
- The copy first reads which kinds the last seed has not finished, and then copies. So the last batch of a seed that ends during the copy is owed: its rows are copied, or its kind is still on the list. `TestTheFormsQueueTakesTheLastBatchOfASeedThatEndsDuringTheCopy` holds this.
- **Do not run `rebuild-refs` from an older build during this release.** It deletes the `scope` rows of `refs_forms_owed`, which the older build does not know. A link is then missing if a question was written during that command and every older server stops before it reads its own copy of the row in `refs_grammar_owed`. `rebuild-refs` of the new build makes the link again. This comes from reading `goneSourceOwed` in `refs/rebuild.go` at v102.0.0 and v106.1.0, not from a run.
- The eight tables stay. The release before this one names them in each write of a text. Task `second-wave` deletes them.
- After a rollback, the release before logs `skipped a row of a kind it does not drain` for each `scope` row. It loses nothing, because it reads the same row in its own queue. The down file of `20270101050001` removes the rows.
- Posting a comment, an answer or a reply to a question sends the database one statement fewer: the one that settled the rows that the old queues relayed. `TestExpertPressStatementCounts` holds the new counts.
- An update that writes the same text of a comment or a question again no longer queues it. Only the dropped `block_grammar_owed` triggers did that, and nothing in the text had changed.

**Proven by:**

@@PROVEN@@

**Not proven:**

@@NOTPROVEN@@

The 24 rows of `refs_one_source_seed_owed` that production held had one cause, which #18863 repaired on `main`: the drain passed over a document with no new edit as if an edit waited. The queue fell to 0 during the roll of that release on 1 January. Nothing of them needed a move. `TestTheBlockIndexTakesADocumentWithNoChangeOfContentSinceItsVersion` in `docs/block_index_unchanged_document_test.go` covers the repair.

**To take this change back before it ran in production:** the commit `@@REVERTSHA@@` on the branch `scratch/INFRA-10507-ref-queues-revert` does it. A plain `git revert` does not work, because a database that ran the migrations, such as staging's, refuses a build that lacks them. So the program goes back, and each of the ten migrations keeps its name and does nothing. Such a database lacks only triggers and relays that older releases used, and the release before works without them: the two-build tests below run it alone on the new schema. Once the change has run in production, only a new migration repairs it.

## Contract change census

@@CENSUS@@

## Verification

@@VERIFICATION@@

Checks: `dispatch results --issue INFRA-10507` at @@HEAD@@
