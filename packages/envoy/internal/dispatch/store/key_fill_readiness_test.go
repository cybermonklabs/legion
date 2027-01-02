//go:build testhooks

package store

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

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
		{"a project's request", "SEEDA", `{"project_key":"SEEDA", "owner":null, "target_project_keys":["SEEDB"]}`},
		{"a request of no project", "", `{"project_key":null, "owner":"person:carol", "target_project_keys":["SEEDB"]}`},
	} {
		for _, order := range [][]string{{"going_request_posts", "going_requests"}, {"going_requests", "going_request_posts"}} {
			t.Run(home.name+", "+strings.Join(order, " then "), func(t *testing.T) {
				database := openTestStore(t)
				facts.LoadHandWrittenRows(t, database.Pool)
				seedContentProjects(t, database)
				installStamps(t, database, order...)
				changeRow(t, database, `insert into comments (id, issue_key, author, body)
					values ($1, 'KEYCASE-2', '{"kind":"user","id":"carol"}', 'a quoted comment')`, comment)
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
