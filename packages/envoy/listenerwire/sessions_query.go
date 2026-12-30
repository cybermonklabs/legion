package listenerwire

import (
	"net/http"
	"net/url"
)

// The query keys of GET /v1/sessions.
const (
	SessionsIDsKey        = "ids"
	SessionsIncludeKey    = "include"
	SessionsDirKey        = "dir"
	SessionsTitleKey      = "title"
	SessionsMachineKey    = "machine"
	SessionsSubagentsKey  = "subagents"
	SessionsUntitledKey   = "untitled"
	SessionsExcludeIDsKey = "exclude_ids"
	SessionsLimitKey      = "limit"
	SessionsPageTokenKey  = "page_token"
)

// SessionsIncludeUnresponsive is the include value that lists the unresponsive sessions beside the
// live ones.
const SessionsIncludeUnresponsive = "unresponsive"

// MaxSessionPageLimit is the largest limit GET /v1/sessions takes.
const MaxSessionPageLimit = 1000

// SessionsTotalHeader is the header of a GET /v1/sessions page that holds total: how many sessions
// the whole read's selectors kept when its first page was read.
const SessionsTotalHeader = "Envoy-Total"

// The codes of GET /v1/sessions's 400 refusals of a page_token: one that does not decode, and one
// that a read under other selectors answered.
const (
	CodePageTokenInvalid = "page_token_invalid"
	CodePageTokenFilters = "page_token_filters"
)

// SessionsQuery is the query of GET /v1/sessions. Its zero value asks for every live session in one
// answer, as a client that sends no query does.
//
// Every selector applies before the listener cuts a page. IDs nil lists every session, and a non-nil
// IDs only the sessions it names, so an empty non-nil IDs lists none. Dir and Title match a
// substring of the session's dir and title, and Machine the session's host or machine_id exactly.
// OmitSubagents leaves out a session whose title ends "(@<name> subagent)", OmitUntitled one whose
// title is empty, and ExcludeIDs the sessions it names, such as the caller's own.
//
// Limit 0 and no PageToken ask for every matching session in one answer, with neither a next link
// nor a total. A Limit from 1 to MaxSessionPageLimit asks for one page: the first Limit matching
// sessions in the order of their session_id, after the session that PageToken names. A page's
// body is the same array of SessionInfo, its SessionsTotalHeader holds total (SessionsTotal), and
// where more matching sessions follow the page, its Link header names the next page
// (SessionsNextPage), with the same selectors and limit and a new PageToken. A page token is
// opaque and binds the read to one snapshot: the selectors and the total of its first page, and
// its place in the order. A client sends only a token that a Link named, under the same
// selectors, with any limit, or with none for every matching session after it.
type SessionsQuery struct {
	IDs                 []string
	IncludeUnresponsive bool
	Dir                 string
	Title               string
	Machine             string
	OmitSubagents       bool
	OmitUntitled        bool
	ExcludeIDs          []string
	Limit               int
	PageToken           string
}

// SessionsQueryError is ParseSessionsQuery's refusal of a query: Key names the query key and Reason
// says what is wrong with it.
type SessionsQueryError struct {
	Key    string
	Reason string
}

func (e *SessionsQueryError) Error() string { return e.Reason }

// Values is the query a client sends for q: one key for each field q sets.
func (q SessionsQuery) Values() url.Values {
	return url.Values{}
}

// ParseSessionsQuery reads GET /v1/sessions's query as the listener does. A refused query is a
// *SessionsQueryError.
func ParseSessionsQuery(values url.Values) (SessionsQuery, error) {
	return SessionsQuery{}, nil
}

// SessionsNextPage reads the target of the one Link with rel="next" in a GET /v1/sessions answer's
// header. The target is a path-absolute reference, which the client resolves against the request's
// URL and sends as it is. Without such a link, the page is the read's last and ok is false.
func SessionsNextPage(header http.Header) (target string, ok bool) {
	return "", false
}

// SessionsTotal reads total from a GET /v1/sessions page's header: how many sessions the read's
// selectors kept when its first page was read. ok is false for an answer with no total, which a
// request with neither limit nor page_token gets.
func SessionsTotal(header http.Header) (total int, ok bool) {
	return 0, false
}
