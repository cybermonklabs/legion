package rolelease

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrReadRefused is the refusal of a read that no project filter applies to: a read of a path
// outside the registry, or of a delegated caller that delegates again.
var ErrReadRefused = errors.New("rolelease: the read is refused")

// ReadCaller is the verified caller of a read as the shared authentication adapter gives it: the
// caller's effective projects and, where an outer listener delegates, the delegated caller, whose
// effective projects already intersect the delegated scope with the listener's verified ceiling.
type ReadCaller struct {
	Projects  []string
	Delegated *ReadCaller
}

// Scope returns the projects that the read's token currently sees: the delegated caller's where a
// listener delegates, never the listener's broader service scope. It refuses a delegated caller
// that delegates again.
func (c ReadCaller) Scope() (ReadScope, error) {
	switch {
	case c.Delegated == nil:
		return ReadScope{projects: slices.Clone(c.Projects)}, nil
	case c.Delegated.Delegated != nil:
		return ReadScope{}, fmt.Errorf("%w: a delegated caller delegates again", ErrReadRefused)
	}
	return ReadScope{projects: slices.Clone(c.Delegated.Projects)}, nil
}

// ReadScope is the set of projects that a read's token currently sees.
type ReadScope struct {
	projects []string
}

// Sees reports whether the scope sees project: a project that it names, or contracts.NoProject,
// which belongs to no project and which no scope names. Claims, claim answers, sends, retries,
// recorded answers, receipts and refusals all decide by this one rule. To see a message gives no
// right over it.
func (s ReadScope) Sees(project string) bool { return visible(project, s.projects) }

func visible(project string, projects []string) bool {
	return project == contracts.NoProject || slices.Contains(projects, project)
}

// CopyProject returns the project of a leader-stored copy: the project token of a role mailbox
// subject, or the origin project of a copy on a session mailbox, contracts.NoProject where that is
// empty. It reports false for a copy that names no single valid project, such as a marker or a copy
// on another subject, which no read shows.
func CopyProject(c MailboxCopy) (string, bool) {
	if rest, ok := strings.CutPrefix(c.Subject, native.RoleMailboxPrefix); ok {
		project, _, ok := strings.Cut(rest, ".")
		return project, ok && isProjectToken(project)
	}
	if !strings.HasPrefix(c.Subject, native.SessionMailboxPrefix) {
		return "", false
	}
	var origins []string
	for _, h := range c.Headers {
		if h.Name == native.HeaderOriginProject {
			origins = append(origins, h.Value)
		}
	}
	switch {
	case len(origins) != 1:
		return "", false
	case origins[0] == "":
		return contracts.NoProject, true
	}
	return origins[0], isProjectToken(origins[0])
}

// ReadPath is one of the role service's read paths of role mail.
type ReadPath string

// The read paths: the role read endpoint, live push, role catch-up, catch-up along a succession
// chain, the successors read and a stopped agent's hand-off.
const (
	ReadPathRole       ReadPath = "role_read"
	ReadPathLivePush   ReadPath = "live_push"
	ReadPathCatchup    ReadPath = "role_catchup"
	ReadPathSuccession ReadPath = "succession_catchup"
	ReadPathSuccessors ReadPath = "successors"
	ReadPathHandOff    ReadPath = "stopped_agent_hand_off"
)

var readPaths = []ReadPath{ReadPathRole, ReadPathLivePush, ReadPathCatchup, ReadPathSuccession, ReadPathSuccessors, ReadPathHandOff}

// ReadPaths returns the registry of read paths: FilterRead filters a read of each, and refuses a
// read of any other path.
func ReadPaths() []ReadPath {
	return slices.Clone(readPaths)
}

// ReadSession is a session that the successors read can name, with the projects it works in.
type ReadSession struct {
	Session  string
	Projects []string
}

// Read is what a read path holds before its filter: the leader-stored copies it can show, and the
// sessions it can name.
type Read struct {
	Copies   []MailboxCopy
	Sessions []ReadSession
}

// FilteredRead is a read after its filter: the copies that the token sees, the sessions that work in
// a project it sees, each with those projects alone, and the copies that it withholds. A withheld
// copy stays stored and unread: the read neither settles nor passes it, so a later reader whose
// token sees its project receives it.
type FilteredRead struct {
	Copies   []MailboxCopy
	Sessions []ReadSession
	Withheld []MailboxCopy
}

// FilterRead filters a read of path by scope, the projects that the read's token currently sees.
// It shows each copy whose project the scope sees and withholds every other, and it names only the
// sessions that work in a project the scope sees, with no other project of theirs. It refuses a path
// outside ReadPaths.
func FilterRead(path ReadPath, scope ReadScope, read Read) (FilteredRead, error) {
	if !slices.Contains(readPaths, path) {
		return FilteredRead{}, fmt.Errorf("%w: %q is no registered read path", ErrReadRefused, path)
	}
	var filtered FilteredRead
	for _, c := range read.Copies {
		if project, ok := CopyProject(c); ok && scope.Sees(project) {
			filtered.Copies = append(filtered.Copies, c)
		} else {
			filtered.Withheld = append(filtered.Withheld, c)
		}
	}
	for _, s := range read.Sessions {
		var seen []string
		for _, project := range s.Projects {
			if scope.Sees(project) {
				seen = append(seen, project)
			}
		}
		if len(seen) > 0 {
			filtered.Sessions = append(filtered.Sessions, ReadSession{Session: s.Session, Projects: seen})
		}
	}
	return filtered, nil
}
