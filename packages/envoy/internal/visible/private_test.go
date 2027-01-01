package visible

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
)

const (
	planOfPriv  = "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded"
	planOfMoved = "private.PRIV.notifications.dispatch.record.PRIV.MOVED-7.plan.recorded"
	stepOfPriv  = "private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.step.recorded"
)

func recordEvent(project, issue, kind, payload string) string {
	return `{"project":"` + project + `","type":"` + kind + `","issue_key":"` + issue + `","actor":{"kind":"user","id":"alice"},"payload":` + payload + `}`
}

func recordCopy(t *testing.T, name, payload string) Copy {
	t.Helper()
	project, issue, kind, valid := contracts.DispatchRecordSubjectParts(name)
	if !valid {
		t.Fatalf("%s is no record's subject", name)
	}
	return on(name, envelope(t, contracts.PublicForm(name), "dispatch", recordEvent(project, issue, kind, payload)))
}

func TestAPrivateNameIsJudgedByTheRightsOfItsProject(t *testing.T) {
	t.Parallel()
	const nothing = `{}`
	lists := []struct {
		name string
		list PrivateList
	}{
		{"listed", PrivateList{State: ListWhole, Projects: []string{"PRIV"}}},
		{"another-listed", PrivateList{State: ListWhole, Projects: []string{"ELSE"}}},
		{"none-listed", PrivateList{State: ListWhole}},
		{"no-list-ever-written", PrivateList{State: ListAbsent}},
		{"list-unread", PrivateList{}},
		{"list-partial", PrivateList{State: ListPartial}},
	}
	tooLarge := on(planOfPriv, envelope(t, planOfPriv, "envoy", "a word in its place"))
	tooLarge.TooLarge = true
	for _, copied := range []struct {
		name string
		Copy
	}{
		{"the-subject", recordCopy(t, planOfPriv, nothing)},
		{"the-first-name-alone", from(planOfPriv, on(ownSubject, recordCopy(t, planOfPriv, nothing).Text().Data))},
		{"an-issue-with-another-projects-key", recordCopy(t, planOfMoved, nothing)},
		{"a-text-with-the-private-topic", on(planOfPriv, envelope(t, planOfPriv, "dispatch", recordEvent("PRIV", "PRIV-1", "plan.recorded", nothing)))},
		{"a-text-too-large", tooLarge},
	} {
		for _, list := range lists {
			for _, member := range []struct {
				name string
				Member
			}{{"full", FullMember}, {"limited", LimitedMember}} {
				unread := rightsUnread()
				unread.Projects = []string{"PRIV"}
				held := Whole
				if list.list.State == ListPartial {
					held = NotNow
				}
				for _, rights := range []struct {
					name   string
					reader Reader
					want   Answer
				}{
					{"with-the-project", full("INFRA", "PRIV"), held},
					{"without-it", full("INFRA"), Withheld},
					{"with-the-issues-project", full("MOVED"), Withheld},
					{"with-none", full(), Withheld},
					{"rights-unread", unread, NotNow},
				} {
					t.Run(strings.Join([]string{copied.name, list.name, member.name, rights.name}, "/"), func(t *testing.T) {
						reader := rights.reader
						reader.Member = member.Member
						if got := Judge(reader, list.list, copied.Copy); got.Answer != rights.want || got.Err != nil {
							t.Errorf("the copy: answer %d, error %v, want %d", got.Answer, got.Err, rights.want)
						}
						name, _ := copied.PrivateName()
						if got, err := JudgeRecorded(reader, list.list, RecordedFacts{Private: name}); got != rights.want || err != nil {
							t.Errorf("the recorded facts: answer %d, error %v, want %d", got, err, rights.want)
						}
						named, err := copied.ProjectFacts(reader)
						if err != nil || !slices.Equal(slices.Compact(named), []string{"PRIV"}) {
							t.Errorf("the copy belongs to %v, error %v, want PRIV alone", named, err)
						}
						if text := copied.TextFor(reader); text.Owner != "PRIV" || text.EventErr != nil {
							t.Errorf("the event belongs to %q, error %v, want PRIV", text.Owner, text.EventErr)
						}
					})
				}
			}
		}
	}
}

