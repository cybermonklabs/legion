package refs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestShortCardReplayChecksEverySourceArmAndRefusesUnknownSources(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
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
		{"missing issue", input, "issue", "PUB-404", false},
		{"missing document", input, "document", "acce5500-0000-4000-8000-000000000999", false},
	} {
		t.Run(one.name, func(t *testing.T) {
			var run string
			if err := database.Pool.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
				values ('{"kind":"user","id":"alice"}', '', 'Where is it?', now() + interval '1 hour')
				returning id::text`).Scan(&run); err != nil {
				t.Fatalf("record a run: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, one.statement, run, one.kind, one.id); err != nil {
				t.Fatalf("record its source: %v", err)
			}
			if _, err := database.Pool.Exec(ctx, input, run, "issue", accessIssue); err != nil {
				t.Fatalf("record the independently readable source: %v", err)
			}
			for _, reader := range []struct {
				who  model.Actor
				want bool
			}{{accessOutsider, false}, {accessInsider, one.insider}, {model.ServerReader, one.insider}} {
				got, err := ShortCardSourcesReadable(ctx, database.Pool, reader.who, run)
				if err != nil || got != reader.want {
					t.Errorf("%s replays source %v/%v: readable %t, error %v, want %t", reader.who.ID, one.kind, one.id, got, err, reader.want)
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
				if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
					Kind: kind, ID: source.address, Supertag: kind, State: graphstore.StateLive,
					MadeAt: time.Now().UTC(), MadeBy: model.Actor{Kind: "user", ID: "alice"}, SourceEvent: graphstore.NoEvent,
				}); err != nil {
					t.Fatal(err)
				}
				var run string
				if err := tx.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
					values ('{"kind":"user","id":"alice"}', '', 'Where is it?', now() + interval '1 hour')
					returning id::text`).Scan(&run); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, input, run, source.kind, source.id); err != nil {
					t.Fatal(err)
				}
				everyProject := accessOutsider
				everyProject.Viewer = &model.Viewer{Open: true}
				for _, reader := range []struct {
					who  model.Actor
					want bool
				}{{accessOutsider, false}, {accessInsider, true}, {everyProject, false}} {
					if got, err := ShortCardSourcesReadable(ctx, tx, reader.who, run); err != nil || got != reader.want {
						t.Errorf("%s replays author-reserved %s: readable %t, error %v, want %t", reader.who.ID, source.kind, got, err, reader.want)
					}
				}
			})
		}
	})
	t.Run("no sources", func(t *testing.T) {
		var run string
		if err := database.Pool.QueryRow(ctx, `insert into going_requests (author, project, words, ends_at)
			values ('{"kind":"user","id":"alice"}', '', 'Where is it?', now() + interval '1 hour')
			returning id::text`).Scan(&run); err != nil {
			t.Fatal(err)
		}
		if got, err := ShortCardSourcesReadable(ctx, database.Pool, accessOutsider, run); err != nil || !got {
			t.Errorf("a run with no source replays %t, error %v, want true", got, err)
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		if got, err := ShortCardSourcesReadable(cancelled, database.Pool, accessOutsider, run); !errors.Is(err, context.Canceled) || got {
			t.Errorf("a failed source read replays %t, error %v, want context cancellation", got, err)
		}
		if _, err := database.Pool.Exec(ctx, `delete from going_requests where id = $1`, run); err != nil {
			t.Fatal(err)
		}
		if got, err := ShortCardSourcesReadable(ctx, database.Pool, accessOutsider, run); err != nil || got {
			t.Errorf("a missing run replays %t, error %v, want false", got, err)
		}
		if got, err := ShortCardSourcesReadable(ctx, database.Pool, model.Actor{Kind: "user", ID: "bob"}, run); !errors.Is(err, ErrNoViewer) || got {
			t.Errorf("a reader with no viewer replays %t, error %v, want ErrNoViewer", got, err)
		}
	})
}
