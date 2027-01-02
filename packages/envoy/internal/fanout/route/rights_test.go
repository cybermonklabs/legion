package route

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	agentC      = "notifications.agent.ses_c"
	agentA      = "notifications.agent.ses_a"
	agentB      = "notifications.agent.ses_b"
	issueOfACME = "notifications.dispatch.issue.ACME.ACME-1.issue.updated"
	issueOfPRIV = "notifications.dispatch.issue.PRIV.PRIV-1.issue.updated"
	planOfPRIV  = "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded"
	slackEvent  = "notifications.slack.t1.c1.message"
	limitedTo   = "limited"
)

var (
	dispatchC = must(native.DispatchAgentSubject("ACME", "ses_c"))
	privates  = visible.PrivateList{State: visible.ListWhole, Projects: []string{"PRIV"}}
)

func readerOf(_ string, r Rights) visible.Reader {
	reader := visible.Reader{Projects: r.Projects(), RightsKnown: true, Member: visible.FullMember, ScopeOpensMail: true}
	if r.Context() == limitedTo {
		reader.Member = visible.LimitedMember
	}
	return reader
}

func withList(list visible.PrivateList) Option {
	return func(s *State) {
		s.visible = NewVisibility(func() visible.PrivateList { return list }, readerOf)
	}
}

func event(project, kind, payload string) string {
	return fmt.Sprintf(`{"project":%q,"type":%q,"issue_key":"%s-1","actor":{"kind":"user","id":"alice"},"payload":%s}`, project, kind, project, payload)
}

func dispatchText(topic, payload string) []byte {
	return envelope(topic, "source", "dispatch", "payload", payload)
}

func directTo(session, author, more string) string {
	return `{"event":{"id":7,"issue_key":null,"artifact_id":null,"project":"","seq":7,"type":"message.created","actor":` + author + `,"notify":true,"created_at":"2026-11-23T20:00:00Z","payload":` +
		`{"id":"5a660655-04ad-4ce0-8a9b-93dd03c412b7","issue_key":null,"author":` + author + `,"body":"Look at the build.","target":"session:` + session + `","in_reply_to":null,"broadcast_id":null,` +
		`"created_at":"2026-11-23T20:00:00Z","edited_at":null,"deleted_at":null,"deleted_by":null,"deliveries":[],"reply_block":null` + more + `}},` +
		`"delivery":{"attempt":1,"mode":"steer"}}`
}

const (
	aPerson        = `{"kind":"user","id":"alice"}`
	dispatchItself = `{"kind":"system","id":"dispatch"}`
)

var longestFirstName = contracts.AgentTopicPrefix + strings.Repeat("s", native.SubjectMaxBytes-len(contracts.AgentTopicPrefix))

var twoProjects = `{"project":"ACME",` + strings.TrimPrefix(event("PRIV", "issue.updated", `{}`), "{")

type oldMail struct {
	name           string
	subject, first string
	roleCopy       bool
	data           []byte
	chain          []string
	all, few       bool
	header         string
	counts         Counts
}

