package api

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type server struct {
	pool   *store.Pool
	other  *pgxpool.Pool
	conn   *pgxpool.Conn
	dialed *pgx.Conn
	serverDeliveryState
	lanes  duty.Work
	sender *mentionSender
}

// group stands in for an errgroup.
type group struct{}

func (g *group) Go(work func() error) {}

// Notify is the notice writer a main package stores.
var Notify func(ctx context.Context, pool *store.Pool)

// optionalActor resolves the caller, before a key is claimed.
func (s *server) optionalActor(ctx context.Context) string {
	_ = s.pool.Exec(ctx, "update tokens set used_at = now() where id = $1") // allowed: keyedwrite.Stops names optionalActor
	return "actor"
}

func (s *server) readThroughPullRequests(ctx context.Context) {
	_ = s.pool.Exec(ctx, "insert into pull_requests (id) values ($1)")
}

func (s *server) versionAtTheCut(ctx context.Context) {
	_ = s.pool.SendBatch(ctx, nil)
}

// persistSuggestions records what a committed write offered.
func (s *server) persistSuggestions(ctx context.Context) {
	_ = s.pool.Exec(ctx, "insert into suggestions (id) values ($1)") // allowed: keyedwrite.Allowed names persistSuggestions
}

// rooms runs the statement its caller names.
func (s *server) rooms(ctx context.Context, sql string) error { return s.pool.Query(ctx, sql) }

func (s *server) postComment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_ = s.optionalActor(ctx)
	s.writeComment(ctx)
	s.persistSuggestions(ctx)
	s.detached.Go(func() { _ = s.pool.Exec(ctx, "update issues set seen = true") }) // allowed: the server's detached work runs after the commit step
	var g group
	g.Go(func() error { return s.pool.Exec(ctx, "insert into reads (id) values ($1)") })
	go func() { _ = s.pool.Exec(ctx, "delete from drafts where id = $1") }()
	Notify(ctx, s.pool)
	_ = s.rooms(ctx, "select id from rooms") // allowed: a read named for a function that runs its caller's SQL
	_ = s.rooms(ctx, "update rooms set seen = true")
	_ = s.pool.Exec(ctx, "select search_text($1), title_lexemes($2)") // allowed: a select of SQL functions that write nothing
	_ = s.pool.Exec(ctx, "select embeddings_enqueue($1, $2, $3)")
	_ = s.pool.Exec(ctx, r.Header.Get("q"))
	_ = s.pool.CopyFrom(ctx, "comments")
	_ = s.pool.SendBatch(ctx, nil)
	_ = s.pool.Begin(ctx)                                                     // allowed: a transaction of the shared pool, which the commit step joins
	_ = s.other.BeginTx(ctx, pgxpool.TxOptions{AccessMode: pgxpool.ReadOnly}) // allowed: a read-only transaction refuses every write
	_ = s.other.BeginTx(ctx, pgxpool.TxOptions{})
	s.resolveBroadcastSessions(ctx)
	s.deliverResolvedCommentMention(ctx)
	s.recordCommentDeliveryResolution(ctx)
	s.lanes.Go(func() { s.sender.serve(ctx) })
	defer func() { _ = s.pool.Exec(ctx, "delete from pending where id = $1") }()
	time.AfterFunc(time.Second, func() { _ = s.pool.Exec(ctx, "update timers set fired = true") })
	_ = s.conn.Exec(ctx, "update conns set used = true")
	_ = s.dialed.Exec(ctx, "update dials set used = true")
}

func (s *server) writeComment(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) deliverResolvedCommentMention(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) recordCommentDeliveryResolution(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) resolveBroadcastSessions(ctx context.Context) {
	var g group
	g.Go(func() error { return s.pool.Begin(ctx) })
}

func (s *server) getComments(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "update comments set read = true") // allowed: a GET is no keyed route
}

func (s *server) putNoteV1(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "update notes set body = $1") // allowed: a PUT of /api/v1 alone is no keyed route
}

func (s *server) reset(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "truncate notes")
}

func (s *server) putNote(w http.ResponseWriter, r *http.Request) {
	_ = s.other.Exec(r.Context(), "update notes set body = $2 where id = $1")
}

func (s *server) patchNote(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "update notes set title = $2 where id = $1")
}

func (s *server) deleteNote(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "delete from notes where id = $1")
}

func (s *server) setClock(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "update clock set now = $1") // allowed: a test hook's PUT is no keyed route
}

func (s *server) clearClock(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "delete from clock") // allowed: a test hook's DELETE is no keyed route
}

func (s *server) deleteMark(w http.ResponseWriter, r *http.Request) {
	_ = s.pool.Exec(r.Context(), "delete from marks where id = $1") // allowed: a row of the INFRA-979 tree is no keyed route
}

func (s *server) postMessage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s.createStoredMessage(ctx, "A-1")
	s.recordPendingMessageDelivery(ctx)
	_, _ = s.messageDeliveryRoute(ctx)
}

// createStoredMessage holds the plant, a bare write on the shared pool, as its first statement.
func (s *server) createStoredMessage(ctx context.Context, issueKey string) {
	_ = s.pool.Exec(ctx, "update issues set updated_at = now() where key = $1", issueKey)
	_ = s.pool.Begin(ctx)
}

func (s *server) recordPendingMessageDelivery(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) messageDeliveryRoute(ctx context.Context) (string, error) {
	return "", s.pool.QueryRow(ctx, "select route from messages where id = $1")
}

// mentionSender sends a comment's mentions on lanes of its own, which a keyed handler starts.
type mentionSender struct{ pool *store.Pool }

func (m *mentionSender) serve(ctx context.Context) {
	_ = m.pool.Exec(ctx, "update lanes set served = true")
	m.sendBatches(ctx)
}

// serverDeliveryState is a struct server embeds, which declares the field detached as the
// server's own does.
type serverDeliveryState struct{ detached duty.Work }

// sendBatches sends four one-trip batches: a read, a write, one another function queued and one
// declared with a value, neither of whose statements the rule can read.
func (m *mentionSender) sendBatches(ctx context.Context) {
	var read pgx.Batch
	read.Queue("select id from lanes where id = $1").QueryRow(func(pgx.Row) error { return nil })
	_ = m.pool.SendBatchInOneTrip(ctx, &read) // allowed: a one-trip batch of a read
	var write pgx.Batch
	write.Queue("delete from lanes where served = true")
	_ = m.pool.SendBatchInOneTrip(ctx, &write)
	var queued pgx.Batch
	queueLanes(&queued)
	_ = m.pool.SendBatchInOneTrip(ctx, &queued)
	valued := pgx.Batch{}
	valued.Queue("select id from lanes")
	_ = m.pool.SendBatchInOneTrip(ctx, &valued)
}

func queueLanes(batch *pgx.Batch) { batch.Queue("select id from lanes") }
