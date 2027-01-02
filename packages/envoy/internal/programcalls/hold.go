package programcalls

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	reasons "github.com/sjawhar/envoy/internal/refusal"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const roleNotInProject = "role_not_in_project"

type rights struct {
	projects []string
	known    bool
}

type hold struct {
	allowed []string
	issued  []string
	session string
	private func() visible.PrivateList
}

func privateProjectsUnknown() *refused {
	const text = "this listener holds no list of private projects it may act on, so it acts for no project the access token does not name; try again shortly"
	reason := reasons.PrivateProjectsUnknown.String()
	return &refused{
		status: http.StatusServiceUnavailable, outcome: outcomeNotInProject, text: text, retryAfter: "1",
		body: listenerwire.EdgeRefusal{Code: reason, Error: text, Reason: reason},
	}
}

func (h *hold) unnamed() ([]string, error) {
	list := h.private()
	switch list.State {
	case visible.ListAbsent:
		return nil, nil
	case visible.ListWhole:
	default:
		return nil, privateProjectsUnknown()
	}
	return slices.DeleteFunc(slices.Clone(list.Projects), func(project string) bool { return slices.Contains(h.allowed, project) }), nil
}

func (h *hold) over(sessionID string) *hold {
	if h == nil || sessionID == "" || h.session != sessionID {
		return h
	}
	return &hold{allowed: h.issued, issued: h.issued, session: h.session, private: h.private}
}

func (h *hold) mayHide() bool {
	if h == nil {
		return false
	}
	unnamed, err := h.unnamed()
	return err != nil || len(unnamed) > 0
}

func (h *hold) refuses(project string) (bool, error) {
	if h == nil || project == "" || project == contracts.NoProject || slices.Contains(h.allowed, project) {
		return false, nil
	}
	unnamed, err := h.unnamed()
	return slices.Contains(unnamed, project), err
}

func (h *hold) hides(of rights) (bool, error) {
	if h == nil || of.known && (len(of.projects) == 0 || slices.ContainsFunc(of.projects, func(project string) bool { return slices.Contains(h.allowed, project) })) {
		return false, nil
	}
	unnamed, err := h.unnamed()
	if err != nil {
		return false, err
	}
	if !of.known {
		return len(unnamed) > 0, nil
	}
	return !slices.ContainsFunc(of.projects, func(project string) bool { return !slices.Contains(unnamed, project) }), nil
}

func (h *hold) refusesTopic(topic string) (bool, error) {
	if h == nil || strings.HasPrefix(topic, contracts.AgentTopicPrefix) {
		return false, nil
	}
	for _, project := range contracts.SubjectProjects(topic) {
		if no, err := h.refuses(project); err != nil || no {
			return no, err
		}
	}
	return false, nil
}

func (h *hold) publishRefusal(topic string) error {
	no, err := h.refusesTopic(topic)
	if err != nil || !no {
		return err
	}
	text := topic + " is not published here: it is a subject of a private project the access token does not name"
	return &refused{status: http.StatusForbidden, outcome: outcomeNotInProject, text: text,
		body: listenerwire.EdgeRefusal{Error: text, Reason: reasons.TopicNotInProject.String(), Expected: []string{"topic"}}}
}

func (h *hold) roleRefusal(role string) error {
	claim, _ := contracts.RoleClaimOf(role)
	no, err := h.refuses(claim.Project)
	if err != nil || !no {
		return err
	}
	text := fmt.Sprintf("role %s is not claimed or read here: it works for project %s, which is private, and the access token does not name it", role, claim.Project)
	return &refused{status: http.StatusForbidden, outcome: outcomeNotInProject, text: text,
		body: listenerwire.EdgeRefusal{Error: text, Reason: roleNotInProject, Expected: []string{"role"}}}
}

func (h *hold) shownRoles(held []string) ([]string, error) {
	return shown(held, func(role string) (bool, error) {
		project, _ := contracts.ParseRoleClaimKey(role)
		return h.refuses(project)
	})
}

func (h *hold) shownTopics(topics []string) ([]string, error) { return shown(topics, h.refusesTopic) }

func shown(names []string, refuses func(string) (bool, error)) ([]string, error) {
	kept := make([]string, 0, len(names))
	for _, name := range names {
		no, err := refuses(name)
		if err != nil {
			return nil, err
		}
		if !no {
			kept = append(kept, name)
		}
	}
	return kept, nil
}

func (c *call) hides(ctx context.Context, sessionID string) (bool, error) {
	judge := c.hold.over(sessionID)
	if !judge.mayHide() {
		return false, nil
	}
	last, err := c.listOf(ctx, sessionID)
	if err != nil && !errors.Is(err, errMalformedList) {
		return false, err
	}
	return judge.hides(last.rights())
}

func (c *call) looksLikeNone(ctx context.Context, sessionID string) (bool, error) {
	hidden, err := c.hides(ctx, sessionID)
	if err != nil || !hidden {
		return false, err
	}
	ctx, cancel := clock.WithShownTimeout(c.clock, ctx, sessionReadTimeout)
	defer cancel()
	if _, err := c.client.LastStoredSequence(ctx, native.SessionListPrefix+sessionID); err != nil {
		return false, c.listUnread(sessionID, err)
	}
	return true, nil
}

func (c *call) sees(ctx context.Context, sessionID string) bool {
	if sessionID == "" {
		return true
	}
	if owner, alias := contracts.TaskSubagentOwner(sessionID); alias {
		sessionID = owner
	}
	hidden, err := c.hides(ctx, sessionID)
	return err == nil && !hidden
}
