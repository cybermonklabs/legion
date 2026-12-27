package refs

import (
	"context"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestCaptureMainD51b606dRegistryStatements prints, byte for byte, every statement each loader of
// this build's registry sends under allScopes, as Closure and Edges resolve nodes, through a
// queryer that records the statement and its arguments and answers rows it builds itself, with no
// database. Each statement stands between a BEGIN line and an END line that name its kind, its
// variant and its call; the BEGIN line carries its length and sha256, and one newline the
// statement does not hold comes before the END line. Where MAIND51B606D_CAPTURE_DIR is set, each
// statement is also written there alone, as sent.
func TestCaptureMainD51b606dRegistryStatements(t *testing.T) {
	t.Parallel()
	ctx := WithResultNodes(context.Background())
	who := model.Actor{Kind: "user", ID: "alice"}
	kinds := slices.Sorted(maps.Keys(nodeRegistry))
	fmt.Printf("MAIND51B606D REGISTRY %s\n", strings.Join(kinds, " "))
	for _, kind := range kinds {
		load := nodeRegistry[kind].load
		if load == nil {
			fmt.Printf("MAIND51B606D UNRESOLVED %s\n", kind)
			continue
		}
		variants := []captureVariant{
			{name: "one-ref", ids: 1, byRefKey: true},
			{name: "many-ref", ids: 2, byRefKey: true},
			{name: "one-id", ids: 1},
			{name: "many-id", ids: 2},
		}
		switch kind {
		case "artifact":
			variants = append(variants, captureVariant{name: "retired-ref", ids: 1, byRefKey: true, answer: captureArtifactRow})
		case "block":
			variants = append(variants, captureVariant{name: "described-ref", ids: blockNodesKeptPlan + 1, byRefKey: true})
		case "lens", "lens_block", "risk":
			variants = append(variants, captureVariant{name: "parent-issue", ids: 1, byRefKey: true, answer: captureReasoningRow})
		}
		for _, variant := range variants {
			t.Run(kind+"/"+variant.name, func(t *testing.T) {
				ids := make([]string, variant.ids)
				for at := range ids {
					ids[at] = fmt.Sprintf("00000000-0000-4000-8000-%012d", at+1)
					if kind == "block" {
						ids[at] = fmt.Sprintf("CAP-1/spec#b%d", at+1)
					}
				}
				q := &captureQueryer{t: t, name: kind + "/" + variant.name, answer: variant.answer}
				if err := load(ctx, q, who, kind, variant.byRefKey, allScopes, ids, map[[2]string]resolvedNode{}); err != nil {
					t.Fatalf("load %s: %v", q.name, err)
				}
				want := 1
				if variant.answer != nil {
					want = 2
				}
				if q.calls != want {
					t.Fatalf("%s sent %d statements, want %d", q.name, q.calls, want)
				}
			})
		}
	}
}

type captureVariant struct {
	name     string
	ids      int
	byRefKey bool
	answer   []any
}

var captureNow = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

var captureArtifactRow = []any{
	"00000000-0000-4000-8000-000000000001", "CAP-1/spec", "CAP-1", "CAP", nil, "spec", "Spec", "doc", true,
	[]byte(`{"kind":"user","id":"alice"}`), captureNow, []byte(`[]`), nil, nil, nil, nil, nil, true,
}

var captureReasoningRow = []any{
	"00000000-0000-4000-8000-000000000001", []byte(`{"kind":"user","id":"alice"}`), captureNow, "live", "project", "CAP", "Captured",
	"issue", "CAP-1", "CAP-1",
	nil, nil, "", nil, nil, nil, nil,
	nil, nil, nil, nil, nil,
}

type captureQueryer struct {
	t      *testing.T
	name   string
	answer []any
	calls  int
}

func (q *captureQueryer) Query(_ context.Context, sql string, args ...any) (pgx.Rows, error) {
	q.calls++
	name := fmt.Sprintf("%s/call-%d", q.name, q.calls)
	shown := make([]string, len(args))
	for at, arg := range args {
		if raw, ok := arg.([]byte); ok {
			shown[at] = fmt.Sprintf("[]byte(%q)", raw)
			continue
		}
		shown[at] = fmt.Sprintf("%#v", arg)
	}
	fmt.Printf("MAIND51B606D ARGS %s %s\n", name, strings.Join(shown, " | "))
	fmt.Printf("MAIND51B606D BEGIN %s bytes=%d sha256=%x\n", name, len(sql), sha256.Sum256([]byte(sql)))
	fmt.Print(sql)
	fmt.Printf("\nMAIND51B606D END %s\n", name)
	if dir := os.Getenv("MAIND51B606D_CAPTURE_DIR"); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			q.t.Fatal(err)
		}
		file := strings.ReplaceAll(name, "/", ".") + ".sql"
		if err := os.WriteFile(filepath.Join(dir, file), []byte(sql), 0o644); err != nil {
			q.t.Fatal(err)
		}
	}
	if q.calls == 1 && q.answer != nil {
		return &captureRows{values: q.answer}, nil
	}
	return &captureRows{}, nil
}

func (q *captureQueryer) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	q.t.Fatalf("%s sent a QueryRow the capture does not answer: %s", q.name, sql)
	return nil
}

type captureRows struct {
	pgx.Rows
	values []any
	read   bool
}

func (r *captureRows) Next() bool {
	if r.read || r.values == nil {
		return false
	}
	r.read = true
	return true
}

func (r *captureRows) Close() {}

func (r *captureRows) Err() error { return nil }

func (r *captureRows) Scan(dest ...any) error {
	if len(dest) != len(r.values) {
		return fmt.Errorf("the capture's row holds %d columns for %d targets", len(r.values), len(dest))
	}
	for at, value := range r.values {
		target := reflect.ValueOf(dest[at]).Elem()
		if value == nil {
			target.SetZero()
			continue
		}
		held := reflect.ValueOf(value)
		if target.Kind() == reflect.Pointer && held.Type() == target.Type().Elem() {
			pointer := reflect.New(held.Type())
			pointer.Elem().Set(held)
			target.Set(pointer)
			continue
		}
		target.Set(held)
	}
	return nil
}
