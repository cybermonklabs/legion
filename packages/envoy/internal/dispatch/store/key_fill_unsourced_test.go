package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

type oldCatalog struct {
	database *Store
	tables   []string
	unkey    map[string]string
}

func (c oldCatalog) sources(name string) []string {
	var sources []string
	for _, table := range c.tables {
		if table != name && table != "projects" && slices.ContainsFunc(RowSecurityClasses[name].edges(), func(edge RowSecurityParent) bool { return edge.Table == table }) {
			sources = append(sources, table)
		}
	}
	return sources
}

func (c oldCatalog) names(t *testing.T, name string, edge RowSecurityParent) (found bool) {
	t.Helper()
	if err := c.database.Pool.QueryRow(t.Context(), `select exists (select from public.`+name+` t, public.`+edge.Table+` p where `+edge.On+`)`).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

type catalogRows struct {
	keys             string
	complete, closed bool
}

func inReplicaRole(ctx context.Context, tx pgx.Tx, statements ...string) error {
	if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
		return err
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	_, err := tx.Exec(ctx, `set local session_replication_role = origin`)
	return err
}

func takeAway(name string) []string {
	return []string{`create table kept.` + name + ` as select * from public.` + name, `delete from public.` + name}
}

func saveKept(ctx context.Context, tx pgx.Tx, name string) error {
	var columns string
	if err := tx.QueryRow(ctx, `select string_agg(quote_ident(attname), ', ' order by attnum) from pg_attribute
		where attrelid = ('public.' || $1)::regclass and attnum > 0 and not attisdropped and attgenerated = ''`, name).Scan(&columns); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into public.`+name+` (`+columns+`) overriding system value select `+columns+` from kept.`+name); err != nil {
		return fmt.Errorf("save the rows of %s: %w", name, err)
	}
	_, err := tx.Exec(ctx, `drop table kept.`+name)
	return err
}

func fillAlone(ctx context.Context, tx pgx.Tx, name string) error {
	statement, err := RowSecurityClasses.fillStatement(name)
	if err != nil {
		return err
	}
	var changed int64
	return tx.QueryRow(ctx, statement, "(0,0)", "(4294967295,0)").Scan(&changed)
}

func rolledBack(t *testing.T, on txBeginner, step func(tx pgx.Tx) error) error {
	t.Helper()
	tx, err := on.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(t.Context())) }()
	return step(tx)
}

// TestTheKeyFillEndsBesideAnAnswerWhoseAgentIsNotNamed: the answer of the command bar about an issue that an agent holds
// waits for good where no source names that agent. The fill ends all the same, leaves the answer without second projects
// and counts it in each table that waits. In the control nobody holds the issue, and the same rows are complete and not
// counted, although going_requests is filled before the sources for which its row waits. A second walk is tried on its own
// first, because a fill that finds a row to fill in each walk never ends.
func TestTheKeyFillEndsBesideAnAnswerWhoseAgentIsNotNamed(t *testing.T) {
	t.Parallel()
	const request = "9e000000-0000-4000-8000-000000000001"
	tables := map[string]string{"going_events": "request_id", "going_request_sources": "request_id", "going_requests": "id"}
	for _, held := range []bool{true, false} {
		t.Run(map[bool]string{true: "an agent holds the issue", false: "control: nobody holds the issue"}[held], func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			plant(t, database, "projects", map[string]any{"key": "HOME"})
			issue := map[string]any{"key": "HOME-1", "project_key": "HOME", "number": 1}
			if held {
				issue["claimed_by"], issue["claimed_at"] = map[string]any{"kind": "session", "id": "holder"}, "2001-01-01T00:00:00Z"
			}
			plant(t, database, "issues", issue)
			plant(t, database, "going_requests", map[string]any{"id": request, "author": map[string]any{"kind": "user", "id": "carol"}, "project": "HOME", "words": "who holds it?"})
			plant(t, database, "going_request_sources", map[string]any{"request_id": request, "kind": "issue", "item_id": "HOME-1"})
			plant(t, database, "going_events", map[string]any{"request_id": request, "sequence": 1, "name": "text", "data": map[string]any{"text": "the holder"}})

			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"going_requests", "going_request_sources"} {
				if err := fillAlone(t.Context(), tx, table); err != nil {
					t.Fatalf("walk %s: %v", table, err)
				}
			}
			again, err := RowSecurityClasses.fillStatement("going_request_sources")
			if err != nil {
				t.Fatal(err)
			}
			var differ int64
			if err := tx.QueryRow(t.Context(), again, "(0,0)", "(4294967295,0)").Scan(&differ); err != nil || differ != 0 {
				t.Fatalf("a second walk of going_request_sources finds %d rows to fill (%v), want none", differ, err)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}

			if err := database.fillKeys(testwait.Context(t), discardLog, RowSecurityClasses, rowSecurityKeyFills()); err != nil {
				t.Fatalf("fill the keys beside an answer that waits: %v", err)
			}
			if done, err := database.KeyFillsDone(t.Context()); err != nil || !done {
				t.Errorf("KeyFillsDone answers %t (%v), want true", done, err)
			}
			var want []string
			for _, table := range slices.Sorted(maps.Keys(tables)) {
				var home string
				var targets []string
				if err := database.Pool.QueryRow(t.Context(), `select project_key, target_project_keys from `+table+` where `+tables[table]+` = $1`, request).Scan(&home, &targets); err != nil {
					t.Fatal(err)
				}
				if home != "HOME" || held != (targets == nil) || !held && !slices.Equal(targets, []string{"HOME"}) {
					t.Errorf("%s belongs to %q and to %v too, want HOME, and as second project nothing yet: %t", table, home, targets, held)
				}
				if held {
					want = append(want, "1 rows of "+table)
				}
			}
			counted, err := database.UnsourcedRows(t.Context())
			if slices.Sort(counted); err != nil || !slices.Equal(counted, want) {
				t.Errorf("the fill counts %q without their source (%v), want %q", counted, err, want)
			}
		})
	}
}

// TestATableWhoseSourceIsFilledLaterIsCountedAfterIt holds the list of the tables whose rows without a source are counted at
// the end of another table's step. That count reads its table whole in one statement, so look at the size of a new one.
func TestATableWhoseSourceIsFilledLaterIsCountedAfterIt(t *testing.T) {
	t.Parallel()
	fills := rowSecurityKeyFills()
	place, later := map[string]int{}, map[string]string{}
	for index, fill := range fills {
		place[fill.table] = index
	}
	for index, fill := range fills {
		for _, table := range fill.counts {
			later[table] = fill.table
			if own := fills[place[table]]; own.unsourced != "" || place[table] >= index {
				t.Errorf("%s is counted by the step of %s and by its own", table, fill.table)
			}
		}
	}
	if want := map[string]string{"artifacts": "artifact_versions", "going_requests": "going_request_sources"}; !maps.Equal(later, want) {
		t.Errorf("the tables that a later step counts are %v, want %v", later, want)
	}
	if place["going_events"] < place["going_request_sources"] {
		t.Error("going_events is filled before going_request_sources, for which its rows wait")
	}
}

func unlessForeignKeyHolds(err error) error {
	if refusal := ReadSQLState(err); refusal.Is(pgerrcode.ForeignKeyViolation) && refusal.PgError().ConstraintName != "" {
		return nil
	}
	return err
}

// UnsourcedRows names each table in which the ended key fill counted rows whose source is not there, with their number.
func (s *Store) UnsourcedRows(ctx context.Context) (counted []string, err error) {
	if err := s.Pool.QueryRow(ctx, `select array(select unsourced || ' rows of ' || table_name from public.key_fills
		where unsourced > 0 and done_at is not null order by table_name)`).Scan(&counted); err != nil {
		return nil, fmt.Errorf("read which rows the key fill left without their source: %w", err)
	}
	return counted, nil
}
