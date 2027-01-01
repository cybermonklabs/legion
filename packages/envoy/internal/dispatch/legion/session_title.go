package legion

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
)

// The two shapes a Legion session titles itself (packages/pi-legion/src/session-title.ts): a
// phase worker or a root architect names its role and its issue, a controller names its project.
const (
	legionTitlePrefix     = "Legion "
	legionTitleSeparator  = " · "
	legionControllerTitle = "controller"
)

// SessionTitle is what a session's title says the session is: a role working one issue, one of
// Legion's six or a role the issue's plan defines, or a project's controller.
type SessionTitle struct {
	Role string
	// Issue is the issue the role works; a root architect's is its tree's root.
	Issue string
	// Controller is whether this is the project's controller session.
	Controller bool
}

// ParseSessionTitle reads a session title as Legion writes it: `Legion <role> · <KEY>` for a root
// architect, a phase worker or a role the issue's plan defines, and `Legion controller · <PROJECT>`
// for a controller. The role is a role of an issue by the one rule of Envoy (legionclaim.IsRole:
// one of Legion's six, or a name of the role grammar but the controller's), so a deployment's
// checker, or the owner's `acceptance`, is a Legion session as an implementer is. A title of any
// other shape, or one naming no role of the grammar, is not a Legion session.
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
		return SessionTitle{Role: legionControllerTitle, Controller: true}, true
	}
	if !legionclaim.IsRole(role) {
		return SessionTitle{}, false
	}
	return SessionTitle{Role: role, Issue: subject}, true
}

// Works is whether the session works issue. Every caller asks it of a WorkerTitle, which has
// already refused a controller, so the issue alone decides: a controller's is empty and matches
// no issue key.
func (t SessionTitle) Works(issue string) bool {
	return t.Issue == issue
}

// WorkerTitle is the parsed title of a session that works an issue, and whether title is one: a
// phase worker or a root architect, never the project's controller, whose subject is a project
// and no issue.
func WorkerTitle(title string) (SessionTitle, bool) {
	parsed, ok := ParseSessionTitle(title)
	if !ok || parsed.Controller {
		return SessionTitle{}, false
	}
	return parsed, true
}

// RoleSessionWorks is whether a session titled title is a Legion role working issue: the title half
// of what makes an issue carry Legion phase work (PhaseWorkOf).
func RoleSessionWorks(title, issue string) bool {
	parsed, ok := WorkerTitle(title)
	return ok && parsed.Works(issue)
}

// DaemonSession is whether session is the one the Legion daemon of a project writes as,
// `legion-daemon:<PROJECT>` (cipheroauth.LegionDaemonSessionPrefix). It has no title, so
// WorkerTitle rejects it. A title read of it reads every event it wrote and answers nothing
// (delivery.ResolveSessionTitles), so callers leave it out.
func DaemonSession(session string) bool {
	return strings.HasPrefix(session, cipheroauth.LegionDaemonSessionPrefix)
}