func TestMailUnderANameOfTheOldDelivery(t *testing.T) {
	t.Parallel()
	onName := Counts{AgentName: 1}
	untold := Counts{AgentName: 1, Untold: 1}
	roleText := envelope("notifications.role.lead-reviewer", "role", "lead-reviewer", "source_session", "ses_x")
	for _, row := range []oldMail{
		{name: "ordinary mail", subject: agentC, first: agentC, data: envelope(agentC), all: true, few: true, counts: onName},
		{name: "role message with its first name", subject: agentC, first: "notifications.role.lead-reviewer", data: roleText, all: true, few: true, header: "notifications.role.lead-reviewer", counts: onName},
		{name: "role message without its first name", subject: agentC, first: agentC, data: roleText, all: true, few: true, counts: onName},
		{name: "role message that its mailbox holds too", subject: agentC, first: agentC, roleCopy: true, data: roleText, counts: Counts{AgentName: 1, RoleCopies: 1}},
		{name: "role message on the Dispatch form", subject: dispatchC, first: dispatchC, data: roleText, all: true, few: true},
		{name: "role message on the Dispatch form that its mailbox holds too", subject: dispatchC, first: dispatchC, roleCopy: true, data: roleText, counts: Counts{RoleCopies: 1}},
		{name: "letter about a lost message", subject: agentC, first: agentC, data: envelope(agentC, "source", "envoy", "role", "lead-reviewer", "payload", `{"reason":"undelivered","event_id":"evt-0"}`), all: true, few: true, counts: onName},
		{name: "word about a gap", subject: agentC, first: agentC, data: envelope(agentC, "source", "envoy", "payload", `{"type":"gap","since":1798000000456}`), all: true, few: true, counts: onName},
		{name: "handed over without a project", subject: agentC, first: agentA, data: envelope(agentC), all: true, few: true, header: agentA, counts: onName},
		{name: "handed over with a private first name", subject: agentC, first: issueOfPRIV, data: envelope(agentC), all: true, header: issueOfPRIV, counts: onName},
		{name: "handed over with a public first name", subject: agentC, first: issueOfACME, data: envelope(agentC), all: true, few: true, header: issueOfACME, counts: onName},
		{name: "handed over with the longest first name", subject: agentC, first: longestFirstName, data: envelope(agentC), all: true, few: true, header: longestFirstName, counts: onName},
		{name: "handed over without a first name", subject: agentC, data: envelope(agentC), all: true, header: "unknown", counts: untold},
		{name: "handed over twice without a project", subject: agentC, first: agentB, data: envelope(agentC), all: true, few: true, header: agentB, counts: onName},
		{name: "handed over twice with a private event", subject: agentC, first: agentB, data: dispatchText(agentC, event("PRIV", "issue.updated", `{}`)), all: true, header: agentB, counts: onName},
		{name: "doubled field", subject: agentC, first: agentC, data: dispatchText(agentC, twoProjects), all: true, counts: untold},
		{name: "doubled field on the Dispatch form", subject: dispatchC, first: dispatchC, data: dispatchText(agentC, twoProjects), all: true, counts: Counts{Untold: 1}},
		{name: "direct message", subject: agentC, first: agentC, data: dispatchText(agentC, directTo("ses_c", aPerson, "")), all: true, few: true, counts: onName},
		{name: "direct message handed over", subject: agentC, first: agentA, data: dispatchText(agentC, directTo("ses_a", aPerson, "")), all: true, few: true, header: agentA, counts: onName},
		{name: "direct message along the chain", subject: agentA, first: agentA, data: dispatchText(agentA, directTo("ses_a", aPerson, "")), chain: []string{"ses_a", "ses_c"}, all: true, few: true, counts: onName},
		{name: "direct message handed over and along the chain", subject: agentB, first: agentA, data: dispatchText(agentB, directTo("ses_a", aPerson, "")), chain: []string{"ses_b", "ses_c"}, all: true, few: true, header: agentA, counts: onName},
		{name: "direct message to another session", subject: agentC, first: agentC, data: dispatchText(agentC, directTo("ses_x", aPerson, "")), all: true, counts: untold},
		{name: "direct message from Dispatch", subject: agentC, first: agentC, data: dispatchText(agentC, directTo("ses_c", dispatchItself, "")), all: true, few: true, counts: onName},
		{name: "direct message with an unknown field", subject: agentC, first: agentC, data: dispatchText(agentC, directTo("ses_c", aPerson, `,"later_field":true`)), all: true, counts: untold},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, reader := range []struct {
				who     string
				project string
				arrives bool
			}{{"who sees every project", "PRIV", row.all}, {"who sees fewer", "ACME", row.few}} {
				w := newWorld(t, withList(privates))
				w.entry(entryText{Session: "ses_c", Kind: EntryList, Projects: []string{reader.project}})
				if len(row.chain) != 0 {
					w.list(row.chain[0])
					w.handover(row.chain[0], row.chain[1])
				}
				m := w.message(row.subject, row.data)
				m.First, m.RoleCopy = row.first, row.roleCopy
				v := w.apply(m)
				want := []string{}
				if reader.arrives {
					want = append(want, "ses_c")
				}
				if got := copied(v); !slices.Equal(got, want) {
					t.Errorf("old name, %s: copies for the session %s = %v, want %v (%+v)", row.name, reader.who, got, want, v)
				}
				for _, c := range v.Copies {
					if c.FirstSubject != row.header {
						t.Errorf("old name, %s: the copy's first name = %q, want %q", row.name, c.FirstSubject, row.header)
					}
				}
				if got := w.s.Counts(); got != row.counts {
					t.Errorf("old name, %s: counts for the session %s = %+v, want %+v", row.name, reader.who, got, row.counts)
				}
			}
		})
	}
}

func TestALimitedMembersCopyNamesItsSenderByTheIDAlone(t *testing.T) {
	t.Parallel()
	sender := map[string]any{"session_id": "ses_x", "title": "a title", "directory": "/work/priv", "machine": "host-7", "roles": []string{"legion-priv-priv-7-implementer"}}
	for context, shown := range map[string]map[string]any{"full": sender, limitedTo: {"session_id": "ses_x"}} {
		t.Run(context, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, withList(privates))
			w.entry(entryText{Session: "ses_a", Kind: EntryList, Context: context, Projects: []string{"ACME"}})
			v := w.apply(w.message(agentA, envelope(agentA, "sender", sender)))
			if got := copied(v); !slices.Equal(got, []string{"ses_a"}) {
				t.Fatalf("copies for %v, want ses_a", got)
			}
			if got, want := bodyOf(t, v.Copies[0]).Body, string(envelope(agentA, "sender", shown)); got != want {
				t.Errorf("the copy holds %s, want %s", got, want)
			}
		})
	}
}

