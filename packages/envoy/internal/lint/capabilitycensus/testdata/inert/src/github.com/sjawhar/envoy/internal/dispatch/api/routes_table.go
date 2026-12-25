package api

import (
	"net/http"

	_ "github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

func declareRoute(route routeDecl) routeDecl { return route }

type scopeRule uint8

const (
	noScopeRule scopeRule = iota
	controllerRule
)

type authorityRule struct {
	Alternative scopeRule
}

type routeRow struct {
	Method           string
	Pattern          string
	Handler          http.HandlerFunc
	Versions         routeVersions
	OAuthAlternative scopeRule
	Authorities      []authorityRule
}

var heldAlternative = noScopeRule

var controllerAuthorities = []authorityRule{{}, {Alternative: controllerRule}}

var reassignedAuthorities = []authorityRule{{}}

func dropAuthorities() { reassignedAuthorities = nil }

var rowRegistry []func(*server) routeRow

func declareRow(row func(*server) routeRow) bool {
	rowRegistry = append(rowRegistry, row)
	return true
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/inert/forms", Handler: s.handleInertForms, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/inert/late", Handler: s.handleInertLate, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/inert/installs", Handler: s.handleInertInstalls, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/inert/plain", Handler: s.handleInertPlain, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/inert/audited", Handler: s.handleInertAudited, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/inert/admitted", Handler: s.handleInertAdmitted, Versions: onlyV2, OAuthAlternative: controllerRule}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/inert/authorized", Handler: s.handleInertAuthorized, Versions: onlyV2, Authorities: controllerAuthorities}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/inert/unread", Handler: s.handleInertUnread, Versions: onlyV2, OAuthAlternative: heldAlternative}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/inert/reassigned", Handler: s.handleInertReassigned, Versions: onlyV2, Authorities: reassignedAuthorities}
})
