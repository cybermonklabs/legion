package envoyload

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// nativeLedger is a native run's own record of who may receive each stored message, from the
// registrations and retirements its sessions committed (NativeSessionsConfig.Registered and
// Retired) and the repositories its broker stand-in answers for each project: each recipient is a
// context, <sid>/<ctx>. It reads each message's subject by the rows fan-out's classes route by
// (internal/fanout/protocol's Classify), written here apart from that code, so the count is no
// program's own: a topic family reaches each context that follows the subject and whose scope
// sees its project; direct mail and a sender notice reach each context of the session they name
// whose scope sees their project; GitHub reaches each follower whose scope sees a project whose
// repositories hold the event's repository; and every other family reaches no context. A context
// takes a message stored after the registration in force for it, and none stored once its
// retirement began.
type nativeLedger struct {
	mu       sync.Mutex
	contexts map[string]*nativeLedgerContext
	// repositories are the repositories of each project, owner/name, as the broker stand-in
	// answers them.
	repositories map[string][]string
}

// nativeLedgerContext is one context's registrations, in the order it committed them, and when
// its retirement began, zero while it runs.
type nativeLedgerContext struct {
	sid, ctx      string
	projects      []string
	registrations []nativeLedgerRegistration
	retiredAt     time.Time
}

// nativeLedgerRegistration is one registration: the sequence its head landed at, which every
// message it takes follows, and what it follows.
type nativeLedgerRegistration struct {
	seq     uint64
	follows []string
}

func newNativeLedger(repositories map[string][]string) *nativeLedger {
	return &nativeLedger{contexts: map[string]*nativeLedgerContext{}, repositories: repositories}
}

// Registered records a context's committed registration.
func (l *nativeLedger) Registered(sid, ctx string, projects, follows []string, reg NativeRegistration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.contexts[sid+"/"+ctx]
	if c == nil {
		c = &nativeLedgerContext{sid: sid, ctx: ctx, projects: slices.Clone(projects)}
		l.contexts[sid+"/"+ctx] = c
	}
	c.retiredAt = time.Time{}
	c.registrations = append(c.registrations, nativeLedgerRegistration{seq: reg.Seq, follows: slices.Clone(follows)})
}

// Retired records when a context's retirement began.
func (l *nativeLedger) Retired(sid, ctx string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if c := l.contexts[sid+"/"+ctx]; c != nil {
		c.retiredAt = at
	}
}

// follows is what c followed at stream sequence seq, and whether a registration was in force.
func (c *nativeLedgerContext) follows(seq uint64) ([]string, bool) {
	for i := len(c.registrations) - 1; i >= 0; i-- {
		if c.registrations[i].seq < seq {
			return c.registrations[i].follows, true
		}
	}
	return nil, false
}

// sees is whether c's person scope permits a copy of project: one of no project, or one of its
// projects.
func (c *nativeLedgerContext) sees(project string) bool {
	return project == "" || project == contracts.NoProject || slices.Contains(c.projects, project)
}

// EligibleRecipients is msg's eligible contexts, each a session recipient named <sid>/<ctx>.
func (l *nativeLedger) EligibleRecipients(msg StoredMessage) EligibleResult {
	result := EligibleResult{ByKind: map[string]int{RecipientSession: 0, RecipientRole: 0, RecipientServiceDurable: 0}}
	l.mu.Lock()
	defer l.mu.Unlock()
	reaches := l.reach(msg.Subject)
	if reaches == nil {
		return result
	}
	for _, key := range slices.Sorted(maps.Keys(l.contexts)) {
		c := l.contexts[key]
		follows, registered := c.follows(msg.StreamSeq)
		if !registered || (!c.retiredAt.IsZero() && !msg.StoredAt.Before(c.retiredAt)) {
			continue
		}
		if reaches(c, follows) {
			result.add(RecipientSession, key)
		}
	}
	return result
}

// reach is the rule subject's family routes by, nil for a family no context takes.
func (l *nativeLedger) reach(subject string) func(c *nativeLedgerContext, follows []string) bool {
	followed := func(follows []string) bool {
		return slices.ContainsFunc(follows, func(topic string) bool { return subjectMatches(topic, subject) })
	}
	family := bus.SubjectFamily(subject)
	switch {
	case family == "agent":
		project, sid, ok := nativeAddressed(strings.TrimPrefix(subject, contracts.AgentTopicPrefix))
		if !ok {
			return nil
		}
		return func(c *nativeLedgerContext, _ []string) bool {
			return c.sid == sid && (project == contracts.NoProject || slices.Contains(c.projects, project))
		}
	case family == "envoy_kept":
		project, sid, ok := nativeAddressed(strings.TrimPrefix(subject, bus.KeptTopicPrefix+"session."))
		if !ok || !strings.HasPrefix(subject, bus.KeptTopicPrefix+"session.") {
			return nil
		}
		return func(c *nativeLedgerContext, _ []string) bool {
			return c.sid == sid && slices.Contains(c.projects, project)
		}
	case family == nativeGitHubFamily:
		holders := l.repositoryHolders(subject)
		return func(c *nativeLedgerContext, follows []string) bool {
			return followed(follows) && slices.ContainsFunc(holders, func(p string) bool { return slices.Contains(c.projects, p) })
		}
	case slices.Contains(nativeTopicFamilies, family):
		project, _, _ := contracts.SubjectProject(subject)
		return func(c *nativeLedgerContext, follows []string) bool { return followed(follows) && c.sees(project) }
	}
	return nil
}

// repositoryHolders is the projects whose repositories hold the repository a GitHub subject names.
func (l *nativeLedger) repositoryHolders(subject string) []string {
	_, repo, _ := contracts.SubjectProject(subject)
	var holders []string
	for _, project := range slices.Sorted(maps.Keys(l.repositories)) {
		if slices.Contains(l.repositories[project], repo) {
			holders = append(holders, project)
		}
	}
	return holders
}

// githubProjects is the projects through which recipient, <sid>/<ctx>, takes a GitHub event on
// subject (EligibleRecipients): those of its scope whose repositories hold the event's repository.
func (l *nativeLedger) githubProjects(recipient, subject string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.contexts[recipient]
	if c == nil {
		return nil
	}
	return slices.DeleteFunc(l.repositoryHolders(subject), func(project string) bool { return !slices.Contains(c.projects, project) })
}

// nativeAddressed reads <project>.<sid>, the tail of a direct or sender-notice subject.
func nativeAddressed(rest string) (project, sid string, ok bool) {
	project, sid, ok = strings.Cut(rest, ".")
	return project, sid, ok && project != "" && sid != "" && !strings.Contains(sid, ".")
}
