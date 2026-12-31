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
)

// SessionsIncludeUnresponsive is the include value that lists the unresponsive sessions beside the
// live ones.
const SessionsIncludeUnresponsive = "unresponsive"

// MaxSessionPageLimit is the largest limit GET /v1/sessions takes.
const MaxSessionPageLimit = 1000

// SessionsTotalHeader is the header of a GET /v1/sessions answer to a request with a limit that
// holds total: how many sessions the selectors and the caller's view kept, before the limit cut
// them.
const SessionsTotalHeader = "Envoy-Total"

// SessionsQuery is the query of GET /v1/sessions. Its zero value asks for every live session, as a
// client that sends no query does.
//
// IDs nil lists every session, and a non-nil IDs only the sessions it names, so an empty non-nil
// IDs lists none. Dir and Title match a substring of the session's dir and title, and Machine the
// session's host or machine_id exactly. OmitSubagents leaves out a session whose title ends
// "(@<name> subagent)", OmitUntitled one whose title is empty, and ExcludeIDs the sessions it
// names, such as the caller's own. IDs, Dir and Title apply before the listener hides the sessions
// of private projects the caller may not see; Machine, OmitSubagents, OmitUntitled and ExcludeIDs
// apply after the caller's view, so what they keep tells nothing of a hidden session.
//
// Limit 0 asks for every matching session in one answer, cut from one read of the listener's
// session copy: the complete set, each session once. A Limit from 1 to MaxSessionPageLimit asks for
// the first Limit matching sessions in the order of their session_id, and the answer's
// SessionsTotalHeader holds how many matched (SessionsTotal). No answer continues another: to read
// every matching session, send no Limit.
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
}

// SessionsQueryError is ParseSessionsQuery's refusal of a query: Key names the query key, and
// Reason says what is wrong with it.
type SessionsQueryError struct {
	Key    string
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
	for key, value := range map[string]string{SessionsDirKey: q.Dir, SessionsTitleKey: q.Title, SessionsMachineKey: q.Machine} {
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
// limit, machine, subagents, untitled or exclude_ids whose value url.ParseQuery cannot decode,
// which ParseQuery would drop, and so would read a wider list than the caller asked for. It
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
		if name == SessionsLimitKey {
			return SessionsQuery{}, limitRefusal()
		}
		return SessionsQuery{}, &SessionsQueryError{Key: name, Reason: name + " does not decode as a query value"}
	}
	values, _ := url.ParseQuery(raw)
	return ParseSessionsQuery(values)
}

var strictSessionsKeys = []string{SessionsLimitKey, SessionsMachineKey, SessionsSubagentsKey, SessionsUntitledKey, SessionsExcludeIDsKey}

// ParseSessionsQuery reads GET /v1/sessions's query as the listener does. A refused query is a
// *SessionsQueryError. A query that sends limit, machine, subagents, untitled, ids or exclude_ids
// more than once is refused, and so is an empty limit. A key it does not know is ignored.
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

func sessionsValue(values url.Values, key string) (string, error) {
	sent := values[key]
	if len(sent) > 1 {
		return "", &SessionsQueryError{Key: key, Reason: fmt.Sprintf("send the %s parameter once", key)}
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

// SessionsTotal reads total from the header of a GET /v1/sessions answer to a request with a
// limit: how many sessions the selectors and the caller's view kept. ok is false for an answer with
// no total, which a request without a limit gets, and for a header that holds anything but one
// whole number.
func SessionsTotal(header http.Header) (total int, ok bool) {
	values := header.Values(SessionsTotalHeader)
	if len(values) != 1 || values[0] == "" || strings.Trim(values[0], "0123456789") != "" {
		return 0, false
	}
	total, err := strconv.Atoi(values[0])
	return total, err == nil
}
