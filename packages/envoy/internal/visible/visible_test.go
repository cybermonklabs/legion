package visible

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	reads    = "ses_c"
	replaced = "ses_a"
	other    = "ses_x"

	ownSubject  = contracts.AgentTopicPrefix + reads
	roleLane    = contracts.RoleTopicPrefix + "lead-reviewer"
	githubLane  = contracts.GithubTopicPrefix + "acme.widgets.pr.7.opened"
	mergeState  = native.GithubMergeStatePrefix + reads + ".acme.widgets.7"
	slackLane   = "notifications.slack.t1.c1.message"
	teamLane    = "notifications.team.standup"
	meetingLane = contracts.GhostWisprTopicPrefix + "m1.ready"
)

func on(subject string, data []byte) Copy {
	frame, _ := copyrules.ReadStoredFrame(subject, data)
	copied := CopyOf(frame, subject)
	copied.ProjectsKnown = true
	return copied
}

func from(origin string, copied Copy) Copy {
	copied.origin = origin
	return copied
}

func originUnknown(copied Copy) Copy {
	copied.OriginUnknown = true
	return copied
}

func of(copied Copy, projects ...string) Copy {
	copied.Projects = projects
	return copied
}

func projectsNotKnown(copied Copy) Copy {
	copied.ProjectsKnown = false
	return copied
}

