//go:build testhooks

package going_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type goingSourceWriterKey struct{}

type goingSourceWriterTrace struct {
	began    chan uint32
	inserts  chan struct{}
	released chan struct{}
	release  func()
}

func newGoingSourceWriterTrace() *goingSourceWriterTrace {
	released := make(chan struct{})
	return &goingSourceWriterTrace{
		began:    make(chan uint32, 1),
		inserts:  make(chan struct{}, 1),
		released: released,
		release:  sync.OnceFunc(func() { close(released) }),
	}
}

func (trace *goingSourceWriterTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(goingSourceWriterKey{}) == nil {
		return ctx
	}
	select {
	case trace.began <- conn.PgConn().PID():
	default:
	}
	if strings.Contains(data.SQL, "insert into going_request_posts") {
		trace.inserts <- struct{}{}
		select {
		case <-trace.released:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*goingSourceWriterTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestGoingSourceWriterOrdersBothCommentsBeforeItsRequest: the writer locks the comments it names in the order of their
// ids, as every writer of their keys does, whatever order its hits name them in, then the message, and its request after
// all. A change of a post's keys holds the post FOR UPDATE and then takes the requests that name it, so another order
// could deadlock with one. An edit of an issue's comment changes no key, so the test takes that lock itself. The writer
// runs a second time over the rows of a first run, and each run's posts keep the protection that the message had when the
// run read it.
func TestGoingSourceWriterOrdersBothCommentsBeforeItsRequest(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"source_writer", "change_of_the_later_comment", "change_of_the_earlier_comment", "change_of_the_message"} {
		t.Run(first+"_commits_first", func(t *testing.T) {
			ctx := testwait.Context(t)
			trace := newGoingSourceWriterTrace()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: trace})
			issue := rig.Issue(t, apitest.BrokerTestProject, "An issue with two comments and a message", nil)
			comment := func(body string) string {
				t.Helper()
				return testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}))
			}
			comments := []string{comment("One comment."), comment("Another comment.")}
			slices.Sort(comments)
			earlier, later := comments[0], comments[1]
			message := apitest.CreateIssueMessage(t, rig.Handler, issue, map[string]any{"body": "The message."}, apitest.BrokerTestPerson).ID

			writerCtx := store.WithViewer(ctx, store.Viewer{Person: apitest.BrokerTestPerson, Open: true, Sees: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}})
			question, err := api.ServerRecordGoingRequestForTest(rig.Served, writerCtx, model.BrowserActor(apitest.BrokerTestPerson), apitest.BrokerTestProject, "Read both comments and the message")
			if err != nil {
				t.Fatal(err)
			}
			var role string
			if err := rig.Served.Deps.Store.Pool.QueryRow(writerCtx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
				t.Fatalf("the source writer runs as %q (%v), want %s", role, err, store.RequestRole)
			}
			hits := []going.Hit{{Kind: "message", ID: message}, {Kind: "comment", ID: later}, {Kind: "comment", ID: earlier}}
			texts := map[string]going.Body{
				hits[0].Key(): {Passage: "The message."},
				hits[1].Key(): {Passage: "One passage."},
				hits[2].Key(): {Passage: "Another passage."},
			}
			if err := api.ServerRecordGoingSourcesForTest(rig.Served, writerCtx, question.ID, hits, texts, nil); err != nil {
				t.Fatalf("store the sources and posts of a first run: %v", err)
			}
			const protect = `update messages set copied_project_keys = array[$2::text] where id = $1::uuid`
			startWriter := func() <-chan error {
				return startGoingLockBackground(t, context.WithValue(writerCtx, goingSourceWriterKey{}, true), "the source writer", func(ctx context.Context) error {
					return api.ServerRecordGoingSourcesForTest(rig.Served, ctx, question.ID, hits, texts, nil)
				})
			}

			var written <-chan error
			if first == "source_writer" {
				written = startWriter()
				select {
				case <-trace.inserts:
				case err := <-written:
					t.Fatalf("the source writer returned before its INSERT: %v", err)
				case <-ctx.Done():
					t.Fatalf("wait for the source writer's INSERT: %v", ctx.Err())
				}
				for name, id := range map[string]string{"earlier": earlier, "later": later} {
					if !goingLockRefused(t, rig, "comments", "update", id) {
						t.Errorf("the source writer reached its INSERT without the %s comment", name)
					}
				}
				if !goingLockRefused(t, rig, "messages", "update", message) {
					t.Error("the source writer reached its INSERT without the message")
				}
				if !goingLockRefused(t, rig, "going_requests", "no key update", question.ID) {
					t.Error("the source writer reached its INSERT without its request")
				}
				if goingLockRefused(t, rig, "going_requests", "key share", question.ID) {
					t.Error("the source writer's lock on its request keeps a row that names the request from being written")
				}
				trace.release()
			} else {
				trace.release()
				change := beginGoingLockTx(t, ctx, rig.Database)
				table, changed := "comments", later
				switch first {
				case "change_of_the_earlier_comment":
					changed = earlier
				case "change_of_the_message":
					table, changed = "messages", message
				}
				if _, err := change.Exec(ctx, `select 1 from `+table+` where id = $1::uuid for update`, changed); err != nil {
					t.Fatalf("hold the post that changes: %v", err)
				}
				written = startWriter()
				writer := testwait.Receive(t, "the source writer's first statement", trace.began)
				if err, early := storetest.WaitForQueuedBehind(t, change, writer, written); early {
					t.Fatalf("the source writer returned %v before the change of a post it names committed", err)
				}
				if goingLockRefused(t, rig, "going_requests", "update", question.ID) {
					t.Error("the source writer locked its request before every post")
				}
				switch first {
				case "change_of_the_message":
					for name, id := range map[string]string{"earlier": earlier, "later": later} {
						if !goingLockRefused(t, rig, "comments", "update", id) {
							t.Errorf("the source writer waits on the message without the %s comment", name)
						}
					}
				case "change_of_the_later_comment":
					if !goingLockRefused(t, rig, "comments", "update", earlier) {
						t.Error("the source writer waits on the later comment without the earlier one")
					}
				default:
					testwait.Until(t, "the later comment to stand free while the source writer waits on the earlier one", func() (bool, bool) {
						refused := goingLockRefused(t, rig, "comments", "update", later)
						return refused, !refused
					})
				}
				if table == "messages" {
					if _, err := change.Exec(ctx, protect, message, apitest.PrivateTestProject); err != nil {
						t.Fatalf("protect the message while the source writer waits on it: %v", err)
					}
				}
				if err := change.Commit(ctx); err != nil {
					t.Fatalf("commit the change of the post: %v", err)
				}
			}
			if err := testwait.Receive(t, "the source writer to commit", written); err != nil {
				t.Fatalf("the source writer: %v", err)
			}
			protected := first == "change_of_the_message"
			if !protected {
				if goingRequestHoldsPrivateProject(t, rig, question.ID) {
					t.Error("the request carries the private project before any of its posts does")
				}
				apitest.SeedExec(t, rig.Database, "protect the message after both runs", protect, message, apitest.PrivateTestProject)
			}
			requireGoingSourceRows(t, rig, question.ID, []string{earlier, later}, message, protected)
		})
	}
}