func TestTheRestOfAPrivateCopyIsJudgedAsInAPublicOne(t *testing.T) {
	t.Parallel()
	listed := PrivateList{State: ListWhole, Projects: []string{"PRIV", "ELSE"}}
	const (
		stepOfAnother = `{"role":"tester","session":"` + other + `"}`
		planOfTwo     = `{"tasks":[{"id":"a","child_issue":"PUB-2"},{"id":"b","child_issue":"ELSE-3"}]}`
	)
	underAnIssueOf := func(project string) Copy {
		subject := contracts.DispatchIssueTopicPrefix + project + "." + project + "-1.issue.updated"
		return from(planOfPriv, on(subject, recordCopy(t, planOfPriv, `{}`).Text().Data))
	}
	for _, row := range []struct {
		name   string
		reader Reader
		list   PrivateList
		copied Copy
		want   Answer
		keeps  []string
		lacks  []string
	}{
		{"full-another-session-list-unread", full("PRIV"), PrivateList{}, recordCopy(t, stepOfPriv, stepOfAnother), NotNow, nil, nil},
		{"full-another-session", full("PRIV"), listed, recordCopy(t, stepOfPriv, stepOfAnother), Cut, []string{"tester"}, []string{other}},
		{"limited-another-session-list-unread", limited("PRIV"), PrivateList{}, recordCopy(t, stepOfPriv, stepOfAnother), Cut, []string{"tester"}, []string{other}},
		{"full-a-further-project-list-unread", full("PRIV"), PrivateList{}, recordCopy(t, planOfPriv, planOfTwo), NotNow, nil, nil},
		{"full-a-further-project", full("PRIV"), listed, recordCopy(t, planOfPriv, planOfTwo), Cut, []string{"PUB-2"}, []string{"ELSE-3"}},
		{"limited-a-further-project", limited("PRIV"), listed, recordCopy(t, planOfPriv, planOfTwo), Cut, nil, []string{"PUB-2", "ELSE-3"}},
		{"full-of-a-second-public-project", full("PRIV"), listed, underAnIssueOf("PUB"), Whole, []string{"PRIV-1"}, nil},
		{"limited-of-a-second-public-project", limited("PRIV"), listed, underAnIssueOf("PUB"), Withheld, nil, nil},
		{"full-of-a-second-private-project", full("PRIV"), listed, underAnIssueOf("ELSE"), Withheld, nil, nil},
		{"full-with-the-second-project-alone", full("ELSE"), listed, underAnIssueOf("ELSE"), Withheld, nil, nil},
		{"full-with-both", full("ELSE", "PRIV"), listed, underAnIssueOf("ELSE"), Whole, []string{"PRIV-1"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			requireShown(t, Judge(row.reader, row.list, row.copied), row.want, nil, row.keeps, row.lacks)
		})
	}
}

func TestACopyThatDoesNotFitItsPrivateNameIsWithheldFromEveryone(t *testing.T) {
	t.Parallel()
	public := contracts.PublicForm(planOfPriv)
	event := recordEvent("PRIV", "PRIV-1", "plan.recorded", `{}`)
	fits := envelope(t, public, "dispatch", event)
	with := func(member string) []byte { return append([]byte("{"+member+","), fits[1:]...) }
	word := on("private.PRIV.notifications.dispatch.server.started", envelope(t, public, "envoy", "a word in its place"))
	word.TooLarge = true
	for _, row := range []struct {
		name   string
		copied Copy
		want   error
	}{
		{"the-topic-of-another-issue", on(planOfPriv, envelope(t, "notifications.dispatch.record.PRIV.PRIV-2.plan.recorded", "dispatch", event)), frameprojects.ErrDispatchProjectUnread},
		{"another-private-topic", on(planOfPriv, envelope(t, stepOfPriv, "dispatch", event)), frameprojects.ErrDispatchProjectUnread},
		{"another-source", on(planOfPriv, envelope(t, public, "agent", event)), frameprojects.ErrDispatchProjectUnread},
		{"a-role-mark", on(planOfPriv, with(`"role":"PRIV.planner"`)), frameprojects.ErrDispatchProjectUnread},
		{"two-topics", on(planOfPriv, with(`"topic":"`+public+`"`)), roleframe.ErrAmbiguousKey},
		{"two-sources", on(planOfPriv, with(`"source":"dispatch"`)), roleframe.ErrAmbiguousKey},
		{"two-roles", on(planOfPriv, with(`"role":"PRIV.planner","role":"PRIV.reviewer"`)), roleframe.ErrAmbiguousKey},
		{"another-project", on(planOfPriv, envelope(t, public, "dispatch", recordEvent("INFRA", "PRIV-1", "plan.recorded", `{}`))), frameprojects.ErrDispatchProjectUnread},
		{"another-issue", on(planOfPriv, envelope(t, public, "dispatch", recordEvent("PRIV", "PRIV-2", "plan.recorded", `{}`))), frameprojects.ErrDispatchProjectUnread},
		{"another-type", on(planOfPriv, envelope(t, public, "dispatch", recordEvent("PRIV", "PRIV-1", "step.recorded", `{}`))), frameprojects.ErrDispatchProjectUnread},
		{"two-projects-in-the-event", on(planOfPriv, envelope(t, public, "dispatch", `{"project":"PRIV",`+event[1:])), roleframe.ErrAmbiguousKey},
		{"an-event-for-one-session", on(planOfPriv, envelope(t, public, "dispatch", `{"event":`+event+`,"delivery":{"attempt":1,"mode":"steer"}}`)), frameprojects.ErrDispatchProjectUnread},
		{"no-event", on(planOfPriv, envelope(t, public, "dispatch", "a text")), frameprojects.ErrDispatchProjectUnread},
		{"a-persons-direct-message", on(planOfPriv, directMessage(t, reads)), frameprojects.ErrDispatchProjectUnread},
		{"a-copy-of-a-persons-direct-message", from(planOfPriv, on(ownSubject, directMessage(t, reads))), frameprojects.ErrDispatchProjectUnread},
		{"the-first-name-alone", from(planOfPriv, on(ownSubject, envelope(t, public, "agent", event))), frameprojects.ErrDispatchProjectUnread},
		{"a-name-of-another-family", on("private.PRIV.notifications.dispatch.server.started", fits), ErrPrivateName},
		{"a-name-of-another-project", on("private.INFRA."+public, fits), ErrPrivateName},
		{"a-name-of-no-event", on("private.PRIV", fits), ErrPrivateName},
		{"a-word-under-a-name-of-another-family", word, ErrPrivateName},
	} {
		t.Run(row.name, func(t *testing.T) {
			name, _ := row.copied.PrivateName()
			if name == nil || name.Project != "" || !errors.Is(name.Err, row.want) {
				t.Fatalf("the private name says %+v, want the error %v", name, row.want)
			}
			closed, stranger := row.copied, full("INFRA")
			closed.TopicClosed = true
			for _, reader := range []Reader{full("INFRA", "PRIV"), limited("INFRA", "PRIV"), stranger, rightsUnread(), successor("PRIV")} {
				for _, list := range []PrivateList{{State: ListWhole, Projects: []string{"PRIV"}}, {State: ListWhole}, {}, {State: ListPartial}} {
					for _, copied := range []Copy{row.copied, closed} {
						requireShown(t, Judge(reader, list, copied), Withheld, row.want, nil, nil)
					}
					if got, err := JudgeRecorded(reader, list, RecordedFacts{Private: name}); got != Withheld || !errors.Is(err, row.want) {
						t.Errorf("the recorded facts: answer %d, error %v, want %d, %v", got, err, Withheld, row.want)
					}
				}
				if named, err := row.copied.ProjectFacts(reader); err == nil {
					t.Errorf("the copy belongs to %v and its name fits, want an error", named)
				}
				if text := row.copied.TextFor(reader); !errors.Is(text.EventErr, row.want) {
					t.Errorf("the text has the error %v, want %v", text.EventErr, row.want)
				}
			}
		})
	}
}