func encoded(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func envelope(t *testing.T, topic, source, payload string) []byte {
	t.Helper()
	return []byte(encoded(t, map[string]string{"topic": topic, "source": source, "payload": payload}))
}

func issueEvent(project, kind, payload string) string {
	return `{"type":"` + kind + `","issue_key":"` + project + `-1","actor":{"kind":"user","id":"alice"},"payload":` + payload + `}`
}

func issueCopy(t *testing.T, project, kind, payload string) Copy {
	t.Helper()
	subject := contracts.DispatchIssueSubject(project, project+"-1", kind)
	return on(subject, envelope(t, subject, "dispatch", issueEvent(project, kind, payload)))
}

func plain(t *testing.T, subject, source string) Copy {
	t.Helper()
	return on(subject, envelope(t, subject, source, "a text"))
}

type dispatchFile struct {
	Frames map[string]string         `json:"frames"`
	Fields map[string]map[string]any `json:"fields"`
}

var readDispatchFile = sync.OnceValues(func() (file dispatchFile, err error) {
	data, err := os.ReadFile("../../cmd/listener/testdata/dispatch-frames.json")
	if err == nil {
		err = json.Unmarshal(data, &file)
	}
	return file, err
})

func dispatchWrites(t *testing.T) dispatchFile {
	t.Helper()
	file, err := readDispatchFile()
	if err != nil {
		t.Fatal(err)
	}
	return file
}

const (
	answeringMessage = "a reply in the session's own conversation to a long message"
	textLeftOut      = ", its text left out"
)

func dispatchPayload(t *testing.T, name, to string) string {
	t.Helper()
	frame, there := dispatchWrites(t).Frames[name]
	if !there {
		t.Fatalf("Dispatch's file holds no frame %q", name)
	}
	return strings.ReplaceAll(payloadOf(t, []byte(frame)), "ses_v", to)
}

func dispatchSend(t *testing.T, name, to string) []byte {
	t.Helper()
	return envelope(t, contracts.LegacyAgentSubject(to), "dispatch", dispatchPayload(t, name, to))
}

func directMessage(t *testing.T, to string) []byte {
	t.Helper()
	return dispatchSend(t, answeringMessage, to)
}

func directMessageEvent(t *testing.T, to string) string {
	t.Helper()
	var sent struct {
		Event json.RawMessage `json:"event"`
	}
	if err := json.Unmarshal([]byte(dispatchPayload(t, answeringMessage, to)), &sent); err != nil {
		t.Fatal(err)
	}
	return string(sent.Event)
}

func directDelivery(t *testing.T, to string, event any) []byte {
	t.Helper()
	return envelope(t, contracts.LegacyAgentSubject(to), "dispatch", encoded(t, map[string]any{
		"event": event, "delivery": map[string]any{"attempt": 1, "mode": "steer"},
	}))
}

func onDispatchForm(t *testing.T, project, session, payload string) Copy {
	t.Helper()
	subject, topic, err := contracts.DispatchSessionCopyNames(project, session)
	if err != nil {
		t.Fatal(err)
	}
	return on(subject, envelope(t, topic, "dispatch", payload))
}

func payloadOf(t *testing.T, data []byte) string {
	t.Helper()
	payload, _, err := roleframe.Field(data, "payload")
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

func directPost(t *testing.T, to string, more map[string]any) []byte {
	t.Helper()
	var sent map[string]map[string]any
	if err := json.Unmarshal([]byte(dispatchPayload(t, "a direct post: the post that starts the session's conversation", to)), &sent); err != nil {
		t.Fatal(err)
	}
	maps.Copy(sent["event"]["payload"].(map[string]any), more)
	return envelope(t, contracts.LegacyAgentSubject(to), "dispatch", encoded(t, sent))
}

func full(projects ...string) Reader {
	return Reader{Session: reads, Projects: projects, RightsKnown: true, Member: FullMember, ScopeOpensMail: true}
}

func limited(projects ...string) Reader {
	reader := full(projects...)
	reader.Member = LimitedMember
	return reader
}

func rightsUnread() Reader {
	return Reader{Session: reads, Member: FullMember, ScopeOpensMail: true}
}

func awaiting(project string, reader Reader) Reader {
	reader.AwaitingCheck = []string{project}
	return reader
}

func successor(projects ...string) Reader {
	reader := full(projects...)
	reader.Addressed, reader.Replaced = []string{replaced}, []string{replaced}
	return reader
}

func TestJudge(t *testing.T) {
	t.Parallel()
	const nothing, mentions = `{}`, `{"blocked_by":["PRIV-2","PUB-3"]}`
	listed := PrivateList{State: ListWhole, Projects: []string{"PRIV"}}
	allPublic := PrivateList{State: ListWhole}
	partial := PrivateList{State: ListPartial}
	unlisted := PrivateList{}
	absent := PrivateList{State: ListAbsent, Projects: []string{"PRIV"}}
	forged := Refusal(copyrules.ForgedTopic)

	infra := issueCopy(t, "INFRA", "issue.updated", nothing)
	pub := issueCopy(t, "PUB", "issue.updated", nothing)
	priv := issueCopy(t, "PRIV", "issue.updated", nothing)
	mentioning := issueCopy(t, "PUB", "issue.updated", mentions)
	ownMentioning := func(blockers string) Copy {
		return issueCopy(t, "INFRA", "issue.updated", `{"blocked_by":[`+blockers+`]}`)
	}
	quoting := issueCopy(t, "INFRA", "comment.created",
		`{"id":"c1","author":{"kind":"user","id":"alice"},"body":"a plain reply","reply_block":{"node":"comment/1#b2","block_id":"b2","text":"a quoted secret"}}`)
	child := issueCopy(t, "PUB", "child.status", `{"child_key":"PRIV-2","from":"todo","to":"done"}`)
	twoTopics := on(ownSubject, []byte(`{"topic":"`+ownSubject+`","topic":"`+slackLane+`","source":"slack","payload":"a text"}`))
	ambiguous := on(infra.frame.Subject(), []byte(`{"topic":"`+infra.frame.Subject()+`","Topic":"`+priv.frame.Subject()+`"}`))
	doubled := func(copied Copy) Copy {
		return on(copied.frame.Subject(), append(bytes.TrimSuffix(bytes.Clone(copied.text.Data), []byte("}")), `,"x":1,"X":2}`...))
	}
	uncuttable := doubled(mentioning)
	unreadable := issueCopy(t, "INFRA", "issue.updated", `{"x":1,"X":2}`)
	sent := plain(t, ownSubject, "agent")
	github, slack, team := plain(t, githubLane, "github"), plain(t, slackLane, "slack"), plain(t, teamLane, "program")
	meeting := plain(t, meetingLane, "ghostwispr")
	about := func(topic string) Copy { return on(ownSubject, envelope(t, topic, "program", "a text")) }
	ofTeam := func(project, payload string) Copy {
		return on(teamLane, envelope(t, teamLane, "dispatch", issueEvent(project, "issue.updated", payload)))
	}
	merged := plain(t, mergeState, "github")
	started := on(contracts.DispatchServerStartedSubject, envelope(t, contracts.DispatchServerStartedSubject, "dispatch", `{"commit":"abc123","started_at":"2026-12-21T00:00:00Z"}`))
	instruction := func(session string) Copy {
		subject, err := native.AgentInputSubject("infra", session, native.AgentInputInstruction)
		if err != nil {
			t.Fatal(err)
		}
		return plain(t, subject, "legion")
	}
	formed := func(project, session string) Copy {
		return onDispatchForm(t, project, session, issueEvent(project, "issue.updated", nothing))
	}
	formedMessage := func(session string) Copy {
		return onDispatchForm(t, contracts.NoProject, session, payloadOf(t, directMessage(t, session)))
	}
	closed := pub
	closed.TopicClosed = true
	tooLarge := func(project string) Copy { return of(plain(t, ownSubject, "envoy"), project) }
	scopeWithoutMail := full("INFRA")
	scopeWithoutMail.ScopeOpensMail = false
	limitedSuccessor := limited("INFRA")
	limitedSuccessor.Addressed = []string{replaced}
	handedOn := from(contracts.LegacyAgentSubject(other), on(contracts.LegacyAgentSubject(replaced), directMessage(t, other)))
	limitedRightsUnread := limited("INFRA")
	limitedRightsUnread.RightsKnown = false

	for _, row := range []struct {
		name   string
		reader Reader
		list   PrivateList
		copied Copy
		want   Answer
		err    error
		keeps  string
		lacks  string
	}{
		{name: "own-project", reader: full("INFRA"), list: listed, copied: infra, want: Whole},
		{name: "public-project", reader: full("INFRA"), list: listed, copied: pub, want: Whole},
		{name: "private-project", reader: full("INFRA"), list: listed, copied: priv, want: Withheld},
		{name: "private-project-in-the-rights", reader: full("INFRA", "PRIV"), list: listed, copied: priv, want: Whole},
		{name: "private-event-on-a-lane-of-no-project", reader: full("INFRA"), list: listed,
			copied: on(roleLane, envelope(t, roleLane, "dispatch", issueEvent("PRIV", "issue.updated", nothing))), want: Withheld},
		{name: "event-of-a-private-child", reader: full("INFRA"), list: listed, copied: child, want: Withheld},
		{name: "agent-message", reader: full("INFRA"), list: unlisted, copied: sent, want: Whole},
		{name: "own-subject-under-a-private-project", reader: full("INFRA"), list: listed,
			copied: plain(t, contracts.AgentSubject("PRIV", reads), "agent"), want: Whole},
		{name: "direct-message", reader: full("INFRA"), list: listed, copied: on(ownSubject, directMessage(t, reads)), want: Whole},
		{name: "direct-message-list-unread", reader: full("INFRA"), list: unlisted, copied: on(ownSubject, directMessage(t, reads)), want: Whole},
		{name: "direct-message-for-a-reader-of-no-session", reader: Reader{RightsKnown: true, Member: FullMember, ScopeOpensMail: true}, list: listed,
			copied: on(ownSubject, directMessage(t, reads)), want: Withheld, err: frameprojects.ErrDispatchProjectUnread},
		{name: "direct-post", reader: full("INFRA"), list: listed, copied: on(ownSubject, directPost(t, reads, nil)), want: Whole},
		{name: "direct-post-with-the-command-that-answers-it", reader: full("INFRA"), list: listed,
			copied: on(ownSubject, directPost(t, reads, map[string]any{"reply_with": map[string]any{"command": "dispatch message"}})), want: Whole},
		{name: "direct-message-with-its-text-left-out", reader: full("INFRA"), list: listed,
			copied: on(ownSubject, dispatchSend(t, "the small copy of a reply to a long message, which keeps its text", reads)), want: Whole},
		{name: "direct-post-with-its-text-left-out", reader: full("INFRA"), list: listed,
			copied: on(ownSubject, dispatchSend(t, "a direct post: a reply that quotes a long block"+textLeftOut, reads)), want: Whole},
		{name: "direct-post-with-a-part-of-its-own-left-out", reader: full("INFRA"), list: listed,
			copied: on(ownSubject, dispatchSend(t, "a direct post: a suggestion of a long text"+textLeftOut, reads)), want: Whole},
		{name: "direct-message-to-another-session", reader: full("INFRA"), list: listed,
			copied: on(ownSubject, directMessage(t, other)), want: Withheld, err: frameprojects.ErrDispatchProjectUnread},
		{name: "direct-message-to-another-session-list-unread", reader: full("INFRA"), list: unlisted,
			copied: on(ownSubject, directMessage(t, other)), want: NotNow},
		{name: "direct-message-on-another-sessions-subject", reader: full("INFRA"), list: listed,
			copied: on(contracts.LegacyAgentSubject(other), directMessage(t, reads)), want: Withheld, err: frameprojects.ErrDispatchProjectUnread},
		{name: "dispatch-form-of-an-own-project-list-unread", reader: full("INFRA"), list: unlisted, copied: formed("INFRA", reads), want: Whole},
		{name: "dispatch-form-of-a-public-project", reader: full("INFRA"), list: listed, copied: formed("PUB", reads), want: Whole},
		{name: "dispatch-form-of-a-public-project-list-unread", reader: full("INFRA"), list: unlisted, copied: formed("PUB", reads), want: NotNow},
		{name: "dispatch-form-of-a-private-project", reader: full("INFRA"), list: listed, copied: formed("PRIV", reads), want: Withheld},
		{name: "dispatch-form-of-a-private-project-in-the-rights", reader: full("INFRA", "PRIV"), list: listed, copied: formed("PRIV", reads), want: Whole},
		{name: "dispatch-form-of-a-private-project-for-another-session", reader: full("INFRA"), list: listed, copied: formed("PRIV", other), want: Withheld},
		{name: "dispatch-form-of-a-private-project-handed-on", reader: full("INFRA"), list: listed,
			copied: from(formed("PRIV", replaced).frame.Subject(), sent), want: Withheld},
		{name: "dispatch-form-that-mentions-a-private-project", reader: full("INFRA"), list: listed,
			copied: onDispatchForm(t, "PUB", reads, issueEvent("PUB", "issue.updated", mentions)), want: Cut, keeps: "PUB-3", lacks: "PRIV-2"},
		{name: "direct-message-on-the-dispatch-form", reader: full("INFRA"), list: listed, copied: formedMessage(reads), want: Whole},
		{name: "direct-message-on-another-sessions-dispatch-form", reader: full("INFRA"), list: listed,
			copied: formedMessage(other), want: Withheld, err: frameprojects.ErrDispatchProjectUnread},
		{name: "direct-message-on-the-dispatch-form-handed-on", reader: full("INFRA"), list: listed,
			copied: from(formedMessage(replaced).frame.Subject(), on(ownSubject, formedMessage(replaced).text.Data)), want: Whole},
		{name: "origin-of-a-private-project", reader: full("INFRA"), list: listed,
			copied: from(native.NoticePrefix+"PRIV."+replaced, plain(t, ownSubject, "envoy")), want: Withheld},
		{name: "github-event", reader: full("INFRA"), list: unlisted, copied: github, want: Whole},
		{name: "merge-state", reader: full("INFRA"), list: unlisted, copied: merged, want: Whole},
		{name: "announcement", reader: full("INFRA"), list: unlisted, copied: started, want: Whole},

		{name: "mention-of-a-private-project", reader: full("INFRA"), list: listed, copied: mentioning, want: Cut, keeps: "PUB-3", lacks: "PRIV-2"},
		{name: "mention-in-the-rights", reader: full("INFRA", "PRIV"), list: listed, copied: mentioning, want: Whole},
		{name: "mention-no-project-private", reader: full("INFRA"), list: allPublic, copied: mentioning, want: Whole},
		{name: "mention-of-an-own-project-list-unread", reader: full("INFRA"), list: unlisted, copied: ownMentioning(`"INFRA-2"`), want: Whole},
		{name: "mention-list-unread", reader: full("INFRA"), list: unlisted, copied: ownMentioning(`"PUB-3"`), want: NotNow},
		{name: "mention-rights-unread", reader: rightsUnread(), list: listed, copied: mentioning, want: NotNow},
		{name: "mention-that-cannot-be-cut", reader: full("INFRA"), list: listed, copied: uncuttable, want: Withheld, err: roleframe.ErrAmbiguousKey},
		{name: "mention-that-cannot-be-cut-list-unread", reader: full("PUB"), list: unlisted, copied: uncuttable, want: NotNow, err: roleframe.ErrAmbiguousKey},
		{name: "mention-that-cannot-be-cut-rights-unread", reader: rightsUnread(), list: listed, copied: uncuttable, want: NotNow, err: roleframe.ErrAmbiguousKey},
		{name: "mention-that-cannot-be-cut-of-no-private-project", reader: full("PUB"),
			list: PrivateList{State: ListWhole, Projects: []string{"OTHER"}}, copied: uncuttable, want: Whole},
		{name: "mention-that-cannot-be-cut-limited", reader: limited("PUB"), list: unlisted, copied: uncuttable, want: Withheld, err: roleframe.ErrAmbiguousKey},
		{name: "event-that-cannot-be-read-list-unread", reader: full("INFRA"), list: unlisted, copied: unreadable, want: NotNow, err: roleframe.ErrAmbiguousKey},
		{name: "event-that-cannot-be-read-no-project-private", reader: full("INFRA"), list: allPublic, copied: unreadable, want: Whole},
		{name: "quote-of-an-unnamed-project", reader: full("INFRA"), list: listed, copied: quoting, want: Cut, keeps: "a plain reply", lacks: "a quoted secret"},
		{name: "quote-of-an-unnamed-project-all-in-the-rights", reader: full("INFRA", "PRIV"), list: listed, copied: quoting, want: Whole},
		{name: "quote-of-an-unnamed-project-list-unread", reader: full("INFRA"), list: unlisted, copied: quoting, want: NotNow},
		{name: "quote-that-cannot-be-cut-rights-unread", reader: rightsUnread(), list: PrivateList{State: ListWhole, Projects: []string{"OTHER"}},
			copied: doubled(quoting), want: NotNow, err: roleframe.ErrAmbiguousKey},
		{name: "quote-of-an-unnamed-project-limited", reader: limited("INFRA"), list: unlisted, copied: quoting, want: Cut, keeps: "a plain reply", lacks: "a quoted secret"},
		{name: "mention-list-absent", reader: full("INFRA"), list: absent, copied: mentioning, want: Whole},
		{name: "event-that-cannot-be-read-list-absent", reader: full("INFRA"), list: absent, copied: unreadable, want: Whole},
		{name: "quote-of-an-unnamed-project-list-absent", reader: full("INFRA"), list: absent, copied: quoting, want: Whole},

		{name: "own-project-list-unread", reader: full("INFRA"), list: unlisted, copied: infra, want: Whole},
		{name: "public-project-list-unread", reader: full("INFRA"), list: unlisted, copied: pub, want: NotNow},
		{name: "own-project-list-partial", reader: full("INFRA"), list: partial, copied: infra, want: NotNow},
		{name: "agent-message-list-partial", reader: full("INFRA"), list: partial, copied: sent, want: Whole},
		{name: "github-event-list-partial", reader: full("INFRA"), list: partial, copied: github, want: Whole},
		{name: "private-project-list-absent", reader: full("INFRA"), list: absent, copied: priv, want: Whole},
		{name: "github-event-list-absent", reader: full("INFRA"), list: absent, copied: github, want: Whole},
		{name: "ambiguous-text-list-absent", reader: full("INFRA"), list: absent, copied: ambiguous, want: NotNow},
		{name: "ambiguous-text-no-project-private", reader: full("INFRA"), list: allPublic, copied: ambiguous, want: Whole},
		{name: "private-project-rights-unread", reader: rightsUnread(), list: listed, copied: priv, want: NotNow},
		{name: "public-project-rights-unread", reader: rightsUnread(), list: listed, copied: pub, want: Whole},
		{name: "ambiguous-text", reader: full("INFRA"), list: listed, copied: ambiguous, want: Withheld, err: roleframe.ErrAmbiguousKey},
		{name: "ambiguous-text-all-in-the-rights", reader: full("INFRA", "PRIV"), list: listed, copied: ambiguous, want: Whole},
		{name: "ambiguous-text-list-unread", reader: full("INFRA"), list: unlisted, copied: ambiguous, want: NotNow},
		{name: "ambiguous-text-rights-unread", reader: rightsUnread(), list: listed, copied: ambiguous, want: NotNow},

		{name: "awaiting-project", reader: awaiting("PRIV", full("INFRA")), list: listed, copied: priv, want: NotNow},
		{name: "awaiting-project-limited", reader: awaiting("PRIV", limited("INFRA")), list: listed, copied: priv, want: NotNow},
		{name: "awaiting-project-list-unread", reader: awaiting("PRIV", full("INFRA")), list: unlisted, copied: priv, want: NotNow},
		{name: "awaiting-project-list-absent", reader: awaiting("PRIV", full("INFRA")), list: absent, copied: priv, want: NotNow},
		{name: "own-project-while-another-awaits", reader: awaiting("PRIV", full("INFRA")), list: listed, copied: infra, want: Whole},
		{name: "public-project-while-another-awaits", reader: awaiting("PRIV", full("INFRA")), list: listed, copied: pub, want: Whole},
		{name: "another-private-project-while-one-awaits", reader: awaiting("PRIV", full("INFRA")),
			list: PrivateList{State: ListWhole, Projects: []string{"PRIV", "SEAL"}}, copied: issueCopy(t, "SEAL", "issue.updated", nothing), want: Withheld},
		{name: "agent-message-while-a-project-awaits", reader: awaiting("PRIV", full("INFRA")), list: listed, copied: sent, want: Whole},
		{name: "mention-of-an-awaiting-project", reader: awaiting("PRIV", full("INFRA")), list: listed, copied: mentioning, want: NotNow},
		{name: "mention-of-a-public-project-while-another-awaits", reader: awaiting("PRIV", full("INFRA")), list: listed, copied: ownMentioning(`"PUB-3"`), want: Whole},
		{name: "quote-of-an-unnamed-project-while-one-awaits", reader: awaiting("PRIV", full("INFRA")), list: listed, copied: quoting, want: NotNow},
		{name: "ambiguous-text-while-a-project-awaits", reader: awaiting("PRIV", full("INFRA")), list: listed, copied: ambiguous, want: NotNow},
		{name: "channel-of-an-awaiting-project", reader: awaiting("PRIV", full("INFRA")), list: listed, copied: of(slack, "PRIV"), want: NotNow},
		{name: "channel-of-an-awaiting-project-limited", reader: awaiting("PRIV", limited("INFRA")), list: listed, copied: of(slack, "PRIV"), want: NotNow},

		{name: "channel-of-no-private-project", reader: full("INFRA"), list: listed, copied: slack, want: Whole},
		{name: "channel-of-a-private-project", reader: full("INFRA"), list: listed, copied: of(slack, "PRIV"), want: Withheld},
		{name: "channel-in-the-rights", reader: full("INFRA", "PRIV"), list: listed, copied: of(slack, "PRIV"), want: Whole},
		{name: "channel-not-known", reader: full("INFRA"), list: listed, copied: projectsNotKnown(slack), want: NotNow},
		{name: "channel-not-known-no-project-private", reader: full("INFRA"), list: allPublic, copied: projectsNotKnown(slack), want: Whole},
		{name: "projects-not-stated", reader: full("INFRA"), list: listed,
			copied: CopyOf(sent.frame, ownSubject), want: NotNow},
		{name: "projects-not-stated-no-project-private", reader: full("INFRA"), list: allPublic,
			copied: CopyOf(sent.frame, ownSubject), want: Whole},
		{name: "slack-source-on-own-subject", reader: full("INFRA"), list: listed, copied: plain(t, ownSubject, "slack"), want: Whole},
		{name: "slack-origin-on-own-subject", reader: full("INFRA"), list: listed, copied: from(slackLane, sent), want: Whole},
		{name: "team-topic-on-own-subject", reader: full("INFRA"), list: listed, copied: about(teamLane), want: Whole},
		{name: "channel-list-unread", reader: full("INFRA"), list: unlisted, copied: slack, want: NotNow},
		{name: "channel-list-partial", reader: full("INFRA"), list: partial, copied: slack, want: NotNow},
		{name: "channel-list-absent", reader: full("INFRA"), list: absent, copied: slack, want: NotNow},
		{name: "channel-list-unread-no-token", reader: withoutToken(), list: unlisted, copied: slack, want: NotNow},
		{name: "channel-list-absent-no-token", reader: withoutToken(), list: absent, copied: slack, want: NotNow},
		{name: "channel-in-the-rights-list-absent", reader: full("INFRA"), list: absent, copied: of(slack, "INFRA"), want: NotNow},
		{name: "slack-origin-on-own-subject-list-absent", reader: full("INFRA"), list: absent, copied: from(slackLane, sent), want: NotNow},
		{name: "slack-topic-on-own-subject", reader: full("INFRA"), list: listed, copied: about(slackLane), want: Whole},
		{name: "slack-topic-on-own-subject-list-absent", reader: full("INFRA"), list: absent, copied: about(slackLane), want: NotNow},
		{name: "slack-source-on-own-subject-list-absent", reader: full("INFRA"), list: absent, copied: plain(t, ownSubject, "slack"), want: Whole},
		{name: "two-topics-on-own-subject", reader: full("INFRA"), list: allPublic, copied: twoTopics, want: Whole},
		{name: "two-topics-on-own-subject-list-absent", reader: full("INFRA"), list: absent, copied: twoTopics, want: NotNow},
		{name: "team-topic-list-absent", reader: full("INFRA"), list: absent, copied: team, want: Whole},
		{name: "meeting-list-absent", reader: full("INFRA"), list: absent, copied: meeting, want: Whole},

		{name: "limited-own-project", reader: limited("INFRA"), list: listed, copied: infra, want: Whole},
		{name: "limited-public-project", reader: limited("INFRA"), list: listed, copied: pub, want: Withheld},
		{name: "limited-public-project-list-unread", reader: limited("INFRA"), list: unlisted, copied: pub, want: Withheld},
		{name: "limited-public-project-list-absent", reader: limited("INFRA"), list: absent, copied: pub, want: Withheld},
		{name: "limited-mention-of-a-public-project", reader: limited("INFRA"), list: listed, copied: ownMentioning(`"PUB-3","INFRA-2"`), want: Cut, keeps: "INFRA-2", lacks: "PUB-3"},
		{name: "limited-dispatch-form-of-an-own-project", reader: limited("INFRA"), list: listed, copied: formed("INFRA", reads), want: Whole},
		{name: "limited-dispatch-form-of-a-public-project", reader: limited("INFRA"), list: listed, copied: formed("PUB", reads), want: Withheld},
		{name: "limited-direct-message-on-the-dispatch-form", reader: limited("INFRA"), list: listed, copied: formedMessage(reads), want: Whole},
		{name: "limited-github-event", reader: limited("INFRA"), list: listed, copied: github, want: Withheld},
		{name: "limited-github-event-handed-on", reader: limited("INFRA"), list: listed, copied: from(githubLane, sent), want: Withheld},
		{name: "limited-github-event-of-an-own-project", reader: limited("INFRA"), list: listed, copied: of(github, "INFRA"), want: Withheld},
		{name: "limited-github-event-of-an-own-project-handed-on", reader: limited("INFRA"), list: listed, copied: of(from(githubLane, sent), "INFRA"), want: Withheld},
		{name: "limited-github-source-of-an-own-project", reader: limited("INFRA"), list: listed, copied: of(plain(t, ownSubject, "github"), "INFRA"), want: Withheld},
		{name: "limited-github-event-not-known", reader: limited("INFRA"), list: listed, copied: projectsNotKnown(github), want: Withheld},
		{name: "limited-agent-message", reader: limited("INFRA"), list: listed, copied: sent, want: Whole},
		{name: "limited-direct-message", reader: limited("INFRA"), list: listed, copied: on(ownSubject, directMessage(t, reads)), want: Whole},
		{name: "limited-inherited-agent-message", reader: limitedSuccessor, list: listed,
			copied: plain(t, contracts.LegacyAgentSubject(replaced), "agent"), want: Whole},
		{name: "limited-role-message", reader: limited("INFRA"), list: listed, copied: plain(t, roleLane, "agent"), want: Whole},
		{name: "limited-ambiguous-text", reader: limited("INFRA"), list: allPublic, copied: ambiguous, want: Withheld, err: roleframe.ErrAmbiguousKey},

		{name: "limited-channel-of-no-project", reader: limited("INFRA"), list: listed, copied: slack, want: Withheld},
		{name: "limited-channel-of-an-own-project", reader: limited("INFRA"), list: listed, copied: of(slack, "INFRA"), want: Whole},
		{name: "limited-channel-of-an-own-project-list-unread", reader: limited("INFRA"), list: unlisted, copied: of(slack, "INFRA"), want: NotNow},
		{name: "limited-channel-of-an-own-project-list-absent", reader: limited("INFRA"), list: absent, copied: of(slack, "INFRA"), want: NotNow},
		{name: "limited-channel-of-an-own-project-list-partial", reader: limited("INFRA"), list: partial, copied: of(slack, "INFRA"), want: NotNow},
		{name: "limited-channel-of-an-own-project-rights-unread", reader: limitedRightsUnread, list: listed, copied: of(slack, "INFRA"), want: NotNow},
		{name: "limited-channel-in-the-rights", reader: limited("INFRA", "PRIV"), list: listed, copied: of(slack, "PRIV"), want: Whole},
		{name: "limited-channel-of-another-project", reader: limited("INFRA"), list: listed, copied: of(slack, "PUB"), want: Withheld},
		{name: "limited-channel-of-another-project-list-unread", reader: limited("INFRA"), list: unlisted, copied: of(slack, "PUB"), want: Withheld},
		{name: "limited-channel-of-an-own-and-a-public-project", reader: limited("INFRA"), list: listed, copied: of(slack, "PUB", "INFRA"), want: Whole},
		{name: "limited-channel-of-an-own-and-a-private-project", reader: limited("INFRA"), list: listed, copied: of(slack, "INFRA", "PRIV"), want: Withheld},
		{name: "limited-channel-of-an-own-and-another-project-list-unread", reader: limited("INFRA"), list: unlisted, copied: of(slack, "INFRA", "PUB"), want: NotNow},
		{name: "limited-channel-not-known", reader: limited("INFRA"), list: listed, copied: projectsNotKnown(slack), want: NotNow},
		{name: "limited-channel-not-known-no-project-private", reader: limited("INFRA"), list: allPublic, copied: projectsNotKnown(slack), want: NotNow},
		{name: "limited-slack-source-on-own-subject", reader: limited("INFRA"), list: listed, copied: plain(t, ownSubject, "slack"), want: Withheld},
		{name: "limited-slack-source-of-an-own-and-a-public-project", reader: limited("INFRA"), list: listed, copied: of(plain(t, ownSubject, "slack"), "INFRA", "PUB"), want: Whole},
		{name: "limited-slack-origin-on-own-subject", reader: limited("INFRA"), list: listed, copied: from(slackLane, sent), want: Withheld},
		{name: "limited-slack-origin-of-an-own-and-a-public-project", reader: limited("INFRA"), list: listed, copied: of(from(slackLane, sent), "INFRA", "PUB"), want: Whole},
		{name: "limited-meeting-of-no-project", reader: limited("INFRA"), list: listed, copied: meeting, want: Withheld},
		{name: "limited-meeting-of-an-own-and-a-public-project", reader: limited("INFRA"), list: listed, copied: of(meeting, "INFRA", "PUB"), want: Whole},
		{name: "limited-meeting-of-another-project", reader: limited("INFRA"), list: listed, copied: of(meeting, "PUB"), want: Withheld},
		{name: "limited-meeting-not-known", reader: limited("INFRA"), list: listed, copied: projectsNotKnown(meeting), want: NotNow},
		{name: "limited-meeting-source-on-own-subject", reader: limited("INFRA"), list: listed, copied: plain(t, ownSubject, "ghostwispr"), want: Withheld},
		{name: "limited-meeting-origin-on-own-subject", reader: limited("INFRA"), list: listed, copied: from(meetingLane, sent), want: Withheld},
		{name: "limited-team-origin-on-own-subject", reader: limited("INFRA"), list: listed, copied: from(teamLane, sent), want: Withheld},
		{name: "limited-team-topic", reader: limited("INFRA"), list: listed, copied: team, want: Withheld},
		{name: "limited-team-topic-of-an-own-and-a-public-project", reader: limited("INFRA"), list: listed, copied: of(team, "INFRA", "PUB"), want: Whole},
		{name: "limited-team-topic-of-an-own-project-list-unread", reader: limited("INFRA"), list: unlisted, copied: of(team, "INFRA"), want: Whole},
		{name: "limited-team-topic-of-an-own-project-list-partial", reader: limited("INFRA"), list: partial, copied: of(team, "INFRA"), want: NotNow},
		{name: "limited-team-topic-of-an-own-and-another-project-list-unread", reader: limited("INFRA"), list: unlisted, copied: of(team, "INFRA", "PUB"), want: NotNow},
		{name: "limited-team-topic-of-another-project", reader: limited("INFRA"), list: listed, copied: of(team, "PUB"), want: Withheld},
		{name: "limited-team-topic-not-known", reader: limited("INFRA"), list: listed, copied: projectsNotKnown(team), want: NotNow},
		{name: "limited-team-event-whose-text-is-of-another-project", reader: limited("INFRA"), list: listed, copied: of(ofTeam("PUB", nothing), "INFRA"), want: Withheld},
		{name: "limited-team-event-that-mentions-another-project", reader: limited("INFRA"), list: listed,
			copied: of(ofTeam("INFRA", `{"blocked_by":["PUB-3","INFRA-2"]}`), "INFRA"), want: Cut, keeps: "INFRA-2", lacks: "PUB-3"},
		{name: "limited-other-topic-of-no-project", reader: limited("INFRA"), list: listed, copied: plain(t, "notifications.whatsapp.p1.j1.message", "whatsapp"), want: Withheld},
		{name: "limited-merge-state", reader: limited("INFRA"), list: listed, copied: merged, want: Withheld},
		{name: "limited-merge-state-of-an-own-project", reader: limited("INFRA"), list: listed, copied: of(merged, "INFRA"), want: Withheld},
		{name: "limited-github-topic-on-own-subject", reader: limited("INFRA"), list: listed, copied: about(githubLane), want: Withheld},
		{name: "limited-github-topic-on-own-subject-of-an-own-project", reader: limited("INFRA"), list: listed, copied: of(about(githubLane), "INFRA"), want: Withheld},
		{name: "limited-slack-topic-on-own-subject", reader: limited("INFRA"), list: listed, copied: about(slackLane), want: Withheld},
		{name: "limited-meeting-topic-on-own-subject", reader: limited("INFRA"), list: listed, copied: about(meetingLane), want: Withheld},
		{name: "limited-team-topic-on-own-subject", reader: limited("INFRA"), list: listed, copied: about(teamLane), want: Withheld},
		{name: "limited-team-topic-on-own-subject-of-an-own-and-a-public-project", reader: limited("INFRA"), list: listed, copied: of(about(teamLane), "INFRA", "PUB"), want: Whole},

		{name: "closed-topic", reader: full("INFRA"), list: listed, copied: closed, want: Withheld},
		{name: "copy-made-without-a-frame", reader: full("INFRA"), list: allPublic, copied: Copy{ProjectsKnown: true}, want: Withheld, err: forged},
		{name: "topic-of-another-session", reader: full("INFRA"), list: allPublic,
			copied: on(contracts.AgentSubject("INFRA", reads), envelope(t, contracts.AgentSubject("INFRA", other), "agent", "a text")), want: Withheld, err: forged},
		{name: "topic-of-another-role", reader: full("INFRA"), list: unlisted,
			copied: on(roleLane, envelope(t, contracts.RoleTopicPrefix+"another-role", "agent", "a text")), want: Withheld, err: forged},
		{name: "slack-topic-on-a-team-subject", reader: full("INFRA"), list: absent, copied: on(teamLane, envelope(t, slackLane, "agent", "a text")), want: Withheld, err: forged},
		{name: "scope-without-mail", reader: scopeWithoutMail, list: listed, copied: sent, want: Withheld},
		{name: "too-large", reader: full("INFRA"), list: listed, copied: tooLarge("INFRA"), want: Whole},
		{name: "too-large-of-a-private-project", reader: full("INFRA"), list: listed, copied: tooLarge("PRIV"), want: Withheld},
		{name: "too-large-of-a-lost-public-project", reader: limited("INFRA"), list: listed, copied: tooLarge("PUB"), want: Withheld},

		{name: "inherited-direct-message", reader: successor("INFRA"), list: listed,
			copied: on(contracts.LegacyAgentSubject(replaced), directMessage(t, replaced)), want: Whole},
		{name: "inherited-private-event", reader: successor("INFRA"), list: listed,
			copied: on(contracts.LegacyAgentSubject(replaced), envelope(t, contracts.LegacyAgentSubject(replaced), "dispatch", issueEvent("PRIV", "issue.updated", nothing))), want: Withheld},
		{name: "handed-on-direct-message", reader: full("INFRA"), list: listed,
			copied: from(contracts.LegacyAgentSubject(replaced), on(ownSubject, directMessage(t, replaced))), want: Whole},
		{name: "direct-message-handed-on-to-a-replaced-session", reader: successor("INFRA"), list: listed, copied: handedOn, want: Whole},
		{name: "limited-direct-message-handed-on-to-a-replaced-session", reader: limitedSuccessor, list: listed, copied: handedOn, want: Whole},
		{name: "direct-message-under-the-name-of-a-session-not-known", reader: successor("INFRA"), list: listed,
			copied: on(contracts.LegacyAgentSubject(other), directMessage(t, other)), want: Withheld, err: frameprojects.ErrDispatchProjectUnread},
		{name: "limited-direct-message-under-the-name-of-a-session-not-known", reader: limitedSuccessor, list: listed,
			copied: on(contracts.LegacyAgentSubject(other), directMessage(t, other)), want: Withheld, err: frameprojects.ErrDispatchProjectUnread},

		{name: "origin-unknown", reader: full("INFRA"), list: listed, copied: originUnknown(sent), want: Withheld},
		{name: "origin-unknown-all-in-the-rights", reader: full("INFRA", "PRIV"), list: listed, copied: originUnknown(sent), want: Whole},
		{name: "origin-unknown-no-project-private", reader: full("INFRA"), list: allPublic, copied: originUnknown(sent), want: Whole},
		{name: "origin-unknown-limited", reader: limited("INFRA"), list: allPublic, copied: originUnknown(sent), want: Withheld},
		{name: "origin-unknown-list-unread", reader: full("INFRA", "PRIV"), list: unlisted, copied: originUnknown(sent), want: NotNow},
		{name: "origin-unknown-list-partial", reader: full("INFRA", "PRIV"), list: partial, copied: originUnknown(sent), want: NotNow},
		{name: "origin-unknown-rights-unread", reader: rightsUnread(), list: listed, copied: originUnknown(sent), want: NotNow},
		{name: "origin-unknown-names-another-session", reader: full("INFRA", "PRIV"), list: listed,
			copied: originUnknown(issueCopy(t, "INFRA", "comment.created", `{"id":"c1","body":"one","ask_sessions":["`+other+`"]}`)), want: Cut, keeps: "one", lacks: other},
		{name: "instruction-to-the-replaced-session", reader: successor("INFRA"), list: listed, copied: instruction(replaced), want: AnotherSession},
		{name: "instruction-to-the-replaced-session-handed-on", reader: successor("INFRA"), list: listed,
			copied: from(instruction(replaced).frame.Subject(), sent), want: AnotherSession},
		{name: "instruction-to-the-replaced-session-on-its-agent-subject", reader: successor("INFRA"), list: listed,
			copied: from(instruction(replaced).frame.Subject(), plain(t, contracts.LegacyAgentSubject(replaced), "legion")), want: AnotherSession},
		{name: "own-instruction", reader: successor("INFRA"), list: listed, copied: instruction(reads), want: Whole},
		{name: "own-instruction-handed-on", reader: successor("INFRA"), list: listed, copied: from(instruction(reads).frame.Subject(), sent), want: Whole},
		{name: "instruction-topic-alone-names-the-replaced-session", reader: successor("INFRA"), list: listed,
			copied: about(instruction(replaced).frame.Subject()), want: Whole},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := Judge(row.reader, row.list, row.copied)
			if got.Answer != row.want || !errors.Is(got.Err, row.err) {
				t.Fatalf("answer %d, error %v, want %d, %v", got.Answer, got.Err, row.want, row.err)
			}
			switch row.want {
			case Whole:
				if !bytes.Equal(got.Data, row.copied.text.Data) {
					t.Errorf("the text is %s, want the stored one %s", got.Data, row.copied.text.Data)
				}
			case Cut:
				if !bytes.Contains(got.Data, []byte(row.keeps)) || bytes.Contains(got.Data, []byte(row.lacks)) {
					t.Errorf("the text is %s, want %q in it and not %q", got.Data, row.keeps, row.lacks)
				}
			default:
				if got.Data != nil {
					t.Errorf("a copy that does not go out has the text %s", got.Data)
				}
			}
		})
	}
}

