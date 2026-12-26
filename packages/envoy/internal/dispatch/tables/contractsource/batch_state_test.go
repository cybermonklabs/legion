package contractsource

import (
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

var apiStateFixture = sync.OnceValues(func() (*Program, error) {
	root := filepath.Join(fixtureRoot, "apistate")
	if err := writeFixtureFiles(root, map[string]string{
		"app/go.mod":  "module example.com/batchstate\n\ngo 1.27\n\nrequire github.com/jackc/pgx/v5 v5.13.0\n\nreplace github.com/jackc/pgx/v5 => ../pgx\n",
		"app/main.go": batchStateSource,
		"pgx/go.mod":  "module github.com/jackc/pgx/v5\n\ngo 1.27\n",
		"pgx/pgx.go": `package pgx
import "context"
type QueuedQuery struct { SQL string }
type Batch struct { QueuedQueries []*QueuedQuery }
func (b *Batch) Queue(query string, args ...any) *QueuedQuery {
 q := &QueuedQuery{SQL:query}; b.QueuedQueries = append(b.QueuedQueries,q); return q
}
type Conn struct{}
func (*Conn) SendBatch(context.Context,*Batch) {}
func (*Conn) BeginTx(context.Context, TxOptions) {}
type TxOptions struct { BeginQuery, CommitQuery string }
`,
	}); err != nil {
		return nil, err
	}
	return loadFixtureProgram(filepath.Join(root, "app"), "./...")
})

func apiStateManifest(t *testing.T) Manifest {
	t.Helper()
	program, err := apiStateFixture()
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := Analyze(program)
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func TestQueuedSQLMutationIsJudgedAtBatchSend(t *testing.T) {
	manifest := apiStateManifest(t)
	for _, row := range []struct {
		function string
		label    bool
		unknown  bool
	}{
		{"unchanged", false, false},
		{"mutated", true, false},
		{"unresolved", false, true},
		{"otherBatch", false, false},
	} {
		t.Run(row.function, func(t *testing.T) {
			for _, site := range manifest.Sites {
				if site.Key.Target.Name != "SendBatch" || !strings.HasSuffix(site.Location.Function, "."+row.function) {
					continue
				}
				label := slices.Contains(site.Statements, "select label from entries")
				unknown := strings.Contains(strings.Join(site.Unknown, ";"), "mutated queued")
				if label != row.label || unknown != row.unknown {
					t.Fatalf("batch dependencies: label=%t unknown=%t, want %t/%t: %+v", label, unknown, row.label, row.unknown, site)
				}
				return
			}
			t.Fatal("batch send disappeared from execution coverage")
		})
	}
}

func TestTransactionOptionSQLRetainsUnresolvedExecution(t *testing.T) {
	manifest := apiStateManifest(t)
	if !strings.Contains(strings.Join(manifest.Unknown, ";"), "transaction option SQL") {
		t.Fatalf("transaction option execution disappeared: %+v", manifest)
	}
}

const batchStateSource = `package main
import (
 "context"
 "github.com/jackc/pgx/v5"
)
func unknown() string
func unchanged(conn *pgx.Conn) {
 var batch pgx.Batch
 batch.Queue("select id from entries")
 conn.SendBatch(context.Background(),&batch)
}
func mutated(conn *pgx.Conn) {
 var batch pgx.Batch
 queued := batch.Queue("select id from entries")
 queued.SQL = "select label from entries"
 conn.SendBatch(context.Background(),&batch)
}
func unresolved(conn *pgx.Conn) {
 var batch pgx.Batch
 queued := batch.Queue("select id from entries")
 queued.SQL = unknown()
 conn.SendBatch(context.Background(),&batch)
}
func otherBatch(conn *pgx.Conn) {
 var batch, other pgx.Batch
 batch.Queue("select id from entries")
 other.Queue("select id from entries").SQL = "select label from entries"
 conn.SendBatch(context.Background(),&batch)
}
func main() {
 var conn *pgx.Conn
 conn.BeginTx(nil, pgx.TxOptions{BeginQuery:"select label from entries"})
}
`
