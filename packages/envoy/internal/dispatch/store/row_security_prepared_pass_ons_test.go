package store

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

const passOnFunctionsHeld = `p.pronamespace = 'public'::regnamespace and p.proname ~ '_row_security_(propagate|passed)$'`

// madeUpRows holds, for each table of preparedPassOns, a row that nobody has and that names whatever its pass-on asks for.
var madeUpRows = map[string]string{
	"agent_sessions": `{"id":"00000000-0000-4000-8000-000000000000"}`,
	"artifacts": `{"id":"00000000-0000-4000-8000-000000000000","ref_key":"NOBODY-0/nothing","project_key":"NOBODY",
		"subject_project":"NOBODY","kind":"doc"}`,
	"comments": `{"id":"00000000-0000-4000-8000-000000000000","issue_key":"NOBODY-0","project_key":"NOBODY",
		"author":{"kind":"user","id":"nobody"},"body":""}`,
	"messages": `{"id":"00000000-0000-4000-8000-000000000000","issue_key":"NOBODY-0","project_key":"NOBODY",
		"broadcast_id":"00000000-0000-4000-8000-000000000000","author":{"kind":"user","id":"nobody"},"body":""}`,
}

var firstSaves = map[string]string{
	"agent_sessions": `insert into agent_sessions (id) values (gen_random_uuid()::text)`,
	"artifacts":      `insert into artifacts (project_key, slug, name, kind, created_by) values ('SEEDA', gen_random_uuid()::text, 'Notes', 'doc', '{"kind":"user","id":"carol"}')`,
	"comments":       `insert into comments (issue_key, author, body) select min(key), '{"kind":"user","id":"carol"}', 'Words.' from issues where project_key = 'SEEDA'`,
	"messages":       `insert into messages (issue_key, author, body) select min(key), '{"kind":"user","id":"carol"}', 'Words.' from issues where project_key = 'SEEDA'`,
}

func preparePassOn(table string) string {
	return fmt.Sprintf(`select public.%[1]s_row_security_passed(jsonb_populate_record(null::public.%[1]s, '%[2]s'), null, 'INSERT')`, table, madeUpRows[table])
}

