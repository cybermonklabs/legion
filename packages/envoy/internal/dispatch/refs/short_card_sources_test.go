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
		{Sequence: 1, Name: "text", Data: map[string]json.RawMessage{"text": json.RawMessage(`"saved replay source data"`)}},
		{Sequence: 2, Name: "end", Data: map[string]json.RawMessage{"words": json.RawMessage(`4`), "items": json.RawMessage(`0`)}},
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

func rawJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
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
				{Sequence: 2, Name: "text", Data: map[string]json.RawMessage{"text": json.RawMessage(`"saved source-arm data"`)}},
				{Sequence: 3, Name: "end", Data: map[string]json.RawMessage{"words": json.RawMessage(`3`), "items": json.RawMessage(`0`)}},
			}
			if one.statement == citation {
				saved = append([]model.GraphFrame{{Sequence: 1, Name: "item", Data: map[string]json.RawMessage{"kind": rawJSON(t, one.kind), "id": rawJSON(t, one.id)}}}, saved...)
			}
			for _, reader := range []struct {
				who  model.Actor
				want bool
			}{{accessOutsider, false}, {accessInsider, one.insider}, {model.ServerReader, one.insider},
				{everyAuthor, one.insider}, {everyOutsider, one.insider}} {
				got, err := ShortCardSourcesReadable(ctx, tx, *reader.who.Viewer, run)
				if err != nil || got != reader.want {
					t.Errorf("%s replays source %v/%v: readable %t, error %v, want %t", reader.who.ID, one.kind, one.id, got, err, reader.want)
				}
				if reader.who.ID == "alice" {
					want := saved
					if !reader.want {
						want = []model.GraphFrame{{Sequence: 3, Name: "error", Data: map[string]json.RawMessage{"code": json.RawMessage(`"ANSWER_WITHDRAWN"`)}}}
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
	for _, one := range []struct {
		name, owner       string
		outsider, insider bool
	}{
		{"an issue that every reader may read", `{"kind":"issue","key":"PUB-1","title":"The issue every case cites"}`, true, true},
		{"a document that every reader may read", `{"kind":"document","artifact_id":"` + accessPublicProjectDoc + `","name":"charter"}`, true, true},
		{"no owner, as an earlier server saved it", `null`, true, true},
		{"an issue of a private project", `{"kind":"issue","key":"PRIV-1","title":"An issue of PRIV"}`, false, true},
		{"a document of a private project", `{"kind":"document","artifact_id":"` + accessPrivateProjectDoc + `","name":"charter"}`, false, true},
		{"an issue that is gone", `{"kind":"issue","key":"PUB-404"}`, false, false},
		{"a document that is gone", `{"kind":"document","artifact_id":"acce5500-0000-4000-8000-000000000999"}`, false, false},
		{"an owner with no identity", `{"kind":"issue"}`, false, false},
		{"an owner of no known kind", `{"kind":"harbour","key":"PUB"}`, false, false},
		{"a project that every reader may read", `{"kind":"project","key":"PUB"}`, true, true},
		{"a private project", `{"kind":"project","key":"PRIV"}`, false, true},
	} {
		t.Run("a comment that every reader may read, owned by "+one.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			run, _ := seedShortCardReplayRun(t, ctx, tx, accessOutsider)
			if _, err := tx.Exec(ctx, `insert into going_events (request_id, sequence, name, data)
				values ($1, 3, 'item', jsonb_strip_nulls(jsonb_build_object('kind', 'comment', 'id', $2::text, 'owner', $3::jsonb)))`,
				run, accessPublicComment, one.owner); err != nil {
				t.Fatalf("save the item: %v", err)
			}
			for _, reader := range []struct {
				who  model.Actor
				want bool
			}{{accessOutsider, one.outsider}, {accessInsider, one.insider}, {everyOutsider, one.insider}} {
				if got, err := ShortCardSourcesReadable(ctx, tx, *reader.who.Viewer, run); err != nil || got != reader.want {
					t.Errorf("the viewer %+v may read the card: %t, error %v, want %t", *reader.who.Viewer, got, err, reader.want)
				}
			}
		})
	}
	for _, one := range []struct{ kind, table, id string }{
		{"comment", "comments", accessPublicComment},
		{"message", "messages", accessPublicMessage},
	} {
		t.Run("deleted "+one.kind, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			run, _ := seedShortCardReplayRun(t, ctx, tx, accessOutsider)
			for _, source := range []string{input, post} {
				if _, err := tx.Exec(ctx, source, run, one.kind, one.id); err != nil {
					t.Fatalf("record the %s as given to the model: %v", one.kind, err)
				}
			}
			requireReadable := func(when string, want bool) {
				t.Helper()
				for _, who := range []model.Actor{accessOutsider, everyOutsider} {
					if got, err := ShortCardSourcesReadable(ctx, tx, *who.Viewer, run); err != nil || got != want {
						t.Errorf("%s the delete of the %s its model was given, the run is readable %t to the viewer %+v, error %v, want %t",
							when, one.kind, got, *who.Viewer, err, want)
					}
				}
			}
			requireReadable("before", true)
			deleted := time.Now()
			markPrefixPost(t, tx, one.table, one.id, nil, &deleted)
			requireReadable("after", false)
		})
	}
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
			if got, err := ShortCardSourcesReadable(ctx, database.Pool, *who.Viewer, run); err != nil || !got {
				t.Errorf("a run with no source for %s replays %t, error %v, want true", who.ID, got, err)
			}
			if got, err := interactionFrames(ctx, database.Pool, who, run); err != nil || !reflect.DeepEqual(got, original) {
				t.Errorf("a run with no source for %s has frames %+v, error %v, want %+v", who.ID, got, err, original)
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if got, err := ShortCardSourcesReadable(cancelled, database.Pool, *who.Viewer, run); !errors.Is(err, context.Canceled) || got {
				t.Errorf("a failed source read replays %t, error %v, want context cancellation", got, err)
			}
			if got, err := interactionFrames(cancelled, database.Pool, who, run); !errors.Is(err, context.Canceled) || len(got) != 0 {
				t.Errorf("a failed frame read replays %+v, error %v, want context cancellation", got, err)
			}
			if _, err := database.Pool.Exec(ctx, `delete from going_requests where id = $1`, run); err != nil {
				t.Fatal(err)
			}
			if got, err := ShortCardSourcesReadable(ctx, database.Pool, *who.Viewer, run); err != nil || got {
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
			if got, err := interactionFrames(ctx, database.Pool, unresolved, run); !errors.Is(err, ErrNoViewer) || len(got) != 0 {
				t.Errorf("a reader with no viewer replays frames %+v, error %v, want ErrNoViewer", got, err)
			}
		}
	})
}

