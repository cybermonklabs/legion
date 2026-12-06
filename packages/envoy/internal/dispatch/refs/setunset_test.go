package refs

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// applyWindowMarkerBackfill, whose only change is testdbcost's measurement, does the same database
// work with the recorder set and unset (packages/envoy/testdbcost/setunset): the same values and
// errors, and the same statements in the same order. In each copy of the binary the scenario writes
// one comment, message and ask in each of windowBackfillStates and one document in each of
// documentWindowBackfillStates into a clone of Open's template, clears every marker, and runs both
// backfills in order, printing after each which item and document it marked. It waits for the
// clone's drop to hand its connection back to storetest's admin pool (storetest.WaitForDrops)
// before TestMain drops the template on that pool.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{storetest.DatabaseURLEnv},
		Spans:     []string{"migrate direct"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			observer, err := pgx.Connect(ctx, setunset.Upstream(t, storetest.DatabaseURLEnv))
			if err != nil {
				t.Fatal(err)
			}
			defer observer.Close(ctx)
			var name string
			t.Run("the backfills", func(t *testing.T) {
				fixture := newOwedWindowFixture(t, windowBackfillStates)
				name = fixture.database.Pool.Config().ConnConfig.Database
				tx, err := fixture.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				createReferenceProject(t, tx, "DOCW")
				documents := owedDocumentFixture{database: fixture.database}
				for index, state := range documentWindowBackfillStates {
					documents.documents = append(documents.documents, owedDocumentFixtureRow{
						id:    writeWindowDocuments(t, tx, []string{fmt.Sprintf("setunset-%02d", index)}, state)[0],
						state: state,
					})
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				clearWindowMarkers(t, fixture.database)
				for _, migration := range windowMarkerBackfills {
					applyWindowMarkerBackfill(t, fixture.database, migration)
					for _, kind := range []ItemKind{ItemComment, ItemMessage, ItemAsk} {
						marked := markedItemsOfKind(t, fixture.database, kind)
						for index, item := range fixture.items[kind] {
							setunset.Value(t, "%s: %s item %d (%s) marked %t", migration, kind, index, item.state.name, slices.Contains(marked, item.id))
						}
					}
					marked := markedDocuments(t, fixture.database)
					for index, document := range documents.documents {
						setunset.Value(t, "%s: document %d (%s) marked %t", migration, index, document.state.name, slices.Contains(marked, document.id))
					}
				}
				fixture.database.Pool.Close()
				testwait.Until(t, "the fixture's backends to end before its drop", func() (int, bool) {
					var n int
					if err := observer.QueryRow(ctx, "select count(*) from pg_stat_activity where datname = $1", name).Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n, n == 0
				})
			})
			storetest.WaitForDrops(t)
			setunset.Value(t, "the fixture's database is dropped")
		},
	})
}
