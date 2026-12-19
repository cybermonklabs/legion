package store

import (
	"fmt"
	"strconv"
	"testing"
)

func TestMigrationCloseRefusesNotesThatDoNotMatchTheCounters(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"cleared", "one_short", "one_extra", "duplicate", "missing_tuple", "foreign_tuple",
		"foreign_tuple_same_held_from_end",
		"wrong_who", "extra_who_field", "wrong_source_event", "subtransaction_xmin", "decimal", "string", "zero", "negative",
		"exponent", "overflow", "twenty_digits", "object", "null", "invalid_json", "over_byte_cap",
	} {
		t.Run(name, func(t *testing.T) {
			db := accountingStore(t)
			var foreign int64
			if name == "one_extra" || name == "foreign_tuple" {
				// Same service and source_event; only the committed tuple's xmin
				// distinguishes it from this migration's rows.
				if err := db.Pool.QueryRow(t.Context(), `insert into graph_tuples
					(from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					values ('block', 'foreign-note', 'title', 'value', 'foreign', now(),
					jsonb_build_object('kind', 'migration', 'id', 'migration:' || $1), 0) returning seq`, accountingFixture).Scan(&foreign); err != nil {
					t.Fatal(err)
				}
			}
			if name == "foreign_tuple_same_held_from_end" {
				// Preserve foreign_tuple's distinct from-end above. This arm holds
				// the committed tuple's from-end too, so C6 cannot mask removal of C4.
				if err := db.Pool.QueryRow(t.Context(), `insert into graph_tuples
					(from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					values ('block', 'accounting#0000', 'title', 'value', 'foreign', now(),
					jsonb_build_object('kind', 'migration', 'id', 'migration:' || $1), 0) returning seq`, accountingFixture).Scan(&foreign); err != nil {
					t.Fatal(err)
				}
			}
			body := accountingOpenHeads("accounting#0000")
			notes := ""
			switch name {
			case "wrong_who":
				body += accountingRawTuple(`'{"kind":"migration","id":"another-service"}'`, "0", "accounting#0000") + accountingNoteAllOwnTuples()
			case "extra_who_field":
				body += accountingRawTuple("("+accountingOwnWho()+"::jsonb || '{\"extra\":true}'::jsonb)::text", "0", "accounting#0000") + accountingNoteAllOwnTuples()
			case "wrong_source_event":
				body += accountingRawTuple(accountingOwnWho(), "1", "accounting#0000") + accountingNoteAllOwnTuples()
			case "subtransaction_xmin":
				body += "savepoint raw_tuple;" + accountingRawTuple(accountingOwnWho(), "0", "accounting#0000") + "release savepoint raw_tuple;"
				body += `select set_config('dispatch.graph_noted_seqs', jsonb_build_array(currval('graph_tuples_seq_seq'))::text, true);`
			default:
				body += accountingAppend("accounting#0000", 2)
				switch name {
				case "cleared":
					notes = "'[]'"
				case "one_short":
					notes = "(current_setting('dispatch.graph_noted_seqs')::jsonb - 1)::text"
				case "one_extra":
					notes = fmt.Sprintf("(current_setting('dispatch.graph_noted_seqs')::jsonb || jsonb_build_array(%d))::text", foreign)
				case "duplicate":
					notes = "jsonb_build_array(current_setting('dispatch.graph_noted_seqs')::jsonb->0, current_setting('dispatch.graph_noted_seqs')::jsonb->0)::text"
				case "foreign_tuple", "foreign_tuple_same_held_from_end":
					notes = fmt.Sprintf("jsonb_build_array(%d, current_setting('dispatch.graph_noted_seqs')::jsonb->1)::text", foreign)
				case "missing_tuple":
					notes = "jsonb_build_array(9223372036854775807::bigint, current_setting('dispatch.graph_noted_seqs')::jsonb->1)::text"
				case "decimal":
					notes = "'[' || (current_setting('dispatch.graph_noted_seqs')::jsonb->>0) || '.0, ' || (current_setting('dispatch.graph_noted_seqs')::jsonb->>1) || ']'"
				case "string":
					notes = "jsonb_build_array(current_setting('dispatch.graph_noted_seqs')::jsonb->>0, current_setting('dispatch.graph_noted_seqs')::jsonb->1)::text"
				case "exponent":
					notes = "'[' || (current_setting('dispatch.graph_noted_seqs')::jsonb->>0) || 'e0, ' || (current_setting('dispatch.graph_noted_seqs')::jsonb->>1) || ']'"
				case "zero", "negative", "overflow", "twenty_digits":
					bad := map[string]string{"zero": "0", "negative": "-1", "overflow": "9223372036854775808", "twenty_digits": "10000000000000000000"}[name]
					notes = "'[" + bad + ", ' || (current_setting('dispatch.graph_noted_seqs')::jsonb->>1) || ']'"
				case "object":
					notes = "'{}'"
				case "null":
					notes = "'null'"
				case "invalid_json":
					notes = "'[?'"
				case "over_byte_cap":
					// Keep the valid ids and every other invariant; only the text
					// length exceeds the inclusive 21002-byte cap.
					notes = "current_setting('dispatch.graph_noted_seqs') || repeat(' ', 21003 - octet_length(current_setting('dispatch.graph_noted_seqs')))"
				}
			}
			if notes != "" {
				body += "select set_config('dispatch.graph_noted_seqs', " + notes + ", true);"
			}
			accountingRun(t, db, body+accountingFinish, "GX011", "graph_tx_close")
		})
	}
}