func TestAMessageOfNoKnownProjectArrivesOnlyForWhoSeesEveryProject(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		data          []byte
		few           bool
		untold        uint64
	}{
		{"a Dispatch text that names no project", issueOfACME, dispatchText(issueOfACME, `{"type":"issue.updated","actor":{"kind":"user","id":"alice"},"payload":{}}`), false, 1},
		{"a Dispatch text that names its project", issueOfACME, dispatchText(issueOfACME, event("ACME", "issue.updated", `{}`)), true, 0},
		{"the word that Dispatch has started", contracts.DispatchServerStartedSubject, dispatchText(contracts.DispatchServerStartedSubject, `{"commit":"abc123","started_at":"2026-12-21T00:00:00Z"}`), true, 0},
		{"a team's message that names no project", "notifications.team.alpha", envelope("notifications.team.alpha"), true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, withList(privates))
			w.entry(entryText{Session: "ses_all", Kind: EntryList, Topics: []string{row.subject}, Projects: []string{"PRIV"}})
			w.entry(entryText{Session: "ses_few", Kind: EntryList, Topics: []string{row.subject}, Projects: []string{"ACME"}})
			want := []string{"ses_all"}
			if row.few {
				want = append(want, "ses_few")
			}
			if got := copied(w.apply(w.message(row.subject, row.data))); !slices.Equal(got, want) {
				t.Errorf("%s: copies for %v, want %v", row.name, got, want)
			}
			if got := w.s.Counts(); got != (Counts{Untold: row.untold}) {
				t.Errorf("%s: counts %+v, want %d untold", row.name, got, row.untold)
			}
		})
	}
}

func TestAMessageOfNoKnownProjectIsCountedOnceWhereNobodyGetsIt(t *testing.T) {
	t.Parallel()
	w := newWorld(t, withList(privates))
	for _, session := range []string{"ses_a", "ses_b"} {
		w.entry(entryText{Session: session, Kind: EntryList, Topics: []string{issueOfACME}, Projects: []string{"ACME"}})
	}
	v := w.apply(w.message(issueOfACME, dispatchText(issueOfACME, twoProjects)))
	if len(v.Copies)+len(v.Behind) != 0 || len(v.Dropped) != 2 {
		t.Errorf("verdict %+v, want the message withheld from both followers", v)
	}
	if got := w.s.Counts(); got != (Counts{Untold: 1}) {
		t.Errorf("a message that nobody gets is counted %d times as one of no known project, want once (%+v)", got.Untold, got)
	}
}

func TestSlackAndProjectMailWaitForTheListOfPrivateProjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject, source string
		list                  visible.ListState
		context               string
		copied, behind        int
	}{
		{"Slack with a whole list", slackEvent, "slack", visible.ListWhole, "full", 1, 0},
		{"Slack with an unread list", slackEvent, "slack", visible.ListUnread, "full", 0, 1},
		{"Slack without synced", slackEvent, "slack", visible.ListPartial, "full", 0, 1},
		{"Slack for a limited member", slackEvent, "slack", visible.ListWhole, limitedTo, 0, 0},
		{"Slack for a limited member with an unread list", slackEvent, "slack", visible.ListUnread, limitedTo, 0, 0},
		{"project mail without synced", issueOfACME, "agent", visible.ListPartial, "full", 0, 1},
		{"project mail with an unread list", issueOfACME, "agent", visible.ListUnread, "full", 0, 1},
		{"GitHub for a limited member", "notifications.github.acme.widgets.push", "github", visible.ListWhole, limitedTo, 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, withList(visible.PrivateList{State: row.list}))
			w.entry(entryText{Session: "ses_a", Kind: EntryList, Topics: []string{row.subject}, Context: row.context, Projects: []string{"BETA"}})
			v := w.apply(w.message(row.subject, envelope(row.subject, "source", row.source)))
			if len(v.Copies) != row.copied || len(v.Behind) != row.behind {
				t.Errorf("%s: %d copies and %d behind, want %d and %d (%+v)", row.name, len(v.Copies), len(v.Behind), row.copied, row.behind, v)
			}
		})
	}
}

