package store

import (
	_ "embed"
	"testing"

	"github.com/jackc/pgx/v5"
)

//go:embed testdata/agreements_acts.sql
var agreementActs string

//go:embed testdata/agreements_faults.sql
var agreementFaults string

func openAgreementActs(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	execScript(t, t.Context(), database, "load the acts of both builds", agreementActs+agreementFaults)
	return database
}

func triggersThatPassOverAnAgreement(t *testing.T) map[string][]string {
	t.Helper()
	database := openAgreementActs(t)
	tx, _ := beginTitlesWrite(t, database, "agreements of both builds")
	for _, statement := range []string{
		`select older_agrees(1, 'd1', 'p1', 'A', null)`, `select older_agrees(1, 'd1', 'p1', 'A', 'session-a')`, `select newer_agrees(1, 'd1', 'p2', 'B', null)`,
		`set constraints all immediate`, `select set_config('dispatch.agreements_states', 'on', true)`,
	} {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var idle []string
	for relation, rows := range map[string]string{
		"decision_keeps": `select * from decision_keeps`,
		"graph_nodes":    `select * from graph_nodes where kind = 'person'`,
		"graph_tuples":   `select * from graph_tuples where source_event = 0`,
	} {
		found, err := tx.Query(t.Context(), `select tgname, pg_get_triggerdef(oid) from pg_trigger
			where not tgisinternal and tgdeferrable and tgrelid = $1::regclass and tgtype & 4 <> 0`, relation)
		if err != nil {
			t.Fatalf("read the commit-time triggers of %s: %v", relation, err)
		}
		triggers, err := pgx.CollectRows(found, pgx.RowToStructByPos[struct{ Name, Definition string }])
		if err != nil {
			t.Fatalf("read the commit-time triggers of %s: %v", relation, err)
		}
		for _, trigger := range triggers {
			condition := triggerCondition.FindStringSubmatch(trigger.Definition)
			if condition == nil {
				continue
			}
			var written, started int
			if err := tx.QueryRow(t.Context(), `select count(*), count(*) filter (where `+condition[1]+`) from (`+rows+`) "new"`).Scan(&written, &started); err != nil {
				t.Fatalf("ask the condition of %s of what an agreement writes: %v", trigger.Name, err)
			}
			if written == 0 {
				t.Fatalf("an agreement writes no row of %s, so the condition of %s says nothing", relation, trigger.Name)
			}
			if started == 0 {
				idle = append(idle, relation+"."+trigger.Name)
			}
		}
	}
	// The node of the person gives its keys to the links that name the person, which writes those links again.
	idle = append(idle, triggersThatPassOver(t, tx, "graph_tuples", 16,
		`graph_tuples "old" join lateral jsonb_populate_record("old", '{"target_project_keys": ["ANOTHER"]}') "new" on "old".source_event = 0`)...)
	return map[string][]string{"agreements.agreements_state_old_decision_written": idle, "agreements.agreements_state_old_decision_removed": idle}
}
