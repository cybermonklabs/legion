package store

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/keylesstest"
)

func waitsForKeys(t *testing.T, database *Store, classes RowSecurityList, table string) bool {
	t.Helper()
	var unfilled bool
	if err := database.Pool.QueryRow(t.Context(), `select `+classes.unfilledRow(table, "t")+` from public.`+table+` t`).Scan(&unfilled); err != nil {
		t.Fatalf("read whether the row of %s waits for its keys: %v", table, err)
	}
	return unfilled
}

func installStamps(t *testing.T, database *Store, tables ...string) {
	t.Helper()
	for _, table := range tables {
		stamp, err := RowSecurityClasses.stampSQL(table)
		if err != nil {
			t.Fatal(err)
		}
		changeRow(t, database, stamp)
	}
}

func TestASuggestionWaitsForTheAskThatReservesIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	keylesstest.DropConstraints(t, database.Pool)
	seedContentProjects(t, database)
	installStamps(t, database, "write_suggestions")
	const ask = "95000000-0000-4000-8000-000000000001"
	carol := map[string]any{"kind": "user", "id": "carol"}
	plant(t, database, "asks", map[string]any{"id": ask, "issue_key": "KEYCASE-1", "author": carol})
	plant(t, database, "graph_nodes", map[string]any{"kind": "ask", "id": ask, "visibility": "author", "made_by": carol})
	changeRow(t, database, `insert into write_suggestions
		(source_kind, source_issue_key, source_ask_id, actor_kind, actor_id, role, rank, suggested_kind, suggested_id, suggested_issue_key)
		values ('ask', 'KEYCASE-1', $1, 'user', 'carol', 'related', 1, 'issue', 'KEYCASE-2', 'KEYCASE-2')`, ask)
	if !waitsForKeys(t, database, RowSecurityClasses, "write_suggestions") {
		t.Error("the suggestion took its keys at its insert, while its ask had none")
	}

	early, err := RowSecurityClasses.fillStatement("write_suggestions")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), early, "(0,0)", "(4294967295,0)"); err != nil {
		t.Fatalf("fill the suggestion before its ask: %v", err)
	}
	if !waitsForKeys(t, database, RowSecurityClasses, "write_suggestions") {
		t.Error("the suggestion's fill gave it keys, while its ask had none")
	}

	changeRow(t, database, `alter table asks disable trigger zz_row_security_propagate`)
	keyRows(t, database, RowSecurityClasses, "asks")
	changeRow(t, database, `alter table asks enable trigger zz_row_security_propagate`)
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from asks t`), `{"project_key":"SEEDA", "reader_person":"carol"}`)
	if !waitsForKeys(t, database, RowSecurityClasses, "write_suggestions") {
		t.Error("the suggestion has keys before its own fill")
	}

	keyRows(t, database, RowSecurityClasses, "write_suggestions")
	requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from write_suggestions t`),
		`{"project_key":"SEEDA", "owner":null, "target_project_keys":["SEEDB"], "target_owner_required":false, "reader_person":"carol"}`)
	for person, want := range map[string]int{"carol": 1, "dave": 0} {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), `set local role dispatch_app`); err != nil {
				return err
			}
			if err := SetViewer(t.Context(), tx, Viewer{Open: true, Person: person, Sees: []string{"SEEDA", "SEEDB"}}); err != nil {
				return err
			}
			var read int
			if err := tx.QueryRow(t.Context(), `select count(*) from write_suggestions`).Scan(&read); err != nil {
				return err
			}
			if read != want {
				t.Errorf("full member %s reads %d suggestions made from carol's reserved ask, want %d", person, read, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestADocumentAndItsNewestVersionBothTakeKeys(t *testing.T) {
	t.Parallel()
	const file = "95000000-0000-4000-8000-000000000002"
	for _, order := range [][]string{{"artifact_versions", "artifacts"}, {"artifacts", "artifact_versions"}} {
		t.Run(strings.Join(order, " then "), func(t *testing.T) {
			database := openTestStore(t)
			seedContentProjects(t, database)
			installStamps(t, database, order...)
			plant(t, database, "artifacts", map[string]any{"id": file, "project_key": "SEEDA", "slug": "cycle", "kind": "doc"})
			plant(t, database, "artifact_versions", map[string]any{"artifact_id": file, "number": 1})
			keyRows(t, database, RowSecurityClasses, order...)
			wantBelongings(t, database, RowSecurityClasses, map[string]string{
				"artifacts where id = '" + file + "'":                  "SEEDA - -",
				"artifact_versions where artifact_id = '" + file + "'": "SEEDA - -",
			})
		})
	}
}

func TestAGoingRequestAndItsPostBothTakeKeys(t *testing.T) {
	t.Parallel()
	const (
		request = "95000000-0000-4000-8000-000000000003"
		comment = "95000000-0000-4000-8000-000000000004"
	)
	for _, home := range []struct{ name, project, want string }{
		{"a project's request", "SEEDA", `{"project_key":"SEEDA", "owner":null, "target_project_keys":["SEEDB"], "reader_person":"carol"}`},
		{"a request of no project", "", `{"project_key":null, "owner":"person:carol", "target_project_keys":["SEEDB"], "reader_person":"carol"}`},
	} {
		for _, order := range [][]string{{"going_request_posts", "going_requests"}, {"going_requests", "going_request_posts"}} {
			t.Run(home.name+", "+strings.Join(order, " then "), func(t *testing.T) {
				database := openTestStore(t)
				seedContentProjects(t, database)
				installStamps(t, database, order...)
				changeRow(t, database, `insert into comments (id, issue_key, author, body, reader_person)
					values ($1, 'KEYCASE-2', '{"kind":"user","id":"carol"}', 'reserved comment', 'carol')`, comment)
				plant(t, database, "going_requests", map[string]any{"id": request, "project": home.project, "author": map[string]any{"kind": "user", "id": "carol"}})
				plant(t, database, "going_request_posts", map[string]any{"request_id": request, "comment_id": comment})
				keyRows(t, database, RowSecurityClasses, order...)
				for _, table := range order {
					requireRowSecurityFields(t, database.Pool.QueryRow(t.Context(), `select to_jsonb(t) from `+table+` t`), home.want)
				}
			})
		}
	}
}

func TestAKeyFillCompletesARowThatHoldsTheEveryProjectKey(t *testing.T) {
	t.Parallel()
	database, classes := openEveryProjectStore(t, true)
	changeRow(t, database, `update every_project_leaf set pending_id = 2 where id = 2`)
	wantEveryProjectTargets(t, database, classes, "before the other target has keys", everyProjectLeaf, 2, []string{"!EARLY", EveryProjectTarget})
	changeRow(t, database, `alter table every_project_keys disable trigger user;
		update every_project_keys set project_key = 'LATER' where id = 2;
		alter table every_project_keys enable trigger user`)
	keyRows(t, database, classes, everyProjectLeaf)
	wantEveryProjectTargets(t, database, classes, "after its own fill", everyProjectLeaf, 2, []string{"!EARLY", EveryProjectTarget, "LATER"})
	wantEveryProjectTargets(t, database, classes, "a row beside it", everyProjectLeaf, 1, []string{"!EARLY"})
	if record := readKeyFill(t, database, everyProjectLeaf); !record.done || record.filled != 1 {
		t.Errorf("the fill reads %+v, want done with the one row that held the every-project key", record)
	}
}
