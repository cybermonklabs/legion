package refs

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestKeptBacklinkCountsDoNotReuseAnAllProjectsCountForANarrowerViewer(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	ask, visibleComment, privateFinding := uuid.NewString(), uuid.NewString(), "lens/"+uuid.NewString()+"#f1"
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`insert into projects (key, name, default_assignee, visibility) values
			('KBOPEN', 'Visible', 'alice@d.example', 'public'), ('KBHID', 'Hidden', 'alice@d.example', 'private')`, nil},
		{`insert into issues (key, project_key, number, title, created_by, rank) values
			('KBOPEN-1', 'KBOPEN', 1, 'Visible', '{"kind":"user","id":"alice"}', 'a')`, nil},
		{`insert into asks (id, issue_key, author, question)
			values ($1::uuid, 'KBOPEN-1', '{"kind":"user","id":"alice"}', 'Which way?')`, []any{ask}},
		{`insert into comments (id, issue_key, author, body) values
			($1::uuid, 'KBOPEN-1', '{"kind":"user","id":"alice"}', 'Visible citation')`, []any{visibleComment}},
		{`insert into graph_nodes (kind, id, supertag, project_key, visibility, state, attributes, made_at, made_by, source_event)
			values ('block', $1, 'block', 'KBHID', 'author', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0)`, []any{privateFinding}},
		{`insert into refs (from_kind, from_id, to_kind, to_id, kind) values
			('comment', $2, 'ask', $1, 'mentions'), ('lens_block', $3, 'ask', $1, 'mentions')`, []any{ask, visibleComment, privateFinding}},
	} {
		if _, err := database.Pool.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("%s: %v", step.sql, err)
		}
	}
	worker := KeptCounts{Pool: database.Pool}
	settle := func() {
		t.Helper()
		worker.fill, worker.fillAfter = nil, worker.clock().Now().Add(-1)
		for pass := 0; ; pass++ {
			if pass == 500 {
				t.Fatal("backlink worker still has work after 500 passes")
			}
			worked, err := worker.Pass(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !worked {
				return
			}
		}
	}
	read := func(tx pgx.Tx, person, projects, open string, want int) {
		t.Helper()
		if _, err := tx.Exec(ctx, `set local role dispatch_app`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `select set_config('dispatch.viewer_sees', $1, true),
			set_config('dispatch.viewer_open', $2, true), set_config('dispatch.viewer_person', $3, true),
			set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true)`, projects, open, person); err != nil {
			t.Fatal(err)
		}
		counts := map[string]int{}
		batch := &pgx.Batch{}
		if err := QueueAskBacklinkCounts(ctx, batch, model.Actor{Kind: "user", ID: person}, []string{ask}, counts); err != nil {
			t.Fatal(err)
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatal(err)
		}
		if got := counts[ask]; got != want {
			t.Errorf("%s sees %s (open=%s): count=%d, want %d", person, projects, open, got, want)
		}
	}
	poison := func(tx pgx.Tx) {
		t.Helper()
		if _, err := tx.Exec(ctx, `set local dispatch.backlink_counts_worker = 'on'`); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `update backlink_counts set count = count + 100 where target_kind = 'ask' and target_id = $1`, ask); err != nil {
			t.Fatal(err)
		}
	}
	settle()
	for _, viewer := range []struct {
		name, person, projects, open string
		want                         int
	}{
		{"all-project author uses stored delta", "alice", "KBOPEN,KBHID", "true", 102},
		{"all-project nonauthor uses stored base", "bob", "KBOPEN,KBHID", "true", 101},
		{"hidden citing project uses live count", "alice", "KBOPEN", "true", 1},
		{"limited viewer uses live count", "alice", "KBOPEN,KBHID", "false", 2},
	} {
		t.Run(viewer.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			poison(tx)
			read(tx, viewer.person, viewer.projects, viewer.open, viewer.want)
		})
	}
}