func TestAWakeForSlackWaitsForNoList(t *testing.T) {
	t.Parallel()
	slack := plain(t, slackLane, "slack")
	listed, partial := PrivateList{State: ListWhole, Projects: []string{"PRIV"}}, PrivateList{State: ListPartial}
	for _, row := range []struct {
		name   string
		list   PrivateList
		copied Copy
		want   Answer
	}{
		{"list-unread", PrivateList{}, slack, Whole},
		{"list-partial", partial, slack, Whole},
		{"list-absent", PrivateList{State: ListAbsent}, slack, Whole},
		{"listed", listed, slack, Whole},
		{"of-a-private-project", listed, of(slack, "PRIV"), Withheld},
		{"of-another-project-list-unread", PrivateList{}, of(slack, "PUB"), NotNow},
		{"no-slack-of-another-project-list-unread", PrivateList{}, issueCopy(t, "PUB", "issue.updated", `{}`), NotNow},
		{"a-refused-frame", listed, Copy{ProjectsKnown: true}, Withheld},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got, _ := JudgeWake(full("INFRA"), row.list, row.copied); got != row.want {
				t.Errorf("answer %d, want %d", got, row.want)
			}
		})
	}
}

func TestAWakeHasTheAnswerOfItsCopy(t *testing.T) {
	t.Parallel()
	listed, allPublic := PrivateList{State: ListWhole, Projects: []string{"PRIV"}}, PrivateList{State: ListWhole}
	uncuttable, record := issueCopy(t, "INFRA", "issue.updated", `{"x":1,"X":2}`), recordCopy(t, planOfPriv, `{}`)
	for _, row := range []struct {
		name   string
		reader Reader
		list   PrivateList
		copied Copy
		want   Answer
		err    error
	}{
		{"uncuttable-list-unread", full("INFRA"), PrivateList{}, uncuttable, NotNow, roleframe.ErrAmbiguousKey},
		{"uncuttable-private-project", full("INFRA"), listed, uncuttable, Withheld, roleframe.ErrAmbiguousKey},
		{"uncuttable-no-project-private", full("INFRA"), allPublic, uncuttable, Whole, nil},
		{"private-name-outside-the-list", full("INFRA"), allPublic, record, Withheld, nil},
		{"private-name-in-the-rights", full("INFRA", "PRIV"), allPublic, record, Whole, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := JudgeWake(row.reader, row.list, row.copied)
			if got != row.want || !errors.Is(err, row.err) {
				t.Errorf("answer %d, error %v, want %d, %v", got, err, row.want, row.err)
			}
			if copied := Judge(row.reader, row.list, row.copied); got != copied.Answer || !errors.Is(err, copied.Err) {
				t.Errorf("answer %d, error %v; the copy has %d, %v", got, err, copied.Answer, copied.Err)
			}
		})
	}
}

