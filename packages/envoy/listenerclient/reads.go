package listenerclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/listenerwire"
)

// RoleLookup carries either the role's live holder or the listener's no-holder answer.
type RoleLookup struct {
	Holder   *listenerwire.RoleHolder
	NoHolder *listenerwire.RoleRefusal
	Raw      []byte
}

// Role reads a role, treating a 404 with a role refusal as a successful lookup.
func (c *Client) Role(ctx context.Context, role string) (RoleLookup, error) {
	result, fault := c.request(ctx, http.MethodGet, c.target("/v1/roles/"+url.PathEscape(role)), nil, "")
	if fault != nil {
		var refusal listenerwire.RoleRefusal
		if result.Status == http.StatusNotFound && json.Unmarshal(result.Raw, &refusal) == nil && refusal.Reason != "" {
			return RoleLookup{NoHolder: &refusal, Raw: result.Raw}, nil
		}
		return RoleLookup{}, fault
	}
	var holder listenerwire.RoleHolder
	if json.Unmarshal(result.Raw, &holder) != nil || holder.Holder == "" {
		return RoleLookup{}, localError("INVALID_ANSWER", "the listener returned an unreadable role answer")
	}
	return RoleLookup{Holder: &holder, Raw: result.Raw}, nil
}

// Sessions reads GET /v1/sessions with the selectors. With a Limit, the answer is the first Limit
// matching sessions, and its Envoy-Total header (listenerwire.SessionsTotal) counts every session
// the selectors keep; an answer without a readable total is INVALID_SESSION_TOTAL. Without a
// Limit, the answer is the whole matching array, with no total.
func (c *Client) Sessions(ctx context.Context, q listenerwire.SessionsQuery) (Result[[]listenerwire.SessionInfo], error) {
	target := c.target("/v1/sessions")
	if query := q.Values().Encode(); query != "" {
		target += "?" + query
	}
	result, err := call[[]listenerwire.SessionInfo](ctx, c, http.MethodGet, target, nil, "")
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
// number of items.
type SessionsList struct {
	Items []listenerwire.SessionInfo `json:"items"`
	Total int                        `json:"total"`
}

// AllSessions reads every session the selectors keep in one request with no limit (it drops any
// Limit in q). The listener answers the whole matching array from one read of its session copy,
// and that array is the answer, so Total is len(Items). It follows no Link. A failed read returns
// no items.
func (c *Client) AllSessions(ctx context.Context, q listenerwire.SessionsQuery) (SessionsList, error) {
	q.Limit = 0
	result, err := c.Sessions(ctx, q)
	if err != nil {
		return SessionsList{}, err
	}
	return SessionsList{Items: result.Value, Total: len(result.Value)}, nil
}
