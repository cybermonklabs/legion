package store

import (
	"fmt"
	"slices"
	"testing"
)

type accountingGuardRow struct {
	name, kind, body, code, function string
}

func accountingExpectedEffects(tuples, heads int) string {
	return accountingAssert(fmt.Sprintf("%s - (current_setting('accounting.budget_start')::jsonb->>0)::bigint = %d", accountingTupleCounter, tuples), "budget boundary did not insert the expected T tuples") +
		accountingAssert(fmt.Sprintf("%s - (current_setting('accounting.budget_start')::jsonb->>1)::bigint = %d", accountingHeadCounter, heads), "budget boundary did not update the expected H heads") +
		accountingAssert(fmt.Sprintf("jsonb_array_length(coalesce(nullif(current_setting('dispatch.graph_noted_seqs', true), ''), '[]')::jsonb) = %d", tuples), "budget boundary noted-list length differs from T") +
		accountingAssert(fmt.Sprintf("jsonb_array_length(current_setting('dispatch.graph_held_nodes')::jsonb) = %d", heads), "budget boundary held-list length differs from H")
}

func accountingGuardRows() []accountingGuardRow {
	one := accountingSaveCounters("budget_start") + accountingOpenHeads("accounting#0000")
	thousand := accountingSaveCounters("budget_start") + accountingOpenHeads(accountingKeys(0, 1000)...)
	heads := one + accountingLock(accountingKeys(1, 600)) + accountingLock(accountingKeys(601, 399))
	appendOne := accountingAppend("accounting#0000", 1)
	appendThousand := accountingAppend("accounting#0000", 1000)
	rawHead := `insert into graph_node_heads (kind, id, locked_xid) values ('block', 'accounting#1000', pg_current_xact_id());
		update graph_node_heads set locked_xid = pg_current_xact_id() where kind = 'block' and id = 'accounting#1000';
		select set_config('dispatch.graph_held_nodes', (select jsonb_agg(kind || '/' || id order by kind collate "C", id collate "C")::text
			from graph_node_heads where locked_xid = pg_current_xact_id()), true);`
	return []accountingGuardRow{
		{"T_boundary_1000_H_1", "budget", one + appendThousand + accountingExpectedEffects(1000, 1) + accountingFinish, "", ""},
		// Both calls are below 1,000. Neither a per-call guard nor the H budget
		// can refuse this fault arm; together the two T guards are its only refusal.
		{"T_cumulative_600_plus_401_H_1", "budget", one + accountingAppend("accounting#0000", 600) + accountingAppend("accounting#0000", 401) + accountingFinish, "GX007", "graph_tx_append_tuples"},
		{"T_close_only_1001_H_1", "budget", one + appendThousand + accountingRawTuple(accountingOwnWho(), "0", "accounting#0000") + accountingNoteAllOwnTuples() + accountingFinish, "GX007", "graph_tx_close"},
		{"H_boundary_1000_T_1", "budget", heads + appendOne + accountingExpectedEffects(1, 1000) + accountingFinish, "", ""},
		{"H_cumulative_1_plus_600_plus_400_T_1", "budget", one + accountingLock(accountingKeys(1, 600)) + accountingLock(accountingKeys(601, 400)) + appendOne + accountingFinish, "GX007", "graph_tx_lock_nodes"},
		{"H_close_only_1001_T_1", "budget", heads + rawHead + appendOne + accountingFinish, "GX007", "graph_tx_close"},
		{"documents_boundary_1000", "sole guard", accountingSaveCounters("budget_start") + accountingOpen(accountingKeys(0, 1000), nil, nil) + accountingExpectedEffects(0, 0) + accountingAssert("(select count(*) from graph_document_gates) = 1000", "document boundary did not take exactly 1000 gates") + accountingFinish, "", ""},
		{"documents_refuse_1001_T_0_H_0", "sole guard", accountingOpen(accountingKeys(0, 1001), nil, nil) + accountingFinish, "GX007", "graph_tx_open"},
		{"open_pairs_boundary_1000_duplicates", "redundant per-call", accountingSaveCounters("budget_start") + accountingOpenHeads(accountingRepeat("accounting#0000", 1000)...) + appendOne + accountingExpectedEffects(1, 1) + accountingFinish, "", ""},
		{"open_pairs_refuse_1001_duplicates", "redundant per-call", accountingOpenHeads(accountingRepeat("accounting#0000", 1001)...) + appendOne + accountingFinish, "GX007", "graph_tx_open"},
		{"lock_pairs_boundary_1000_duplicates", "redundant per-call", one + accountingLock(accountingRepeat("accounting#0000", 1000)) + appendOne + accountingExpectedEffects(1, 1) + accountingFinish, "", ""},
		{"lock_pairs_refuse_1001_duplicates", "redundant per-call", one + accountingLock(accountingRepeat("accounting#0000", 1001)) + appendOne + accountingFinish, "GX007", "graph_tx_lock_nodes"},
		{"append_call_boundary_1000", "redundant per-call", one + appendThousand + accountingExpectedEffects(1000, 1) + accountingFinish, "", ""},
		{"append_call_refuse_1001", "redundant per-call", one + accountingAppend("accounting#0000", 1001) + accountingFinish, "GX007", "graph_tx_append_tuples"},
		{"held_rerequest_at_H_1000", "deduplication", thousand + accountingSaveCounters("held") + accountingLock(accountingKeys(0, 1000)) + accountingAssert(accountingCountersEqual("held"), "re-requesting 1000 held keys updated a head") + appendOne + accountingExpectedEffects(1, 1000) + accountingFinish, "", ""},
	}
}