func TestALegionDaemonGetsAMessageWholeOrNotAtAll(t *testing.T) {
	t.Parallel()
	listed, allPublic := PrivateList{State: ListWhole, Projects: []string{"PRIV"}}, PrivateList{State: ListWhole}
	const mention = `{"blocked_by":["PRIV-2"]}`
	checked := func(of string) Copy {
		return issueCopy(t, "INFRA", "check.state_changed", `{"roles":["tester"],"results":["r-1"]`+of+`}`)
	}
	for _, row := range []struct {
		name   string
		list   PrivateList
		copied Copy
		want   Answer
		err    error
	}{
		{"public-project", listed, issueCopy(t, "PUB", "issue.updated", `{}`), Whole, nil},
		{"public-project-list-unread", PrivateList{}, issueCopy(t, "PUB", "issue.updated", `{}`), NotNow, nil},
		{"private-project", listed, issueCopy(t, "PRIV", "issue.updated", `{}`), Withheld, nil},
		{"mention-of-a-private-project", listed, issueCopy(t, "INFRA", "issue.updated", mention), Withheld, nil},
		{"mention-no-project-private", allPublic, issueCopy(t, "INFRA", "issue.updated", mention), Whole, nil},
		{"mention-list-unread", PrivateList{}, issueCopy(t, "INFRA", "issue.updated", mention), NotNow, nil},
		{"another-session", listed, issueCopy(t, "INFRA", "comment.created", `{"id":"c1","body":"one","ask_sessions":["`+other+`"]}`), Whole, nil},
		{"for-the-servers-alone", listed, issueCopy(t, "INFRA", "issue.updated", `{"references_changed":[{"kind":"issue","id":"PUB-2","project":"PUB"}]}`), Whole, nil},
		{"result-of-a-public-project", listed, checked(`,"result_sources":[{"project":"PUB","role":"tester"}]`), Whole, nil},
		{"result-of-a-private-project", listed, checked(`,"result_sources":[{"project":"PRIV","role":"tester"}]`), Withheld, nil},
		{"result-that-names-no-project", listed, checked(""), Whole, nil},
		{"slack", listed, plain(t, slackLane, "slack"), Whole, nil},
		{"slack-list-absent", PrivateList{State: ListAbsent}, plain(t, slackLane, "slack"), NotNow, nil},
		{"private-name", allPublic, recordCopy(t, planOfPriv, `{}`), Withheld, nil},
		{"text-that-cannot-be-cut", listed, issueCopy(t, "INFRA", "issue.updated", `{"x":1,"X":2}`), Withheld, roleframe.ErrAmbiguousKey},
		{"a-refused-frame", allPublic, Copy{}, Withheld, Refusal(copyrules.ForgedTopic)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			copied := row.copied
			copied.ProjectsKnown = true
			if got, err := JudgeHandOff(reads, row.list, copied); got != row.want || !errors.Is(err, row.err) {
				t.Errorf("answer %d, error %v, want %d, %v", got, err, row.want, row.err)
			}
		})
	}
}

