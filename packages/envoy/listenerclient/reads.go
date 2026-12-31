package listenerclient

import (
	"context"
	"encoding/json"
	"errors"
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
	result, fault := c.request(ctx, http.MethodGet, c.target("/v1/roles/"+url.PathEscape(role)), nil, "", shortPause, 0)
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

// Sessions reads one page using the supplied listener selectors. A 503 with a Retry-After, the
// listener's answer while its session copy refills, is waited out twice (at most 5 s each).
func (c *Client) Sessions(ctx context.Context, q listenerwire.SessionsQuery) (Result[[]listenerwire.SessionInfo], error) {
	return c.sessionsPage(ctx, c.sessionsTarget(q))
}

func (c *Client) sessionsPage(ctx context.Context, target string) (Result[[]listenerwire.SessionInfo], error) {
	raw, fault := c.request(ctx, http.MethodGet, target, nil, "", retryAfterPause, sessionReadAttempts)
	return decode[[]listenerwire.SessionInfo](c, http.MethodGet, "", raw, fault)
}

func (c *Client) sessionsTarget(q listenerwire.SessionsQuery) string {
	target := c.target("/v1/sessions")
	if query := q.Values().Encode(); query != "" {
		target += "?" + query
	}
	return target
}

// SessionsList is a complete walk of the listener's session pages.
type SessionsList struct {
	Items []listenerwire.SessionInfo `json:"items"`
	Total int                        `json:"total"`
}

// AllSessions reads every session the selectors keep: page 1 with MaxSessionPageLimit, then each
// page that a next link names (only a target listenerwire.SessionsNextPage returns), to the first
// page with no next link. The link's token holds page 1's commit horizon, so every session page 1
// counted that still exists and still matches comes once, and one that registers or leaves during
// the walk comes at most once: the items can differ from Total, page 1's total, by those sessions.
// Each page waits out a refilling answer as Sessions does. A followed page refused with
// page_token_invalid, whose token the listener can no longer read, restarts the walk from page 1
// once; a second such refusal fails. A page with no total is the whole list of a listener that
// does not page (UNPAGED_ANSWER), and an unreadable total is INVALID_SESSION_TOTAL. Page 1 with
// more sessions than items and no next link to follow is ALL_NEEDS_ONE_PAGE. A failed read
// returns no items.
func (c *Client) AllSessions(ctx context.Context, q listenerwire.SessionsQuery) (SessionsList, error) {
	q.Limit = listenerwire.MaxSessionPageLimit
	q.PageToken = ""
	first := c.sessionsTarget(q)
	list, tokenRefused, err := c.walkSessions(ctx, first)
	if tokenRefused {
		list, _, err = c.walkSessions(ctx, first)
	}
	return list, err
}

func (c *Client) walkSessions(ctx context.Context, target string) (SessionsList, bool, error) {
	visited := map[string]bool{}
	list := SessionsList{Items: []listenerwire.SessionInfo{}}
	for {
		visited[target] = true
		followed := len(visited) > 1
		page, err := c.sessionsPage(ctx, target)
		if err != nil {
			var refusal *Error
			tokenRefused := followed && errors.As(err, &refusal) && refusal.Status == http.StatusBadRequest && refusal.Code == listenerwire.CodePageTokenInvalid
			return SessionsList{}, tokenRefused, err
		}
		if len(page.Headers.Values(listenerwire.SessionsTotalHeader)) == 0 {
			return SessionsList{}, false, localError("UNPAGED_ANSWER", "a session page has no total: the listener sent its whole list, as a listener that does not page does")
		}
		total, valid := listenerwire.SessionsTotal(page.Headers)
		if !valid {
			return SessionsList{}, false, localError("INVALID_SESSION_TOTAL", "a session page has an unreadable total")
		}
		if !followed {
			list.Total = total
		}
		list.Items = append(list.Items, page.Value...)
		next, ok := listenerwire.SessionsNextPage(page.Headers)
		if !ok {
			if !followed && total > len(list.Items) {
				return SessionsList{}, false, localError("ALL_NEEDS_ONE_PAGE", "the session list needs another page and the listener gave no next link to follow")
			}
			return list, false, nil
		}
		base, _ := url.Parse(target)
		link, err := url.Parse(next)
		if err != nil {
			return SessionsList{}, false, localError("INVALID_SESSION_LINK", "the listener returned an unreadable next link")
		}
		target = base.ResolveReference(link).String()
		if visited[target] {
			return SessionsList{}, false, localError("INVALID_SESSION_LINK", "the listener repeated a next link")
		}
	}
}
