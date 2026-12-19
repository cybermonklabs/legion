// Package api stands in for the server's package api: its route table, as the route reader reads
// one, the prose policy of each route, and its handlers.
package api

import "net/http"

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type bodyKind int

const (
	bodyNone bodyKind = iota
	bodyJSON
)

type routeShape struct{ Request any }

type requestBody struct {
	Kind bodyKind
	Type any
}

// readerRule is how the server finds the person who reads a route's prose.
type readerRule string

const (
	readerComment readerRule = "comment"
	readerNewAsk  readerRule = "new_ask"
)

// dryRunWritesNothing is why a dry run takes prose the check does not read.
const dryRunWritesNothing = "a dry run stores none of its text"

// writingRoute is a route's prose policy.
type writingRoute struct {
	Reader    readerRule
	DryRun    string
	Generated bool
}

type routeDecl struct {
	Method   string
	Pattern  string
	Handler  func(*server, http.ResponseWriter, *http.Request)
	TestHook bool
	Shape    routeShape
	Writing  writingRoute
}

type routeRow struct {
	Method   string
	Pattern  string
	Handler  http.HandlerFunc
	Versions routeVersions
	Body     requestBody
	Writing  writingRoute
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return true }

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/comments", Handler: (*server).postComment, Writing: writingRoute{Reader: readerComment}})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/comments/{id}/body", Handler: s.putCommentBody, Writing: writingRoute{Reader: readerComment}}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/issues/{key}/messages", Handler: s.postMessage, Writing: writingRoute{Reader: readerComment, Generated: true}}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/asks", Handler: (*server).postAsk, Writing: writingRoute{Reader: readerNewAsk}})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/results/dry-run", Handler: s.dryRunResult, Writing: writingRoute{DryRun: dryRunWritesNothing}}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/issues/{key}/handoffs/{phase}", Handler: (*server).postHandoff})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/comments", Handler: (*server).getComments, Writing: writingRoute{Reader: readerComment}})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodDelete, Pattern: "/notes/{id}", Handler: s.deleteNote, Versions: onlyV2, Writing: writingRoute{Reader: readerComment}}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPatch, Pattern: "/comments/{id}", Handler: s.editComment, Body: requestBody{Kind: bodyJSON, Type: commentInput{}}, Writing: writingRoute{Reader: readerComment}}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/drafts/dry-run", Handler: (*server).dryRunDraft, TestHook: true, Writing: writingRoute{DryRun: dryRunWritesNothing}})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/notes", Handler: (*server).postNote, Writing: writingRoute{Reader: readerComment}})
