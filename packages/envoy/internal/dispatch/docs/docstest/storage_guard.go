package docstest

import (
	"context"
	"log/slog"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// GuardRevision is the revision the lines of a GuardedStore name.
const GuardRevision = "storage-guard-writer-test"

// GuardLines keeps the storage guard's lines (store.GuardRefusedSchema) a GuardedStore writes,
// beside every other record written to its Logger.
type GuardLines struct {
	records logtest.Recorder
}

// Logger is the logger the lines are written to: a GuardedStore's guard log
// (store.WithGuardLog), which a test may hand a writer's own log too.
func (g *GuardLines) Logger() *slog.Logger { return slog.New(&g.records) }

// GuardedStore opens a second store on the database database is on, as a process of a release
// whose schema version is version opens its own: its connections declare version
// (store.WithSchemaVersion) and write the line of each statement the storage guard refuses to the
// GuardLines it answers (store.WithGuardLog). It is closed when t ends.
func GuardedStore(t testing.TB, database *store.Store, version int) (*store.Store, *GuardLines) {
	t.Helper()
	lines := &GuardLines{}
	guarded, err := store.Open(context.Background(), database.Pool.Config().ConnString(), store.WithSchemaVersion(version), store.WithGuardLog(lines.Logger(), GuardRevision))
	if err != nil {
		t.Fatalf("open the store at version %d: %v", version, err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the store at version "+strconv.Itoa(version)+" to come back, so its pools close", guarded.Pool.Close)
	})
	return guarded, lines
}

// During runs write and answers the table each line written meanwhile names, in the order they
// were written, and write's error.
func (g *GuardLines) During(write func() error) ([]string, error) {
	before := len(g.tables())
	err := write()
	return g.tables()[before:], err
}

// tables is the table each line kept so far names.
func (g *GuardLines) tables() []string {
	var tables []string
	for _, record := range g.records.Records() {
		if record.Message != store.GuardRefusedMessage {
			continue
		}
		table := ""
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key == "table" {
				table = attr.Value.String()
			}
			return true
		})
		tables = append(tables, table)
	}
	return tables
}
