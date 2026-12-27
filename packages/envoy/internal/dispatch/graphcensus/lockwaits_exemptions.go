package graphcensus

//lockwaits:exempt ["backfill_asks.go", "askFollowerRowsRead", "select f.ask_id::text, f.session_id, f.since from ask_followers f", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["backfill_asks.go", "writeAskFollowerBatch", "select f.ask_id::text, f.session_id, f.since from ask_followers f", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["backfill_block_refs.go", "HeldBlockRefRowsStatement", "select r.artifact_id::text, r.block_id, r.kind, r.to_kind, r.to_id from block_refs r", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["backfill_block_refs.go", "heldBlockRefRows", "select r.artifact_id::text, r.block_id, r.kind, r.to_kind, r.to_id from block_refs r", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["backfill_blocks.go", "HeldBlockRowsStatement", "order by d.artifact_id, d.block_id for update of d", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["backfill_blocks.go", "heldBlockRows", "order by d.artifact_id, d.block_id for update of d", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["orphans.go", "StateOrphanedGone", "select state from graph_nodes where kind = $1 and id = $2 for update", "a row lock whose answer its caller reads"]
