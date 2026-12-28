package storetest

import (
	"context"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CommitAnswer is the answer of one COMMIT that a store LosesCommitAnswer opened never reads.
type CommitAnswer struct {
	t    testing.TB
	link *Link
	lost chan struct{}

	mu      sync.Mutex
	text    string
	wrote   *pgx.Conn
	losing  *pgx.Conn
	release func()
}

// LosesCommitAnswer is a store on database's own database, and the CommitAnswer that Lose arms.
// The database receives the COMMIT and ends the transaction. The connection then goes silent, as
// one whose peer died does, so the caller waits until its context ends.
func LosesCommitAnswer(t testing.TB, database *store.Store) (*store.Store, *CommitAnswer) {
	t.Helper()
	answer := &CommitAnswer{t: t, lost: make(chan struct{})}
	linked, link := LinkedStore(t, database, answer)
	answer.link = link
	through := Reopened(t, linked, func(config *pgxpool.Config) {
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &commitAnswerConn{Conn: conn, answer: answer}, nil
		}
	})
	t.Cleanup(answer.restore)
	return through, answer
}

func (a *CommitAnswer) restore() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.release != nil {
		a.release()
	}
}

// Lose loses the answer of the next COMMIT whose transaction sent a statement that holds text,
// which is in lower case.
func (a *CommitAnswer) Lose(text string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.text = text
}

// Lost is closed once the COMMIT has left and its connection is silent.
func (a *CommitAnswer) Lost() <-chan struct{} { return a.lost }

func (a *CommitAnswer) sees(conn *pgx.Conn, sql string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.text == "":
	case strings.Contains(strings.ToLower(sql), a.text):
		a.wrote = conn
	case conn == a.wrote && strings.EqualFold(strings.TrimSpace(sql), "commit"):
		a.text, a.losing = "", conn
	}
}

func (a *CommitAnswer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	a.sees(conn, data.SQL)
	return ctx
}

func (*CommitAnswer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (a *CommitAnswer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		a.sees(conn, query.SQL)
	}
	return ctx
}

func (*CommitAnswer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*CommitAnswer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (a *CommitAnswer) losesOn(conn *commitAnswerConn) *pgx.Conn {
	a.mu.Lock()
	defer a.mu.Unlock()
	losing := a.losing
	if losing == nil || losing.PgConn().Conn() != net.Conn(conn) {
		return nil
	}
	a.losing = nil
	return losing
}

type commitAnswerConn struct {
	net.Conn
	answer *CommitAnswer

	mu      sync.Mutex
	sending chan struct{}
}

func (c *commitAnswerConn) NetConn() net.Conn { return c.Conn }

func (c *commitAnswerConn) Write(p []byte) (int, error) {
	losing := c.answer.losesOn(c)
	if losing == nil {
		return c.Conn.Write(p)
	}
	sending := make(chan struct{})
	c.mu.Lock()
	c.sending = sending
	c.mu.Unlock()
	written, err := c.Conn.Write(p)
	release := c.answer.link.Hold(c.answer.t, losing)
	c.answer.mu.Lock()
	c.answer.release = release
	c.answer.mu.Unlock()
	close(sending)
	close(c.answer.lost)
	return written, err
}

func (c *commitAnswerConn) Read(p []byte) (int, error) {
	c.mu.Lock()
	sending := c.sending
	c.mu.Unlock()
	if sending != nil {
		<-sending
	}
	return c.Conn.Read(p)
}