func TestRecordedVisibility(t *testing.T) {
	t.Parallel()
	listed := PrivateList{State: ListWhole, Projects: []string{"PRIV"}}
	allPublic := PrivateList{State: ListWhole}
	closed := full("INFRA")
	closed.ScopeOpensMail = false
	partial, absent := PrivateList{State: ListPartial}, PrivateList{State: ListAbsent, Projects: []string{"PRIV"}}
	for _, row := range []struct {
		name   string
		reader Reader
		list   PrivateList
		facts  RecordedFacts
		want   Answer
		err    error
	}{
		{"no-project", full("INFRA"), PrivateList{}, RecordedFacts{OriginFamily: OtherOrigin}, Whole, nil},
		{"no-project-list-absent", full("INFRA"), absent, RecordedFacts{OriginFamily: OtherOrigin}, Whole, nil},
		{"slack-list-unread", full("INFRA"), PrivateList{}, RecordedFacts{OriginFamily: SlackOrigin}, NotNow, nil},
		{"slack-list-partial", full("INFRA"), partial, RecordedFacts{OriginFamily: SlackOrigin}, NotNow, nil},
		{"slack-list-absent", full("INFRA"), absent, RecordedFacts{OriginFamily: SlackOrigin}, NotNow, nil},
		{"slack-list-unread-no-token", withoutToken(), PrivateList{}, RecordedFacts{OriginFamily: SlackOrigin}, NotNow, nil},
		{"slack-list-absent-no-token", withoutToken(), absent, RecordedFacts{OriginFamily: SlackOrigin}, NotNow, nil},
		{"slack", full("INFRA"), listed, RecordedFacts{OriginFamily: SlackOrigin}, Whole, nil},
		{"origin-not-recorded-list-unread", full("INFRA"), PrivateList{}, RecordedFacts{}, NotNow, nil},
		{"origin-not-recorded-list-absent", full("INFRA"), absent, RecordedFacts{}, NotNow, nil},
		{"origin-not-recorded", full("INFRA"), listed, RecordedFacts{}, Whole, nil},
		{"scope-without-mail", closed, allPublic, RecordedFacts{}, Withheld, nil},
		{"own-project-list-unread", full("INFRA"), PrivateList{}, RecordedFacts{OriginFamily: OtherOrigin, Projects: []string{"INFRA"}}, Whole, nil},
		{"public-project", full("INFRA"), listed, RecordedFacts{Projects: []string{"PUB"}}, Whole, nil},
		{"private-project", full("INFRA"), listed, RecordedFacts{Projects: []string{"PRIV"}}, Withheld, nil},
		{"public-project-list-unread", full("INFRA"), PrivateList{}, RecordedFacts{OriginFamily: OtherOrigin, Projects: []string{"PUB"}}, NotNow, nil},
		{"private-project-list-absent", full("INFRA"), absent, RecordedFacts{OriginFamily: OtherOrigin, Projects: []string{"PRIV"}}, Whole, nil},
		{"own-project-list-partial", full("INFRA"), partial, RecordedFacts{OriginFamily: OtherOrigin, Projects: []string{"INFRA"}}, NotNow, nil},
		{"private-project-rights-unread", rightsUnread(), listed, RecordedFacts{Projects: []string{"PRIV"}}, NotNow, nil},
		{"project-unread-no-project-private", full("INFRA"), allPublic, RecordedFacts{ProjectErr: roleframe.ErrUnreadable}, Whole, nil},
		{"project-unread-list-unread", full("INFRA"), PrivateList{}, RecordedFacts{OriginFamily: OtherOrigin, ProjectErr: roleframe.ErrUnreadable}, NotNow, nil},
		{"project-unread-private-project", full("INFRA"), listed, RecordedFacts{ProjectErr: roleframe.ErrUnreadable}, Withheld, roleframe.ErrUnreadable},
		{"project-unread-skips-mention-error", full("INFRA", "PRIV"), listed, RecordedFacts{ProjectErr: roleframe.ErrUnreadable, MentionErr: roleframe.ErrAmbiguousKey}, Whole, nil},
		{"mention-of-a-private-project", full("INFRA"), listed, RecordedFacts{Projects: []string{"INFRA"}, MentionedProjects: []string{"PRIV"}}, Cut, nil},
		{"mention-list-unread", full("INFRA"), PrivateList{}, RecordedFacts{OriginFamily: OtherOrigin, Projects: []string{"INFRA"}, MentionedProjects: []string{"PUB"}}, NotNow, nil},
		{"mention-list-absent", full("INFRA"), absent, RecordedFacts{OriginFamily: OtherOrigin, Projects: []string{"INFRA"}, MentionedProjects: []string{"PRIV"}}, Whole, nil},
		{"mention-rights-unread", rightsUnread(), listed, RecordedFacts{Projects: []string{"PUB"}, MentionedProjects: []string{"PRIV"}}, NotNow, nil},
		{"uncuttable-list-unread", full("INFRA"), PrivateList{}, RecordedFacts{OriginFamily: OtherOrigin, Projects: []string{"INFRA"}, MentionErr: roleframe.ErrAmbiguousKey}, NotNow, roleframe.ErrAmbiguousKey},
		{"uncuttable-private-project", full("INFRA"), listed, RecordedFacts{Projects: []string{"INFRA"}, MentionErr: roleframe.ErrAmbiguousKey}, Withheld, roleframe.ErrAmbiguousKey},
		{"uncuttable-no-project-private", full("INFRA"), allPublic, RecordedFacts{Projects: []string{"INFRA"}, MentionErr: roleframe.ErrAmbiguousKey}, Whole, nil},
		{"limited-own-project-list-unread", limited("INFRA"), PrivateList{}, RecordedFacts{OriginFamily: OtherOrigin, Projects: []string{"INFRA"}}, Whole, nil},
		{"limited-public-project", limited("INFRA"), allPublic, RecordedFacts{Projects: []string{"PUB"}}, Withheld, nil},
		{"limited-mention-of-a-public-project", limited("INFRA"), allPublic, RecordedFacts{Projects: []string{"INFRA"}, MentionedProjects: []string{"PUB"}}, Cut, nil},
		{"limited-uncuttable-no-project-private", limited("INFRA"), allPublic, RecordedFacts{Projects: []string{"INFRA"}, MentionErr: roleframe.ErrAmbiguousKey}, Withheld, roleframe.ErrAmbiguousKey},
		{"limited-project-unread", limited("INFRA"), allPublic, RecordedFacts{ProjectErr: roleframe.ErrUnreadable}, Withheld, roleframe.ErrUnreadable},
		{"limited-uncuttable-list-unread", limited("INFRA"), PrivateList{}, RecordedFacts{OriginFamily: OtherOrigin, Projects: []string{"INFRA"}, MentionErr: roleframe.ErrAmbiguousKey}, Withheld, roleframe.ErrAmbiguousKey},
		{"login-names-the-project", limited("INFRA"), allPublic, RecordedFacts{Login: "login:INFRA"}, Whole, nil},
		{"login-names-another-project", full("PRIV"), allPublic, RecordedFacts{Login: "login:INFRA"}, Withheld, nil},
		{"login-not-read", rightsUnread(), allPublic, RecordedFacts{Login: "login:INFRA"}, NotNow, nil},
		{"no-login-may-have-it-login-not-read", rightsUnread(), allPublic, RecordedFacts{Login: "login:"}, Withheld, nil},
		{"login-entry-in-no-known-form", full("INFRA"), allPublic, RecordedFacts{Login: "INFRA"}, Withheld, nil},
		{"login-names-the-private-name-alone", full("PRIV"), listed, RecordedFacts{Private: &PrivateName{Project: "PRIV"}, Login: "login:INFRA"}, Withheld, nil},
		{"login-names-the-private-name-and-the-project", full("INFRA", "PRIV"), listed, RecordedFacts{Private: &PrivateName{Project: "PRIV"}, Login: "login:INFRA"}, Whole, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			answer, err := JudgeRecorded(row.reader, row.list, row.facts)
			if answer != row.want || !errors.Is(err, row.err) {
				t.Fatalf("answer %d, error %v, want %d, %v", answer, err, row.want, row.err)
			}
		})
	}
}