func TestARecordOfAPrivateCopyKeepsWhoseItIs(t *testing.T) {
	t.Parallel()
	listed := PrivateList{State: ListWhole, Projects: []string{"PRIV", "ELSE"}}
	ofPriv, ofNobody := &PrivateName{Project: "PRIV"}, &PrivateName{}
	ofEmptyName := full("")
	for _, row := range []struct {
		name   string
		reader Reader
		list   PrivateList
		facts  RecordedFacts
		want   Answer
	}{
		{"no-project-with-rights", full("PRIV"), listed, RecordedFacts{Private: ofNobody}, Withheld},
		{"no-project-nothing-private", full("PRIV"), PrivateList{State: ListWhole}, RecordedFacts{Private: ofNobody}, Withheld},
		{"no-project-rights-unread", rightsUnread(), listed, RecordedFacts{Private: ofNobody}, NotNow},
		{"no-project-rights-that-name-none", ofEmptyName, listed, RecordedFacts{Private: ofNobody}, Withheld},
		{"a-second-public-project", full("PRIV"), listed, RecordedFacts{Private: ofPriv, Projects: []string{"PUB"}}, Whole},
		{"limited-a-second-public-project", limited("PRIV"), listed, RecordedFacts{Private: ofPriv, Projects: []string{"PUB"}}, Withheld},
		{"a-second-private-project", full("PRIV"), listed, RecordedFacts{Private: ofPriv, Projects: []string{"ELSE"}}, Withheld},
		{"the-second-project-alone", full("ELSE"), PrivateList{State: ListWhole}, RecordedFacts{Private: ofPriv, Projects: []string{"ELSE"}}, Withheld},
		{"a-session-that-it-names", full("PRIV"), PrivateList{}, RecordedFacts{Private: ofPriv, Unplaced: true}, NotNow},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, err := JudgeRecorded(row.reader, row.list, row.facts); got != row.want || err != nil {
				t.Errorf("answer %d, error %v, want %d", got, err, row.want)
			}
		})
	}
}

func TestAPublicNameHasNoPrivateOne(t *testing.T) {
	t.Parallel()
	for _, copied := range []Copy{
		recordCopy(t, contracts.PublicForm(planOfPriv), `{}`),
		from(contracts.PublicForm(planOfPriv), on(ownSubject, recordCopy(t, planOfPriv, `{}`).Text().Data)),
		on(ownSubject, envelope(t, planOfPriv, "agent", "a text")),
	} {
		name, text := copied.PrivateName()
		if name != nil || HasPrivateName(copied.frame.Subject(), copied.origin) || !reflect.DeepEqual(text, copied.Text()) {
			t.Errorf("%s, first %s: the private name says %+v", copied.frame.Subject(), copied.origin, name)
		}
	}
	if owner, valid := PrivateEventOwnerOf(planOfMoved); !valid || owner != (PrivateEventOwner{Project: "PRIV", Issue: "MOVED-7", Kind: "plan.recorded"}) {
		t.Errorf("%s says %+v, %t", planOfMoved, owner, valid)
	}
}
