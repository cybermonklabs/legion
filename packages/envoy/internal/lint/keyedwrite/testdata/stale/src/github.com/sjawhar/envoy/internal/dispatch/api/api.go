// Package api holds stale entries of keyedwrite's censuses: writeComment renamed (the plant),
// persistSuggestions and mentionSender.serve gone, deliverResolvedCommentMention no longer
// reached, messageDeliveryRoute reading through no pool statement, loadMessage sending nothing
// through an interface, writeNearCopyCheck handed the pool, lockInboxReadOwners calling no lock it
// is handed, writeMarksIn handing its lock in place rather than in a variable,
// resolveBroadcastSessions starting no goroutine, and route declarations whose method, pattern,
// handler, test-hook mark, versions or INFRA-979 mark the route reader cannot read.
package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type routeDecl struct {
	Method   string
	Pattern  string
	Handler  func(*server, http.ResponseWriter, *http.Request)
	TestHook bool
}

type routeRow struct {
	Method     string
	Pattern    string
	Handler    http.HandlerFunc
	Versions   routeVersions
	OfINFRA979 bool
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return true }

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments", Handler: (*server).postComment})

var (
	posted     = http.MethodPost
	oddPattern = "/api/v1/odd"
	hooked     = true
	versions   = bothVersions
	marked     = false
)

var _ = declareRoute(routeDecl{Method: posted, Pattern: "/api/v1/odd", Handler: (*server).postComment})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: oddPattern, Handler: (*server).postComment})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/plain", Handler: plainHandler})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/_test/hooked", Handler: (*server).postComment, TestHook: hooked})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/versioned", Handler: s.postComment, Versions: versions}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/marked", Handler: s.postComment, OfINFRA979: marked}
})

func plainHandler(s *server, w http.ResponseWriter, r *http.Request) {}

type server struct {
	pool *store.Pool
	docs *docs.Service
}

// queryer is what writeNearCopyCheck sends through.
type queryer interface {
	Exec(ctx context.Context, sql string, args ...any) error
}

func (s *server) optionalActor(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) readThroughPullRequests(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) versionAtTheCut(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) postComment(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s.optionalActor(ctx)
	s.writeAComment(ctx)
	s.recordCommentDeliveryResolution(ctx)
	s.createStoredMessage(ctx)
	s.recordPendingMessageDelivery(ctx)
	s.messageDeliveryRoute(ctx)
	s.resolveBroadcastSessions(ctx)
	s.loadMessage(ctx)
	s.writeNearCopyCheck(ctx, s.pool)
	s.writeMarksIn(ctx)
	s.docs.Settle(ctx)
	s.beginHolding(ctx)
	_ = s.pool.WaitForOwnerRows(ctx)
}

func (s *server) writeAComment(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) deliverResolvedCommentMention(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) recordCommentDeliveryResolution(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) createStoredMessage(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) recordPendingMessageDelivery(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) messageDeliveryRoute(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) resolveBroadcastSessions(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) loadMessage(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *server) writeNearCopyCheck(ctx context.Context, q queryer) {
	_ = q.Exec(ctx, "select 1")
}

func (s *server) writeMarksIn(ctx context.Context) {
	lockMarkThreads(ctx, s.pool, store.LockOwners)
	lockInboxReadOwners(ctx, s.pool)
}

func lockMarkThreads(ctx context.Context, q store.OwnerLocker, lock func(context.Context, store.OwnerLocker) error) {
	_ = lock(ctx, q)
}

func lockInboxReadOwners(ctx context.Context, q store.OwnerLocker) {
	_ = store.LockOwners(ctx, q)
}

// Deliver is the one caller of deliverResolvedCommentMention, which no keyed route reaches.
func Deliver(s *server) { s.deliverResolvedCommentMention(context.Background()) }

func (s *server) beginHolding(ctx context.Context) { _ = s.pool.BeginHolding(ctx) }