func TestRecordedUncuttableTextAgreesWithRelay(t *testing.T) {
	t.Parallel()
	copied := issueCopy(t, "INFRA", "issue.updated", `{"blocked_by":["PUB-3","INFRA-2"],"x":1,"X":2}`)
	for _, row := range []struct {
		name   string
		reader Reader
		want   Answer
		err    error
	}{
		{"limited", limited("INFRA"), Withheld, roleframe.ErrAmbiguousKey},
		{"full", full("INFRA"), Whole, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			projects, projectErr := copied.ProjectFacts(row.reader)
			if projectErr != nil || !slices.Contains(projects, "INFRA") {
				t.Fatalf("project facts %v, error %v, want INFRA and no error", projects, projectErr)
			}
			facts := RecordedFacts{Projects: projects}
			_, facts.MentionErr = copied.text.Cut(frameprojects.Reader{Sees: func(project string) bool {
				facts.MentionedProjects = append(facts.MentionedProjects, project)
				return true
			}, SeesUnknownQuote: func() bool { return true }, SeesCutReferences: func() bool { return true }})
			if !errors.Is(facts.MentionErr, roleframe.ErrAmbiguousKey) {
				t.Fatalf("mention facts %+v, want an ambiguous-key error", facts)
			}
			private := PrivateList{State: ListWhole}
			relay := Judge(row.reader, private, copied)
			record, err := JudgeRecorded(row.reader, private, facts)
			if relay.Answer != row.want || !errors.Is(relay.Err, row.err) || record != row.want || !errors.Is(err, row.err) {
				t.Fatalf("relay answer %d, error %v; record answer %d, error %v; want %d, %v", relay.Answer, relay.Err, record, err, row.want, row.err)
			}
		})
	}
}

func TestRecordedFactsDoNotCarryAConditionalCutFailure(t *testing.T) {
	t.Parallel()
	copied := issueCopy(t, "INFRA", "issue.updated", `{"blocked_by":["PUB-3","INFRA-2"]}`)
	copied = on(copied.frame.Subject(), append(bytes.TrimSuffix(bytes.Clone(copied.text.Data), []byte("}")), `,"x":1,"X":2}`...))
	reader := limited("INFRA")
	projects, projectErr := copied.ProjectFacts(reader)
	if projectErr != nil {
		t.Fatal(projectErr)
	}
	facts := RecordedFacts{Projects: projects}
	_, facts.MentionErr = copied.text.Cut(frameprojects.Reader{Sees: func(project string) bool {
		facts.MentionedProjects = append(facts.MentionedProjects, project)
		return true
	}, SeesUnknownQuote: func() bool { return true }, SeesCutReferences: func() bool { return true }})
	if facts.MentionErr != nil || !slices.Contains(facts.MentionedProjects, "PUB") {
		t.Fatalf("mention facts %+v, want PUB and no unconditional cut error", facts)
	}
	private := PrivateList{State: ListWhole}
	relay := Judge(reader, private, copied)
	record, err := JudgeRecorded(reader, private, facts)
	if relay.Answer != Withheld || !errors.Is(relay.Err, roleframe.ErrAmbiguousKey) || record != Cut || err != nil {
		t.Fatalf("relay answer %d, error %v; record answer %d, error %v; want Withheld with an ambiguous key, and Cut with no error", relay.Answer, relay.Err, record, err)
	}
}

