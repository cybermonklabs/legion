package api

import (
	"context"
	"net/http"
)

// routeLayer is one layer a route's handler runs inside: whether it applies to a route, the
// wrapper routeLayers puts around the handler, and the judge judgeStep runs in its place.
type routeLayer struct {
	applies func(*apiRoute) bool
	wrap    func(*server, apiRoute, http.HandlerFunc) http.HandlerFunc
	judge   func(*server, context.Context, queryer, ruleStep) error
}

// routeLayerTable is every layer, outermost first. countAnswers wraps every route, the capability
// route's included, which the test's Census.CheckLayers names; auditAnswers wraps none.
var routeLayerTable = []routeLayer{
	{applies: everyRoute, wrap: (*server).countAnswers, judge: (*server).judgesNothing},
	{applies: noRoute, wrap: (*server).auditAnswers, judge: (*server).judgesNothing},
}

// everyRoute applies a layer to every route.
func everyRoute(*apiRoute) bool { return true }

// noRoute applies a layer to no route.
func noRoute(*apiRoute) bool { return false }

// judgesNothing is the judge of a layer that refuses nothing.
func (s *server) judgesNothing(ctx context.Context, q queryer, step ruleStep) error { return nil }

// countingWriter counts each answer in a table: the writer every route's handler answers through,
// so the walk enters its WriteHeader at the handler's.
type countingWriter struct{ http.ResponseWriter }

func (w countingWriter) WriteHeader(status int) {
	_, _ = sharedPool.Exec(context.Background(), `insert into answer_counts (status) values ($1)`, status)
	w.ResponseWriter.WriteHeader(status)
}

func (s *server) countAnswers(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { next(countingWriter{w}, r) }
}

// auditingWriter audits each answer in a table. Only a row that wraps no route hands it on, so no
// request of the capability route answers through it.
type auditingWriter struct{ http.ResponseWriter }

func (w auditingWriter) WriteHeader(status int) {
	_, _ = sharedPool.Exec(context.Background(), `insert into answer_audits (status) values ($1)`, status)
	w.ResponseWriter.WriteHeader(status)
}

func (s *server) auditAnswers(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { next(auditingWriter{w}, r) }
}
