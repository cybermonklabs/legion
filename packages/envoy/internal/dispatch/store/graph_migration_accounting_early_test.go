package store

import "testing"

func TestMigrationEarlyCallsRefuseCountersBelowTheirFloors(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, floor, counter, operation, function string }{
		{"append", "tuples_inserted_floor", accountingTupleCounter, accountingAppend("accounting#0000", 1), "graph_tx_append_tuples"},
		{"lock", "heads_updated_floor", accountingHeadCounter, accountingLock(accountingKeys(1, 1)), "graph_tx_lock_nodes"},
	} {
		t.Run(row.name, func(t *testing.T) {
			db := accountingStore(t)
			accountingRequireFloors(t, db)
			body := accountingOpenHeads("accounting#0000") + "update graph_transactions set " + row.floor + " = " + row.counter + " + 1 where id = current_setting('dispatch.graph_transaction')::uuid;"
			accountingRun(t, db, body+row.operation+accountingFinish, "GX011", row.function)
		})
	}
}

func TestMigrationSavepointRerequestsWithNoHeadWriteAreAllowed(t *testing.T) {
	t.Parallel()
	body := accountingOpenHeads("accounting#0000") + accountingSaveCounters("held") + "savepoint rerequest;" + accountingLock(accountingKeys(0, 1)) + "release savepoint rerequest;"
	body += accountingAssert(accountingCountersEqual("held"), "held-key request in a savepoint wrote a head") + accountingFinish
	accountingRun(t, accountingStore(t), body, "", "")
}

func TestMigrationHeldOrderUsesKindAndFullIDRatherThanEncodedKey(t *testing.T) {
	t.Parallel()
	body := accountingOpen(nil, []string{"a-", "a", "A"}, []string{"accounting#slash/id", "accounting#z", "accounting#quote\"\\\x01"})
	body += accountingAssert(`current_setting('dispatch.graph_held_nodes')::jsonb = to_jsonb(array[
		E'A/accounting#quote"\\\001', 'a/accounting#z', 'a-/accounting#slash/id'])`, "held order compared encoded keys instead of (kind,full id) in C order")
	accountingRun(t, accountingStore(t), body+accountingFinish, "", "")
}