func TestDirectToRequiresTheReadersOwnLane(t *testing.T) {
	t.Parallel()
	underItsOwnTopic := func(subject string) Copy {
		text := bytes.Replace(directMessage(t, other), []byte(contracts.LegacyAgentSubject(other)), []byte(subject), 1)
		return from(contracts.LegacyAgentSubject(other), on(subject, text))
	}
	for _, row := range []struct {
		name   string
		reader Reader
		copied Copy
		want   bool
	}{
		{"own-agent", full(), on(ownSubject, directMessage(t, reads)), true},
		{"own-dispatch-form", full(), on(native.DispatchAgentPrefix+"INFRA."+reads, directMessage(t, reads)), true},
		{"another-agent", full(), on(contracts.LegacyAgentSubject(other), directMessage(t, reads)), false},
		{"another-dispatch-form", full(), on(native.DispatchAgentPrefix+"INFRA."+other, directMessage(t, reads)), false},
		{"own-notice-form", full(), on(native.NoticePrefix+"INFRA."+reads, directMessage(t, reads)), false},
		{"role", full(), on(roleLane, directMessage(t, reads)), false},
		{"inherited-agent", successor(), on(contracts.LegacyAgentSubject(replaced), directMessage(t, replaced)), true},
		{"handed-on", full(), from(contracts.LegacyAgentSubject(replaced), on(ownSubject, directMessage(t, replaced))), true},
		{"handed-on-to-a-replaced-session", successor(), from(contracts.LegacyAgentSubject(other), on(contracts.LegacyAgentSubject(replaced), directMessage(t, other))), true},
		{"under-the-name-of-a-session-not-known", successor(), on(contracts.LegacyAgentSubject(other), directMessage(t, other)), false},
		{"first-name-on-a-longer-agent-subject", successor(), underItsOwnTopic(contracts.LegacyAgentSubject(replaced) + ".x"), false},
		{"first-name-on-the-agent-subject-of-a-project", successor(), underItsOwnTopic(contracts.AgentSubject("INFRA", replaced)), false},
		{"another-target", full(), on(ownSubject, directMessage(t, other)), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if direct, err := row.copied.DirectTo(row.reader); err != nil || direct != row.want {
				t.Fatalf("direct %t, error %v, want %t and no error", direct, err, row.want)
			}
		})
	}
}

func TestEventFamilyVisibility(t *testing.T) {
	t.Parallel()
	for _, family := range []struct {
		name, subject string
		channel       bool
		github        bool
	}{
		{"github", "notifications.github._._.push", false, true},
		{"slack", "notifications.slack.t1.c1.message", true, false},
		{"team", "notifications.team.standup", true, false},
		{"meeting", "notifications.ghostwispr.m1.ready", true, false},
		{"whatsapp", "notifications.whatsapp.p1.j1.message", false, false},
		{"unknown", "notifications.unknown.event", false, false},
	} {
		for _, place := range []string{"subject", "origin", "topic"} {
			for _, projects := range [][]string{nil, {"INFRA"}} {
				name := family.name + "/" + place
				if len(projects) == 0 {
					name += "/no-project"
				} else {
					name += "/own-project"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					copied := plain(t, ownSubject, "agent")
					switch place {
					case "subject":
						copied = from(ownSubject, plain(t, family.subject, "agent"))
						copied.text.Topic = ownSubject
					case "origin":
						copied.origin = family.subject
					case "topic":
						copied.text.Topic = family.subject
					}
					copied.Projects = projects
					want := Whole
					if family.github || len(projects) == 0 && (family.channel || place == "subject") {
						want = Withheld
					}
					if got := Judge(limited("INFRA"), PrivateList{State: ListWhole}, copied); got.Answer != want {
						t.Fatalf("answer %d, error %v, want %d", got.Answer, got.Err, want)
					}
				})
			}
		}
	}
}

func TestOnlyNamedProjectsOpenAPrivateOneWhateverTheScope(t *testing.T) {
	t.Parallel()
	private := PrivateList{State: ListWhole, Projects: []string{"PRIV"}}
	pub, priv := issueCopy(t, "PUB", "issue.updated", `{}`), issueCopy(t, "PRIV", "issue.updated", `{}`)
	for _, row := range []struct {
		name   string
		rights native.CanonicalScope
		opens  bool
	}{
		{"named", native.CanonicalScope{Scope: native.RoleScopeNamed}, true},
		{"person", native.CanonicalScope{Scope: native.RoleScopePerson}, true},
		{"public", native.CanonicalScope{Scope: native.RoleScopePublic}, true},
		{"all", native.CanonicalScope{Scope: native.RoleScopeAll}, true},
		{"read-only", native.CanonicalScope{Scope: native.RoleScopePerson, ReadOnly: true}, false},
		{"approve-only", native.CanonicalScope{Scope: native.RoleScopePerson, ApproveOnly: true}, false},
		{"none", native.CanonicalScope{Scope: native.RoleScopeNone}, false},
		{"results", native.CanonicalScope{Scope: native.RoleScopeResults}, false},
		{"unknown-word", native.CanonicalScope{Scope: "deploys"}, false},
		{"no-word", native.CanonicalScope{}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			opened := Withheld
			if row.opens {
				opened = Whole
			}
			readerOf := func(member string, projects ...string) Reader {
				rights := row.rights
				rights.Member, rights.Projects = member, projects
				return ReaderOf(reads, rights)
			}
			for _, asked := range []struct {
				what   string
				reader Reader
				copied Copy
				want   Answer
			}{
				{"a public project", readerOf(native.TokenMemberFull, "INFRA"), pub, opened},
				{"a public project, the member not stated", readerOf("", "INFRA"), pub, Withheld},
				{"a public project, a limited member", readerOf(native.TokenMemberLimited, "INFRA"), pub, Withheld},
				{"a public project of a limited member's rights", readerOf(native.TokenMemberLimited, "INFRA", "PUB"), pub, opened},
				{"a private project outside the rights", readerOf(native.TokenMemberFull, "INFRA"), priv, Withheld},
				{"a private project of the rights", readerOf(native.TokenMemberFull, "INFRA", "PRIV"), priv, opened},
			} {
				if got := Judge(asked.reader, private, asked.copied); got.Answer != asked.want {
					t.Errorf("%s: answer %d, want %d", asked.what, got.Answer, asked.want)
				}
			}
		})
	}
}

func TestOneStoredCopyIsJudgedByTheRightsOfEachMoment(t *testing.T) {
	t.Parallel()
	event := issueCopy(t, "ACME", "issue.updated", `{"blocked_by":["PRIV-2","ACME-3"]}`)
	stored := slices.Clone(event.text.Data)
	private := func(projects ...string) PrivateList { return PrivateList{State: ListWhole, Projects: projects} }
	for _, moment := range []struct {
		name   string
		reader Reader
		list   PrivateList
		want   Answer
	}{
		{"the rights name both projects", full("ACME", "PRIV"), private("ACME", "PRIV"), Whole},
		{"the session has lost the one that the text mentions", full("ACME"), private("ACME", "PRIV"), Cut},
		{"the session has lost the event's own", full("PRIV"), private("ACME", "PRIV"), Withheld},
		{"both have become public", full("INFRA"), private(), Whole},
		{"the event's project has turned private again", full("INFRA"), private("ACME"), Withheld},
		{"the list cannot be read any more", full("INFRA"), PrivateList{}, NotNow},
		{"the member has become a limited one", limited("INFRA"), private(), Withheld},
	} {
		if got := Judge(moment.reader, moment.list, event); got.Answer != moment.want {
			t.Errorf("%s: answer %d, want %d", moment.name, got.Answer, moment.want)
		}
	}
	if !bytes.Equal(event.text.Data, stored) {
		t.Errorf("the judgements changed the stored text to %s", event.text.Data)
	}
}

func protectedBy(t *testing.T, data []byte, list string) []byte {
	t.Helper()
	var item contracts.Envelope
	if err := json.Unmarshal(data, &item); err != nil {
		t.Fatal(err)
	}
	before, event, targeted := strings.Cut(item.Payload, `"event":{`)
	if !targeted {
		t.Fatalf("the payload %s holds no event beside a delivery", item.Payload)
	}
	return envelope(t, item.Topic, item.Source, before+`"event":{"`+contracts.ProtectedProjectsField+`":`+list+`,`+event)
}

