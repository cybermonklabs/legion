//go:build ignore

package refs

var unreadDeletes = map[string]UnreadDelete{
	"refs.ItemIndexing.queueBlockRefs": {Reason: "its table is the refs table of an item kind's tables (ItemKind.tables: comment_block_refs, " +
		"message_block_refs or ask_block_refs), which planItemBlocks gives the indexing",
		Code: map[string]string{
			"refs.ItemIndexing.queueBlockRefs": "7708703f4afaf46f",
			"refs.ItemKind.tables":             "30e3f613ae5d6ac1",
			"refs.planItemBlocks":              "8850e51e3a58a6bf",
		}},
	"refs.OwedQueue.settleOwedStatement": {Reason: "its table is an owed queue's (OwedQueue.table, unexported), which only the queues package refs " +
		"declares name: the *_owed tables of the grammar and the forms rebuilds",
		Code: map[string]string{
			"refs.OwedQueue.settleOwedStatement": "57f355315e84f569",
			"refs.BlockGrammarOwed":              "ae30d64887f26653",
			"refs.RefsGrammarOwed":               "8e8f2e06c08b350c",
			"refs.RefsFormsOwed":                 "aaec976b9c043c8a",
			"refs.RefsStoreFormsOwed":            "e71d6ba455ae7a54",
			"refs.RefsResultFormsOwed":           "e360b98617915c36",
			"refs.RefsDecisionsFormsOwed":        "8ffc5ddee091fdd3",
			"refs.RefsDecisionsFormsSeedOwed":    "60f970c63b67ac14",
		}},
}