func TestALimitedMemberGetsOnlyTheRoleMessagesOfItsOwnProjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project, context string
		copied                 int
	}{
		{"a public project that the rights do not name", "ACME", "full", 1},
		{"the same for a limited member", "ACME", limitedTo, 0},
		{"a limited member's own project", "BETA", limitedTo, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, withList(privates))
			w.entry(entryText{Session: "ses_a", Kind: EntryList, Context: row.context, Projects: []string{"BETA"}})
			topic := contracts.RoleSubject(row.project, "lead")
			m := w.message(agentA, envelope(topic, "role", "lead", "source_session", "ses_x"))
			m.First = topic
			if v := w.apply(m); len(v.Copies) != row.copied {
				t.Errorf("a role's message of %s: %d copies, want %d (%+v)", row.name, len(v.Copies), row.copied, v)
			}
		})
	}
}

type listKeys map[string]string

func (keys listKeys) read() visible.PrivateList {
	list := visible.PrivateList{State: visible.ListPartial}
	for key, text := range keys {
		switch {
		case key != "synced":
			list.Projects = append(list.Projects, key)
		case copyrules.PrivateListRefusal(copyrules.PrivateListPrefix+key, nil, []byte(text)) == "":
			list.State = visible.ListWhole
		}
	}
	return list
}

func TestAKeyWithAStrangeTextMakesItsProjectPrivateAlone(t *testing.T) {
	t.Parallel()
	const synced = "2026-12-29T20:57:00.123456789Z"
	for _, row := range []struct {
		name, project, synced string
		copied, behind        int
	}{
		{"the project of the key", "ODD", synced, 0, 0},
		{"another public project", "ACME", synced, 1, 0},
		{"another public project while synced has the wrong form", "ACME", "public", 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			list := listKeys{"PRIV": "122 committed", "ODD": "123 cancelled", "synced": row.synced}.read()
			subject := contracts.DispatchIssueSubject(row.project, row.project+"-1", "issue.updated")
			w := newWorld(t, withList(list))
			w.entry(entryText{Session: "ses_a", Kind: EntryList, Topics: []string{subject}, Projects: []string{"BETA"}})
			v := w.apply(w.message(subject, dispatchText(subject, event(row.project, "issue.updated", `{}`))))
			if len(v.Copies) != row.copied || len(v.Behind) != row.behind {
				t.Errorf("a key with a strange text, %s: %d copies and %d behind, want %d and %d (%+v)", row.name, len(v.Copies), len(v.Behind), row.copied, row.behind, v)
			}
		})
	}
}

func planText(project, issue, kind, topic string) []byte {
	return dispatchText(topic, fmt.Sprintf(`{"project":%q,"type":%q,"issue_key":%q,"actor":{"kind":"user","id":"alice"},"payload":{}}`, project, kind, issue))
}

