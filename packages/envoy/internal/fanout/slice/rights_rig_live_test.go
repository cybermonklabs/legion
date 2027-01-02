//go:build natslive && unix

package slice

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/fanouttest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	contextHeader  = "Test-Context"
	projectsHeader = "Test-Projects"
	issues         = "notifications.dispatch.issue.>"
)

type rightsOf struct {
	context  string
	projects []string
}

func (r rightsOf) Context() string    { return r.context }
func (r rightsOf) Projects() []string { return r.projects }

func rightsIn(header map[string][]string) rightsOf {
	h := nats.Header(header)
	return rightsOf{context: h.Get(contextHeader), projects: strings.Fields(h.Get(projectsHeader))}
}

type projectLists struct{ rigLists }

func (l projectLists) DecodeList(subject string, header map[string][]string, body []byte) (route.ListEntry, error) {
	entry, err := l.rigLists.DecodeList(subject, header, body)
	entry.Rights = rightsIn(header)
	return entry, err
}

func (r *rig) listWith(session string, rights rightsOf, topics ...string) uint64 {
	r.t.Helper()
	if len(topics) == 0 {
		topics = []string{issues}
	}
	header := nats.Header{contextHeader: {rights.context}, projectsHeader: {strings.Join(rights.projects, " ")}}
	seq := r.entry(fanouttest.FixtureListEntry{Session: session, Kind: route.EntryList, Topics: topics, Change: 1}, header)
	r.keeping.Lock()
	defer r.keeping.Unlock()
	r.stored[len(r.stored)-1].Entry.Rights = rights
	return seq
}

func (r *rig) mailboxUnder(session string, rights rightsOf) string {
	r.t.Helper()
	subject, err := native.SessionMailboxSubject(session, rights.context)
	if err != nil {
		r.t.Fatal(err)
	}
	return subject
}

func (r *rig) heldBy(session string, contexts map[string]rightsOf) []string {
	r.t.Helper()
	var held []string
	for _, c := range r.copies(session) {
		raw, err := r.raw.GetMsg(native.MailboxStream, c.seq, nats.Context(r.ctx))
		if err != nil {
			r.t.Fatal(err)
		}
		under := "an unknown context"
		for name, rights := range contexts {
			if raw.Subject == r.mailboxUnder(session, rights) {
				under = name
			}
		}
		kind := c.header.Kind
		if kind == native.SessionMailCopyKindProjectRemoved {
			word, err := native.DecodeRemovalBody(raw.Data)
			if err != nil {
				r.t.Fatalf("the word at %d holds %q: %v", c.seq, raw.Data, err)
			}
			kind += " " + word.OriginProject
		}
		held = append(held, fmt.Sprintf("%s of %d by list %d under %s", kind, c.header.LogSeq, c.header.ListSeq, under))
	}
	return held
}

func (r *rig) twoRights(session string) (both, one rightsOf, names map[string]rightsOf) {
	both = rightsOf{context: fanouttest.FixtureContext(session + " with both projects"), projects: []string{"ACME", "BETA"}}
	one = rightsOf{context: fanouttest.FixtureContext(session + " with one project"), projects: []string{"ACME"}}
	return both, one, map[string]rightsOf{"both": both, "one": one}
}

func byProjects(cfg *Config, d *Dependencies) {
	withPrivateList(func() visible.PrivateList {
		return visible.PrivateList{State: visible.ListWhole, Projects: []string{"BETA"}}
	})(cfg, d)
}

func withPrivateList(private func() visible.PrivateList) func(*Config, *Dependencies) {
	return func(_ *Config, d *Dependencies) {
		d.Lists = projectLists{}
		d.Visible = route.NewVisibility(private, func(_ string, rights route.Rights) visible.Reader {
			return visible.Reader{Projects: rights.Projects(), RightsKnown: true, Member: visible.FullMember, ScopeOpensMail: true}
		})
	}
}

func (r *rig) issueEvent(project string) uint64 {
	r.t.Helper()
	return r.issueEventOf(project, "issue.updated", "{}")
}

func (r *rig) issueEventOf(project, kind, payload string) uint64 {
	r.t.Helper()
	return r.event(fmt.Sprintf("notifications.dispatch.issue.%s.%s-1.%s", project, project, kind), "dispatch",
		fmt.Sprintf(`{"project":%q,"type":%q,"issue_key":"%s-1","actor":{"kind":"user","id":"alice"},"payload":%s}`, project, kind, project, payload))
}

func (r *rig) event(subject, source, payload string) uint64 {
	r.t.Helper()
	event := fmt.Sprintf("%s-%d", source, time.Now().UnixNano())
	body, err := json.Marshal(listenerwire.Envelope{
		EventID: event, Source: source, SourceEventID: event, Topic: subject, DedupeKey: event, IssuedAt: time.Now().UnixMilli(),
		PayloadSummary: "something changed", TraceID: event, Payload: payload,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return r.send(&nats.Msg{Subject: subject, Data: body})
}
