package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestCardReadbackAfterAskBackfill(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	const id = "00000000-0000-4000-8000-000000000001"
	const want = "Use the west door"
	const nodeOnly = "Use the east door"
	const corpus = `{"kind":"project","id":"DEMO","read":{"name":"Demo"}}
{"kind":"issue","id":"DEMO-1","read":{"title":"Doors","project":"DEMO","status":"todo","created_by":{"kind":"user","id":"reader@example.test"}}}
{"kind":"ask","id":"` + id + `","read":{"ask":{"id":"` + id + `","issue_key":"DEMO-1","author":{"kind":"user","id":"reader@example.test"},"question":"Which door?","options":[{"label":"West","description":"The open door"}],"urgency":"med","state":"answered","answer":{"user":"reader@example.test","at":"2026-01-01T00:00:00Z","text":"` + want + `","selected":["West"]}}}}
`
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "items.jsonl"), []byte(corpus), 0600); err != nil {
		t.Fatal(err)
	}
	script := "card_questions.py"
	sql, err := exec.CommandContext(ctx, "python3", "-B", script, "load-sql", "--corpus", dir).CombinedOutput()
	if err != nil {
		t.Fatalf("generate loader SQL: %v: %s", err, sql)
	}
	if _, err := database.Pool.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("load the synthetic corpus: %v", err)
	}
	if err := docs.NewDecisionStep(database, "", nil).Boot(ctx); err != nil {
		t.Fatalf("backfill asks as the second startup does: %v", err)
	}
	check := func(text string, node bool, refusal string) {
		t.Helper()
		var rowAnswer string
		if err := database.Pool.QueryRow(ctx, `select answer->>'text' from asks where id = $1`, id).Scan(&rowAnswer); err != nil || rowAnswer != want {
			t.Fatalf("legacy row answer = %q, %v; want %q unchanged", rowAnswer, err, want)
		}
		var snapshot []byte
		if err := database.Pool.QueryRow(ctx, cardPostsSQL()).Scan(&snapshot); err != nil {
			t.Fatalf("read the canonical post query: %v", err)
		}
		var posts struct {
			Asks []struct {
				NodePresent bool `json:"node_present"`
				Answer      struct{ Text string }
			}
		}
		if err := json.Unmarshal(snapshot, &posts); err != nil || len(posts.Asks) != 1 || posts.Asks[0].NodePresent != node || posts.Asks[0].Answer.Text != text {
			t.Fatalf("expected one ask with node=%v and answer=%q: %s (%v)", node, text, snapshot, err)
		}
		path := filepath.Join(dir, "posts.json")
		if err := os.WriteFile(path, snapshot, 0600); err != nil {
			t.Fatal(err)
		}
		out, err := exec.CommandContext(ctx, "python3", "-B", script, "verify", "--corpus", dir, "--stored-posts", path).CombinedOutput()
		if refusal == "" {
			if err != nil || !strings.Contains(string(out), `{"ask": 1}; 0 differ`) {
				t.Fatalf("verify the migrated positive: %v: %s", err, out)
			}
			return
		}
		if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || !strings.Contains(string(out), refusal) {
			t.Fatalf("verify must refuse %q with exit 2: %v: %s", refusal, err, out)
		}
	}
	check(want, true, "")
	changed, err := database.Pool.Exec(ctx, `update graph_tuples set to_id = $1
		where from_kind = $2 and from_id = $3 and kind = $4 and to_kind = $5 and to_id = $6 and asserted`,
		nodeOnly, graphstore.KindAsk, id, graphstore.TupleAnswer, graphstore.KindValue, want)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("change only the live node answer: %v (%v)", err, changed)
	}
	check(nodeOnly, true, "stored card projection differs")
	if _, err := database.Pool.Exec(ctx, `update asks set node_kind = null, node_address = null where id = $1`, id); err != nil {
		t.Fatalf("clear the ask's required graph binding before deleting the referenced node: %v", err)
	}
	removed, err := database.Pool.Exec(ctx, `delete from graph_nodes where kind = $1 and id = $2`, graphstore.KindAsk, id)
	if err != nil || removed.RowsAffected() != 1 {
		t.Fatalf("remove the required ask graph node: %v (%v)", err, removed)
	}
	check(want, false, "no live ask node")
}