func TestAnEventOnAPrivateProjectsOwnName(t *testing.T) {
	t.Parallel()
	public := contracts.PublicForm(planOfPRIV)
	plan := planText("PRIV", "PRIV-1", "plan.recorded", public)
	const (
		ofAnotherIssue = "private.PRIV.notifications.dispatch.record.PRIV.MOVED-7.plan.recorded"
		projectOfPRIV  = "notifications.dispatch.project.PRIV.project.updated"
		documentOfPRIV = "notifications.dispatch.document.PRIV.note.artifact.version"
	)
	unlisted := visible.PrivateList{State: visible.ListWhole}
	for _, row := range []struct {
		name, subject string
		data          []byte
		list          visible.PrivateList
		opts          []Option
		follow        string
		project       string
		copies        []string
		forged        string
	}{
		{name: "right to the project", subject: planOfPRIV, data: plan, list: privates, project: "PRIV", copies: []string{KindMessage}},
		{name: "follow by a wildcard", subject: planOfPRIV, data: plan, list: privates, follow: "notifications.dispatch.record.PRIV.>", project: "PRIV", copies: []string{KindMessage}},
		{name: "right while the list is unread", subject: planOfPRIV, data: plan, project: "PRIV", copies: []string{KindMessage}},
		{name: "no right to a project that is not listed", subject: planOfPRIV, data: plan, list: unlisted, project: "ACME"},
		{name: "follow of the private form", subject: planOfPRIV, data: plan, list: privates, follow: planOfPRIV, project: "PRIV"},
		{name: "issue of another project", subject: ofAnotherIssue, data: planText("PRIV", "MOVED-7", "plan.recorded", contracts.PublicForm(ofAnotherIssue)), list: privates, follow: contracts.PublicForm(ofAnotherIssue), project: "PRIV", copies: []string{KindMessage}},
		{name: "text of another project", subject: planOfPRIV, data: planText("ACME", "PRIV-1", "plan.recorded", public), list: privates, project: "PRIV", forged: ForgedPrivateName},
		{name: "text of another issue", subject: planOfPRIV, data: planText("PRIV", "PRIV-2", "plan.recorded", public), list: privates, project: "PRIV", forged: ForgedPrivateName},
		{name: "text of another type", subject: planOfPRIV, data: planText("PRIV", "PRIV-1", "step.recorded", public), list: privates, project: "PRIV", forged: ForgedPrivateName},
		{name: "family without a private form", subject: "private.PRIV.notifications.team.alpha", data: envelope("notifications.team.alpha"), list: privates, follow: "notifications.team.alpha", project: "PRIV", forged: ForgedPrivateName},
		{name: "issue event", subject: "private.PRIV." + issueOfPRIV, data: dispatchText(issueOfPRIV, event("PRIV", "issue.updated", `{}`)), list: privates, follow: issueOfPRIV, project: "PRIV", forged: ForgedPrivateName},
		{name: "project event", subject: "private.PRIV." + projectOfPRIV, data: dispatchText(projectOfPRIV, event("PRIV", "project.updated", `{}`)), list: privates, follow: projectOfPRIV, project: "PRIV", forged: ForgedPrivateName},
		{name: "document event", subject: "private.PRIV." + documentOfPRIV, data: dispatchText(documentOfPRIV, event("PRIV", "artifact.version", `{}`)), list: privates, follow: documentOfPRIV, project: "PRIV", forged: ForgedPrivateName},
		{name: "name of another project inside", subject: "private.PRIV.notifications.dispatch.record.ACME.ACME-1.plan.recorded", data: planText("ACME", "ACME-1", "plan.recorded", "notifications.dispatch.record.ACME.ACME-1.plan.recorded"), list: privates, follow: "notifications.dispatch.record.>", project: "PRIV", forged: ForgedPrivateName},
		{name: "sources checked", subject: planOfPRIV, data: plan, list: privates, opts: []Option{CheckSources()}, project: "PRIV", copies: []string{KindMessage}},
		{name: "large text without an event", subject: planOfPRIV, data: paddedTo(t, public, maxFinishedBody+1, "source", "dispatch", "trace_id", "trace-1"), list: privates, project: "PRIV", forged: ForgedPrivateName},
		{name: "large text", subject: planOfPRIV, data: tooLargePlan(public), list: privates, project: "PRIV", copies: []string{KindTooLarge}},
		{name: "wake", subject: "private.PRIV.notifications.legion.wake", data: envelope("notifications.legion.wake"), list: privates, follow: "notifications.>", project: "PRIV"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			follow := row.follow
			if follow == "" {
				follow = public
			}
			w := newWorld(t, append(row.opts, withList(row.list))...)
			w.entry(entryText{Session: "ses_a", Kind: EntryList, Topics: []string{follow}, Projects: []string{row.project}})
			v := w.apply(w.message(row.subject, row.data))
			if v.Forged != row.forged {
				t.Errorf("private name, %s: refused as %q, want %q", row.name, v.Forged, row.forged)
			}
			if got := kinds(v); !slices.Equal(got, row.copies) || len(v.Behind) != 0 {
				t.Errorf("private name, %s: copies %v and behind %v, want %v and none", row.name, got, v.Behind, row.copies)
			}
			for _, c := range v.Copies {
				if body := bodyOf(t, c); body.OriginSubject != row.subject || body.OriginProject != "PRIV" || body.Publisher != "dispatch" || c.FirstSubject != "" {
					t.Errorf("private name, %s: the copy says %+v and first name %q, want the name in the log, PRIV and Dispatch", row.name, body, c.FirstSubject)
				}
			}
			if got := w.s.Counts(); got != (Counts{}) {
				t.Errorf("private name, %s: counts %+v, want none", row.name, got)
			}
		})
	}
}

func tooLargePlan(topic string) []byte {
	return dispatchText(topic, `{"project":"PRIV","type":"plan.recorded","issue_key":"PRIV-1","actor":{"kind":"user","id":"alice"},"payload":{"text":"`+strings.Repeat("x", 1_100_000)+`"}}`)
}

func TestAnEventOnBothNamesGivesTwoCopiesWithOneEventID(t *testing.T) {
	t.Parallel()
	public := contracts.PublicForm(planOfPRIV)
	w := newWorld(t, withList(privates))
	w.entry(entryText{Session: "ses_a", Kind: EntryList, Topics: []string{public}, Projects: []string{"PRIV"}})
	var ids, events []string
	for _, subject := range []string{public, planOfPRIV} {
		v := w.apply(w.message(subject, planText("PRIV", "PRIV-1", "plan.recorded", public)))
		if len(v.Copies) != 1 {
			t.Fatalf("copies of the event on %s: %+v, want one", subject, v)
		}
		ids = append(ids, v.Copies[0].MessageID)
		events = append(events, readWord(t, bodyOf(t, v.Copies[0]).Body).EventID)
	}
	if ids[0] == ids[1] || events[0] != events[1] {
		t.Errorf("message ids %v and event ids %v, want two message ids and one event id", ids, events)
	}
}

