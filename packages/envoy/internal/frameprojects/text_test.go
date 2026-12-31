package frameprojects

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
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
		{"an agent's message that quotes a Dispatch event", stored(t, lane, "agent", comment), []string{"ACME"}, nil},
		{"a child's event whose child key is none", stored(t, lane, "dispatch", issueEvent("child.status", `"issue_key":"ACME-1",`, `{"child_key":"PRIV","from":"todo","to":"done"}`)), nil, ErrDispatchProjectUnread},
		{"a child's event of no issue", stored(t, lane, "dispatch", issueEvent("child.status", `"issue_key":null,"project":"ACME",`, `{"child_key":"PRIV-2","from":"todo","to":"done"}`)), nil, ErrDispatchProjectUnread},
		{"a Dispatch event that contradicts itself", stored(t, lane, "dispatch", issueEvent("issue.updated", `"issue_key":"PRIV-1","project":"ACME",`, `{}`)), nil, ErrDispatchProjectUnread},
		{"a Dispatch event whose issue key is none", stored(t, lane, "dispatch", issueEvent("issue.updated", `"issue_key":"PRIV","project":"ACME",`, `{}`)), nil, ErrDispatchProjectUnread},
		{"a person's direct message", stored(t, agent, "dispatch", `{"event":`+issueEvent("message.created", `"issue_key":null,`,
			`{"id":"5a660655-04ad-4ce0-8a9b-93dd03c412b7","issue_key":null,"author":{"kind":"user","id":"alice"},"body":"look","target":"session:ses_v","in_reply_to":null,"created_at":"2026-11-23T20:00:00Z","deliveries":[]}`)+
			`,"delivery":{"attempt":1,"mode":"steer"}}`), nil, ErrDispatchProjectUnread},
		{"Dispatch's announcement of its start", stored(t, "notifications.dispatch.server.started", "dispatch", `{"commit":"abc","started_at":"2026-12-21T00:00:00Z"}`), nil, ErrDispatchProjectUnread},
	} {
		got, err := Read(row.data).Projects()
		slices.Sort(got)
		if got = slices.Compact(got); !slices.Equal(got, row.want) || !errors.Is(err, row.err) || (err == nil) != (row.err == nil) {
			t.Errorf("%s: %q, %v, want %q, %v", row.name, got, err, row.want, row.err)
		}
	}
}
