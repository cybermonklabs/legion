package frameprojects

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	lane  = "notifications.role.ACME.reviewer"
	agent = "notifications.agent.ses_v"
)

func stored(t *testing.T, topic, source, payload string) []byte {
	t.Helper()
	data, err := json.Marshal(map[string]string{"topic": topic, "source": source, "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func issueEvent(kind, fields, payload string) string {
	return `{"type":"` + kind + `",` + fields + `"actor":{"kind":"user","id":"alice"},"payload":` + payload + `}`
}

func TestTheTextAloneSaysWhichProjectsARoleMessageNames(t *testing.T) {
	t.Parallel()
	comment := issueEvent("issue.updated", `"issue_key":"PRIV-1",`, `{"status":"done"}`)
	listing := func(list string) []byte {
		return stored(t, lane, "dispatch", issueEvent("issue.updated", `"issue_key":"PRIV-1","protected_projects":`+list+`,`, `{"status":"done"}`))
	}
	for _, row := range []struct {
		name string
		data []byte
		want []string
		err  error
	}{
		{"the lane of one project under the mark of another", []byte(`{"topic":"` + lane + `","role":"PRIV.reviewer"}`), []string{"ACME", "PRIV"}, nil},
		{"an agent subject under a mark", []byte(`{"topic":"` + agent + `","role":"PRIV.reviewer"}`), []string{"PRIV"}, nil},
		{"an issue's topic", []byte(`{"topic":"notifications.dispatch.issue.PRIV.PRIV-1.comment.created"}`), []string{"PRIV"}, nil},
		{"a private record's topic", []byte(`{"topic":"private.PRIV.notifications.dispatch.record.PRIV.PRIV-1.plan.recorded"}`), []string{"PRIV"}, nil},
		{"an agent subject and no mark", []byte(`{"topic":"notifications.agent.PRIV.ses_v","source":"agent"}`), nil, nil},
		{"a topic that stands twice", []byte(`{"topic":"` + lane + `","topic":"notifications.role.PRIV.reviewer"}`), nil, roleframe.ErrAmbiguousKey},
		{"a mark that stands twice", []byte(`{"topic":"` + lane + `","role":"ACME.reviewer","role":"PRIV.reviewer"}`), nil, roleframe.ErrAmbiguousKey},
		{"a source that stands twice", []byte(`{"topic":"` + lane + `","source":"agent","source":"dispatch"}`), nil, roleframe.ErrAmbiguousKey},
		{"a mark that is no text", []byte(`{"topic":"` + agent + `","role":7}`), nil, roleframe.ErrUnreadable},
		{"a mark that is no text beside a topic that can be read", []byte(`{"topic":"` + lane + `","role":7}`), nil, roleframe.ErrUnreadable},
		{"no JSON", []byte("a note for PRIV"), nil, roleframe.ErrUnreadable},
		{"a Dispatch event", stored(t, lane, "dispatch", comment), []string{"ACME", "PRIV"}, nil},
		{"a child's event", stored(t, lane, "dispatch", issueEvent("child.status", `"issue_key":"ACME-1",`, `{"child_key":"PRIV-2","from":"todo","to":"done"}`)), []string{"ACME", "PRIV"}, nil},
		{"an event that other projects protect", listing(`["HIDE","PRIV","SEAL"]`), []string{"ACME", "HIDE", "PRIV", "SEAL"}, nil},
		{"a child's event that a third project protects", stored(t, lane, "dispatch", issueEvent("child.status", `"issue_key":"ACME-1","protected_projects":["HIDE"],`,
			`{"child_key":"PRIV-2","from":"todo","to":"done"}`)), []string{"ACME", "HIDE", "PRIV"}, nil},
		{"an event whose list of protecting projects is empty", listing(`[]`), []string{"ACME", "PRIV"}, nil},
		{"an event whose list of protecting projects is null", listing(`null`), nil, ErrProtectedProjectsUnread},
		{"an event whose list of protecting projects is a text", listing(`"HIDE"`), nil, ErrProtectedProjectsUnread},
		{"an event that a number protects", listing(`["HIDE",7]`), nil, ErrProtectedProjectsUnread},
		{"an event that a word which is no project key protects", listing(`["HIDE","hide"]`), nil, ErrProtectedProjectsUnread},
		{"an event that nothing protects, in a list", listing(`[null]`), nil, ErrProtectedProjectsUnread},
		{"an event that asks for a project of the login", listing(`["HIDE","login:CORE,OPEN"]`), []string{"ACME", "HIDE", "PRIV"}, nil},
		{"an event that no login may have", listing(`["login:"]`), []string{"ACME", "PRIV"}, nil},
		{"an event that asks for a login by a word which is no project key", listing(`["login:core"]`), nil, ErrProtectedProjectsUnread},
		{"an event that asks for a login by keys out of order", listing(`["login:OPEN,CORE"]`), nil, ErrProtectedProjectsUnread},
		{"an event that asks for a login twice", listing(`["login:CORE","login:OPEN"]`), nil, ErrProtectedProjectsUnread},
		{"an agent's message that quotes a Dispatch event", stored(t, lane, "agent", comment), []string{"ACME"}, nil},
		{"a child's event whose child key is none", stored(t, lane, "dispatch", issueEvent("child.status", `"issue_key":"ACME-1",`, `{"child_key":"PRIV","from":"todo","to":"done"}`)), nil, ErrDispatchProjectUnread},
		{"a child's event of no issue", stored(t, lane, "dispatch", issueEvent("child.status", `"issue_key":null,"project":"ACME",`, `{"child_key":"PRIV-2","from":"todo","to":"done"}`)), nil, ErrDispatchProjectUnread},
		{"a Dispatch event that contradicts itself", stored(t, lane, "dispatch", issueEvent("issue.updated", `"issue_key":"PRIV-1","project":"ACME",`, `{}`)), nil, ErrDispatchProjectUnread},
		{"a Dispatch event whose issue key is none", stored(t, lane, "dispatch", issueEvent("issue.updated", `"issue_key":"PRIV","project":"ACME",`, `{}`)), nil, ErrDispatchProjectUnread},
		{"a person's direct message", stored(t, agent, "dispatch", directMessage(`"issue_key":null,`)), nil, ErrDispatchProjectUnread},
		{"Dispatch's announcement of its start", stored(t, "notifications.dispatch.server.started", "dispatch", `{"commit":"abc","started_at":"2026-12-21T00:00:00Z"}`), nil, ErrDispatchProjectUnread},
	} {
		got, err := Read(row.data).Projects()
		slices.Sort(got)
		if got = slices.Compact(got); !slices.Equal(got, row.want) || !errors.Is(err, row.err) || (err == nil) != (row.err == nil) {
			t.Errorf("%s: %q, %v, want %q, %v", row.name, got, err, row.want, row.err)
		}
	}
}

func directMessage(fields string) string {
	return `{"event":` + issueEvent("message.created", fields,
		`{"id":"5a660655-04ad-4ce0-8a9b-93dd03c412b7","issue_key":null,"author":{"kind":"user","id":"alice"},"body":"look","target":"session:ses_v","in_reply_to":null,"created_at":"2026-11-23T20:00:00Z","deliveries":[]}`) +
		`,"delivery":{"attempt":1,"mode":"steer"}}`
}

func TestAMessageSaysWhichProjectsProtectIt(t *testing.T) {
	t.Parallel()
	direct := func(member string) string { return directMessage(`"issue_key":null,` + member) }
	const listed = `"protected_projects":["HIDE","PRIV"],`
	const asking = `"protected_projects":["login:CORE,OPEN","HIDE"],`
	both := native.ProtectedProjects{Projects: []string{"HIDE", "PRIV"}}
	login := native.ProtectedProjects{Projects: []string{"HIDE"}, Login: "login:CORE,OPEN"}
	var none native.ProtectedProjects
	for _, row := range []struct {
		name string
		data []byte
		want native.ProtectedProjects
		err  error
	}{
		{"an event", stored(t, lane, "dispatch", issueEvent("issue.updated", `"issue_key":"PRIV-1",`+listed, `{}`)), both, nil},
		{"an event of no project beside its delivery", stored(t, agent, "dispatch", direct(listed)), both, nil},
		{"an event that asks for a login", stored(t, lane, "dispatch", issueEvent("issue.updated", `"issue_key":"PRIV-1",`+asking, `{}`)), login, nil},
		{"an event of no project that asks for a login", stored(t, agent, "dispatch", direct(asking)), login, nil},
		{"an event that no login may have", stored(t, agent, "dispatch", direct(`"protected_projects":["login:"],`)), native.ProtectedProjects{Login: "login:"}, nil},
		{"an event without a list", stored(t, agent, "dispatch", direct("")), none, nil},
		{"a comment that speaks of the member", stored(t, lane, "dispatch", issueEvent("comment.created", `"issue_key":"PRIV-1",`, `{"body":"what is protected_projects?"}`)), none, nil},
		{"an agent's message that quotes an event", stored(t, agent, "agent", direct(asking)), none, nil},
		{"no JSON", []byte("a note on protected_projects"), none, nil},
		{"a list that cannot be read", stored(t, agent, "dispatch", direct(`"protected_projects":"HIDE",`)), none, ErrProtectedProjectsUnread},
		{"a login entry that cannot be read", stored(t, agent, "dispatch", direct(`"protected_projects":["login:core"],`)), none, ErrProtectedProjectsUnread},
		{"a list that stands twice", stored(t, agent, "dispatch", direct(listed+listed)), none, roleframe.ErrAmbiguousKey},
		{"a source that stands twice", []byte(`{"source":"agent","source":"dispatch","payload":"protected_projects"}`), none, roleframe.ErrAmbiguousKey},
	} {
		got, err := ProtectedProjects(row.data)
		if !slices.Equal(got.Projects, row.want.Projects) || got.Login != row.want.Login || !errors.Is(err, row.err) || (err == nil) != (row.err == nil) {
			t.Errorf("%s: %q, %v, want %q, %v", row.name, got, err, row.want, row.err)
		}
	}
}