func TestAPrivateEventIsMatchedUnderEachOfItsPublicNames(t *testing.T) {
	t.Parallel()
	const stored = "private.PRIV." + issueOfPRIV
	for _, row := range []struct {
		name, follow string
		matches      bool
	}{
		{"name with the project", issueOfPRIV, true},
		{"name without the project", "notifications.dispatch.issue.PRIV-1.issue.updated", true},
		{"any issue", "notifications.dispatch.issue.*.issue.updated", true},
		{"all of the project", "notifications.dispatch.issue.PRIV.>", true},
		{"private name", stored, false},
		{"all of another project", "notifications.dispatch.issue.ACME.>", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_a", row.follow)
			w.s.addTopics(w.message(stored, nil))
			if got := slices.Contains(w.s.order, "ses_a"); got != row.matches || len(w.s.order) > 1 {
				t.Errorf("a private event reaches the follower of %s %t (%v), want %t, once", row.follow, got, w.s.order, row.matches)
			}
		})
	}
}

func TestAnEventOfTwoPrivateProjectsNeedsTheRightToBoth(t *testing.T) {
	t.Parallel()
	const second = "notifications.dispatch.issue.ELSE.ELSE-1.issue.updated"
	w := newWorld(t, withList(visible.PrivateList{State: visible.ListWhole, Projects: []string{"ELSE", "PRIV"}}))
	for session, projects := range map[string][]string{"ses_first": {"PRIV"}, "ses_second": {"ELSE"}, "ses_both": {"ELSE", "PRIV"}} {
		w.entry(entryText{Session: session, Kind: EntryList, Topics: []string{second}, Projects: projects})
	}
	m := w.message(second, planText("PRIV", "PRIV-1", "plan.recorded", contracts.PublicForm(planOfPRIV)))
	m.First = planOfPRIV
	if v := w.apply(m); !slices.Equal(copied(v), []string{"ses_both"}) || v.Forged != "" {
		t.Errorf("an event of PRIV under an issue of ELSE is copied for %v (%+v), want ses_both alone", copied(v), v)
	}
}

// The filters are what a listener's subscription takes of the private names for each topic.
func TestAPrivateEventIsFollowedByTheTopicsWhoseFiltersTakeIt(t *testing.T) {
	t.Parallel()
	every := []string{"private.*.notifications.dispatch.issue.>", "private.*.notifications.dispatch.project.>", "private.*.notifications.dispatch.document.>", "private.*.notifications.dispatch.record.>"}
	var names []string
	for _, project := range []string{"PRIV", "A1"} {
		for _, kind := range []string{"comment.created", "updated", "check.result.recorded"} {
			for _, of := range []string{"issue." + project + "." + project + "-7.", "record." + project + "." + project + "-7.plan.", "project." + project + ".", "document." + project + ".note."} {
				names = append(names, "private."+project+".notifications.dispatch."+of+kind)
			}
		}
	}
	for _, row := range []struct {
		topic   string
		filters []string
	}{
		{"notifications.>", every},
		{"notifications.dispatch.>", every},
		{"notifications.dispatch.issue.PRIV.>", []string{"private.PRIV.notifications.dispatch.issue.PRIV.>"}},
		{"notifications.dispatch.issue.PRIV-7.>", []string{"private.PRIV.notifications.dispatch.issue.PRIV.PRIV-7.>"}},
		{"notifications.dispatch.issue.*.updated", []string{"private.*.notifications.dispatch.issue.*.*.updated"}},
		{"notifications.dispatch.project.>", []string{"private.*.notifications.dispatch.project.>"}},
		{"notifications.dispatch.project.PRIV.>", []string{"private.PRIV.notifications.dispatch.project.PRIV.>"}},
		{"notifications.dispatch.project.*.>", []string{"private.*.notifications.dispatch.project.*.>"}},
		{"notifications.dispatch.project.PRIV.comment.created", []string{"private.PRIV.notifications.dispatch.project.PRIV.comment.created"}},
		{"notifications.dispatch.project.*.updated", []string{"private.*.notifications.dispatch.project.*.updated"}},
		{"notifications.dispatch.project.PRIV", nil},
		{"notifications.dispatch.project.priv.>", nil},
		{"notifications.dispatch.document.>", []string{"private.*.notifications.dispatch.document.>"}},
		{"notifications.dispatch.document.PRIV.note.>", []string{"private.PRIV.notifications.dispatch.document.PRIV.note.>"}},
		{"notifications.dispatch.document.*.*.comment.created", []string{"private.*.notifications.dispatch.document.*.*.comment.created"}},
		{"notifications.dispatch.document.PRIV.note", nil},
		{"notifications.dispatch.record.PRIV.PRIV-7.>", []string{"private.PRIV.notifications.dispatch.record.PRIV.PRIV-7.>"}},
		{"notifications.dispatch.record.PRIV.*.plan.updated", []string{"private.PRIV.notifications.dispatch.record.PRIV.*.plan.updated"}},
		{"notifications.dispatch.record.PRIV.PRIV-7.updated", nil},
		{"private.PRIV.notifications.dispatch.project.PRIV.>", nil},
		{"notifications.agent.ses_b", nil},
	} {
		t.Run(row.topic, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_a", row.topic)
			for _, name := range names {
				want := slices.ContainsFunc(row.filters, func(filter string) bool { return contracts.FilterCovers(filter, name) })
				w.s.order, w.s.recipients = w.s.order[:0], map[string]recipient{}
				w.s.addTopics(w.message(name, nil))
				if got := len(w.s.order) == 1; got != want {
					t.Errorf("%s is followed %t, want %t as its filters take it", name, got, want)
				}
			}
		})
	}
}

