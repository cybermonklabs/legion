package textversionstest

import (
	"context"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// SeedProject, SeedIssue and WriteIssue, whose only change is testdbcost's measurement, do the same
// database work with the recorder set and unset (packages/envoy/testdbcost/setunset): the same
// values and errors, and the same statements in the same order. In each copy of the binary the
// scenario migrates a database of its own, seeds ACME-1 (SeedIssue, which calls SeedProject) and
// writes ACME-2's events (WriteIssue). It prints the project and issue it read back and what
// WriteIssue answered.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"DISPATCH_TEST_DATABASE_URL"},
		Spans:     []string{"seed textversionstest.SeedProject", "seed textversionstest.SeedIssue", "seed textversionstest.WriteIssue"},
		Run: func(t *testing.T) {
			ctx := context.Background()
			database, err := store.Open(ctx, testdb.DatabaseOn(t, os.Getenv("DISPATCH_TEST_DATABASE_URL"), "", "textversions_setunset"))
			if err != nil {
				t.Fatal(err)
			}
			defer database.Pool.Close()
			if err := database.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			SeedIssue(t, database) // SeedIssue calls SeedProject before InsertIssue.
			var projectName, defaultAssignee string
			err = database.Pool.QueryRow(ctx, "select name, default_assignee from projects where key = $1", Project).Scan(&projectName, &defaultAssignee)
			setunset.Value(t, "SeedProject's row: name %s, default_assignee %s, %v", projectName, defaultAssignee, err)
			if err != nil {
				t.Fatal(err)
			}
			var project, title string
			err = database.Pool.QueryRow(ctx, "select project_key, title from issues where key = $1", Issue).Scan(&project, &title)
			setunset.Value(t, "SeedIssue and SeedProject: %s, %s, %v", project, title, err)
			if err != nil {
				t.Fatal(err)
			}
			written := WriteIssue(t, database, events.NewBroker(), 2)
			setunset.Value(t, "WriteIssue: %+v", written)
		},
	})
}