func TestMigrationCanonicalNineteenDigitNotesReachTheByteBoundary(t *testing.T) {
	t.Parallel()
	for _, boundary := range []bool{false, true} {
		t.Run(strconv.FormatBool(boundary), func(t *testing.T) {
			body := `select setval('graph_tuples_seq_seq', 9223372036854774808, false);`
			body += accountingOpenHeads("accounting#0000") + accountingAppend("accounting#0000", 1000)
			body += accountingAssert("octet_length(current_setting('dispatch.graph_noted_seqs')) = 21000", "1000 canonical nineteen-digit notes did not occupy 21000 bytes")
			if boundary {
				body += `select set_config('dispatch.graph_noted_seqs', current_setting('dispatch.graph_noted_seqs') || '  ', true);`
				body += accountingAssert("octet_length(current_setting('dispatch.graph_noted_seqs')) = 21002", "valid notes did not reach the inclusive byte boundary")
			}
			accountingRun(t, accountingStore(t), body+accountingFinish, "", "")
		})
	}
}

func TestMigrationHeldCountReconcilesWithHeadUpdates(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, setup, rewrite, code string }{
		{"open_only", accountingOpenHeads("accounting#0000"), "", ""},
		{"open_and_lock", accountingOpenHeads("accounting#0000") + accountingLock(accountingKeys(1, 1)), "", ""},
		{"open_and_rerequest", accountingOpenHeads("accounting#0000") + accountingLock(accountingKeys(0, 1)), "", ""},
		{"thousand", accountingOpenHeads(accountingKeys(0, 1000)...), "", ""},
		{"cleared", accountingOpenHeads("accounting#0000") + accountingLock(accountingKeys(1, 1)), "'[]'", "GX011"},
		{"padded_unheld", accountingOpenHeads("accounting#0000"), "'[\"block/accounting#0000\", \"block/accounting#unheld\"]'", "GX011"},
		{"substituted_unheld", accountingOpenHeads("accounting#0000"), "'[\"block/accounting#unheld\"]'", "GX011"},
		{"reordered", accountingOpenHeads(accountingKeys(0, 2)...), "'[\"block/accounting#0001\", \"block/accounting#0000\"]'", "GX011"},
		{"duplicate", accountingOpenHeads(accountingKeys(0, 2)...), "'[\"block/accounting#0000\", \"block/accounting#0000\"]'", "GX011"},
		{"not_array", accountingOpenHeads("accounting#0000"), "'{}'", "GX011"},
		{"not_strings", accountingOpenHeads("accounting#0000"), "'[1]'", "GX011"},
		{"no_separator", accountingOpenHeads("accounting#0000"), "'[\"block\"]'", "GX011"},
		{"invalid_json", accountingOpenHeads("accounting#0000"), "'[?'", "GX011"},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := row.setup
			if row.rewrite != "" {
				body += "select set_config('dispatch.graph_held_nodes', " + row.rewrite + ", true);"
			}
			accountingRun(t, accountingStore(t), body+accountingFinish, row.code, "graph_tx_close")
		})
	}
	for _, name := range []string{"wrong_locked_xid", "deleted_head", "large_id_without_byte_cap"} {
		t.Run(name, func(t *testing.T) {
			body := ""
			code := "GX011"
			switch name {
			case "wrong_locked_xid":
				body = accountingOpenHeads("accounting#0000") + `delete from graph_node_heads where kind = 'block' and id = 'accounting#0000';
					insert into graph_node_heads (kind, id, locked_xid) values ('block', 'accounting#0000', null);`
			case "deleted_head":
				body = accountingOpenHeads("accounting#0000") + `delete from graph_node_heads where kind = 'block' and id = 'accounting#0000';`
			case "large_id_without_byte_cap":
				// Held ids have no cumulative byte cap. Keep the indexed id below
				// PostgreSQL's index-entry limit but the whole list above 21002 bytes.
				ids := accountingKeys(0, 30)
				for i := range ids {
					ids[i] += fmt.Sprintf("/%0800d", i)
				}
				body = accountingOpenHeads(ids...)
				code = ""
			}
			accountingRun(t, accountingStore(t), body+accountingFinish, code, "graph_tx_close")
		})
	}
}

func TestMigrationAppendFromEndMustBeHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, setup, from, code, function string }{
		{"held_at_open", accountingOpenHeads("accounting#0000"), "accounting#0000", "", ""},
		{"held_lazily", accountingOpenHeads() + accountingLock(accountingKeys(0, 1)), "accounting#0000", "", ""},
		{"unheld", accountingOpenHeads("accounting#0000"), "accounting#0001", "GX006", "graph_tx_append_tuples"},
		{"forged_held_list", accountingOpenHeads("accounting#0000") + `select set_config('dispatch.graph_held_nodes', '["block/accounting#0001"]', true);`, "accounting#0001", "GX006", "graph_tx_append_tuples"},
		{"cleared_list_does_not_refuse_append", accountingOpenHeads("accounting#0000") + `select set_config('dispatch.graph_held_nodes', '[]', true);`, "accounting#0000", "GX011", "graph_tx_close"},
	} {
		t.Run(row.name, func(t *testing.T) {
			accountingRun(t, accountingStore(t), row.setup+accountingAppend(row.from, 1)+accountingFinish, row.code, row.function)
		})
	}
	t.Run("unheld_refusal_has_no_insert", func(t *testing.T) {
		body := accountingOpenHeads("accounting#0000") + accountingRefusalWithoutEffects(accountingAppend("accounting#0001", 1), "GX006") + accountingFinish
		accountingRun(t, accountingStore(t), body, "", "")
	})
	t.Run("close_checks_tuple_membership", func(t *testing.T) {
		body := accountingOpenHeads("accounting#0000") + accountingRawTuple(accountingOwnWho(), "0", "accounting#0001") + accountingNoteAllOwnTuples() + accountingFinish
		accountingRun(t, accountingStore(t), body, "GX006", "graph_tx_close")
	})
}

func TestMigrationCloseUsesTheInsertedFloors(t *testing.T) {
	t.Parallel()
	db := accountingStore(t)
	accountingRequireFloors(t, db)
	body := accountingOpenHeads("accounting#0000") + accountingAppend("accounting#0000", 600)
	// Keep the current row's forged H consistent with the actual held list. A
	// close that trusts the changed floors would then accept both reconciliations.
	body += `update graph_node_heads set locked_xid = pg_current_xact_id() where kind = 'block' and id = 'accounting#0000';`
	body += `update graph_transactions set tuples_inserted_floor = tuples_inserted_floor + 600,
		heads_updated_floor = heads_updated_floor + 1 where id = current_setting('dispatch.graph_transaction')::uuid;
		select set_config('dispatch.graph_noted_seqs', '[]', true);`
	body += accountingAppend("accounting#0000", 600) + accountingFinish
	accountingRun(t, db, body, "GX011", "graph_tx_close")
}

func TestMigrationCloseRefusesAChangedOrMissingIdentityRow(t *testing.T) {
	t.Parallel()
	// Every ordinary data column, including the nullable ones, has a mutation arm.
	mutations := map[string]string{
		"id": "gen_random_uuid()", "xid": "'1'::xid8", "opened_at": "opened_at + interval '1 second'",
		"writer_kind": "'service'", "person_id": "'changed'", "session_id": "'changed'",
		"session_proven": "true", "acting_credential_id": "'changed'", "service": "'migration:changed'",
		"summary": "'changed'", "seq_floor": "seq_floor + 1", "event_floor": "event_floor + 1",
		"node_mode_events": "not node_mode_events", "protocol": "protocol + 1", "discovery": "'scan'",
		"tuples_inserted_floor": "tuples_inserted_floor + 1", "heads_updated_floor": "heads_updated_floor + 1",
	}
	for column, expression := range mutations {
		t.Run(column, func(t *testing.T) {
			db := accountingStore(t)
			accountingRequireFloors(t, db)
			// Preserve the table's existing cross-column shape checks so that the
			// deferred close, not a CHECK constraint, is the only refusing guard.
			set := column + " = " + expression
			switch column {
			case "person_id", "session_id", "session_proven":
				set += ", writer_kind = 'person', discovery = 'scan', tuples_inserted_floor = null, heads_updated_floor = null"
			case "writer_kind", "discovery":
				set = "writer_kind = 'service', discovery = 'scan', tuples_inserted_floor = null, heads_updated_floor = null"
			}
			body := accountingOpenHeads("accounting#0000") + "update graph_transactions set " + set + " where id = current_setting('dispatch.graph_transaction')::uuid;" + accountingFinish
			accountingRun(t, db, body, "GX011", "graph_tx_close")
		})
	}
	t.Run("deleted", func(t *testing.T) {
		body := accountingOpenHeads("accounting#0000") + `delete from graph_transactions where id = current_setting('dispatch.graph_transaction')::uuid;` + accountingFinish
		accountingRun(t, accountingStore(t), body, "GX011", "graph_tx_close")
	})
}