func TestNoFollowReachesAClosedLane(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, subject string
		want          []string
	}{
		{"role", "notifications.role.reviewer", nil},
		{"daemon wake", "notifications.legion.wake", nil},
		{"daemon report", "notifications.legion.acme.reports", nil},
		{"kept for a role", "notifications.envoy.kept.role.reviewer", nil},
		{"kept for a daemon", "notifications.envoy.kept.daemon.acme", nil},
		{"takeover", "notifications.envoy.takeover.reviewer", nil},
		{"exception", "notifications.envoy.exceptions.notifications.agent.ses_x", nil},
		{"resume", "notifications.envoy.resume.ses_x", nil},
		{"rate report", "notifications.envoy.github_rate.acme._", []string{"ses_lane", "ses_wide"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, withList(privates))
			w.entry(entryText{Session: "ses_wide", Kind: EntryList, Topics: []string{"notifications.>"}, Projects: []string{"PRIV"}})
			w.entry(entryText{Session: "ses_lane", Kind: EntryList, Topics: []string{row.subject}, Projects: []string{"PRIV"}})
			m := w.message(row.subject, envelope(row.subject, "source", "legion-daemon"))
			m.HeaderBlock = laneBlock("msg-1")
			v := w.apply(m)
			if got := copied(v); !slices.Equal(got, row.want) && len(got)+len(row.want) != 0 || v.Forged != "" {
				t.Errorf("closed lane %s: copies for %v and refused as %q, want %v", row.subject, got, v.Forged, row.want)
			}
			if got := w.s.Counts(); got != (Counts{}) {
				t.Errorf("closed lane %s: counts %+v, want none", row.subject, got)
			}
			for _, c := range v.Copies {
				if got := bodyOf(t, c).Publisher; got != "legion-daemon" {
					t.Errorf("a rate report's publisher = %q, want legion-daemon", got)
				}
			}
		})
	}
}

func TestTheSourceIsCheckedAgainstTheFirstName(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, first, forged string
	}{
		{"an event that a listener handed over", issueOfACME, ""},
		{"an event that came on the session's own name", agentC, native.ForgedSourceReason},
		{"an event whose first name nobody can tell", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, CheckSources())
			w.list("ses_c")
			m := w.message(agentC, dispatchText(agentC, event("ACME", "issue.updated", `{}`)))
			m.First = row.first
			if v := w.apply(m); v.Forged != row.forged || (row.forged == "") != (len(v.Copies) == 1) {
				t.Errorf("%s: refused as %q with %d copies, want %q", row.name, v.Forged, len(v.Copies), row.forged)
			}
		})
	}
}

