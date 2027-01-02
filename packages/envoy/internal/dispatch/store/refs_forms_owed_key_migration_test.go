package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	refsFormsOweByAnyKey         = 20270102040000
	refsFormsOwedKeyHoldsTheRule = 20270102040001
)

func TestAWriteOwesItsTextBesideTheRowOfALaterRule(t *testing.T) {
	t.Parallel()
	database := openMigratedTestStore(t, refsFormsOweByAnyKey)
	facts.LoadHandWrittenRows(t, database.Pool)
	seedQueueRows(t, database)
	check := func(when, want string) {
		t.Helper()
		for _, test := range queueWrites {
			inQueueTx(t, database, test.before, func(tx pgx.Tx) {
				for entry := range strings.FieldsSeq(storedByTheSet(test.stored, test.bridged)) {
					kind, id, _ := strings.Cut(strings.TrimPrefix(entry, "forms:"), ":")
					queueExec(t, tx, `insert into refs_forms_owed (kind, id, rule) values ('`+kind+`', '@`+id+`', 2)`)
				}
				queueExec(t, tx, test.write)
				var rules []string
				if err := tx.QueryRow(t.Context(), `select array(select distinct rules from (
					select string_agg(rule::text, ' ' order by rule) as rules from refs_forms_owed group by kind, id) texts)`).Scan(&rules); err != nil {
					t.Fatal(err)
				}
				if len(rules) != 1 || rules[0] != want {
					t.Errorf("%s, %s: its texts are owed for the rules %q, want %q for each", when, test.name, rules, want)
				}
			})
		}
	}

	check("while the key leaves the rule out", "2")
	migrateThrough(t, database, refsFormsOwedKeyHoldsTheRule)
	check("once the key holds the rule", "1 2")
}
