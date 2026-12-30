package listenerwire

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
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

// SessionsQueryError is ParseSessionsQuery's refusal of a query: Key names the query key, Code is
// the code of the listener's 400 answer, if it has one, and Reason says what is wrong with it.
type SessionsQueryError struct {
	Key    string
	Code   string
	Reason string
}

func (e *SessionsQueryError) Error() string { return e.Reason }

// Values is the query a client sends for q: one key for each field q sets.
func (q SessionsQuery) Values() url.Values {
	values := url.Values{}
	if q.IDs != nil {
		values.Set(SessionsIDsKey, strings.Join(q.IDs, ","))
	}
	if q.IncludeUnresponsive {
		values.Set(SessionsIncludeKey, SessionsIncludeUnresponsive)
	}
	for key, value := range map[string]string{SessionsDirKey: q.Dir, SessionsTitleKey: q.Title, SessionsMachineKey: q.Machine, SessionsPageTokenKey: q.PageToken} {
		if value != "" {
			values.Set(key, value)
		}
	}
	if q.OmitSubagents {
		values.Set(SessionsSubagentsKey, "false")
	}
	if q.OmitUntitled {
		values.Set(SessionsUntitledKey, "false")
	}
	if len(q.ExcludeIDs) > 0 {
		values.Set(SessionsExcludeIDsKey, strings.Join(q.ExcludeIDs, ","))
	}
	if q.Limit > 0 {
		values.Set(SessionsLimitKey, strconv.Itoa(q.Limit))
	}
	return values
}

// ParseSessionsRawQuery reads GET /v1/sessions's raw query as the listener does.
func ParseSessionsRawQuery(raw string) (SessionsQuery, error) {
	values, _ := url.ParseQuery(raw)
	return ParseSessionsQuery(values)
}

// ParseSessionsQuery reads GET /v1/sessions's query as the listener does. A refused query is a
// *SessionsQueryError.
func ParseSessionsQuery(values url.Values) (SessionsQuery, error) {
	q := SessionsQuery{
		IncludeUnresponsive: slices.Contains(strings.Split(values.Get(SessionsIncludeKey), ","), SessionsIncludeUnresponsive),
		Dir:                 values.Get(SessionsDirKey),
		Title:               values.Get(SessionsTitleKey),
		Machine:             values.Get(SessionsMachineKey),
		PageToken:           values.Get(SessionsPageTokenKey),
	}
	var err error
	if values.Has(SessionsIDsKey) {
		if q.IDs, err = sessionIDList(values, SessionsIDsKey); err != nil {
			return SessionsQuery{}, err
		}
	}
	if values.Has(SessionsExcludeIDsKey) {
		excluded, err := sessionIDList(values, SessionsExcludeIDsKey)
		if err != nil {
			return SessionsQuery{}, err
		}
		if len(excluded) > 0 {
			q.ExcludeIDs = excluded
		}
	}
	keepSubagents, err := sessionsFlag(values, SessionsSubagentsKey)
	if err != nil {
		return SessionsQuery{}, err
	}
	keepUntitled, err := sessionsFlag(values, SessionsUntitledKey)
	if err != nil {
		return SessionsQuery{}, err
	}
	q.OmitSubagents, q.OmitUntitled = !keepSubagents, !keepUntitled
	if limit := values.Get(SessionsLimitKey); limit != "" {
		if q.Limit, err = strconv.Atoi(limit); err != nil || q.Limit < 1 || q.Limit > MaxSessionPageLimit {
			return SessionsQuery{}, &SessionsQueryError{Key: SessionsLimitKey, Reason: fmt.Sprintf("%s takes a whole number from 1 to %d", SessionsLimitKey, MaxSessionPageLimit)}
		}
	}
	return q, nil
}

func sessionIDList(values url.Values, key string) ([]string, error) {
	sent := values[key]
	if len(sent) != 1 {
		return nil, &SessionsQueryError{Key: key, Reason: fmt.Sprintf("send the %s parameter once", key)}
	}
	ids := []string{}
	seen := map[string]bool{}
	for field := range strings.SplitSeq(sent[0], ",") {
		id := strings.TrimSpace(field)
		if id == "" || seen[id] {
			continue
		}
		if len(ids) == MaxSessionQueryIDs {
			return nil, &SessionsQueryError{Key: key, Reason: fmt.Sprintf("%s may name at most %d sessions", key, MaxSessionQueryIDs)}
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids, nil
}

func sessionsFlag(values url.Values, key string) (bool, error) {
	if !values.Has(key) {
		return true, nil
	}
	switch values.Get(key) {
	case "true":
		return true, nil
	case "false":
		return false, nil
	}
	return false, &SessionsQueryError{Key: key, Reason: key + " takes true or false"}
}

// SessionsNextPage reads the target of the one Link with rel="next" in a GET /v1/sessions answer's
// header. The target is a path-absolute reference, which the client resolves against the request's
// URL and sends as it is. Without such a link, the page is the read's last and ok is false; ok is
// also false for a header with more than one such link, since it names no one next page.
func SessionsNextPage(header http.Header) (target string, ok bool) {
	var targets []string
	for _, value := range header.Values("Link") {
		rest := strings.TrimSpace(value)
		for strings.HasPrefix(rest, "<") {
			end := strings.IndexByte(rest, '>')
			if end < 0 {
				break
			}
			linked, params := rest[1:end], rest[end+1:]
			rest = ""
			if comma := strings.IndexByte(params, ','); comma >= 0 {
				params, rest = params[:comma], strings.TrimSpace(params[comma+1:])
			}
			if nextRelation(params) {
				targets = append(targets, linked)
			}
		}
	}
	if len(targets) != 1 {
		return "", false
	}
	return targets[0], true
}

func nextRelation(params string) bool {
	for param := range strings.SplitSeq(params, ";") {
		name, value, found := strings.Cut(strings.TrimSpace(param), "=")
		if !found || !strings.EqualFold(strings.TrimSpace(name), "rel") {
			continue
		}
		for relation := range strings.FieldsSeq(strings.Trim(strings.TrimSpace(value), `"`)) {
			if strings.EqualFold(relation, "next") {
				return true
			}
		}
	}
	return false
}

// SessionsTotal reads total from a GET /v1/sessions page's header: how many sessions the read's
// selectors kept when its first page was read. ok is false for an answer with no total, which a
// request with neither limit nor page_token gets, and for a header that holds anything but one
// whole number.
func SessionsTotal(header http.Header) (total int, ok bool) {
	values := header.Values(SessionsTotalHeader)
	if len(values) != 1 || values[0] == "" || strings.Trim(values[0], "0123456789") != "" {
		return 0, false
	}
	total, err := strconv.Atoi(values[0])
	return total, err == nil
}
