package docs

//lockwaits:exempt ["block_index_roll.go", "markVersionedDocuments", "with held as ( select b.artifact_id from document_block_versions b", "a lock inside a larger statement, ahead of the write or the read it guards"]
//lockwaits:exempt ["block_index_roll.go", "readEventsAfterCursor", "with held as ( select b.artifact_id from document_block_versions b", "a lock inside a larger statement, ahead of the write or the read it guards"]
//lockwaits:exempt ["decision_restore.go", "readState", "where a.issue_key = $1 and a.kind = 'question' order by a.id for no key update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["decision_step_catch_up.go", "catchUpAsk", "from asks where id = $1::uuid for no key update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["service.go", "lockSettlementCursor", "select pg_advisory_xact_lock(hashtext($1))", "a lock that keeps a bound of its own"]
