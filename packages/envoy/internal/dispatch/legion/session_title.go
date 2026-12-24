package legion

import (
	"strings"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

const (
	legionTitlePrefix     = "Legion "
	legionTitleSeparator  = " · "
	legionControllerTitle = "controller"
)

type SessionTitle struct {
	Role       string
	Issue      string
	Project    string
	Controller bool
}

func ParseSessionTitle(title string) (SessionTitle, bool) {
	rest, isLegion := strings.CutPrefix(strings.TrimSpace(title), legionTitlePrefix)
	if !isLegion {
		return SessionTitle{}, false
	}
	role, subject, found := strings.Cut(rest, legionTitleSeparator)
	if !found {
		return SessionTitle{}, false
	}
	role, subject = strings.TrimSpace(role), strings.TrimSpace(subject)
	if subject == "" {
		return SessionTitle{}, false
	}
	if role == legionControllerTitle {
		return SessionTitle{Role: legionControllerTitle, Project: subject, Controller: true}, true
	}
	if !legionclaim.IsRole(role) {
		return SessionTitle{}, false
	}
	return SessionTitle{Role: role, Issue: subject}, true
}

func (t SessionTitle) Works(issue string) bool {
	return t.Issue == issue
}

func WorkerTitle(title string) (SessionTitle, bool) {
	parsed, ok := ParseSessionTitle(title)
	if !ok || parsed.Controller {
		return SessionTitle{}, false
	}
	return parsed, true
}

func RoleSessionWorks(title, issue string) bool {
	parsed, ok := WorkerTitle(title)
	return ok && parsed.Works(issue)
}

func DaemonSession(session string) bool {
	return strings.HasPrefix(session, ciphertoken.LegionDaemonSessionPrefix)
}

func (t SessionTitle) OfProject(project string) bool {
	if t.Controller {
		return strings.EqualFold(t.Project, project)
	}
	key, _, found := strings.Cut(t.Issue, "-")
	return found && strings.EqualFold(key, project)
}