func installedPassOn(t *testing.T, database *Store, table string) string {
	t.Helper()
	var definition string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_functiondef(p.oid) from pg_proc p
		where `+passOnFunctionsHeld+` and p.proname in ($1 || '_row_security_propagate', $1 || '_row_security_passed') order by p.proname limit 1`, table).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	return definition
}

func newSession(t *testing.T, database *Store) *pgx.Conn {
	t.Helper()
	session, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close(t.Context()) })
	return session
}

// plannedPassOns are the statements of table's pass-on that session holds a kept plan of. PostgreSQL names each such plan
// by its statement, where perform reads SELECT.
func plannedPassOns(t *testing.T, session *pgx.Conn, table, body string) []string {
	t.Helper()
	planned := map[string]bool{}
	for _, statement := range readNames(t, session, `select ident from pg_backend_memory_contexts where name = 'CachedPlan' and ident like '%(select (new).*)%'`) {
		if _, rest, _ := strings.Cut(statement, " "); strings.Contains(body, rest) {
			planned[statement] = true
		}
	}
	return slices.Sorted(maps.Keys(planned))
}

func TestASelectWithAMadeUpRowPlansWhatTheFirstSaveRuns(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	for _, table := range preparedPassOns {
		body := installedPassOn(t, database, table)
		planned := func(t *testing.T, prepared bool) (before, after []string) {
			t.Helper()
			session := newSession(t, database)
			if prepared {
				tx, err := session.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(t.Context(), preparePassOn(table)); err != nil {
					t.Fatalf("prepare the pass-on: %v", err)
				}
				var number *string
				if err := tx.QueryRow(t.Context(), `select pg_current_xact_id_if_assigned()::text`).Scan(&number); err != nil {
					t.Fatal(err)
				}
				if number != nil {
					t.Errorf("the select took the transaction number %s, so it wrote or locked a row", *number)
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			before = plannedPassOns(t, session, table, body)
			if _, err := session.Exec(t.Context(), firstSaves[table]); err != nil {
				t.Fatal(err)
			}
			return before, plannedPassOns(t, session, table, body)
		}
		t.Run(table, func(t *testing.T) {
			before, after := planned(t, true)
			if len(before) == 0 {
				t.Error("the session keeps no plan of what the select ran")
			}
			for _, statement := range after {
				if !slices.Contains(before, statement) {
					t.Errorf("the first save plans what the select did not: %s", statement)
				}
			}
			t.Logf("the select planned %d statements, and the first save runs %d", len(before), len(after))
		})
		t.Run(table+" without the select", func(t *testing.T) {
			if before, after := planned(t, false); len(before) != 0 || len(after) == 0 {
				t.Errorf("control: the session holds plans of %d statements before its first save and %d after it, want none and some", len(before), len(after))
			}
		})
	}
}

func TestAMessageLooksForItsBroadcastOnlyWhereItNamesOne(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	body := installedPassOn(t, database, "messages")
	const broadcast = "b2000000-0000-4000-8000-000000000001"
	contentExec(t, database, `insert into broadcasts (id, author, body, delivery) values ($1, '{"kind":"user","id":"carol"}', 'For all.', 'btw')`, broadcast)
	for _, row := range []struct {
		name, insert string
		looks        bool
	}{
		{"a plain message", firstSaves["messages"], false},
		{"a message of a broadcast", `insert into messages (author, body, target, broadcast_id, broadcast_position)
			values ('{"kind":"user","id":"carol"}', 'For all.', 'session:one', '` + broadcast + `', 0)`, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := newSession(t, database)
			if _, err := session.Exec(t.Context(), row.insert); err != nil {
				t.Fatal(err)
			}
			looked := slices.ContainsFunc(plannedPassOns(t, session, "messages", body), func(statement string) bool {
				return strings.Contains(statement, "public.broadcasts p")
			})
			if looked != row.looks {
				t.Errorf("the message looks for a broadcast: %t, want %t", looked, row.looks)
			}
		})
	}
}

// TestARequestMayNotCallAPassOn: the function works as the owner of the tables, so a request with a row of its own making
// would lock and rewrite rows that it may not see.
func TestARequestMayNotCallAPassOn(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	for _, table := range preparedPassOns {
		contentExec(t, database, preparePassOn(table))
		err := contentIssueRequest(t.Context(), database, "SEEDA", func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), preparePassOn(table))
			return err
		})
		if !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("a request that passes the keys of a row of %s on gets %v, want no right to", table, err)
		}
	}
}

func TestThePreparedPassOnsGoDownToWhatStoodBefore(t *testing.T) {
	t.Parallel()
	prepared := regexp.MustCompile(`^function (?:` + strings.Join(preparedPassOns, "|") + `)_row_security_(?:propagate|passed)\(`)
	held := func(tx pgx.Tx) map[string]string {
		all := definitions(t, tx)
		maps.DeleteFunc(all, func(name, _ string) bool { return !prepared.MatchString(name) })
		return all
	}
	before, after := openMigratedTestStore(t, 20261230165500), openMigratedTestStore(t, 20261231040000)
	in := func(database *Store, work func(pgx.Tx)) {
		t.Helper()
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error { work(tx); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	var stood map[string]string
	in(before, func(tx pgx.Tx) { stood = held(tx) })
	in(after, func(tx pgx.Tx) {
		if replaced := held(tx); len(replaced) != 2*len(preparedPassOns) || len(stood) != len(preparedPassOns) {
			t.Fatalf("%d functions stood before the migration and %d after it, want %d and %d", len(stood), len(replaced), len(preparedPassOns), 2*len(preparedPassOns))
		}
		down, err := RowSecurityPreparedPassOnsDownSQL()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), down); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(held(tx), stood) {
			t.Error("the down file leaves other functions than stood before the migration")
		}
	})
}
