//go:build testhooks

package upkeep_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const messageRowsLeft = `select (select count(*) from embeddings where kind = 'message_block')
	+ (select count(*) from embedding_window_states where kind = 'message_block')
	+ (select count(*) from embedding_queue where kind = 'message_block')
	+ (select count(*) from meaning_vectors where kind = 'message_block')
	+ (select count(*) from refs where from_kind = 'message')`

const messageWindows = `select count(*) from embeddings where kind = 'message_block'`

const commentRows = `select coalesce(string_agg(row, E'\n' order by row), '') from (
	select 'window ' || e::text as row from embeddings e where kind = 'comment_block'
	union all select 'state ' || s::text from embedding_window_states s where kind = 'comment_block'
	union all select 'copy ' || v::text from meaning_vectors v where kind = 'comment_block'
	union all select 'reference ' || r::text from refs r where from_kind = 'comment') kept`

const everyWindowMarked = `update moved_posts_copy set windows_cursor = null`

const dropRecordsOfTheCopy = `
	drop table moved_posts_copy, comment_parties_cursor;
	alter table server_build_announcements drop column reads_no_message_table`

func (f *fixture) comment(t *testing.T, key, body string) string {
	t.Helper()
	var comment model.Comment
	must(t, json.Unmarshal(f.request(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": body}, http.StatusCreated), &comment))
	return comment.ID
}

func window(t *testing.T, f *fixture, kind, item, id, body string, count int) {
	t.Helper()
	exec(t, f.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding)
		select $1 || '_block', $1 || '/' || $2 || '#b' || n, $3, $4, $4, $5, $6::text::vector from generate_series(1, $7::int) n`,
		kind, id, body, hash(body), embed.BedrockModel, vector, count)
	exec(t, f.Pool, `insert into embedding_window_states (kind, owner_key, block_state) values ($1 || '_block', $1 || '/' || $2, $3)`,
		kind, item, hash(body))
}

func TestTheWindowsOfMessagesGoInBatches(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	issue := f.create(t, "Crossings", "A list.")
	const posts, windows, batch = 5, 50, 100
	var ids []string
	for n := range posts {
		body := fmt.Sprintf("Zebra number %d is at the river.", n)
		id := f.comment(t, issue.Key, body)
		window(t, f, "comment", id, id, body, 1)
		window(t, f, "message", id, id, body, windows)
		ids = append(ids, id)
	}
	exec(t, f.Pool, `insert into embedding_queue (kind, id, text_snapshot, content_hash) values ('message_block', 'message/' || $1 || '#b51', 'A queued text', 'new')`, ids[0])
	exec(t, f.Pool, `insert into embedding_window_states (kind, owner_key, block_state) values ('message_block', 'message/' || gen_random_uuid(), 'gone')`)
	exec(t, f.Pool, `insert into meaning_vectors (project_key, kind, id, owner_id, model, embedding)
		select 'UP', 'message_block', 'message/' || $1 || '#b' || n, $1, $2, $3::text::halfvec from generate_series(1, 3) n on conflict do nothing`, ids[0], embed.BedrockModel, vector)
	exec(t, f.Pool, `update meaning_vectors_fill set kind = '', id = '', done = false, paused = false, requires_backup = false, backup_ref = null`)
	for filled := false; !filled; {
		copied, err := f.FillMeaningVectorsBatch(t.Context())
		must(t, err)
		filled = copied.Done
	}
	if copies := number(t, f, `select count(*) from meaning_vectors where kind = 'comment_block'`); copies != posts {
		t.Fatalf("the fixture has %d copies of the comments' vectors, want %d", copies, posts)
	}
	comments := textAt(t, f, commentRows)

	w, hold := f.worker(t)
	must(t, w.Activate(t.Context()))
	drain(t, w, f)
	w.MessageBatchSize(batch)
	held := begin(t, f, pgx.ReadCommitted)
	exec(t, held, `select from embeddings where kind = 'message_block' and id = 'message/' || $1 || '#b7' for update`, ids[2])
	left := number(t, f, messageWindows)
	if left != posts*windows {
		t.Fatalf("the fixture has %d windows of messages, want %d", left, posts*windows)
	}
	for range 12 {
		done, err := w.DeleteMessageRows(t.Context())
		must(t, err)
		if done {
			t.Fatalf("the pass says it is done while another transaction holds a window; %d rows are left", number(t, f, messageRowsLeft))
		}
		now := number(t, f, messageWindows)
		if left-now > batch {
			t.Fatalf("one batch deleted %d windows, want %d at most", left-now, batch)
		}
		left = now
	}
	if all := number(t, f, messageRowsLeft); left != 1 || all != 1 {
		t.Fatalf("with one window held, the pass left %d windows and %d rows of messages, want the held window alone", left, all)
	}
	must(t, held.Rollback(t.Context()))
	must(t, hold.Release(t.Context()))

	f.startWith(t, nil, upkeep.RunWithMessagesAtOnce)
	testwait.Eventually(t, "the search upkeep to delete the window that was held", func() bool {
		return number(t, f, messageRowsLeft) == 0
	})
	if now := textAt(t, f, commentRows); now != comments {
		t.Errorf("the comments' rows changed\nfrom %s\nto %s", comments, now)
	}
}

func TestTheReferencesOfMessagesGo(t *testing.T) {
	f := openFixture(t, true)
	f.api(t)
	issue, cited := f.create(t, "Citing", "A list."), f.create(t, "Cited", "Another list.")
	post := f.comment(t, issue.Key, "See dispatch://"+cited.Key+".")
	citer := f.comment(t, issue.Key, "As dispatch://"+issue.Key+"/message/"+post+" says.")
	exec(t, f.Pool, `insert into refs (from_kind, from_id, to_kind, to_id, excerpt_text)
		values ('message', $1, 'issue', $2, 'See the other list.'), ('message', gen_random_uuid()::text, 'issue', $2, 'Of no comment.')`, post, cited.Key)
	exec(t, f.Pool, everyWindowMarked)
	comments := textAt(t, f, commentRows)

	w, _ := f.worker(t)
	must(t, w.Activate(t.Context()))
	w.ServeAs("", true)
	for range 2 {
		_, err := w.DeleteMessageRows(t.Context())
		must(t, err)
	}
	if left := number(t, f, messageRowsLeft); left != 0 {
		t.Fatalf("%d references still start at a message, want none", left)
	}
	if owed := number(t, f, `select (select count(*) from refs_forms_owed where kind = 'message') + (select count(*) from refs_grammar_owed where kind = 'message')
		+ (select count(*) from refs_decisions_forms_owed where kind = 'message') + (select count(*) from refs_store_forms_owed where kind = 'message')
		+ (select count(*) from refs_result_forms_owed where kind = 'message') + (select count(*) from refs_one_source_owed where kind = 'message')`); owed != 0 {
		t.Errorf("the pass left %d messages owed an index, which nothing settles", owed)
	}
	if now := textAt(t, f, commentRows); now != comments {
		t.Errorf("the references of the comments changed\nfrom %s\nto %s", comments, now)
	}
	to := number(t, f, `select count(*) from refs where (from_kind, from_id, to_kind, to_id) = ('comment', $1, 'message', $2)`, citer, post)
	node, found, err := refs.Node(t.Context(), f.Pool, model.ServerReader, "message", post, false)
	must(t, err)
	if to != 1 || !found || node.Kind != "comment" || node.ID != post {
		t.Errorf("%d references to the message, which opens %s %s (found %t); want one, and the comment %s", to, node.Kind, node.ID, found, post)
	}
}

func TestTheRowsOfMessagesGoWithoutTheRecordsOfTheCopy(t *testing.T) {
	for _, embeds := range []bool{false, true} {
		t.Run(fmt.Sprintf("the server has an embedder %t", embeds), func(t *testing.T) {
			f := openFixture(t, true)
			f.api(t)
			id := f.comment(t, f.create(t, "Crossings", "A list.").Key, "A zebra.")
			window(t, f, "message", id, id, "A zebra.", 3)
			exec(t, f.Pool, dropRecordsOfTheCopy)
			records := &logtest.Recorder{}
			f.startWith(t, slog.New(records), func(ctx context.Context, cfg upkeep.Config) {
				cfg.Embeds = embeds
				upkeep.RunWithMessagesAtOnce(ctx, cfg)
			})
			testwait.Until(t, "the search upkeep to delete the windows of messages", func() (string, bool) {
				var failed []string
				for _, record := range records.Records() {
					if record.Level >= slog.LevelWarn {
						failed = append(failed, record.Message)
						record.Attrs(func(attribute slog.Attr) bool {
							failed = append(failed, attribute.String())
							return true
						})
					}
				}
				if len(failed) != 0 {
					t.Fatalf("the search upkeep logs %q", failed)
				}
				left := number(t, f, messageRowsLeft)
				return fmt.Sprintf("%d rows left", left), left == 0
			})
		})
	}
}

func TestTheRowsOfMessagesStayWhile(t *testing.T) {
	for _, row := range []struct {
		what           string
		embeds         bool
		begin, release func(t *testing.T, f *fixture)
	}{
		{
			what: "a comment's windows are not marked yet and the server has an embedder", embeds: true,
			begin:   func(*testing.T, *fixture) {},
			release: func(t *testing.T, f *fixture) { exec(t, f.Pool, everyWindowMarked) },
		},
		{
			what: "the record of the copy stands and a comment's windows are not marked yet", embeds: true,
			begin:   func(*testing.T, *fixture) {},
			release: func(t *testing.T, f *fixture) { exec(t, f.Pool, dropRecordsOfTheCopy) },
		},
		{
			what: "a process of another build is live",
			begin: func(t *testing.T, f *fixture) {
				_, err := processes.Register(t.Context(), f.Pool, processes.Instance{Commit: "before", SigningKeys: []string{"key"}}, nil)
				must(t, err)
			},
			release: func(t *testing.T, f *fixture) { exec(t, f.Pool, `delete from server_processes`) },
		},
		{
			what: "the graph of messages stands",
			begin: func(t *testing.T, f *fixture) {
				exec(t, f.Pool, `create index if not exists embeddings_cosine_message_block on embeddings using hnsw (embedding vector_cosine_ops)
					where kind = 'message_block' and embedding is not null`)
			},
			release: func(t *testing.T, f *fixture) {
				_, err := f.RetireIndexes(t.Context())
				must(t, err)
			},
		},
	} {
		t.Run(row.what, func(t *testing.T) {
			f := openFixture(t, true)
			f.api(t)
			id := f.comment(t, f.create(t, "Crossings", "A list.").Key, "A zebra.")
			window(t, f, "message", id, id, "A zebra.", 3)
			w, _ := f.worker(t)
			must(t, w.Activate(t.Context()))
			w.ServeAs("this", row.embeds)
			row.begin(t, f)
			before := number(t, f, messageRowsLeft)
			for range 3 {
				done, err := w.DeleteMessageRows(t.Context())
				must(t, err)
				if left := number(t, f, messageRowsLeft); done || left != before {
					t.Fatalf("the pass left %d of %d rows (done %t), want every one while %s", left, before, done, row.what)
				}
			}
			row.release(t, f)
			for range 4 {
				_, err := w.DeleteMessageRows(t.Context())
				must(t, err)
			}
			if left := number(t, f, messageRowsLeft); left != 0 {
				t.Errorf("the pass left %d rows once it no longer has to wait, want none", left)
			}
		})
	}
}
