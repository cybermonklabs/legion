package listenerclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"

	"github.com/sjawhar/envoy/listenerwire"
)

// RoleLookup carries either the role's live holder or the listener's no-holder answer, with the
// answer's HTTP status and its X-Request-Id.
type RoleLookup struct {
	Holder    *listenerwire.RoleHolder
	NoHolder  *listenerwire.RoleRefusal
	Raw       []byte
	Status    int
	RequestID string
}

// Role reads a role, treating a 404 with a role refusal as a successful lookup.
func (c *Caller) Role(ctx context.Context, role string) (RoleLookup, error) {
	result, fault := c.request(ctx, http.MethodGet, "/v1/roles/"+url.PathEscape(role), nil, "")
	if fault != nil {
		var refusal listenerwire.RoleRefusal
		if result.Status == http.StatusNotFound && json.Unmarshal(result.Raw, &refusal) == nil && refusal.Reason != "" {
			return RoleLookup{NoHolder: &refusal, Raw: result.Raw, Status: result.Status, RequestID: c.redact(requestID(result.Headers))}, nil
		}
		return RoleLookup{}, fault
	}
	var holder listenerwire.RoleHolder
	if json.Unmarshal(result.Raw, &holder) != nil || holder.Holder == "" {
		return RoleLookup{}, localError("INVALID_ANSWER", "the listener returned an unreadable role answer")
	}
	return RoleLookup{Holder: &holder, Raw: result.Raw, Status: result.Status, RequestID: c.redact(requestID(result.Headers))}, nil
}

// Sessions reads GET /v1/sessions with the selectors. With a Limit, the answer is the first Limit
// matching sessions, and its Envoy-Total header (listenerwire.SessionsTotal) counts every session
// the selectors keep; an answer without a readable total is INVALID_SESSION_TOTAL. Without a
// Limit, the answer is the whole matching array, with no total.
func (c *Caller) Sessions(ctx context.Context, q listenerwire.SessionsQuery) (Result[[]listenerwire.SessionInfo], error) {
	result, err := call[[]listenerwire.SessionInfo](ctx, c, http.MethodGet, sessionsPath(q), nil, "")
	if err != nil || q.Limit == 0 {
		return result, err
	}
	if _, ok := listenerwire.SessionsTotal(result.Headers); !ok {
		e := localError("INVALID_SESSION_TOTAL", "the listener's session page has no readable total")
		e.Status, e.RequestID = result.Status, c.redact(requestID(result.Headers))
		return result, e
	}
	return result, nil
}

// SessionsList is every session one read of the listener's session list matched; Total is the
// number of items. Raw holds the listener's bytes of each item, in order, when the answer could be
// split into them. Its JSON is {"items","total"}, each item the listener's bytes, so a member that
// SessionInfo does not declare survives.
type SessionsList struct {
	Items []listenerwire.SessionInfo `json:"items"`
	Raw   []json.RawMessage          `json:"-"`
	Total int                        `json:"total"`
}

// RawItems are the listener's bytes of each item, or the encoded Items when Raw does not hold one
// for each.
func (l SessionsList) RawItems() []json.RawMessage {
	if len(l.Raw) == len(l.Items) {
		return slices.Clone(l.Raw)
	}
	items := make([]json.RawMessage, 0, len(l.Items))
	for _, item := range l.Items {
		data, err := json.Marshal(item)
		if err != nil {
			continue
		}
		items = append(items, data)
	}
	return items
}

// MarshalJSON encodes the list as its type's comment says.
func (l SessionsList) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Items []json.RawMessage `json:"items"`
		Total int               `json:"total"`
	}{l.RawItems(), l.Total})
}

// AllSessions reads every session the selectors keep in one request with no limit (it drops any
// Limit in q). The listener answers the whole matching array from one read of its session copy,
// and that array is the answer, so Total is len(Items). It follows no Link. A failed read returns
// no items.
func (c *Caller) AllSessions(ctx context.Context, q listenerwire.SessionsQuery) (SessionsList, error) {
	q.Limit = 0
	result, err := c.Sessions(ctx, q)
	if err != nil {
		return SessionsList{}, err
	}
	list := SessionsList{Items: result.Value, Total: len(result.Value)}
	if json.Unmarshal(result.Raw, &list.Raw) != nil || len(list.Raw) != len(list.Items) {
		list.Raw = nil
	}
	return list, nil
}
