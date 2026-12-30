package listenerclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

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

// Sessions reads one page using the supplied listener selectors.
func (c *Client) Sessions(ctx context.Context, q listenerwire.SessionsQuery) (Result[[]listenerwire.SessionInfo], error) {
	return call[[]listenerwire.SessionInfo](ctx, c, http.MethodGet, c.sessionsTarget(q), nil, "")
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

// AllSessions follows the listener's next links and checks the number of returned items.
func (c *Client) AllSessions(ctx context.Context, q listenerwire.SessionsQuery) (SessionsList, error) {
	q.Limit = listenerwire.MaxSessionPageLimit
	q.PageToken = ""
	target := c.sessionsTarget(q)
	visited := map[string]bool{}
	list := SessionsList{Items: []listenerwire.SessionInfo{}}
	for {
		visited[target] = true
		page, err := call[[]listenerwire.SessionInfo](ctx, c, http.MethodGet, target, nil, "")
		if err != nil {
			return SessionsList{}, err
		}
		total, valid := listenerwire.SessionsTotal(page.Headers)
		if !valid || len(visited) > 1 && total != list.Total {
			return SessionsList{}, localError("INVALID_SESSION_TOTAL", "a session page has a missing or inconsistent total")
		}
		list.Total = total
		list.Items = append(list.Items, page.Value...)
		next, ok := listenerwire.SessionsNextPage(page.Headers)
		if len(list.Items) > total || ok && len(list.Items) >= total {
			return SessionsList{}, localError("INVALID_SESSION_TOTAL", "the session pages disagree with their total")
		}
		if !ok {
			if len(list.Items) == total {
				return list, nil
			}
			if len(visited) == 1 {
				return SessionsList{}, localError("ALL_NEEDS_ONE_PAGE", "the session list needs another page and the listener supplied no next link")
			}
			return SessionsList{}, localError("INVALID_SESSION_TOTAL", "the session pages ended before their total")
		}
		base, _ := url.Parse(target)
		link, err := url.Parse(next)
		if err != nil || link.IsAbs() || link.Host != "" || !strings.HasPrefix(link.Path, "/") || link.Fragment != "" {
			return SessionsList{}, localError("INVALID_SESSION_LINK", "the listener returned an invalid next link")
		}
		target = base.ResolveReference(link).String()
		if visited[target] {
			return SessionsList{}, localError("INVALID_SESSION_LINK", "the listener repeated a next link")
		}
	}
}