func TestRoleAndAgentNamesCompareByWhomTheyName(t *testing.T) {
	t.Parallel()
	const claim = "ACME.legion-acme-acme-1-tester"
	scoped := contracts.AgentSubject("ACME", "ses_a")
	for _, row := range []struct {
		name, subject, topic, forged string
		direct                       bool
	}{
		{"old agent name in the text", scoped, agentA, "", true},
		{"name of another agent in the text", scoped, agentB, "forged_topic", false},
		{"recipient topic on the Dispatch form", dispatchA, scoped, "", true},
		{"another team in the text", "notifications.team.alpha", "notifications.team.beta", "forged_topic", false},
		{"an agent in the text of a team", "notifications.team.alpha", agentB, "forged_topic", false},
		{"old role name in the text", contracts.RoleTopicPrefix + claim, contracts.RoleTopicPrefix + "legion-acme-acme-1-tester", "", false},
		{"role of another project in the text", contracts.RoleTopicPrefix + claim, contracts.RoleTopicPrefix + "OTHER.legion-other-other-1-tester", "forged_topic", false},
		{"another repository in the text", "notifications.github.acme.widgets.push", "notifications.github.acme.gadgets.push", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_a")
			w.list("ses_b", row.topic)
			v := w.apply(w.message(row.subject, envelope(row.topic)))
			if v.Forged != row.forged {
				t.Errorf("%s: refused as %q, want %q", row.name, v.Forged, row.forged)
			}
			want := []string{}
			if row.direct {
				want = append(want, "ses_a")
			}
			if got := copied(v); !slices.Equal(got, want) {
				t.Errorf("%s: copies for %v, want %v", row.name, got, want)
			}
		})
	}
}

func TestAWithheldTextThatCannotBeReadComesWithItsError(t *testing.T) {
	t.Parallel()
	uncuttable := dispatchText(issueOfACME, event("ACME", "issue.updated", `{"x":1,"X":2}`))
	for _, row := range []struct {
		name           string
		list           visible.PrivateList
		subject, first string
		data           []byte
		waits          bool
		err            error
	}{
		{name: "nothing can be cut out of it", list: privates, subject: issueOfACME, first: issueOfACME, data: uncuttable, err: roleframe.ErrAmbiguousKey},
		{name: "nothing can be cut out of it, and the list is unread", subject: issueOfACME, first: issueOfACME, data: uncuttable, waits: true},
		{name: "two projects in one event", list: privates, subject: agentC, first: agentC, data: dispatchText(agentC, twoProjects), err: roleframe.ErrAmbiguousKey},
		{name: "a first name that nobody can tell", list: privates, subject: agentC, data: envelope(agentC)},
		{name: "a project that the rights do not hold", list: privates, subject: issueOfPRIV, first: issueOfPRIV, data: dispatchText(issueOfPRIV, event("PRIV", "issue.updated", `{}`))},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, withList(row.list))
			w.entry(entryText{Session: "ses_c", Kind: EntryList, Topics: []string{row.subject}, Projects: []string{"ACME"}})
			m := w.message(row.subject, row.data)
			m.First = row.first
			v := w.apply(m)
			if row.waits {
				if !slices.Equal(v.Behind, []string{"ses_c"}) || len(v.Dropped)+len(v.Copies) != 0 {
					t.Errorf("verdict %+v, want ses_c behind", v)
				}
				return
			}
			if len(v.Copies)+len(v.Behind) != 0 || len(v.Dropped) != 1 || v.Dropped[0].Session != "ses_c" || v.Dropped[0].Reason != DropWithheld {
				t.Fatalf("verdict %+v, want the message withheld from ses_c", v)
			}
			if got := v.Dropped[0].Err; !errors.Is(got, row.err) {
				t.Errorf("the drop's error is %v, want %v", got, row.err)
			}
		})
	}
}

func TestAMessageThatIsAppliedAgainIsCountedOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t, func(s *State) { s.visible = unknownAnswerOnce{new(bool)} })
	w.list("ses_c")
	m := w.message(agentC, envelope(agentC))
	if _, err := w.s.Apply(m); err == nil {
		t.Fatal("Apply gave no error for an answer that it does not know")
	}
	if got := w.s.Counts(); got != (Counts{}) {
		t.Errorf("counts %+v after an unknown answer, want none before the message is applied again", got)
	}
	w.apply(m)
	if got := w.s.Counts(); got != (Counts{AgentName: 1}) {
		t.Errorf("counts %+v after the message was applied, want it once", got)
	}
}

type unknownAnswerOnce struct{ failed *bool }

func (f unknownAnswerOnce) Judge(Judgement) visible.Verdict {
	if !*f.failed {
		*f.failed = true
		return visible.Verdict{Answer: AnotherSession + 1}
	}
	return visible.Verdict{Answer: Whole}
}

func TestTheSourceCheckGoesByThePublicName(t *testing.T) {
	t.Parallel()
	if got := sourceRefusal("dispatch", "private.PRIV."+issueOfPRIV); got != "" {
		t.Errorf("Dispatch's own event on a private name is refused as %q, want it to pass", got)
	}
	if got := sourceRefusal("github", "private.PRIV."+issueOfPRIV); got != native.ForgedSourceReason {
		t.Errorf("another source on a private name is refused as %q, want %q", got, native.ForgedSourceReason)
	}
}