// requireGoingSourceRows: two runs over the same hits leave one source row for each hit and one post row for each hit
// and run, all with the keys that their parents give them. The message is protected by now, so the request carries its
// project. Only the post of a run that read the protected message copied it.
func requireGoingSourceRows(t *testing.T, rig *testserver.PrivateProjectRig, request string, comments []string, message string, protected bool) {
	t.Helper()
	for _, table := range []struct {
		name, id string
		want     int
	}{{"going_request_sources", "request_id", 3}, {"going_request_posts", "request_id", 6}, {"going_requests", "id", 1}} {
		metadata, err := store.RowSecurityMetadataFor(store.RowSecurityClasses, table.name)
		if err != nil {
			t.Fatal(err)
		}
		stored, expected := make([]string, len(metadata.Columns)), make([]string, len(metadata.Columns))
		for index, column := range metadata.Columns {
			stored[index] = "t." + pgx.Identifier{column.Name}.Sanitize()
			expected[index] = "k." + pgx.Identifier{"key_" + column.Name}.Sanitize()
		}
		var total, wrong, incomplete int
		if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*),
			count(*) filter (where row(`+strings.Join(stored, ", ")+`) is distinct from
				(select row(`+strings.Join(expected, ", ")+`) from (`+metadata.ExpectedKeys+`) k)),
			count(*) filter (where (`+metadata.Complete+`) is not true)
			from public.`+table.name+` t where `+table.id+` = $1::uuid`, request).Scan(&total, &wrong, &incomplete); err != nil || total != table.want || wrong != 0 || incomplete != 0 {
			t.Errorf("%s holds %d rows, %d with other keys than their parents give and %d incomplete (%v); want %d, all complete and right",
				table.name, total, wrong, incomplete, err, table.want)
		}
	}
	posts := func(column, id string) (total, copies int) {
		t.Helper()
		if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where $3::text = any(copied_project_keys))
			from going_request_posts where request_id = $1::uuid and `+column+` = $2::uuid`, request, id, apitest.PrivateTestProject).Scan(&total, &copies); err != nil {
			t.Fatal(err)
		}
		return total, copies
	}
	for _, comment := range comments {
		if total, copies := posts("comment_id", comment); total != 2 || copies != 0 {
			t.Errorf("comment %s has %d posts, %d of them with the private project; want 2 and none", comment, total, copies)
		}
	}
	want := 0
	if protected {
		want = 1
	}
	if total, copies := posts("message_id", message); total != 2 || copies != want {
		t.Errorf("the message has %d posts, %d of them with the private project; want 2 and %d", total, copies, want)
	}
	if !goingRequestHoldsPrivateProject(t, rig, request) {
		t.Error("the request does not carry the private project of the message that its posts name")
	}
}

func goingRequestHoldsPrivateProject(t *testing.T, rig *testserver.PrivateProjectRig, request string) bool {
	t.Helper()
	var project string
	var copied []string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select project_key, copied_project_keys from going_requests where id = $1::uuid`, request).Scan(&project, &copied); err != nil {
		t.Fatal(err)
	}
	if project != apitest.BrokerTestProject {
		t.Errorf("the request stands in %q, want %q", project, apitest.BrokerTestProject)
	}
	return slices.Contains(copied, apitest.PrivateTestProject)
}

func goingLockRefused(t *testing.T, rig *testserver.PrivateProjectRig, table, strength, id string) bool {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), rig.Database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), fmt.Sprintf(`select 1 from %s where id = $1::uuid for %s nowait`, table, strength), id)
		return err
	})
	if err != nil && !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("lock %s %s for %s: %v", table, id, strength, err)
	}
	return err != nil
}

func beginGoingLockTx(t *testing.T, ctx context.Context, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func startGoingLockBackground(t *testing.T, ctx context.Context, what string, work func(ctx context.Context) error) <-chan error {
	t.Helper()
	runCtx, cancel := context.WithCancel(ctx)
	answered, joined := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(joined)
		answered <- work(runCtx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.ReceiveInCleanup(t, what+" to return", joined)
	})
	return answered
}
