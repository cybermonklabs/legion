// Package api stands in for the server's package api: its route table, as the route reader reads
// one, and its handlers.
package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type server struct {
	store *store.Store
	items itemRewriter
	deps  struct{ SearchItemsWorkerRuns bool }
}

// itemRewriter is an interface the store's Store implements.
type itemRewriter interface {
	Rewrite(ctx context.Context) error
}

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

type routeRow struct {
	Method  string
	Pattern string
	Handler http.HandlerFunc
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return true }

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/search", Handler: (*server).search})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/move", Handler: (*server).moveIssue})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/refill", Handler: (*server).refill})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/import", Handler: (*server).importItems})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/items", Handler: (*server).listItems})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPatch, Pattern: "/items/{id}", Handler: s.editItem}
})

// search drains the queue through its stop, as a search of the present does: the write past the
// stop is not reported.
func (s *server) search(w http.ResponseWriter, r *http.Request) {
	_ = s.drainSearchItemsBeforeSearch(r.Context())
}

// drainSearchItemsBeforeSearch runs the worker's batch where no worker runs: the census's stop.
func (s *server) drainSearchItemsBeforeSearch(ctx context.Context) error {
	if s.deps.SearchItemsWorkerRuns {
		return nil
	}
	return s.store.DrainSearchItemsQueue(ctx)
}

// moveIssue writes search_items in the person's write, through the store's Relabel.
func (s *server) moveIssue(w http.ResponseWriter, r *http.Request) {
	_ = s.store.Relabel(r.Context(), "A-1")
}

// refill starts a goroutine that writes search_items.
func (s *server) refill(w http.ResponseWriter, r *http.Request) {
	go s.store.Refill(context.Background())
}

// importItems copies into search_items.
func (s *server) importItems(w http.ResponseWriter, r *http.Request) {
	_ = s.store.CopyItems(r.Context())
}

// listItems reads search_items and writes other tables alone.
func (s *server) listItems(w http.ResponseWriter, r *http.Request) {
	_ = s.store.QueueItems(r.Context())
}

// editItem hands a writer of search_items to a call, and calls the interface a writer of it
// implements.
func (s *server) editItem(w http.ResponseWriter, r *http.Request) {
	_ = inTransaction(r.Context(), s.store.Clear)
	_ = itemRun.run(s.store.Reindex, r.Context())
	_ = s.items.Rewrite(r.Context())
}

func inTransaction(ctx context.Context, run func(context.Context) error) error { return nil }

type itemRun func(context.Context) error

func (run itemRun) run(ctx context.Context) error { return run(ctx) }

// lockSearchItemsQuery is a constant of the store's lock's name and statement in another package,
// which is not the store's lock.
const lockSearchItemsQuery = `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`

type tx interface {
	Exec(ctx context.Context, sql string, args ...any) error
}

func writesUnderALockOfItsOwn(ctx context.Context, t tx) {
	t.Exec(ctx, lockSearchItemsQuery)
	t.Exec(ctx, "delete from search_items where id = $1", "A-1") // want `^searchitemswriters: writesUnderALockOfItsOwn writes search_items outside the search items lock: "delete from search_items where id = \$1"\.`
}
