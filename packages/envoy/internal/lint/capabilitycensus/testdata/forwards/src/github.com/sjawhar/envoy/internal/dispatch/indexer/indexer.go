// Package indexer stands in for a package of the server with a read that one entry returns and
// another only logs (onerow.go of package api).
package indexer

import (
	"context"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// titleQuery is the statement ReadTitle sends, held outside it, which the pin of ReadTitle's code
// covers.
const titleQuery = "select title from rows where key = $1"

// ReadTitle answers pgx.ErrNoRows where no row is found.
func ReadTitle(ctx context.Context, pool *pgxpool.Pool, key string) error {
	var title string
	return pool.QueryRow(ctx, titleQuery, key).Scan(&title)
}

// Index reads the title and logs a failure, so no error leaves it.
func Index(ctx context.Context, pool *pgxpool.Pool, key string) {
	if err := ReadTitle(ctx, pool, key); err != nil {
		slog.Error("index the title", "error", err)
	}
}

// scanTitle scans the row its caller hands it.
func scanTitle(row pgx.Row) (string, error) {
	var title string
	err := row.Scan(&title)
	return title, err
}

// HandedTitle hands scanTitle the row of a QueryRow straight from the call: the read is that
// QueryRow's, and its not-found reaches the writer.
func HandedTitle(ctx context.Context, pool *pgxpool.Pool, key string) error {
	_, err := scanTitle(pool.QueryRow(ctx, "select title from rows where key = $1", key))
	return err
}

// Pinger is a value that answers a ping, which Ping asserts from any: package api's pass cannot
// list its types.
type Pinger interface{ Ping() error }

func Ping(value any) error {
	if p, ok := value.(Pinger); ok {
		return p.Ping()
	}
	return nil
}

// Pager pages; PageAll calls it, and no function of package api reaches PageAll.
type Pager interface{ Page() error }

func PageAll(p Pager) error { return p.Page() }

// OnPage is written here and in package served, and read only by RunOnPage, which no function of
// package api reaches.
var OnPage func() error

func init() { OnPage = func() error { return nil } }

func RunOnPage() error { return OnPage() }

// Bell rings; RingAll calls it, which only ringUnwalked calls, a function of package api no walk
// of the census reaches.
type Bell interface{ Ring() error }

func RingAll(b Bell) error { return b.Ring() }

// Gong strikes; StrikeOne calls it and OnQuiet, dials an endpoint and signs, and a judge alone
// reaches it (judgeTitler).
type Gong interface{ Strike() error }

func StrikeOne(g Gong) error {
	OnQuiet()
	Dial(AnyEndpoint(nil))
	if err := SignWith(nil); err != nil {
		return err
	}
	return g.Strike()
}

// OnQuiet is written here with a function that runs a read, and in package served with one that
// runs nothing.
var OnQuiet = func() { Index(context.Background(), nil, "quiet") }

// Notes runs its note, which NewNotes and KeyNotes each write with a literal they declare.
type Notes struct{ note func() error }

func (n *Notes) Run() error { return n.note() }

// NewNotes's literal calls the function its caller passes.
func NewNotes(check func() error) *Notes {
	n := &Notes{}
	n.note = func() error { return check() }
	return n
}

// KeyNotes's literal reads the key its caller passes, and calls nothing its caller hands it.
func KeyNotes(pool *pgxpool.Pool, key string) *Notes {
	n := &Notes{}
	n.note = func() error {
		Index(context.Background(), pool, key)
		return nil
	}
	return n
}

// Chime chimes; ChimeAll calls it, which only the handler of a GET route calls.
type Chime interface{ Chime() error }

func ChimeAll(c Chime) error { return c.Chime() }

// gated is what keepGated sets: a literal that runs keepGated's parameter. RunGated, which a
// route's handler calls, runs it.
var gated func() error

// Gate hands its parameter on to keepGated. No function of package api's program calls it, so
// that package's pass reads its parameter as nothing.
func Gate(converted func() error) { keepGated(converted) }

func keepGated(converted func() error) { gated = func() error { return converted() } }

// RunGated runs gated where one is set.
func RunGated() error {
	if gated == nil {
		return nil
	}
	return gated()
}
