package refs

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func seedShortCardReplayRun(t *testing.T, ctx context.Context, tx pgx.Tx, author model.Actor) (string, []model.GraphFrame) {
	t.Helper()
	encoded, err := json.Marshal(author.Recorded())
	if err != nil {
		t.Fatal(err)
	}
	var run string
	if err := tx.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
		values ($1, '', 'Where is it?', now() + interval '1 hour') returning id::text`, encoded).Scan(&run); err != nil {
		t.Fatal(err)
	}
	frames := []model.GraphFrame{
		{Sequence: 1, Name: "text", Data: map[string]any{"text": "saved replay source data"}},
		{Sequence: 2, Name: "end", Data: map[string]any{"words": json.Number("4"), "items": json.Number("0")}},
	}
	for _, frame := range frames {
		data, err := json.Marshal(frame.Data)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into going_events (request_id, sequence, name, data) values ($1, $2, $3, $4)`,
			run, frame.Sequence, frame.Name, data); err != nil {
			t.Fatal(err)
		}
	}
	if written, err := graphstore.WriteRun(ctx, tx, run); err != nil || !written.Held {
		t.Fatalf("write the saved run's interaction and frame tuples: %+v, error %v", written, err)
	}
	return run, frames
}

func TestShortCardReplayChecksEverySourceArmAndRefusesUnknownSources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	everyAuthor := accessInsider
	everyAuthor.Viewer = &model.Viewer{Open: true}
	everyOutsider := accessOutsider
	everyOutsider.Viewer = &model.Viewer{Open: true}
	const input = `insert into going_request_sources (request_id, kind, item_id) values ($1, $2, $3)`
	const citation = `insert into going_events (request_id, sequence, name, data)
		values ($1, 1, 'item', jsonb_build_object('kind', $2::text, 'id', $3::text))`
	const post = `insert into going_request_posts (request_id, comment_id, message_id)
		values ($1, case when $2::text = 'comment' then $3::uuid end,
			case when $2::text = 'message' then $3::uuid end)`
	for _, one := range []struct {
		name, statement string
		kind, id        any
		insider         bool
	}{
		{"uncited issue", input, "issue", "PRIV-1", true},
		{"uncited document", input, "document", accessPrivateDocument, true},
		{"uncited ask", input, "ask", accessPrivateAsk, true},
		{"uncited comment", input, "comment", accessPrivateComment, true},
		{"uncited message", input, "message", accessPrivateMessage, true},
		{"citation alone", citation, "issue", "PRIV-1", true},
		{"comment post alone", post, "comment", accessPrivateComment, true},
		{"message post alone", post, "message", accessPrivateMessage, true},
		{"unknown source kind", citation, "artifact", accessPublicDocument, false},
		{"null source kind", citation, nil, accessPublicDocument, false},
		{"null source id", citation, "document", nil, false},
		{"malformed uuid", citation, "document", "not-a-uuid", false},
		{"malformed ask uuid", citation, "ask", "not-a-uuid", false},
		{"malformed comment uuid", citation, "comment", "not-a-uuid", false},
		{"malformed message uuid", citation, "message", "not-a-uuid", false},
		{"missing issue", input, "issue", "PUB-404", false},
		{"missing document", input, "document", "acce5500-0000-4000-8000-000000000999", false},
		{"missing ask", input, "ask", "acce5500-0000-4000-8000-000000000999", false},
		{"missing comment", input, "comment", "acce5500-0000-4000-8000-000000000999", false},
		{"missing message", input, "message", "acce5500-0000-4000-8000-000000000999", false},
	} {
		t.Run(one.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			var run string
			if err := tx.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
				values ('{"kind":"user","id":"alice"}', '', 'Where is it?', now() + interval '1 hour')
				returning id::text`).Scan(&run); err != nil {
				t.Fatalf("record a run: %v", err)
			}
			if _, err := tx.Exec(ctx, one.statement, run, one.kind, one.id); err != nil {
				t.Fatalf("record its source: %v", err)
			}
			if _, err := tx.Exec(ctx, input, run, "issue", accessIssue); err != nil {
				t.Fatalf("record the independently readable source: %v", err)
			}
			if _, err := tx.Exec(ctx, `insert into going_events (request_id, sequence, name, data) values
				($1, 2, 'text', '{"text":"saved source-arm data"}'),
				($1, 3, 'end', '{"words":3,"items":0}')`, run); err != nil {
				t.Fatal(err)
			}
			if written, err := graphstore.WriteRun(ctx, tx, run); err != nil || !written.Held {
				t.Fatalf("write the source-arm interaction and frames: %+v, error %v", written, err)
			}
			saved := []model.GraphFrame{
				{Sequence: 2, Name: "text", Data: map[string]any{"text": "saved source-arm data"}},
				{Sequence: 3, Name: "end", Data: map[string]any{"words": json.Number("3"), "items": json.Number("0")}},
			}
			if one.statement == citation {
				saved = append([]model.GraphFrame{{Sequence: 1, Name: "item", Data: map[string]any{"kind": one.kind, "id": one.id}}}, saved...)
			}
			for _, reader := range []struct {
				who  model.Actor
				want bool
			}{{accessOutsider, false}, {accessInsider, one.insider}, {model.ServerReader, one.insider},
				{everyAuthor, one.insider}, {everyOutsider, one.insider}} {
				got, err := ShortCardSourcesReadable(ctx, tx, reader.who, run)
				if err != nil || got != reader.want {
					t.Errorf("%s replays source %v/%v: readable %t, error %v, want %t", reader.who.ID, one.kind, one.id, got, err, reader.want)
				}
				if reader.who.ID == "alice" {
					want := saved
					if !reader.want {
						want = []model.GraphFrame{{Sequence: 3, Name: "error", Data: map[string]any{"code": "ANSWER_WITHDRAWN"}}}
					}
					if got, err := interactionFrames(ctx, tx, reader.who, run); err != nil || !reflect.DeepEqual(got, want) {
						t.Errorf("%s reads source-arm frames %+v, error %v, want %+v", reader.who.ID, got, err, want)
					}
					node, found, err := Node(ctx, tx, reader.who, graphstore.KindInteraction, run, false)
					if err != nil || !found || !reflect.DeepEqual(node.Frames, want) {
						t.Errorf("%s reads source-arm node: found %t, frames %+v, error %v, want %+v", reader.who.ID, found, node.Frames, err, want)
					}
				}
			}
		})
	}
	t.Run("author visibility", func(t *testing.T) {
		for _, source := range []struct{ kind, id, address string }{
			{"issue", accessIssue, accessIssue},
			{"document", accessPublicDocument, "PUB-1/open"},
			{"ask", accessPublicAsk, accessPublicAsk},
			{"comment", accessPublicComment, accessPublicComment},
			{"message", accessPublicMessage, accessPublicMessage},
		} {
			t.Run(source.kind, func(t *testing.T) {
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				kind := source.kind
				if kind == "document" {
					kind = graphstore.KindArtifact
				}
				readers := []struct {
					name   string
					who    model.Actor
					author bool
				}{
					{"held author", accessInsider, true},
					{"held nonauthor", accessOutsider, false},
					{"open empty-Sees author", everyAuthor, true},
					{"open empty-Sees nonauthor", everyOutsider, false},
				}
				runs := map[string]string{}
				var original []model.GraphFrame
				for _, who := range []model.Actor{accessInsider, accessOutsider} {
					run, frames := seedShortCardReplayRun(t, ctx, tx, who)
					if _, err := tx.Exec(ctx, input, run, source.kind, source.id); err != nil {
						t.Fatal(err)
					}
					runs[who.ID], original = run, frames
				}
				check := func(t *testing.T, reserved bool) {
					t.Helper()
					for _, reader := range readers {
						t.Run(reader.name, func(t *testing.T) {
							readable := !reserved || reader.author
							if _, found, err := Node(ctx, tx, reader.who, kind, source.address, true); err != nil || found != readable {
								t.Errorf("source node %s for %s: found %t, error %v, want %t", source.kind, reader.who.ID, found, err, readable)
							}
							run := runs[reader.who.ID]
							if got, err := ShortCardSourcesReadable(ctx, tx, reader.who, run); err != nil || got != readable {
								t.Errorf("source replay for %s: readable %t, error %v, want %t", reader.who.ID, got, err, readable)
							}
							want := original
							if !readable {
								want = []model.GraphFrame{{Sequence: 2, Name: "error", Data: map[string]any{"code": "ANSWER_WITHDRAWN"}}}
							}
							if got, err := interactionFrames(ctx, tx, reader.who, run); err != nil || !reflect.DeepEqual(got, want) {
								t.Errorf("saved interaction frames for %s: %+v, error %v, want %+v", reader.who.ID, got, err, want)
							}
							node, found, err := Node(ctx, tx, reader.who, graphstore.KindInteraction, run, false)
							if err != nil || !found || !reflect.DeepEqual(node.Frames, want) {
								t.Errorf("saved interaction node for %s: found %t, frames %+v, error %v, want %+v", reader.who.ID, found, node.Frames, err, want)
							}
						})
					}
				}
				t.Run("before reservation", func(t *testing.T) { check(t, false) })
				if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
					Kind: kind, ID: source.address, Supertag: kind, State: graphstore.StateLive,
					MadeAt: time.Now().UTC(), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
				}); err != nil {
					t.Fatal(err)
				}
				t.Run("after reservation", func(t *testing.T) { check(t, true) })
			})
		}
	})
	t.Run("no sources", func(t *testing.T) {
		for _, who := range []model.Actor{accessOutsider, accessInsider, everyOutsider, everyAuthor} {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			run, original := seedShortCardReplayRun(t, ctx, tx, who)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if got, err := ShortCardSourcesReadable(ctx, database.Pool, who, run); err != nil || !got {
				t.Errorf("a run with no source for %s replays %t, error %v, want true", who.ID, got, err)
			}
			if got, err := interactionFrames(ctx, database.Pool, who, run); err != nil || !reflect.DeepEqual(got, original) {
				t.Errorf("a run with no source for %s has frames %+v, error %v, want %+v", who.ID, got, err, original)
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if got, err := ShortCardSourcesReadable(cancelled, database.Pool, who, run); !errors.Is(err, context.Canceled) || got {
				t.Errorf("a failed source read replays %t, error %v, want context cancellation", got, err)
			}
			if got, err := interactionFrames(cancelled, database.Pool, who, run); !errors.Is(err, context.Canceled) || len(got) != 0 {
				t.Errorf("a failed frame read replays %+v, error %v, want context cancellation", got, err)
			}
			if _, err := database.Pool.Exec(ctx, `delete from going_requests where id = $1`, run); err != nil {
				t.Fatal(err)
			}
			if got, err := ShortCardSourcesReadable(ctx, database.Pool, who, run); err != nil || got {
				t.Errorf("a missing run for %s replays %t, error %v, want false", who.ID, got, err)
			}
			if got, err := interactionFrames(ctx, database.Pool, who, run); err != nil || len(got) != 0 {
				t.Errorf("a missing run for %s replays frames %+v, error %v, want none", who.ID, got, err)
			}
			node, found, err := Node(ctx, database.Pool, who, graphstore.KindInteraction, run, false)
			if err != nil || !found || len(node.Frames) != 0 {
				t.Errorf("a rowless interaction for %s: found %t, frames %+v, error %v, want a node with no frames", who.ID, found, node.Frames, err)
			}
			unresolved := who
			unresolved.Viewer = nil
			if got, err := ShortCardSourcesReadable(ctx, database.Pool, unresolved, run); !errors.Is(err, ErrNoViewer) || got {
				t.Errorf("a reader with no viewer replays %t, error %v, want ErrNoViewer", got, err)
			}
			if got, err := interactionFrames(ctx, database.Pool, unresolved, run); !errors.Is(err, ErrNoViewer) || len(got) != 0 {
				t.Errorf("a reader with no viewer replays frames %+v, error %v, want ErrNoViewer", got, err)
			}
		}
	})
}