func TestADirectMessageReachesOnlyAnAgentThatSeesEachProjectThatProtectsIt(t *testing.T) {
	t.Parallel()
	private := PrivateList{State: ListWhole, Projects: []string{"HIDE", "PRIV", "SEAL"}}
	nonePrivate := PrivateList{State: ListWhole}
	unread := frameprojects.ErrProtectedProjectsUnread
	const two, one, public, broken = `["HIDE","PRIV"]`, `["PRIV"]`, `["PUB"]`, `"HIDE"`
	const login, loginOfTwo, nobody, loginAndHidden, brokenLogin = `["login:PUB"]`, `["login:OPEN,PUB"]`, `["login:"]`, `["PRIV","login:PUB"]`, `["login:pub"]`
	for _, form := range []struct {
		name string
		data []byte
	}{
		{"message", directMessage(t, reads)},
		{"post", directPost(t, reads, nil)},
	} {
		for _, row := range []struct {
			name      string
			reader    Reader
			list      PrivateList
			protected string
			want      Answer
			err       error
		}{
			{"no-list-to-an-agent-of-a-hidden-project", full("HIDE"), private, "", Whole, nil},
			{"each-project-in-the-rights", full("HIDE", "PRIV"), private, two, Cut, nil},
			{"only-the-first-in-the-rights", full("HIDE"), private, two, Withheld, nil},
			{"only-the-second-in-the-rights", full("PRIV"), private, two, Withheld, nil},
			{"one-project-that-is-not-in-the-rights", full("HIDE"), private, one, Withheld, nil},
			{"a-project-that-is-not-private-yet", full("HIDE"), private, public, Cut, nil},
			{"private-projects-not-read", full("HIDE"), listNotRead, two, NotNow, nil},
			{"private-projects-not-read-each-in-the-rights", full("HIDE", "PRIV"), listNotRead, two, Cut, nil},
			{"rights-not-read", rightsUnread(), private, two, NotNow, nil},
			{"limited-each-project-in-the-rights", limited("HIDE", "PRIV"), private, two, Cut, nil},
			{"limited-a-project-that-is-not-private-yet", limited("HIDE"), private, public, Withheld, nil},
			{"unreadable-list", full("HIDE", "PRIV"), private, broken, Withheld, unread},
			{"unreadable-list-every-private-project-in-the-rights", full("HIDE", "PRIV", "SEAL"), private, broken, Withheld, unread},
			{"unreadable-list-while-no-project-is-private", full("HIDE"), PrivateList{State: ListWhole}, broken, Withheld, unread},
			{"unreadable-list-rights-not-read", rightsUnread(), private, broken, Withheld, unread},
			{"unreadable-list-limited", limited("HIDE", "PRIV", "SEAL"), private, broken, Withheld, unread},
			{"unreadable-list-private-projects-not-read", full("HIDE", "PRIV", "SEAL"), listNotRead, broken, Withheld, unread},
			{"login-names-the-project", full("PUB"), nonePrivate, login, Cut, nil},
			{"login-names-the-project-private-projects-not-read", full("PUB"), listNotRead, login, Cut, nil},
			{"login-names-the-project-limited", limited("PUB"), nonePrivate, login, Cut, nil},
			{"login-names-another-project", full("OPEN"), nonePrivate, login, Withheld, nil},
			{"login-names-another-project-limited", limited("OPEN"), nonePrivate, login, Withheld, nil},
			{"login-names-no-project", full(), nonePrivate, login, Withheld, nil},
			{"login-names-every-private-project-but-not-this-one", full("HIDE", "PRIV", "SEAL"), private, login, Withheld, nil},
			{"login-not-read", rightsUnread(), nonePrivate, login, NotNow, nil},
			{"login-names-the-awaiting-project", awaiting("PUB", full("HIDE")), nonePrivate, login, NotNow, nil},
			{"login-names-another-project-while-one-awaits", awaiting("PRIV", full("HIDE")), nonePrivate, login, Withheld, nil},
			{"one-of-two-projects-awaits", awaiting("PRIV", full("HIDE")), private, two, NotNow, nil},
			{"login-names-one-of-two-projects", full("PUB"), nonePrivate, loginOfTwo, Cut, nil},
			{"login-names-none-of-two-projects", full("HIDE"), nonePrivate, loginOfTwo, Withheld, nil},
			{"no-login-may-have-it", full("HIDE", "OPEN", "PRIV", "PUB", "SEAL"), nonePrivate, nobody, Withheld, nil},
			{"no-login-may-have-it-login-not-read", rightsUnread(), nonePrivate, nobody, Withheld, nil},
			{"login-names-the-project-and-the-hidden-one", full("PRIV", "PUB"), private, loginAndHidden, Cut, nil},
			{"login-names-the-project-but-not-the-hidden-one", full("PUB"), private, loginAndHidden, Withheld, nil},
			{"login-names-the-hidden-project-alone", full("PRIV"), private, loginAndHidden, Withheld, nil},
			{"unreadable-login-entry", full("PUB"), nonePrivate, brokenLogin, Withheld, unread},
			{"unreadable-login-entry-login-not-read", rightsUnread(), nonePrivate, brokenLogin, Withheld, unread},
		} {
			t.Run(form.name+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				data := form.data
				if row.protected != "" {
					data = protectedBy(t, data, row.protected)
				}
				copied := on(ownSubject, data)
				got := Judge(row.reader, row.list, copied)
				requireShown(t, got, row.want, row.err, nil, []string{contracts.ProtectedProjectsField})
				if got.Data != nil && !bytes.Equal(got.Data, form.data) {
					t.Errorf("the text is %s, want the message without the list: %s", got.Data, form.data)
				}
				facts := RecordedFacts{OriginFamily: copied.OriginFamily(), Login: copied.Login}
				facts.Projects, facts.ProjectErr = copied.ProjectFacts(row.reader)
				want := row.want
				if want == Cut {
					want = Whole
				}
				if row.protected == broken || strings.Contains(row.protected, "login:") {
					if answer, err := JudgeHandOff(reads, row.list, copied); answer != Withheld || !errors.Is(err, row.err) {
						t.Errorf("a daemon in the session's place gets answer %d, error %v, want %d, %v", answer, err, Withheld, row.err)
					}
				}
				if recorded, err := JudgeRecorded(row.reader, row.list, facts); recorded != want || !errors.Is(err, row.err) {
					t.Errorf("the record %+v gives answer %d, error %v, want %d, %v", facts, recorded, err, want, row.err)
				}
			})
		}
	}
}

func TestEachHolderOfARoleIsJudgedByTheProjectsThatProtectItsCopy(t *testing.T) {
	t.Parallel()
	event := issueEvent("PUB", "comment.created", `{"id":"c1","body":"a plain reply"}`)
	listing := strings.Replace(event, `{`, `{"`+contracts.ProtectedProjectsField+`":["PRIV"],`, 1)
	copied := on(roleLane, envelope(t, roleLane, "dispatch", listing))
	first := Judge(full("PUB", "PRIV"), privListed, copied)
	requireShown(t, first, Cut, nil, []string{"a plain reply"}, []string{contracts.ProtectedProjectsField})
	if want := envelope(t, roleLane, "dispatch", event); !bytes.Equal(first.Data, want) {
		t.Errorf("the first holder gets %s, want %s", first.Data, want)
	}
	requireShown(t, Judge(full("PUB"), privListed, copied), Withheld, nil, nil, nil)
	unread := on(roleLane, envelope(t, roleLane, "dispatch", strings.Replace(listing, `["PRIV"]`, `{"projects":["PRIV"]}`, 1)))
	requireShown(t, Judge(full("PUB", "PRIV"), PrivateList{State: ListWhole}, unread), Withheld, frameprojects.ErrProtectedProjectsUnread, nil, nil)
	asking := on(roleLane, envelope(t, roleLane, "dispatch", strings.Replace(listing, `["PRIV"]`, `["login:CORE,OPEN"]`, 1)))
	requireShown(t, Judge(full("PUB", "OPEN"), PrivateList{State: ListWhole}, asking), Cut, nil, []string{"a plain reply"}, []string{contracts.ProtectedProjectsField})
	requireShown(t, Judge(full("PUB"), PrivateList{State: ListWhole}, asking), Withheld, nil, nil, nil)
	record := strings.Replace(recordEvent("PRIV", "PRIV-1", "plan.recorded", `{}`), `{`, `{"`+contracts.ProtectedProjectsField+`":["login:OPEN"],`, 1)
	named := on(planOfPriv, envelope(t, contracts.PublicForm(planOfPriv), "dispatch", record))
	requireShown(t, Judge(full("PRIV", "OPEN"), privListed, named), Cut, nil, nil, []string{contracts.ProtectedProjectsField})
	requireShown(t, Judge(full("PRIV"), privListed, named), Withheld, nil, nil, nil)
}

func TestADirectMessagesKeysAreTheOnesDispatchWrites(t *testing.T) {
	t.Parallel()
	private := PrivateList{State: ListWhole, Projects: []string{"PRIV"}}
	absent := map[string]string{
		"trees":                              "filled only for a caller that sent Dispatch-Trees: 1 and on /ws/live frames",
		"references_changed":                 "a delivery carries no reference changes (finishPendingMessageDelivery)",
		"references_changed_truncated":       "as references_changed",
		"references_changed_truncated_kinds": "as references_changed",
		"thread_logins":                      "carried by message.created and message.answered events, absent on a delivery",
	}
	for _, part := range []struct {
		name     string
		of       string
		accepted []string
		standIn  []string
		object   func(event map[string]any) map[string]any
	}{
		{"the event", "model.Event", directMessageEventKeys, []string{contracts.ProtectedProjectsField}, func(event map[string]any) map[string]any { return event }},
		{"the message", "model.MessageEventPayload", directMessageKeys, []string{"payload_omitted"}, func(event map[string]any) map[string]any { return event["payload"].(map[string]any) }},
	} {
		written := dispatchWrites(t).Fields[part.of]
		if len(written) < 8 {
			t.Fatalf("%s: read %d JSON keys of %s, too few to be the type's", part.name, len(written), part.of)
		}
		for key, empty := range written {
			var event map[string]any
			if err := json.Unmarshal([]byte(directMessageEvent(t, reads)), &event); err != nil {
				t.Fatal(err)
			}
			if object := part.object(event); object[key] == nil {
				object[key] = empty
			}
			want := Whole
			reason, unsent := absent[key]
			if unsent {
				want = Withheld
			}
			if got := Judge(full("INFRA"), private, on(ownSubject, directDelivery(t, reads, event))); got.Answer != want {
				t.Errorf("%s: a direct message with the key %q of %s gets answer %d, error %v, want %d (a reason to leave the key out: %q)", part.name, key, part.of, got.Answer, got.Err, want, reason)
			}
		}
		for _, key := range part.accepted {
			if _, writes := written[key]; !writes && !slices.Contains(part.standIn, key) {
				t.Errorf("%s: a direct message may hold the key %q, which neither %s nor what Dispatch adds to a copy of it writes", part.name, key, part.of)
			}
		}
	}
}
