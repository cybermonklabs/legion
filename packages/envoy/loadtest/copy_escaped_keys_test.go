package main

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAReplicasAnswerHoldsTheWordsOfItsFact answers a question with keys after a line break, after a tab and within a
// line. The row holds the answer as JSON, where a line break is an escape, and the graph holds it as plain text. The
// label that the answer chooses is JSON in both.
func TestAReplicasAnswerHoldsTheWordsOfItsFact(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	writeSmallCopySource(t, database, "OPEN", 3)
	const multiple = 3
	var slug, text string
	t.Run("answer a question", func(t *testing.T) {
		handler := newCopyTestServer(t, database)
		body := func(v map[string]any) string {
			b, err := json.Marshal(v)
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		read := func(sql string) (v string) {
			if err := database.Pool.QueryRow(ctx, sql).Scan(&v); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
			return v
		}
		copyTestPost(t, handler, "/api/v1/projects/OPEN/artifacts", body(map[string]any{"name": "charter.md", "content": "# Charter\n"}))
		slug = read(`select slug from artifacts where issue_key is null and project_key = 'OPEN'`)
		copyTestPost(t, handler, "/api/v1/issues/OPEN-1/asks", body(map[string]any{
			"question": "Which comes first?", "urgency": "low",
			"options": []map[string]string{{"label": "After\nOPEN-2", "description": "It follows\nOPEN-2."}},
		}))
		text = "First\nOPEN-2, then OPEN-3.\n\nOPEN-3\tOPEN-1\nOPEN/" + slug + " says so, and C:\\nOPEN-2 is a path."
		copyTestPost(t, handler, "/api/v1/asks/"+read(`select id::text from asks where issue_key = 'OPEN-1'`)+"/answer",
			body(map[string]any{"expected_edited_at": nil, "selected": []string{"After\nOPEN-2"}, "text": text}))
	})
	opts := copyOptions{CopyID: "escaped", Multiple: multiple, PrivateProjects: []string{}, SkipMigrate: true, RecoveryPoint: time.Now().UTC()}
	if _, err := copyDatabase(ctx, newStoreTestCopyTarget(t, database), opts); err != nil {
		t.Fatal(err)
	}
	type answer struct {
		Key, Row, Fact, Option, Event, Selected, SelectedFact string
	}
	for r := range multiple {
		key := replicaKey(t, "OPEN-1", 3, r)
		rows, err := database.Pool.Query(ctx, `select a.issue_key, a.answer->>'text',
				(select string_agg(t.to_id, ' | ') from graph_tuples t where t.from_kind = a.node_kind and t.from_id = a.node_address and t.kind = 'answer'),
				a.options->0->>'description',
				(select string_agg(e.payload::text, ' ') from events e where e.issue_key = a.issue_key and e.type = 'ask.answered'),
				a.answer->'selected'->>0,
				(select string_agg(t.to_id::jsonb->>0, ' | ') from graph_tuples t where t.from_kind = a.node_kind and t.from_id = a.node_address and t.kind = 'selected')
			from asks a where a.issue_key = $1`, key)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[answer])
		if err != nil {
			t.Fatalf("the answer of %s: %v", key, err)
		}
		// The n after a backslash that the writer typed is a letter of the text, so the key after it is none.
		const typed = `C:\nOPEN-2`
		pairs := []string{typed, typed}
		for n := 1; n <= 3; n++ {
			source := "OPEN-" + strconv.Itoa(n)
			pairs = append(pairs, source, replicaKey(t, source, 3, r))
		}
		if r > 0 {
			pairs = append(pairs, "OPEN/"+slug, "OPEN/"+slug+"-r"+strconv.Itoa(r))
		}
		replica := strings.NewReplacer(pairs...)
		want := replica.Replace(text)
		if got.Row != want {
			t.Errorf("the row of %s answers %q, want %q", key, got.Row, want)
		}
		if got.Fact != got.Row {
			t.Errorf("the graph's answer of %s is %q, want the row's %q", key, got.Fact, got.Row)
		}
		if description := replica.Replace("It follows\nOPEN-2."); got.Option != description {
			t.Errorf("the option of %s reads %q, want %q", key, got.Option, description)
		}
		if label := replica.Replace("After\nOPEN-2"); got.Selected != label || got.SelectedFact != label {
			t.Errorf("the row of %s selects %q and the graph %q, want %q of both", key, got.Selected, got.SelectedFact, label)
		}
		if first := strings.Trim(strconv.Quote(want[:strings.Index(want, ",")]), `"`); !strings.Contains(got.Event, first) {
			t.Errorf("the event of %s is %s, want it to hold %s", key, got.Event, first)
		}
	}
}
