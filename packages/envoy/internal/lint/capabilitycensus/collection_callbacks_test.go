package capabilitycensus

import (
	"maps"
	"strings"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

func TestCollectionCallbacksQueuedCutEffectsReachEveryHashConsumer(t *testing.T) {
	const root = "github.com/sjawhar/envoy/internal/callbackcollections"
	const pgx = `package pgx
 type Rows interface { Err() error }
 type BatchResults interface { Query() (Rows, error); Close() error }
 type QueuedQuery struct { Arguments []any; Fn func(BatchResults) error }
 func (q *QueuedQuery) Query(fn func(Rows) error) {}
 type Batch struct { QueuedQueries []*QueuedQuery }
 func (b *Batch) Queue(sql string, args ...any) *QueuedQuery { return nil }
 `
	const helper = `package helper
 func Observe(values []string) int { return len(values) }
 `
	const source = `package callbackcollections
 import (
  "strings"
  "github.com/jackc/pgx/v5"
  "` + root + `/helper"
 )
 type statement struct { fn func(pgx.BatchResults) error; args []any }
 type Results struct { statements []statement }
 func bind(batch *pgx.Batch) []statement {
  statements := make([]statement, len(batch.QueuedQueries))
  for index, queued := range batch.QueuedQueries { statements[index] = statement{fn:queued.Fn, args:queued.Arguments} }
  return statements
 }
 func Send(batch *pgx.Batch) *Results { return &Results{statements:bind(batch)} }
 func (b *Results) Query() (pgx.Rows,error) { return nil,nil }
 func (b *Results) Close() error {
  for _, statement := range b.statements { if statement.fn != nil { if err := statement.fn(b); err != nil { return err } } }
  return nil
 }
 func Read() string {
  values := []string{"title"}
  batch := &pgx.Batch{}
  batch.Queue("select 1", values).Query(func(rows pgx.Rows) error { _ = helper.Observe(values); return nil })
  _ = Send(batch).Close()
  return strings.Join(values, ",")
 }
 `
	collect := func(t *testing.T, caller, supplier string) *builtCode {
		t.Helper()
		dir, cleanup, err := analysistest.WriteFiles(map[string]string{
			root + "/root.go":          caller,
			root + "/helper/helper.go": supplier,
			pgxModule + "/batch.go":    pgx,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		var code *builtCode
		analyzer := &analysis.Analyzer{Name: "callbackcollections", Doc: "checks queued callback collection closure", Requires: []*analysis.Analyzer{program.Analyzer}, Run: func(pass *analysis.Pass) (any, error) {
			code = newBuiltCode(pass.ResultOf[program.Analyzer].(*program.Result).Program())
			code.collections.boundaries = maps.Clone(collectionBoundaries)
			for name, boundary := range code.collections.boundaries {
				boundary.Configuration, boundary.Hooks = nil, nil
				code.collections.boundaries[name] = boundary
			}
			return nil, nil
		}}
		analysistest.Run(t, dir, analyzer, root)
		if code == nil {
			t.Fatal("callback fixture analysis returned no built code")
		}
		return code
	}
	name := root + ".Read"
	baseline := collect(t, source, helper)
	pin := baseline.functionCode(name)
	if pin == "" {
		t.Fatal("a read-only queued callback copied into cut results supplies no function pin")
	}
	if baseline.ownCode(name) == "" {
		t.Fatal("a read-only queued callback supplies no own pin")
	}
	if got, missing := baseline.codeOf([]string{name}); got == "" || len(missing) != 0 {
		t.Fatalf("a read-only queued callback supplies explicit pin %q, missing %q", got, missing)
	}
	changed := collect(t, source, strings.Replace(helper, "return len(values)", "return len(values)+1", 1)).functionCode(name)
	if changed == "" || changed == pin {
		t.Errorf("a nested callback supplier edit supplies %q, want a changed complete pin from %q", changed, pin)
	}
	for _, row := range []struct{ name, caller, supplier string }{
		{"callback-backing-write", source, strings.Replace(helper, "return len(values)", `values[0] = "changed"; return len(values)`, 1)},
		{"retained-captured-alias", strings.Replace(source, "_ = helper.Observe(values);", "held = values; _ = helper.Observe(values);", 1) + "\nvar held []string\n", helper},
		{"unknown-callback", strings.Replace(strings.Replace(source, "func(rows pgx.Rows) error { _ = helper.Observe(values); return nil }", "unknown", 1), `"`+root+`/helper"`, "", 1) + "\nvar unknown func(pgx.Rows) error\n", helper},
		{"unknown-callback-alternative", strings.Replace(source, `batch.Queue("select 1", values).Query(func(rows pgx.Rows) error { _ = helper.Observe(values); return nil })`, `callback := func(rows pgx.Rows) error { _ = helper.Observe(values); return nil }; if unknown != nil { callback = unknown }; batch.Queue("select 1", values).Query(callback)`, 1) + "\nvar unknown func(pgx.Rows) error\n", helper},
		{"caller-backing-write", strings.Replace(source, "return strings.Join(values", `values[0] = "changed"; return strings.Join(values`, 1), helper},
		{"unknown-nested-supplier", source, strings.Replace(helper, "return len(values)", "unknown(values); return len(values)", 1) + "\nvar unknown func([]string)\n"},
		{"unknown-stored-copy", strings.Replace(source, "fn:queued.Fn", "fn:unknown", 1) + "\nvar unknown func(pgx.BatchResults) error\n", helper},
	} {
		t.Run(row.name, func(t *testing.T) {
			code := collect(t, row.caller, row.supplier)
			if got := code.functionCode(name); got != "" {
				t.Errorf("unsafe callback collection supplies function pin %q", got)
			}
			if got := code.ownCode(name); got != "" {
				t.Errorf("unsafe callback collection supplies own pin %q", got)
			}
			if got, missing := code.codeOf([]string{name}); got != "" || len(missing) != 1 || missing[0] != name {
				t.Errorf("unsafe callback collection supplies explicit pin %q, missing %q", got, missing)
			}
		})
	}
}