// TestClaimantSourcesKeepPublicReplayAndRequireTheirProjectsInPrivate: the source identities protect the answer
// without appearing among its item frames. An unplaced claimant cannot authorize a private replay.
func TestClaimantSourcesKeepPublicReplayAndRequireTheirProjectsInPrivate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	seedNodeAccess(t, ctx, database.Pool)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `insert into agent_sessions (id, project_key, placed_by_broker) values
		('known-public', 'PUB', true), ('known-hidden', 'PRIV', true), ('unplaced-claimant', null, true)`); err != nil {
		t.Fatal(err)
	}
	for _, source := range []struct {
		name, kind, id    string
		outsider, insider bool
	}{
		{"public session", "session", "known-public", true, true},
		{"hidden session", "session", "known-hidden", false, true},
		{"unplaced session", "session", "unplaced-claimant", false, false},
		{"unknown session", "session", "unknown-claimant", false, false},
		{"public project", "project", "PUB", true, true},
		{"hidden project", "project", "PRIV", false, true},
		{"unknown project", "project", "UNKNOWN", false, false},
	} {
		t.Run(source.name, func(t *testing.T) {
			run, frames := seedShortCardReplayRun(t, ctx, tx, accessInsider)
			if _, err := tx.Exec(ctx, `insert into going_request_sources (request_id, kind, item_id) values ($1, $2, $3)`,
				run, source.kind, source.id); err != nil {
				t.Fatal(err)
			}
			for _, reader := range []struct {
				name   string
				viewer model.Viewer
				want   bool
			}{
				{"public deployment", model.Viewer{Open: true}, true},
				{"server", *model.ServerViewer, true},
				{"outsider", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PUB"}}, source.outsider},
				{"insider", model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"PUB", "PRIV"}}, source.insider},
				{"limited outsider", model.Viewer{Restricted: true, AnyPrivate: true, Sees: []string{"PUB"}}, source.outsider},
			} {
				if got, err := ShortCardSourcesReadable(ctx, tx, reader.viewer, run); err != nil || got != reader.want {
					t.Errorf("%s replays %s: %t, %v, want %t", reader.name, source.name, got, err, reader.want)
				}
			}
			public := accessInsider
			public.Viewer = &model.Viewer{Open: true}
			if got, err := interactionFrames(ctx, tx, public, run); err != nil || !reflect.DeepEqual(got, frames) {
				t.Errorf("public frames are %+v, %v, want unchanged %+v with no claimant source item", got, err, frames)
			}
		})
	}
}
