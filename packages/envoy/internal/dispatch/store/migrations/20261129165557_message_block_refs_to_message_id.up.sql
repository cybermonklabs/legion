-- pgmigrate:non-transactional
-- heldByABlock's probe of message_block_refs (refs/graph.go blockHolds) asks whether one of a
-- message's blocks holds a link to the target of the message's own mention: to_kind and to_id
-- compared with the mention's, and message_id with the mention's from_id read as a canonical uuid
-- in a sub-select of its own, a parameter of the probe. message_block_refs_to keys the message as
-- text, `message_id::text`, whose cast calls uuid_out, which is not leakproof: under row security
-- PostgreSQL uses no index for such a condition, so the request role keyed only to_kind and to_id
-- and tested the message in a filter after the policy, one read of every link to the target for
-- each probe (plan D6, group C; departure 19). This index keys the typed column itself, so each
-- probe is one index probe of one message's links to one target. message_block_refs_to stays: the
-- build before this one reads it.
-- It is built `concurrently`, outside the runner's transaction, because while a release rolls the
-- build before this one keeps serving and writes message_block_refs each time it indexes a
-- message's blocks: a plain build holds SHARE on the table for the length of one read of it, which
-- blocks those writes, and that read grows with the table. A concurrent build takes no lock that
-- blocks a write.
-- A failed concurrent build leaves an INVALID index of this name on message_block_refs, which the
-- runner drops with DROP INDEX CONCURRENTLY and builds again on the next attempt.
create index concurrently if not exists message_block_refs_to_message_id
  on message_block_refs (to_kind, to_id, message_id);
