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
// opaque and binds the read to its selectors, the total of its first page, its place in the order
// and its first page's commit horizon: the place in the session bucket that the answering copy
// held. A listener answers a later page only from a copy that holds the bucket whole at that
// horizon, and otherwise answers 503 with Retry-After, so every session the first page counted
// that the bucket still holds and that still matches the selectors comes on exactly one page, and
// a session that registers, leaves or changes what the selectors match during the read comes on at
// most one. A token whose bucket was replaced is refused 400 with CodePageTokenInvalid, also when
// the replacement comes while its page is read. A client sends only a token that a Link named,
// under the same selectors, with any limit, or with none for every matching session after it.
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

// ParseSessionsRawQuery reads GET /v1/sessions's raw query as the listener does. It refuses a
// limit, page_token, machine, subagents, untitled or exclude_ids whose value url.ParseQuery cannot
// decode, which ParseQuery would drop, and so would read a wider list than the caller asked for. It
// reads the rest as ParseSessionsQuery does; a pair of any other key that does not decode is
// dropped, as the listener always did.
func ParseSessionsRawQuery(raw string) (SessionsQuery, error) {
	for pair := range strings.SplitSeq(raw, "&") {
		key, value, _ := strings.Cut(pair, "=")
		name, err := url.QueryUnescape(key)
		if err != nil || !slices.Contains(strictSessionsKeys, name) {
			continue
		}
		if _, err := url.QueryUnescape(value); err == nil && !strings.Contains(pair, ";") {
			continue
		}
		switch name {
		case SessionsLimitKey:
			return SessionsQuery{}, limitRefusal()
		case SessionsPageTokenKey:
			return SessionsQuery{}, pageTokenRefusal(SessionsPageTokenKey + " does not decode as a query value")
		}
		return SessionsQuery{}, &SessionsQueryError{Key: name, Reason: name + " does not decode as a query value"}
	}
	values, _ := url.ParseQuery(raw)
	return ParseSessionsQuery(values)
}

var strictSessionsKeys = []string{SessionsLimitKey, SessionsPageTokenKey, SessionsMachineKey, SessionsSubagentsKey, SessionsUntitledKey, SessionsExcludeIDsKey}

// ParseSessionsQuery reads GET /v1/sessions's query as the listener does. A refused query is a
// *SessionsQueryError. A query that sends limit, page_token, machine, subagents, untitled, ids or
// exclude_ids more than once is refused, and so are an empty limit and an empty page_token.
func ParseSessionsQuery(values url.Values) (SessionsQuery, error) {
	q := SessionsQuery{
		IncludeUnresponsive: slices.Contains(strings.Split(values.Get(SessionsIncludeKey), ","), SessionsIncludeUnresponsive),
		Dir:                 values.Get(SessionsDirKey),
		Title:               values.Get(SessionsTitleKey),
	}
	var err error
	if q.Machine, err = sessionsValue(values, SessionsMachineKey); err != nil {
		return SessionsQuery{}, err
	}
	if q.PageToken, err = sessionsValue(values, SessionsPageTokenKey); err != nil {
		return SessionsQuery{}, err
	}
	if values.Has(SessionsPageTokenKey) && q.PageToken == "" {
		return SessionsQuery{}, pageTokenRefusal(SessionsPageTokenKey + " is empty: send the token a next link named, or no page_token for the first page")
	}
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
	if values.Has(SessionsLimitKey) {
		limit, err := sessionsValue(values, SessionsLimitKey)
		if err != nil {
			return SessionsQuery{}, err
		}
		if q.Limit, err = strconv.Atoi(limit); err != nil || q.Limit < 1 || q.Limit > MaxSessionPageLimit {
			return SessionsQuery{}, limitRefusal()
		}
	}
	return q, nil
}

func limitRefusal() *SessionsQueryError {
	return &SessionsQueryError{Key: SessionsLimitKey, Reason: fmt.Sprintf("%s takes a whole number from 1 to %d", SessionsLimitKey, MaxSessionPageLimit)}
}

func pageTokenRefusal(reason string) *SessionsQueryError {
	return &SessionsQueryError{Key: SessionsPageTokenKey, Code: CodePageTokenInvalid, Reason: reason}
}

func sessionsValue(values url.Values, key string) (string, error) {
	sent := values[key]
	if len(sent) > 1 {
		refusal := &SessionsQueryError{Key: key, Reason: fmt.Sprintf("send the %s parameter once", key)}
		if key == SessionsPageTokenKey {
			refusal.Code = CodePageTokenInvalid
		}
		return "", refusal
	}
	if len(sent) == 0 {
		return "", nil
	}
	return sent[0], nil
}

func sessionIDList(values url.Values, key string) ([]string, error) {
	sent, err := sessionsValue(values, key)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	seen := map[string]bool{}
	for field := range strings.SplitSeq(sent, ",") {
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
	sent, err := sessionsValue(values, key)
	if err != nil {
		return false, err
	}
	switch sent {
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
// also false for a header with more than one such link, since it names no one next page, and for
// a target that is not path-absolute, such as one that names another host. A comma or semicolon
// inside a quoted parameter value separates nothing.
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
			params, rest, _ = cutUnquoted(params, ',')
			rest = strings.TrimSpace(rest)
			if nextRelation(params) {
				targets = append(targets, linked)
			}
		}
	}
	if len(targets) != 1 || !strings.HasPrefix(targets[0], "/") || strings.HasPrefix(targets[0], "//") {
		return "", false
	}
	return targets[0], true
}

func nextRelation(params string) bool {
	for {
		param, rest, more := cutUnquoted(params, ';')
		name, value, found := strings.Cut(strings.TrimSpace(param), "=")
		if found && strings.EqualFold(strings.TrimSpace(name), "rel") {
			for relation := range strings.FieldsSeq(strings.Trim(strings.TrimSpace(value), `"`)) {
				if strings.EqualFold(relation, "next") {
					return true
				}
			}
		}
		if !more {
			return false
		}
		params = rest
	}
}

func cutUnquoted(s string, separator byte) (before, after string, found bool) {
	quoted := false
	for i := 0; i < len(s); i++ {
		switch {
		case quoted && s[i] == '\\':
			i++
		case s[i] == '"':
			quoted = !quoted
		case !quoted && s[i] == separator:
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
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
