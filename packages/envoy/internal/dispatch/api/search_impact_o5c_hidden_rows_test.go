package api

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Reuse the exact two carried bodies, their mutation order, before/after-index assertions and
// observer controls. The only changed fixture input is the server's O5c setting.
func TestImpactO5cHiddenRows(t *testing.T) {
	t.Parallel()
	for _, changes := range impactO5cVariants {
		t.Run(changes.String(), func(t *testing.T) {
			t.Parallel()
			setting := impactO5bHiddenRowsSetting{o5b: o5bSettings{changes: o5bAuthor | o5bFilter}, o5c: changes}
			t.Run("TestRowsAReaderMayNotReadChangeNoneOfItsResults", func(t *testing.T) {
				t.Parallel()
				impactO5bRowsAReaderMayNotReadChangeNoneOfItsResults(t, setting)
			})
			for _, word := range []string{"aurora", "tidewater"} {
				t.Run("TestAOneWordCommentMadeAuthorOnlyChangesNoneOfTheReadersResults/"+word, func(t *testing.T) {
					t.Parallel()
					impactO5bOneWordRevocation(t, setting, word)
				})
			}
			for _, step := range []string{"greatest-driver-impacts", "10001-hidden-first", "hidden-boundary-tie", "issue-moved-out"} {
				t.Run(step, func(t *testing.T) {
					t.Parallel()
					impactO5cHiddenStep(t, changes, step)
				})
			}
		})
	}
}

func impactO5cReserve(t *testing.T, db *store.Store, ids []string) {
	t.Helper()
	visibility, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(searchItemsAuthor))
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		// Batches avoid one graph writer call per hidden row. Use the real graph writer so its
		// visibility marks and the worker's later pass have the same path as the carried tests.
		for start := 0; start < len(ids); start += 250 {
			end := min(start+250, len(ids))
			nodes := make([]graphstore.Node, 0, end-start)
			for _, id := range ids[start:end] {
				nodes = append(nodes, graphstore.Node{Kind: "message", ID: id, Supertag: "message", Visibility: visibility,
					State: graphstore.StateLive, MadeAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
					MadeBy: searchItemsAuthor, SourceEvent: graphstore.NoEvent})
			}
			if err := graphstore.Write(t.Context(), tx, nodes, nil); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func impactO5cHiddenStep(t *testing.T, changes o5cChanges, step string) {
	t.Helper()
	db := storetest.Open(t)
	seedSearchItemsParent(t, db)
	hidden := 1
	if step == "greatest-driver-impacts" {
		hidden = 400
	}
	if step == "10001-hidden-first" {
		hidden = 10001
	}
	searchItemsCommit(t, db, "add the hidden rows' host", []searchItemsStatement{insertSearchIssue("SRCH-2", 2, "Neutral hidden host")})
	impactExec(t, db, `update issues set updated_at = '2026-01-01'::timestamptz where key like 'SRCH-%'`)
	body := "astrolabe hiddenprobe"
	if step == "greatest-driver-impacts" {
		body = "astrolabe astrolabe astrolabe astrolabe hiddenprobe"
	}
	impactExec(t, db, `insert into messages(id,issue_key,author,body) select
	  ('00000000-0000-4000-0000-'||lpad(n::text,12,'0'))::uuid,'SRCH-2',$1::jsonb,$2
	  from generate_series(1,$3::int) n`, searchItemsAuthorJSON, body, hidden)
	impactExec(t, db, `insert into messages(id,issue_key,author,body) select
	  ('ffffffff-ffff-4fff-8fff-'||lpad(n::text,12,'0'))::uuid,'SRCH-1',$1::jsonb,'astrolabe readableprobe'
	  from generate_series(1,150) n`, searchItemsAuthorJSON)
	impactRefill(t, db)
	impactO5bBuild(t, db)
	served := impactO5bServer(t, db)
	p := impactParameters("astrolabe")
	var ids []string
	for n := 1; n <= hidden; n++ {
		ids = append(ids, fmt.Sprintf("00000000-0000-4000-0000-%012d", n))
	}
	if step == "issue-moved-out" {
		searchItemsCommit(t, db, "add an inaccessible destination", []searchItemsStatement{
			searchItemsSQL(`insert into projects(key,name,default_assignee,visibility,owner) values('DSTN','Destination','alice','private','alice')`),
		})
		impactExec(t, db, `update issues set project_key='DSTN' where key='SRCH-2'`)
	} else {
		impactO5cReserve(t, db, ids)
	}
	before := impactO5cAnswer(t, served, 0, p)
	if before.total != 150 {
		t.Fatalf("%s fixture total=%d, want 150", step, before.total)
	}
	check := func(t *testing.T) {
		t.Helper()
		got := impactO5cAnswer(t, served, changes, p)
		if !impactO5bEqual(got, before) {
			t.Fatalf("%s with %s: %+v, want %+v", step, changes, got, before)
		}
		for _, id := range ids {
			if slices.Contains(got.rows, "message "+id) {
				t.Fatalf("hidden row %s escaped", id)
			}
		}
	}
	t.Run("before the index takes the change", check)
	// Force a text change too, so every marked row really writes search_items and the trigger
	// removes its stale public postings (or moves them to the destination project).
	impactExec(t, db, `update messages set body = body || ' indexedchange' where issue_key='SRCH-2'`)
	impactRefill(t, db)
	t.Run("after the index takes the change", check)
	t.Run("control: the observer sees the indexed change", func(t *testing.T) {
		observer := p
		observer.text, observer.who = "indexedchange", searchItemsAuthor
		if step == "issue-moved-out" {
			observer.project, observer.viewer = "", model.Viewer{Sees: []string{"SRCH", "DSTN"}}
		}
		answer := impactO5cAnswer(t, served, changes, observer)
		if answer.total != min(hidden, 10000) || len(answer.rows) == 0 {
			t.Fatalf("observer did not see %d indexed rows: %+v", hidden, answer)
		}
		reader := observer
		reader.who, reader.viewer = searchItemsReader, p.viewer
		if hiddenAnswer := impactO5cAnswer(t, served, changes, reader); hiddenAnswer.total != 0 {
			t.Fatalf("reader saw the indexed hidden change: %+v", hiddenAnswer)
		}
	})
}
