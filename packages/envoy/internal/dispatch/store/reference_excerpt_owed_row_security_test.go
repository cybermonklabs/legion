package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestReferenceExcerptOwedPassesARowOnlyToAViewerOfItsDocument (20261205112600):
// reference_excerpt_owed takes class D, through the document its row names
// (dispatch_artifact_visible), as reference_excerpt_freshness does. PUB is public and PRIV
// private, and the system pool writes the owed row of each project's document. Under the request
// role, bob, an open viewer who sees PUB alone, reads the row of PUB's document and no row of
// PRIV's, and carol, who sees both, reads both. bob's update and delete reach the row of PUB's
// document and no row of PRIV's, each in a transaction rolled back after it.
//
// Negative control: with no policy on the table, as 20261205112557 made it, bob reads the row of
// PRIV's document, and his update and delete reach it.
func TestReferenceExcerptOwedPassesARowOnlyToAViewerOfItsDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openMigratedTestStore(t, latestVersion)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := system.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed (%s): %v", strings.Join(strings.Fields(sql), " "), err)
		}
	}
	exec(`insert into people (email, member_kind) values
		('alice@example.com', 'full'), ('bob@example.com', 'full'), ('carol@example.com', 'full')`)
	made := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Microsecond)
	documents := map[string]string{
		"PUB":  seedRequestPoolProject(t, ctx, system, "PUB", model.ProjectPublic, "1", made),
		"PRIV": seedRequestPoolProject(t, ctx, system, "PRIV", model.ProjectPrivate, "2", made),
	}
	exec(`insert into reference_excerpt_owed (artifact_id, version) values ($1, 2), ($2, 2)`, documents["PUB"], documents["PRIV"])

	request, err := OpenRequestPoolForTest(ctx, system.Pool)
	if err != nil {
		t.Fatalf("open the request pool beside the system pool: %v", err)
	}
	t.Cleanup(request.Close)
	bob := model.Viewer{Person: "bob@example.com", Open: true, Sees: []string{"PUB"}, AnyPrivate: true}
	carol := model.Viewer{Person: "carol@example.com", Open: true, Sees: []string{"PRIV", "PUB"}, AnyPrivate: true}
	for _, read := range []struct {
		name    string
		viewer  model.Viewer
		project string
		want    int
	}{
		{"bob", bob, "PUB", 1},
		{"bob", bob, "PRIV", 0},
		{"carol", carol, "PUB", 1},
		{"carol", carol, "PRIV", 1},
	} {
		var found int
		if err := request.QueryRow(WithViewer(ctx, read.viewer), `
			select count(*) from reference_excerpt_owed where artifact_id = $1::uuid
		`, documents[read.project]).Scan(&found); err != nil {
			t.Fatalf("read the owed row of %s's document as %s: %v", read.project, read.name, err)
		}
		if found != read.want {
			t.Errorf("%s reads %d owed rows of %s's document under the request role, want %d", read.name, found, read.project, read.want)
		}
	}

	viewed := WithViewer(ctx, bob)
	for _, write := range []struct {
		name, sql string
	}{
		{"update", `update reference_excerpt_owed set version = 3 where artifact_id = $1::uuid`},
		{"delete", `delete from reference_excerpt_owed where artifact_id = $1::uuid`},
	} {
		for _, row := range []struct {
			project string
			want    int64
		}{{"PUB", 1}, {"PRIV", 0}} {
			tx, err := request.Begin(viewed)
			if err != nil {
				t.Fatal(err)
			}
			tag, err := tx.Exec(viewed, write.sql, documents[row.project])
			_ = tx.Rollback(ctx)
			if err != nil {
				t.Fatalf("bob's %s of the owed row of %s's document: %v", write.name, row.project, err)
			}
			if tag.RowsAffected() != row.want {
				t.Errorf("bob's %s of the owed row of %s's document reaches %d rows under the request role, want %d", write.name, row.project, tag.RowsAffected(), row.want)
			}
		}
	}
}
