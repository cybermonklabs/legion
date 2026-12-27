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
	"github.com/sjawhar/envoy/listenerwire/native"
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

// RetryAfter is the wait in every answer that is unavailable: the first wait of a client library.
const RetryAfter = 5 * time.Second

const retryAfterMs = uint64(RetryAfter / time.Millisecond)

// CallerKind is what a verified caller is.
type CallerKind string

const (
	CallerSession  CallerKind = "session"
	CallerDispatch CallerKind = "dispatch"
	CallerDaemon   CallerKind = "daemon"
	CallerOperator CallerKind = "operator"
)

// Caller is who calls, from the verified sign-in and never from the text of the call.
type Caller struct {
	Kind CallerKind
	// Principal is an opaque text that is only compared, and goes into no log and no message. It is empty
	// for a session whose sign-in names none: two such sessions are not known to belong to one person.
	// That of a daemon is the token of its project.
	Principal string
	// Session and Context are set for a CallerSession alone.
	Session string
	Context string
	// Owner is the program that suspends and resumes the session, empty if its sign-in names none.
	Owner string
	// Projects are the projects that the token names.
	Projects []string
	// SeesAll is a service that no project is hidden from.
	SeesAll bool
}

// Sees says whether the caller sees project: one that its token names, a public one, or
// contracts.NoProject.
func (c Caller) Sees(project string, public Public) Answer {
	if c.SeesAll {
		return Yes
	}
	return sees(project, c.Projects, public)
}

func (c Caller) sight() native.Visibility {
	if c.SeesAll {
		return native.Visibility{}
	}
	return native.Visibility{Known: true, Projects: distinct(c.Projects)}
}

func (c Caller) seesSession(h Holder) bool {
	return c.SeesAll || h.Session == c.Session && c.Session != "" ||
		slices.ContainsFunc(h.Sees.Projects, func(project string) bool { return slices.Contains(c.Projects, project) })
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
