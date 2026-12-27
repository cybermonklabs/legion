//go:build ignore

package legionbench

var unreadDeletes = map[string]UnreadDelete{
	"legionbench.resetConsumers": {Reason: "it truncates the tables of consumerTables the database holds (existingTables), the Legion facts " +
		"consumer's: issue_facts, issue_filings, issue_facts_cursor, issue_facts_computed and delivery_changes_pending",
		Code: map[string]string{
			"legionbench.resetConsumers": "e8926ed93c73a370",
			"legionbench.consumerTables": "21828c5f29249c17",
			"legionbench.existingTables": "82fd4a6f741c72ba",
		}},
}
