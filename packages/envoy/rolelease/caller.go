// Package rolelease holds the decisions of the role service: who holds a role, which answer a send
// gets, who may read and confirm, whom a wake or a notice goes to, and when a record ends. Every
// function gets values and the time, and returns the next record or a refusal. The package has no
// store, clock or network of its own.
//
// Two ideas carry it. An epoch starts at the clock, so a new holder is above every old one also after
// the leases were lost. And what cannot be known is Unknown: it refuses nothing, grants nothing and
// ends nothing.
package rolelease

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// Answer is yes, no or unknown. The zero value is Unknown, so a value that nobody filled in decides
// nothing. The order is that of the mailbox's Answer.
type Answer uint8

const (
	Unknown Answer = iota
	Yes
	No
)

// Public says whether a project is public, Unknown while nobody can say.
type Public = func(project string) Answer

// RetryAfter is the wait in every answer that is unavailable: the first wait of a client library. The answer
// of a send has native.RoleUnavailableRetryMS, the one wait that its contract allows.
const RetryAfter = 5 * time.Second

const retryAfterMs = uint64(RetryAfter / time.Millisecond)

// CallerKind is what a verified caller is.
type CallerKind string

const (
	CallerSession  CallerKind = "session"
	CallerDispatch CallerKind = "dispatch"
	CallerDaemon   CallerKind = "daemon"
	CallerOperator CallerKind = "operator"

	// CallerUnnamed sends through a listener and names no session, as a scheduled job does. It reads no notice.
	CallerUnnamed CallerKind = "unnamed"
	// CallerListener is a listener that names nobody for whom it calls.
	CallerListener CallerKind = "listener"
)

// Caller is who calls, from the verified sign-in and never from the text of the call.
//
// Principal is an opaque text that is only compared, and goes into no log and no message. That of a session
// is a digest, since the text behind it can hold an address. It is empty for a session whose sign-in names
// none: two such sessions are not known to belong to one person. Owner is the program that suspends and
// resumes the session.
//
// Ceiling is what the listener that passed the call on serves. It limits nothing where it is not known: for a
// listener of every project, and for a caller that calls the service itself.
//
// Limited is set for a session whose person sees only the projects that name them, public ones too.
type Caller struct {
	Kind      CallerKind
	Principal string
	Session   string
	Context   string
	Owner     string
	Projects  []string
	SeesAll   bool
	Limited   bool
	Ceiling   Visibility
}

// Sees says whether the caller sees project: one that its token names, a public one unless the caller is Limited,
// or contracts.NoProject. What its ceiling leaves out it never sees, and a ceiling leaves out contracts.NoProject.
func (c Caller) Sees(project string, public Public) Answer {
	switch {
	case !c.Reaches(project):
		return No
	case c.SeesAll:
		return Yes
	case c.Limited:
		public = func(string) Answer { return No }
	}
	return sees(project, c.Projects, public)
}

// MayHold says whether the caller may hold a role of project: any that it sees, but a Limited one no role of
// contracts.NoProject. The messages of such a role name no project, so nobody can say what they speak of.
func (c Caller) MayHold(project string, public Public) Answer {
	if c.Limited && project == contracts.NoProject {
		return No
	}
	return c.Sees(project, public)
}

// Reaches says whether the listener that passed the call on serves project. A caller that calls the service itself
// reaches every project.
func (c Caller) Reaches(project string) bool {
	return !c.Ceiling.Known || slices.Contains(c.Ceiling.Projects, project)
}

func (c Caller) names(project string) bool {
	return c.Reaches(project) && slices.Contains(c.Projects, project)
}

func (c Caller) sight() Visibility {
	if c.SeesAll {
		return Visibility{}
	}
	return Visibility{Known: true, Projects: distinct(c.Projects), Limited: c.Limited}
}

func (c Caller) hearsHolders() Caller {
	c.SeesAll = c.SeesAll || c.Kind != CallerSession && c.Kind != CallerUnnamed
	return c
}

func (c Caller) seesSession(h Holder, public Public) Answer {
	switch {
	case c.SeesAll, h.Session == c.Session && c.Session != "":
		return Yes
	case !h.Sees.Known:
		return No
	case len(h.Sees.Projects) == 0 && !c.Ceiling.Known && !c.Limited:
		return Yes
	}
	seen := No
	for _, project := range h.Sees.Projects {
		switch c.Sees(project, public) {
		case Yes:
			return Yes
		case Unknown:
			seen = Unknown
		}
	}
	return seen
}

func sees(project string, named []string, public Public) Answer {
	if project == contracts.NoProject || slices.Contains(named, project) {
		return Yes
	}
	return public(project)
}

func every(projects []string, sees func(project string) Answer) Answer {
	all := Yes
	for _, project := range projects {
		switch sees(project) {
		case No:
			return No
		case Unknown:
			all = Unknown
		}
	}
	return all
}

func distinct(projects []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(projects)))
}