func TestMigrationAccountingGuardInventory(t *testing.T) {
	t.Parallel()
	// These names are independent of the fixture table. Adding or losing a guard
	// requires an explicit decision about its boundary and isolated fault arm.
	want := map[string]string{
		"T_boundary_1000_H_1":                  "budget",
		"T_cumulative_600_plus_401_H_1":        "budget",
		"T_close_only_1001_H_1":                "budget",
		"H_boundary_1000_T_1":                  "budget",
		"H_cumulative_1_plus_600_plus_400_T_1": "budget",
		"H_close_only_1001_T_1":                "budget",
		"documents_boundary_1000":              "sole guard",
		"documents_refuse_1001_T_0_H_0":        "sole guard",
		"open_pairs_boundary_1000_duplicates":  "redundant per-call",
		"open_pairs_refuse_1001_duplicates":    "redundant per-call",
		"lock_pairs_boundary_1000_duplicates":  "redundant per-call",
		"lock_pairs_refuse_1001_duplicates":    "redundant per-call",
		"append_call_boundary_1000":            "redundant per-call",
		"append_call_refuse_1001":              "redundant per-call",
		"held_rerequest_at_H_1000":             "deduplication",
	}
	seen := map[string]bool{}
	for _, row := range accountingGuardRows() {
		if seen[row.name] || want[row.name] != row.kind {
			t.Errorf("unclassified or duplicate accounting guard %q (%s)", row.name, row.kind)
		}
		seen[row.name] = true
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("accounting guard %q has no runner fixture", name)
		}
	}
}

func TestMigrationProtocolBoundsAreEnforcedByTheRunner(t *testing.T) {
	t.Parallel()
	for _, row := range accountingGuardRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Logf("guard classification: %s", row.kind)
			accountingRun(t, accountingStore(t), row.body, row.code, row.function)
		})
	}
}

func TestMigrationBudgetRefusalsHaveNoEffect(t *testing.T) {
	t.Parallel()
	one := accountingOpenHeads("accounting#0000")
	for _, row := range []struct{ name, setup, operation string }{
		{"T_cumulative", one + accountingAppend("accounting#0000", 600), accountingAppend("accounting#0000", 401)},
		{"H_cumulative", one + accountingLock(accountingKeys(1, 600)), accountingLock(accountingKeys(601, 400))},
		{"documents", "", accountingOpen(accountingKeys(0, 1001), nil, nil)},
		{"open_pairs_redundant", "", accountingOpenHeads(accountingRepeat("accounting#0000", 1001)...)},
		{"lock_pairs_redundant", one, accountingLock(accountingRepeat("accounting#0000", 1001))},
		{"append_call_redundant", one, accountingAppend("accounting#0000", 1001)},
	} {
		t.Run(row.name, func(t *testing.T) {
			accountingRun(t, accountingStore(t), row.setup+accountingRefusalWithoutEffects(row.operation, "GX007")+accountingFinish, "", "")
		})
	}
}

func TestMigrationCumulativeBoundIgnoresTheNoteList(t *testing.T) {
	t.Parallel()
	for _, notes := range []string{"cleared", "kept", "foreign"} {
		t.Run(notes, func(t *testing.T) {
			db := accountingStore(t)
			rewrite := ""
			switch notes {
			case "cleared":
				rewrite = `select set_config('dispatch.graph_noted_seqs', '[]', true);`
			case "foreign":
				var foreign int64
				if err := db.Pool.QueryRow(t.Context(), `insert into graph_tuples
					(from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					values ('person', 'foreign-note', 'title', 'value', 'foreign', now(), '{}', 0) returning seq`).Scan(&foreign); err != nil {
					t.Fatal(err)
				}
				rewrite = fmt.Sprintf("select set_config('dispatch.graph_noted_seqs', '[%d]', true);", foreign)
			}
			body := accountingOpenHeads("accounting#0000") + accountingAppend("accounting#0000", 600) + rewrite
			body += accountingCounterNotice("before the second 600-tuple append, notes " + notes)
			body += accountingAppend("accounting#0000", 600) + accountingFinish
			// Baseline selector: the old writable-note-length implementation commits
			// this cleared-list case. No new Go API or SQL column is needed to reach it.
			accountingRun(t, db, body, "GX007", "graph_tx_append_tuples")
		})
	}
}

func TestMigrationHeldRequestsUseDistinctKeysAndCOrder(t *testing.T) {
	t.Parallel()
	ids := []string{"accounting#z", "accounting#a/with/slash", "accounting#Z", "accounting#a/with/slash"}
	want := slices.Clone(ids[:3])
	slices.Sort(want)
	body := accountingOpenHeads(ids...) + accountingSaveCounters("duplicates") + accountingLock(ids)
	body += accountingAssert(accountingCountersEqual("duplicates"), "duplicate held-key requests moved h")
	body += accountingAssert(fmt.Sprintf("current_setting('dispatch.graph_held_nodes')::jsonb = to_jsonb(%s)", accountingArray([]string{"block/" + want[0], "block/" + want[1], "block/" + want[2]})), "held list is not distinct (kind,id) C order with full ids")
	body += accountingAppend(ids[0], 1) + accountingFinish
	accountingRun(t, accountingStore(t), body, "", "")
}
