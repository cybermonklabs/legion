package route

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var start = time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)

const maxFinishedBody = copyrules.MaxFinishedBody

const nonce = "0123456789abcdef0123456789abcdef"

type testRights struct{ context, projects string }

func rights(context string, projects ...string) testRights {
	return testRights{context: context, projects: strings.Join(projects, ",")}
}

func (r testRights) Context() string { return r.context }

func (r testRights) Projects() []string {
	if r.projects == "" {
		return nil
	}
	return strings.Split(r.projects, ",")
}

type entryText struct {
	Session     string   `json:"session"`
	Kind        string   `json:"kind"`
	Topics      []string `json:"topics,omitempty"`
	Context     string   `json:"context,omitempty"`
	Change      uint64   `json:"change,omitempty"`
	FirstSeq    uint64   `json:"first_seq,omitempty"`
	WriteID     string   `json:"write_id,omitempty"`
	WriteBefore string   `json:"write_before,omitempty"`
	Successor   string   `json:"successor,omitempty"`
	Projects    []string `json:"projects,omitempty"`
}

type fakeLists struct{}

func (fakeLists) DecodeList(_ string, _ map[string][]string, body []byte) (ListEntry, error) {
	var text entryText
	if err := json.Unmarshal(body, &text); err != nil {
		return ListEntry{}, err
	}
	e := ListEntry{Session: text.Session, Kind: text.Kind, Topics: text.Topics, Change: text.Change, FirstSeq: text.FirstSeq,
		WriteID: text.WriteID, WriteBefore: text.WriteBefore, Successor: text.Successor}
	if text.Context != "" {
		e.Rights = rights(text.Context, text.Projects...)
	}
	return e, nil
}

type fakeVisibility struct {
	answers map[string]Answer
	cut     map[string][]byte
	asked   []Judgement
}

func (f *fakeVisibility) Judge(j Judgement) visible.Verdict {
	f.asked = append(f.asked, j)
	answer, set := f.answers[j.Session]
	if !set {
		return visible.Verdict{Answer: Whole}
	}
	return visible.Verdict{Answer: answer, Data: f.cut[j.Session]}
}

type world struct {
	t     *testing.T
	s     *State
	vis   *fakeVisibility
	logID string
	seq   uint64
	at    int64
	write map[string]string
}

func newWorld(t *testing.T, opts ...Option) *world {
	vis := &fakeVisibility{answers: map[string]Answer{}, cut: map[string][]byte{}}
	return &world{t: t, s: New(fakeLists{}, vis, opts...), vis: vis, logID: "log-a", at: start.UnixNano(), write: map[string]string{}}
}

func (w *world) message(subject string, data []byte) Message {
	w.seq++
	w.at += int64(time.Second)
	return Message{LogID: w.logID, Seq: w.seq, StoredAt: w.at, Subject: subject, First: subject, Header: map[string][]string{}, Data: data}
}

func (w *world) apply(m Message) Verdict {
	w.t.Helper()
	v, err := w.s.Apply(m)
	if err != nil {
		w.t.Fatalf("Apply(%s at %d): %v", m.Subject, m.Seq, err)
	}
	return v
}

func (w *world) entry(e entryText) Verdict {
	w.t.Helper()
	if e.WriteID == "" {
		e.WriteID = fmt.Sprintf("write-%d", w.seq+1)
	}
	if e.WriteBefore == "" {
		e.WriteBefore = w.write[e.Session]
	}
	if e.Context == "" && e.Kind != EntryMoveBackEnd {
		e.Context = "ctx-" + e.Session
	}
	w.write[e.Session] = e.WriteID
	body, err := json.Marshal(e)
	if err != nil {
		w.t.Fatal(err)
	}
	return w.apply(w.message(native.SessionListPrefix+e.Session, body))
}

func (w *world) list(session string, topics ...string) Verdict {
	w.t.Helper()
	return w.entry(entryText{Session: session, Kind: EntryList, Topics: topics})
}

func (w *world) handover(from, to string) Verdict {
	w.t.Helper()
	return w.entry(entryText{Session: from, Kind: EntryHandover, Successor: to, Context: "ctx-" + from + "-handover"})
}

func (w *world) send(subject string) Verdict {
	w.t.Helper()
	return w.apply(w.message(subject, envelope(subject)))
}

func envelope(topic string, set ...any) []byte {
	fields := map[string]any{
		"event_id": "evt-1", "source": "agent", "source_event_id": "src-1", "topic": topic, "dedupe_key": "dedupe-1",
		"issued_at": 1798000000000, "payload_summary": "a summary", "trace_id": "trace-1", "payload": `{"text":"hello"}`,
	}
	for i := 0; i+1 < len(set); i += 2 {
		if set[i+1] == nil {
			delete(fields, set[i].(string))
			continue
		}
		fields[set[i].(string)] = set[i+1]
	}
	data, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return data
}

func laneBlock(msgID string) []byte {
	return []byte("NATS/1.0\r\nNats-Msg-Id: " + msgID + "\r\n\r\n")
}

func copied(v Verdict) []string {
	sessions := make([]string, 0, len(v.Copies))
	for _, c := range v.Copies {
		sessions = append(sessions, c.Session)
	}
	return sessions
}

func subagentSubject(parent string) string {
	return contracts.AgentTopicPrefix + contracts.TaskSubagentPrefix + base64.RawURLEncoding.EncodeToString([]byte(parent)) + "~child1"
}

type copyBodyText struct {
	FirstAt           int64             `json:"first_at"`
	PublicationDigest string            `json:"publication_digest"`
	Publisher         string            `json:"publisher"`
	MentionDedupeKeys map[string]string `json:"mention_dedupe_keys"`
	OriginSubject     string            `json:"origin_subject"`
	OriginProject     string            `json:"origin_project"`
	ProtectedProjects []string          `json:"protected_projects"`
	SourceProjects    []string          `json:"source_projects"`
	Body              string            `json:"body"`
}

func bodyOf(t *testing.T, c Copy) copyBodyText {
	t.Helper()
	var body copyBodyText
	if err := json.Unmarshal(c.Body, &body); err != nil {
		t.Fatalf("the copy body %q does not read: %v", c.Body, err)
	}
	return body
}

func gapOf(t *testing.T, c Copy) map[string]any {
	t.Helper()
	if c.Kind != KindGap {
		t.Fatalf("copy for %s is of kind %q, want a gap", c.Session, c.Kind)
	}
	var gap map[string]any
	if err := json.Unmarshal(c.Body, &gap); err != nil {
		t.Fatalf("the gap %q does not read: %v", c.Body, err)
	}
	return gap
}

func must(subject string, err error) string {
	if err != nil {
		panic(err)
	}
	return subject
}

var (
	dispatchA    = must(native.DispatchAgentSubject("ACME", "ses_a"))
	noticeA      = must(native.NoticeSubject("ACME", "ses_a"))
	mergeA       = must(native.MergeStateSubject("acme", "widgets", "7", "ses_a"))
	wakeA        = must(native.BrokerWakeSubject("ses_a"))
	instructionA = must(native.AgentInputSubject("acme", "ses_a", native.AgentInputInstruction))
	controlA     = must(native.AgentInputSubject("acme", "ses_a", native.AgentInputControl))
)

type directLane struct {
	name, subject string
	block         []byte
}

var directLanesOfA = []directLane{
	{"the agent subject in the old form", contracts.LegacyAgentSubject("ses_a"), nil},
	{"the agent subject under a project", contracts.AgentSubject("ACME", "ses_a"), nil},
	{"Dispatch's lane", dispatchA, nil},
	{"the notice lane", noticeA, laneBlock("notice.kept." + nonce)},
	{"the merge state", mergeA, nil},
	{"the broker's wake", wakeA, laneBlock("brokerwake." + nonce)},
	{"the daemon's instruction lane", instructionA, nil},
	{"the daemon's control on its lane", controlA, nil},
}

func TestDirectMailOfEachLaneReachesTheSessionItNames(t *testing.T) {
	t.Parallel()
	for _, lane := range directLanesOfA {
		t.Run(lane.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, InstructionsFrom(start))
			w.list("ses_a")
			w.list("ses_b")
			m := w.message(lane.subject, envelope(lane.subject))
			m.HeaderBlock = lane.block
			v := w.apply(m)
			if got := copied(v); !slices.Equal(got, []string{"ses_a"}) {
				t.Fatalf("copies for %v, want ses_a alone (verdict %+v)", got, v)
			}
			if c := v.Copies[0]; c.Kind != KindMessage || c.Context != "ctx-ses_a" || c.MessageID != idOf(t, m) || c.ListSeq != 1 {
				t.Errorf("copy = %+v, want a message judged by ses_a's list at 1 with the message's id", c)
			}
		})
	}
}

func TestAWideFollowOverAnotherSessionsLaneBringsNoneOfItsMail(t *testing.T) {
	t.Parallel()
	for _, lane := range directLanesOfA {
		t.Run(lane.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, InstructionsFrom(start))
			w.list("ses_a")
			w.list("ses_b", "notifications.>", "notifications.*.agent.>", "notifications.envoy.>", "notifications.github.>", "notifications.legion.>")
			m := w.message(lane.subject, envelope(lane.subject))
			m.HeaderBlock = lane.block
			if got := copied(w.apply(m)); !slices.Equal(got, []string{"ses_a"}) {
				t.Fatalf("copies for %v, want ses_a alone", got)
			}
		})
	}
	t.Run("a subject under a lane that names no session goes nowhere", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, InstructionsFrom(start))
		w.list("ses_b", "notifications.>")
		for _, subject := range []string{native.DispatchAgentPrefix + "ses_a", native.NoticePrefix + "ACME.bad.ses_a", contracts.AgentTopicPrefix + "ACME.x.ses_a", "notifications.legion.acme.input.v1.ses_a.unknown"} {
			if got := copied(w.send(subject)); len(got) != 0 {
				t.Errorf("%s: copies for %v, want none", subject, got)
			}
		}
	})
}

func TestASubagentsMailIsItsParentsDirectMail(t *testing.T) {
	t.Parallel()
	subject := subagentSubject("ses_p")
	t.Run("the parent gets it, and the copy keeps its subject", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_p")
		w.list("ses_b", "notifications.agent.>")
		v := w.send(subject)
		if got := copied(v); !slices.Equal(got, []string{"ses_p"}) {
			t.Fatalf("copies for %v, want the parent ses_p alone", got)
		}
		if body := bodyOf(t, v.Copies[0]); body.OriginSubject != subject {
			t.Errorf("origin_subject = %q, want the subagent's subject %q", body.OriginSubject, subject)
		}
		if asked := w.vis.asked[len(w.vis.asked)-1]; asked.Named != "ses_p" || asked.Session != "ses_p" {
			t.Errorf("visible was asked %+v, want ses_p named and judged", asked)
		}
	})
	t.Run("along the parent's chain", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_p")
		w.list("ses_q")
		w.handover("ses_p", "ses_q")
		if got := copied(w.send(subject)); !slices.Equal(got, []string{"ses_q"}) {
			t.Fatalf("copies for %v, want the parent's successor ses_q", got)
		}
	})
	t.Run("an ended parent's, by the rights in its end", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_p")
		w.entry(entryText{Session: "ses_p", Kind: EntryOwnEnd, Context: "ctx-end"})
		v := w.send(subject)
		if len(v.Copies) != 1 || v.Copies[0].Context != "ctx-end" {
			t.Fatalf("copies %+v, want one by the end's rights ctx-end", v.Copies)
		}
	})
	t.Run("a name that does not decode goes nowhere and is counted", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_p")
		w.list("ses_b", "notifications.agent.>")
		v := w.send(contracts.AgentTopicPrefix + contracts.TaskSubagentPrefix + "!!~child1")
		if len(v.Copies)+len(v.Dropped)+len(v.BeforeList)+len(v.Behind) != 0 {
			t.Errorf("verdict %+v, want nothing", v)
		}
		if got := w.s.Counts().SubagentUndecoded; got != 1 {
			t.Errorf("SubagentUndecoded = %d, want 1", got)
		}
	})
	t.Run("before the parent has a list it is reported, not copied", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		v := w.send(subject)
		if len(v.Copies) != 0 || !slices.Equal(v.BeforeList, []string{"ses_p"}) {
			t.Errorf("verdict %+v, want no copy and ses_p before its list", v)
		}
	})
}

func TestDirectMailOfAReplacedSessionGoesToTheEndOfItsChain(t *testing.T) {
	t.Parallel()
	t.Run("two links", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_a")
		w.list("ses_b")
		w.list("ses_c")
		w.handover("ses_a", "ses_b")
		w.handover("ses_b", "ses_c")
		if got := copied(w.send(dispatchA)); !slices.Equal(got, []string{"ses_c"}) {
			t.Fatalf("copies for %v, want ses_c", got)
		}
	})
	t.Run("with nothing of the sender but the id", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_a")
		w.list("ses_b")
		stored := envelope(agentA, "sender", map[string]any{"session_id": "ses_x", "title": "a title", "roles": []string{"legion-priv-priv-7-implementer"}})
		if got := bodyOf(t, w.apply(w.message(agentA, stored)).Copies[0]).Body; got != string(stored) {
			t.Errorf("the named session's copy holds %s, want the stored text %s", got, stored)
		}
		w.handover("ses_a", "ses_b")
		want := string(envelope(agentA, "sender", map[string]any{"session_id": "ses_x"}))
		w.vis.cut["ses_b"] = stored
		for _, answer := range []Answer{Whole, Cut} {
			w.vis.answers["ses_b"] = answer
			if got := bodyOf(t, w.apply(w.message(agentA, stored)).Copies[0]).Body; got != want {
				t.Errorf("answer %v: the successor's copy holds %s, want %s", answer, got, want)
			}
		}
	})
	t.Run("with the name of the session that it replaced", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t, withList(visible.PrivateList{State: visible.ListWhole, Projects: []string{"HIDE"}}))
		for _, id := range []string{"ses_a", "ses_b"} {
			w.entry(entryText{Session: id, Kind: EntryList, Projects: []string{"ACME"}})
		}
		w.handover("ses_a", "ses_b")
		v := w.apply(w.message(agentA, dispatchText(agentA, event("ACME", "comment.created", `{"id":"1","body":"See it.","ask_sessions":["ses_a","ses_x"]}`))))
		if got := copied(v); !slices.Equal(got, []string{"ses_b"}) {
			t.Fatalf("copies for %v, want ses_b", got)
		}
		if got := bodyOf(t, v.Copies[0]).Body; !strings.Contains(got, `\"ask_sessions\":[\"ses_a\"]`) {
			t.Errorf("the successor's copy holds %s, want ses_a alone asked", got)
		}
	})
	t.Run("with the projects that protect it", func(t *testing.T) {
		t.Parallel()
		hidden := []string{"HIDE"}
		w := newWorld(t, withList(visible.PrivateList{State: visible.ListWhole, Projects: hidden}))
		for _, id := range []string{"ses_a", "ses_b"} {
			w.entry(entryText{Session: id, Kind: EntryList, Projects: hidden})
		}
		w.handover("ses_a", "ses_b")
		said := directTo("ses_a", aPerson, "")
		protected := strings.Replace(said, `{"event":{`, `{"event":{"protected_projects":["HIDE"],`, 1)
		v := w.apply(w.message(agentA, envelope(agentA, "source", "dispatch", "payload", protected, "sender", map[string]any{"session_id": "ses_x", "roles": []string{"legion-hide-hide-7-implementer"}})))
		if got := copied(v); !slices.Equal(got, []string{"ses_b"}) {
			t.Fatalf("copies for %v, want ses_b", got)
		}
		got := bodyOf(t, v.Copies[0])
		if !slices.Equal(got.ProtectedProjects, hidden) {
			t.Errorf("the successor's copy names the protecting projects %q, want HIDE", got.ProtectedProjects)
		}
		if want := string(envelope(agentA, "source", "dispatch", "payload", said, "sender", map[string]any{"session_id": "ses_x"})); got.Body != want {
			t.Errorf("the successor's copy holds %s, want %s", got.Body, want)
		}
	})
	t.Run("to an end that has left the log, before its list", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_b")
		w.list("ses_a")
		w.handover("ses_a", "ses_b")
		w.at += entryLife - int64(2*time.Second)
		v := w.send(dispatchA)
		if len(v.Copies) != 0 || !slices.Equal(v.BeforeList, []string{"ses_b"}) {
			t.Errorf("verdict %+v, want no copy and ses_b before its list", v)
		}
	})
}

func TestAChainThatLeadsNowhereLeavesTheMailInTheNamedSessionsMailbox(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		build func(w *world)
	}{
		{"the next one's own handover is older", func(w *world) {
			w.list("ses_a")
			w.list("ses_b")
			w.list("ses_c")
			w.handover("ses_b", "ses_c")
			w.handover("ses_a", "ses_b")
		}},
		{"the next one is back on the old path", func(w *world) {
			w.list("ses_a")
			w.list("ses_b")
			w.handover("ses_a", "ses_b")
			w.entry(entryText{Session: "ses_b", Kind: EntryMoveBackEnd})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			row.build(w)
			v := w.send(dispatchA)
			if got := copied(v); !slices.Equal(got, []string{"ses_a"}) {
				t.Fatalf("copies for %v, want ses_a's own mailbox", got)
			}
			if c := v.Copies[0]; c.Context != "ctx-ses_a-handover" {
				t.Errorf("copy judged by %q, want the rights ses_a's handover repeats", c.Context)
			}
			if end, err := EndOf("ses_a", func(id string) (*ListEntry, error) { return w.s.sessions[id].current, nil }); err != nil || end != "ses_a" {
				t.Errorf("by the newest entries alone the chain ends at %q (%v), want ses_a", end, err)
			}
		})
	}
}

var agentInputKinds = []string{native.AgentInputInstruction, native.AgentInputControl}

func TestADaemonInstructionStaysWithTheSessionItNames(t *testing.T) {
	t.Parallel()
	for _, kind := range agentInputKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, InstructionsFrom(start))
			w.list("ses_a")
			w.list("ses_b")
			w.handover("ses_a", "ses_b")
			v := w.send(must(native.AgentInputSubject("acme", "ses_a", kind)))
			if got := copied(v); !slices.Equal(got, []string{"ses_a"}) {
				t.Fatalf("copies for %v, want ses_a's own mailbox", got)
			}
			if c := v.Copies[0]; c.Context != "ctx-ses_a-handover" {
				t.Errorf("copy judged by %q, want the rights ses_a's handover repeats", c.Context)
			}
		})
	}
}

func TestTheBorderOfDaemonInstructions(t *testing.T) {
	t.Parallel()
	for _, kind := range agentInputKinds {
		for _, row := range []struct {
			name   string
			opts   []Option
			drop   string
			counts Counts
		}{
			{"with no border, none is copied and each is counted", nil, DropNoBorder, Counts{NoBorder: 1}},
			{"stored before the border, not copied and counted", []Option{InstructionsFrom(start.Add(3 * time.Second))}, DropBeforeBorder, Counts{BeforeBorder: 1}},
			{"stored before a border in the year 9999, not copied and counted", []Option{InstructionsFrom(time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC))}, DropBeforeBorder, Counts{BeforeBorder: 1}},
			{"stored at the border, copied", []Option{InstructionsFrom(start.Add(2 * time.Second))}, "", Counts{}},
			{"stored after the border, copied", []Option{InstructionsFrom(start.Add(time.Second))}, "", Counts{}},
		} {
			t.Run(kind+": "+row.name, func(t *testing.T) {
				t.Parallel()
				w := newWorld(t, row.opts...)
				w.list("ses_a")
				v := w.send(must(native.AgentInputSubject("acme", "ses_a", kind)))
				if w.s.Counts() != row.counts {
					t.Errorf("counts %+v, want %+v", w.s.Counts(), row.counts)
				}
				if row.drop != "" {
					if len(v.Copies) != 0 || !slices.Equal(v.Dropped, []Drop{{Session: "ses_a", Reason: row.drop}}) {
						t.Errorf("verdict %+v, want ses_a dropped as %s", v, row.drop)
					}
					return
				}
				if got := copied(v); !slices.Equal(got, []string{"ses_a"}) || len(v.Dropped) != 0 {
					t.Errorf("verdict %+v, want a copy for ses_a", v)
				}
			})
		}
	}
}

func TestTopicsMatchByNATSWildcards(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		pattern, subject string
		match            bool
	}{
		{"notifications.team.alpha", "notifications.team.alpha", true},
		{"notifications.team.alpha", "notifications.team.beta", false},
		{"notifications.team.*", "notifications.team.alpha", true},
		{"notifications.team.*", "notifications.team.alpha.more", false},
		{"notifications.*.alpha.>", "notifications.team.alpha.x.y", true},
		{"notifications.team.>", "notifications.team.alpha.more", true},
		{"notifications.team.>", "notifications.team", false},
		{"notifications.team.alpha.>", "notifications.team.alpha", false},
		{"notifications.dispatch.issue.ACME-1", "notifications.dispatch.issue.ACME.ACME-1", true},
		{"notifications.dispatch.issue.ACME.ACME-1", "notifications.dispatch.issue.ACME-1", true},
		{"notifications.dispatch.issue.ACME-1.>", "notifications.dispatch.issue.ACME.ACME-1.task.changed", true},
		{"notifications.dispatch.issue.ACME.ACME-1.>", "notifications.dispatch.issue.ACME-1.task.changed", true},
		{"notifications.dispatch.issue.ACME-1.>", "notifications.dispatch.issue.ACME.ACME-2.task.changed", false},
		{"notifications.github.acme.widgets.*", "notifications.github.acme.widgets.push", true},
		{"notifications.github.acme.widgets.*", "notifications.github.acme.widgets.body", false},
		{"notifications.github.>", "notifications.github.acme.widgets.ci.workflow_run", false},
		{"notifications.github.acme.widgets.body", "notifications.github.acme.widgets.body", true},
		{"notifications.github.*.*.ci.>", "notifications.github.acme.widgets.ci.workflow_run", true},
	} {
		t.Run(row.pattern+" on "+row.subject, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_a", row.pattern)
			got := copied(w.send(row.subject))
			if want := row.match; (len(got) == 1) != want || len(got) > 1 {
				t.Errorf("copies for %v, want a copy %t", got, want)
			}
			w.list("ses_a", "notifications.elsewhere", row.pattern, row.pattern)
			w.list("ses_b", "notifications.elsewhere")
			at, followers := w.s.Followers(row.subject, w.at)
			if at != w.seq || (len(followers) == 1) != row.match || row.match && (followers[0].Session != "ses_a" || !slices.Equal(followers[0].Topics, []string{row.pattern, row.pattern})) {
				t.Errorf("at %d the followers are %+v, want at %d ses_a alone by each of its topics that match: %t", at, followers, w.seq, row.match)
			}
		})
	}
}

func TestAListCountsOnlyFromItsOwnNumber(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.s.Load([]ListEntry{
		{Session: "ses_a", Kind: EntryList, Rights: rights("ctx-old"), Seq: 3, WriteID: "w3"},
		{Session: "ses_a", Kind: EntryList, Topics: []string{"notifications.team.alpha"}, Rights: rights("ctx-new"), Seq: 10, WriteID: "w10"},
	})
	w.seq = 4
	if v := w.send(dispatchA); len(v.Copies) != 1 || v.Copies[0].Context != "ctx-old" {
		t.Fatalf("direct mail at 5 copied as %+v, want one by the list at 3", v.Copies)
	}
	if got := copied(w.send("notifications.team.alpha")); len(got) != 0 {
		t.Fatalf("the topic at 6 copied for %v, want none: the list that follows it counts from 10", got)
	}
	w.seq = 10
	if v := w.send("notifications.team.alpha"); len(v.Copies) != 1 || v.Copies[0].Context != "ctx-new" {
		t.Fatalf("the topic at 11 copied as %+v, want one by the list at 10", v.Copies)
	}
}

func TestAWaitingListCountsWhateverTheMessageAtItsNumberIs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		at   func(w *world)
	}{
		{"an ordinary message", func(w *world) { w.send("notifications.team.beta") }},
		{"another session's list", func(w *world) { w.list("ses_b", "notifications.team.beta") }},
		{"another session's end", func(w *world) { w.entry(entryText{Session: "ses_b", Kind: EntryOwnEnd}) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.seq = 10
			w.s.Load([]ListEntry{{Session: "ses_a", Kind: EntryList, Topics: []string{"notifications.team.alpha"}, Rights: rights("ctx-a"), Seq: 11, WriteID: "write-a"}})
			row.at(w)
			if got := copied(w.send("notifications.team.alpha")); !slices.Equal(got, []string{"ses_a"}) {
				t.Errorf("a list counts from 11, where %s stands: the message at 12 is copied for %v, want ses_a", row.name, got)
			}
		})
	}
}

func TestAnOwnEndEndsTopicsButNotDirectNames(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.list("ses_a", "notifications.team.alpha")
	w.entry(entryText{Session: "ses_a", Kind: EntryOwnEnd, Topics: []string{"notifications.team.alpha"}})
	if got := copied(w.send("notifications.team.alpha")); len(got) != 0 {
		t.Errorf("the topic copied for %v after the end, want none", got)
	}
	if got := copied(w.send(dispatchA)); !slices.Equal(got, []string{"ses_a"}) {
		t.Errorf("direct mail copied for %v after the end, want ses_a", got)
	}
}

func TestAnEntryCountsForTheLogsAgeAndNoLonger(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.list("ses_a")
	w.entry(entryText{Session: "ses_a", Kind: EntryOwnEnd})
	ended := w.at
	w.at = ended + entryLife - 2*int64(time.Second)
	if got := copied(w.send(dispatchA)); !slices.Equal(got, []string{"ses_a"}) {
		t.Fatalf("copies for %v a second before the end's age, want ses_a", got)
	}
	if got := copied(w.send(dispatchA)); len(got) != 0 {
		t.Fatalf("copies for %v at the end's age, want none", got)
	}
}

func TestAHandoverEndsTheReplacedSessionsTopics(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.list("ses_a", "notifications.team.alpha")
	w.list("ses_b")
	w.entry(entryText{Session: "ses_a", Kind: EntryHandover, Successor: "ses_b", Topics: []string{"notifications.team.alpha"}})
	if got := copied(w.send("notifications.team.alpha")); len(got) != 0 {
		t.Errorf("the replaced session's topic copied for %v, want none", got)
	}
}

func TestAMoveBackEndsDirectMail(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.list("ses_a")
	w.entry(entryText{Session: "ses_a", Kind: EntryMoveBackEnd})
	if v := w.send(dispatchA); len(v.Copies)+len(v.Dropped)+len(v.BeforeList) != 0 {
		t.Errorf("verdict %+v, want nothing: the session is on the old path", v)
	}
}

func TestASessionNamedTwiceGetsOneCopy(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.list("ses_a", "notifications.team.alpha", "notifications.team.>", "notifications.*.alpha")
	if got := copied(w.send("notifications.team.alpha")); !slices.Equal(got, []string{"ses_a"}) {
		t.Errorf("copies for %v, want one for ses_a", got)
	}
}

func TestVisiblesAnswers(t *testing.T) {
	t.Parallel()
	cut := envelope("notifications.team.alpha", "payload", `{"text":"cut"}`)
	for _, row := range []struct {
		answer Answer
		want   func(t *testing.T, v Verdict)
	}{
		{NotNow, func(t *testing.T, v Verdict) {
			if len(v.Copies) != 0 || !slices.Equal(v.Behind, []string{"ses_a"}) {
				t.Errorf("verdict %+v, want ses_a behind and no copy", v)
			}
		}},
		{Withheld, func(t *testing.T, v Verdict) {
			if len(v.Copies) != 0 || !slices.Equal(v.Dropped, []Drop{{Session: "ses_a", Reason: DropWithheld}}) {
				t.Errorf("verdict %+v, want ses_a dropped as withheld", v)
			}
		}},
		{AnotherSession, func(t *testing.T, v Verdict) {
			if len(v.Copies) != 0 || !slices.Equal(v.Dropped, []Drop{{Session: "ses_a", Reason: DropAnotherSession}}) {
				t.Errorf("verdict %+v, want ses_a dropped as another session's", v)
			}
		}},
		{Cut, func(t *testing.T, v Verdict) {
			if len(v.Copies) != 1 || bodyOf(t, v.Copies[0]).Body != string(cut) {
				t.Errorf("copies %+v, want one whose body is the cut text", v.Copies)
			}
		}},
	} {
		t.Run(fmt.Sprint(row.answer), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_a", "notifications.team.alpha")
			w.vis.answers["ses_a"], w.vis.cut["ses_a"] = row.answer, cut
			row.want(t, w.send("notifications.team.alpha"))
		})
	}
}

func TestForgedMessagesGetNoCopy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		opts    []Option
		subject string
		block   []byte
		data    []byte
		forged  string
	}{
		{"a notice with no header block", nil, noticeA, nil, envelope(noticeA), "lane_message_id"},
		{"a notice in a direct get's answer", nil, noticeA, []byte("NATS/1.0\r\nNats-Msg-Id: notice.kept." + nonce + "\r\nNats-Stream: KV_x\r\n\r\n"), envelope(noticeA), "lane_direct_get"},
		{"a team's message that is no JSON", nil, "notifications.team.alpha", nil, []byte("hello"), copyrules.ForgedTopic},
		{"a wake in no writer's form", nil, wakeA, laneBlock("brokerwake.short"), envelope(wakeA), "lane_message_id"},
		{"Dispatch stated off its lane, sources checked", []Option{CheckSources()}, "notifications.team.alpha", nil, envelope("notifications.team.alpha", "source", "dispatch"), native.ForgedSourceReason},
		{"Dispatch stated off its lane, sources not checked", nil, "notifications.team.alpha", nil, envelope("notifications.team.alpha", "source", "dispatch"), ""},
		{"Dispatch on its own lane, sources checked", []Option{CheckSources()}, dispatchA, nil, envelope(dispatchA, "source", "dispatch"), ""},
		{"the daemon on its own lane, sources checked", []Option{CheckSources(), InstructionsFrom(time.Unix(0, 0))}, instructionA, nil, envelope(instructionA, "source", "legion-daemon"), ""},
		{"the daemon stated off its lane, sources checked", []Option{CheckSources()}, "notifications.team.alpha", nil, envelope("notifications.team.alpha", "source", "legion-daemon"), native.ForgedSourceReason},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, row.opts...)
			w.list("ses_a", "notifications.team.alpha")
			m := w.message(row.subject, row.data)
			m.HeaderBlock = row.block
			v := w.apply(m)
			if v.Forged != row.forged {
				t.Fatalf("Forged = %q, want %q", v.Forged, row.forged)
			}
			if forged := row.forged != ""; forged == (len(v.Copies) != 0) || len(v.Dropped) != 0 {
				t.Errorf("copies %+v and drops %+v for a message forged %t", v.Copies, v.Dropped, forged)
			}
		})
	}
}

func TestTheSourceCheckPassesWhatEnvoyWritesForNoSession(t *testing.T) {
	t.Parallel()
	const wake = "notifications.legion.wake"
	for _, row := range []struct{ name, source, subject, first, forged string }{
		{name: "a wake report", source: "envoy", subject: wake},
		{name: "a wake report of a project", source: "envoy", subject: "notifications.legion.acme.wake"},
		{name: "a report of a role's message", source: "envoy", subject: "notifications.legion.acme.reports"},
		{name: "a delivery that failed", source: "envoy", subject: "notifications.envoy.exceptions.notifications.team.alpha"},
		{name: "a wake report stated as Dispatch's", source: "dispatch", subject: wake, forged: native.ForgedSourceReason},
		{name: "a rate report stated as Envoy's", source: "envoy", subject: "notifications.envoy.github_rate.none", forged: native.ForgedSourceReason},
		{name: "Dispatch's mail for a session stated as Envoy's", source: "envoy", subject: dispatchA, forged: native.ForgedSourceReason},
		{name: "an instruction stated as Envoy's", source: "envoy", subject: instructionA, forged: native.ForgedSourceReason},
		{name: "a wake report on a session's own name", source: "envoy", subject: agentA, first: wake, forged: native.ForgedSourceReason},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t, CheckSources(), InstructionsFrom(time.Unix(0, 0)))
			w.list("ses_a", "notifications.>")
			m := w.message(row.subject, envelope(row.subject, "source", row.source))
			m.First = cmp.Or(row.first, row.subject)
			v := w.apply(m)
			if v.Forged != row.forged || len(v.Copies) != 0 || len(v.Dropped) != 0 {
				t.Errorf("%s: refused as %q with %d copies and %d drops, want %q and none", row.name, v.Forged, len(v.Copies), len(v.Dropped), row.forged)
			}
		})
	}
}

func TestRouteKeepsTheTopicsOfTheSessionsThatTopicsOfNames(t *testing.T) {
	t.Parallel()
	const topic = "notifications.team.alpha"
	w := newWorld(t, TopicsOf(func(id string) bool { return id != "ses_other" }))
	own := map[string]bool{"ses_a": true}
	w.s.Owns(func(id string) bool { return own[id] })
	for _, id := range []string{"ses_a", "ses_joins", "ses_other"} {
		w.list(id, topic)
	}
	first := *w.s.sessions["ses_joins"].current
	w.list("ses_joins", topic)
	followers := w.s.index.matchPublic(nil, topic)
	slices.Sort(followers)
	if !slices.Equal(followers, []string{"ses_a", "ses_joins"}) {
		t.Errorf("the index names %v, want the two sessions whose topics route keeps", followers)
	}
	if kept := w.s.sessions["ses_other"].current.Topics; kept != nil {
		t.Errorf("route keeps the topics %v of another slice's session", kept)
	}
	own["ses_joins"] = true
	w.s.Load([]ListEntry{first})
	if got := copied(w.send(topic)); !slices.Equal(got, []string{"ses_a", "ses_joins"}) {
		t.Errorf("copies for %v, want one for the session that joins after its list was renewed, too", got)
	}
}

func TestOwnsLimitsWhatRouteDecidesToTheSlicesSessions(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.s.Owns(func(id string) bool { return id == "ses_a" })
	w.list("ses_a", "notifications.team.alpha")
	w.list("ses_b", "notifications.team.alpha")
	w.list("ses_c", "notifications.team.alpha")
	w.vis.answers["ses_c"] = NotNow
	v := w.send("notifications.team.alpha")
	if got := copied(v); !slices.Equal(got, []string{"ses_a"}) || len(v.Behind) != 0 {
		t.Errorf("verdict %+v, want a copy for ses_a alone", v)
	}
	w.handover("ses_b", "ses_a")
	if got := copied(w.send(must(native.DispatchAgentSubject("ACME", "ses_b")))); !slices.Equal(got, []string{"ses_a"}) {
		t.Errorf("copies for %v, want ses_b's mail in ses_a's mailbox across slices", got)
	}
}

func TestAnyEventIDGivesAMessageWithTheMessagesID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, id string }{
		{"256 bytes", strings.Repeat("e", 256)},
		{"257 bytes", strings.Repeat("e", 257)},
		{"a space", "evt 1"},
		{"a letter past ASCII", "evté"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_a", "notifications.team.alpha")
			m := w.message("notifications.team.alpha", envelope("notifications.team.alpha", "event_id", row.id))
			v := w.apply(m)
			if len(v.Copies) != 1 {
				t.Fatalf("copies %+v, want one", v.Copies)
			}
			if c := v.Copies[0]; c.Kind != KindMessage || c.MessageID != idOf(t, m) {
				t.Errorf("copy %+v, want a message with the message's id", c)
			}
		})
	}
}

func notUTF8(topic string) []byte {
	return bytes.Replace(envelope(topic), []byte("hello"), []byte("hell\xff"), 1)
}

func TestAMessageOfWhichNoCopyCanBeMadeIsDropped(t *testing.T) {
	t.Parallel()
	const push, updated, team = "notifications.github.acme.widgets.push", "notifications.dispatch.project.ACME.updated", "notifications.team.alpha"
	for _, row := range []struct {
		name, subject, first string
		data                 []byte
		says                 string
	}{
		{"an event id alone", push, push, []byte(`{"event_id":"evt-1"}`), "malformed envelope"},
		{"no event id", push, push, envelope(push, "event_id", nil), "event_id"},
		{"an empty event id", push, push, envelope(push, "event_id", ""), "event_id"},
		{"a text that is no JSON", updated, updated, []byte("hello"), "not JSON"},
		{"a text that is not UTF-8", updated, updated, notUTF8(updated), "not UTF-8"},
		{"a team's message that is not UTF-8", team, team, notUTF8(team), "not UTF-8"},
		{"a first name longer than a subject can be", agentA, longestFirstName + "s", envelope(agentA), "first_subject"},
		{"a first name with a control character", agentA, agentB + "\x01", envelope(agentA), "first_subject"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_a", row.subject)
			m := w.message(row.subject, row.data)
			m.First = row.first
			v := w.apply(m)
			if len(v.Copies) != 0 || v.Forged != "" || len(v.Dropped) != 1 || v.Dropped[0].Session != "ses_a" || v.Dropped[0].Reason != DropUnreadable {
				t.Fatalf("%s: copies for %v, %d dropped and forged %q, want ses_a dropped as unreadable", row.name, copied(v), len(v.Dropped), v.Forged)
			}
			if err := v.Dropped[0].Err; err == nil || !strings.Contains(err.Error(), row.says) {
				t.Errorf("%s: the drop's error is %v, want one that names %q", row.name, err, row.says)
			}
		})
	}
}

func TestAListWhoseChainBrokeGivesAGap(t *testing.T) {
	t.Parallel()
	t.Run("an entry that follows another than the one route holds", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_a")
		v := w.entry(entryText{Session: "ses_a", Kind: EntryList, WriteBefore: "write-lost", Context: "ctx-later"})
		if len(v.Copies) != 1 {
			t.Fatalf("copies %+v, want one gap", v.Copies)
		}
		gap := gapOf(t, v.Copies[0])
		if want := map[string]any{"reason": "list_chain_broken", "since": float64(w.at / 1e6)}; fmt.Sprint(gap) != fmt.Sprint(want) {
			t.Errorf("gap %v, want %v", gap, want)
		}
		if c := v.Copies[0]; c.Session != "ses_a" || c.Context != "ctx-later" {
			t.Errorf("gap %+v, want it in ses_a's mailbox under the new entry's rights", c)
		}
	})
	t.Run("into the mailbox at the end of the chain", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_b")
		w.list("ses_a")
		v := w.entry(entryText{Session: "ses_a", Kind: EntryHandover, Successor: "ses_b", WriteBefore: "write-lost"})
		if got := copied(v); !slices.Equal(got, []string{"ses_b"}) || v.Copies[0].Kind != KindGap {
			t.Errorf("copies %+v, want a gap for ses_b", v.Copies)
		}
	})
	t.Run("the same entry written back", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_a")
		if v := w.entry(entryText{Session: "ses_a", Kind: EntryList, WriteID: w.write["ses_a"], WriteBefore: "write-older"}); len(v.Copies) != 0 {
			t.Errorf("copies %+v, want none for a repeat", v.Copies)
		}
		if v := w.send(dispatchA); len(v.Copies) != 1 || v.Copies[0].ListSeq != 2 {
			t.Errorf("copies %+v, want one naming the repeat's own first writing 2 (fake decoder sets none)", v.Copies)
		}
	})
	t.Run("an entry that follows the one route holds", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_a")
		if v := w.list("ses_a", "notifications.team.alpha"); len(v.Copies) != 0 {
			t.Errorf("copies %+v, want none", v.Copies)
		}
	})
	t.Run("a renewal after an old sending landed on a lost number", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.s.Load([]ListEntry{{Session: "ses_a", Kind: EntryList, Rights: rights("ctx-old"), Seq: 5, WriteID: "write-old-sending"}})
		w.seq = 9
		v := w.entry(entryText{Session: "ses_a", Kind: EntryList, WriteID: "write-newer", WriteBefore: "write-lost", FirstSeq: 7})
		if len(v.Copies) != 1 || gapOf(t, v.Copies[0])["reason"] != "list_chain_broken" {
			t.Errorf("copies %+v, want a list_chain_broken gap", v.Copies)
		}
	})
	t.Run("once told lost, the next break makes no second gap", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_a")
		w.s.ToldLost("ses_a")
		if v := w.entry(entryText{Session: "ses_a", Kind: EntryList, WriteBefore: "write-lost"}); len(v.Copies) != 0 {
			t.Errorf("copies %+v, want no gap for a loss already told", v.Copies)
		}
		if v := w.entry(entryText{Session: "ses_a", Kind: EntryList, WriteBefore: "write-lost-again"}); len(v.Copies) != 1 {
			t.Errorf("copies %+v, want a gap for a later break", v.Copies)
		}
	})
}

func TestASessionNewToFanoutComparesNoEarlierEntry(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	if v := w.entry(entryText{Session: "ses_a", Kind: EntryList, WriteBefore: "write-before-fan-out"}); len(v.Copies) != 0 {
		t.Errorf("copies %+v, want none", v.Copies)
	}
}

func TestAListEntryRouteCannotReadIsAnError(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, subject, body string }{
		{"no entry", native.SessionListPrefix + "ses_a", "not json"},
		{"another session's entry", native.SessionListPrefix + "ses_a", `{"session":"ses_b","kind":"list","context":"c"}`},
		{"no rights", native.SessionListPrefix + "ses_a", `{"session":"ses_a","kind":"list"}`},
		{"a kind route does not know", native.SessionListPrefix + "ses_a", `{"session":"ses_a","kind":"later","context":"c"}`},
		{"a handover to nobody", native.SessionListPrefix + "ses_a", `{"session":"ses_a","kind":"handover","context":"c"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			if _, err := w.s.Apply(w.message(row.subject, []byte(row.body))); err == nil {
				t.Errorf("Apply took %s", row.body)
			}
		})
	}
}

func TestAnEntryThatDropsAProjectGivesAProjectRemovedWord(t *testing.T) {
	t.Parallel()
	removing := func(t *testing.T, w *world, session string, projects ...string) (Verdict, Message) {
		t.Helper()
		body, err := json.Marshal(entryText{Session: session, Kind: EntryList, Context: "ctx-" + session, Projects: projects, WriteID: "write-removing", WriteBefore: w.write[session]})
		if err != nil {
			t.Fatal(err)
		}
		w.write[session] = "write-removing"
		m := w.message(native.SessionListPrefix+session, body)
		return w.apply(m), m
	}
	t.Run("one of two projects dropped, one word", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.entry(entryText{Session: "ses_a", Kind: EntryList, Projects: []string{"ACME", "BETA"}})
		v, m := removing(t, w, "ses_a", "ACME")
		if len(v.Copies) != 1 {
			t.Fatalf("copies %+v, want one word", v.Copies)
		}
		c := v.Copies[0]
		if c.Session != "ses_a" || c.Kind != KindProjectRemoved || c.Context != "ctx-ses_a" || c.ListSeq != m.Seq || c.MessageID != projectRemovedID("ses_a", "BETA", "write-removing") {
			t.Errorf("word %+v, want ses_a's project_removed naming the removing entry %d with its marker id", c, m.Seq)
		}
		body, err := native.DecodeRemovalBody(c.Body)
		if err != nil {
			t.Fatalf("the word's body %s does not read: %v", c.Body, err)
		}
		if want := (native.RemovalBody{FirstAt: uint64(m.StoredAt / 1e6), OriginProject: "BETA"}); body != want {
			t.Errorf("word body %+v, want %+v", body, want)
		}
		again := newWorld(t)
		again.entry(entryText{Session: "ses_a", Kind: EntryList, Projects: []string{"ACME", "BETA"}})
		if v, _ := removing(t, again, "ses_a", "ACME"); len(v.Copies) != 1 || v.Copies[0].MessageID != c.MessageID {
			t.Errorf("the same entry read again gives %+v, want the same message id %s", v.Copies, c.MessageID)
		}
	})
	t.Run("both projects kept, no word", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.entry(entryText{Session: "ses_a", Kind: EntryList, Projects: []string{"ACME", "BETA"}})
		if v, _ := removing(t, w, "ses_a", "BETA", "ACME"); len(v.Copies) != 0 {
			t.Errorf("copies %+v, want none", v.Copies)
		}
	})
	t.Run("into the mailbox at the end of the chain", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_b")
		w.entry(entryText{Session: "ses_a", Kind: EntryList, Projects: []string{"ACME", "BETA"}})
		v := w.entry(entryText{Session: "ses_a", Kind: EntryHandover, Successor: "ses_b", Projects: []string{"ACME"}})
		if got := copied(v); !slices.Equal(got, []string{"ses_b"}) || v.Copies[0].Kind != KindProjectRemoved {
			t.Errorf("copies %+v, want the word in ses_b's mailbox", v.Copies)
		}
	})
}

func TestTheCopyBodyHoldsTheMessagesFields(t *testing.T) {
	t.Parallel()
	subject := "notifications.dispatch.project.ACME.updated"
	data := envelope(subject, "mention_dedupe_keys", map[string]string{"ses_b": "mention-b", "no session": "mention-c"}, "sender", map[string]string{"session_id": "ses_sender"})
	w := newWorld(t)
	w.list("ses_a", subject)
	m := w.message(subject, data)
	m.Header = map[string][]string{"Nats-Msg-Id": {"msg-1"}}
	v := w.apply(m)
	if len(v.Copies) != 1 {
		t.Fatalf("copies %+v, want one", v.Copies)
	}
	digest, err := native.ComputePublicationDigest("ses_sender", native.MsgIDPublicationID("msg-1"), subject)
	if err != nil {
		t.Fatal(err)
	}
	want := copyBodyText{
		FirstAt: m.StoredAt / 1e6, PublicationDigest: digest.String(), Publisher: "dispatch",
		MentionDedupeKeys: map[string]string{"ses_b": "mention-b"}, OriginSubject: subject, OriginProject: "ACME", Body: string(data),
	}
	if got := bodyOf(t, v.Copies[0]); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("copy body\n%+v\nwant\n%+v", got, want)
	}
}

func TestTheCopyBodyLeavesGitHubsBodyOut(t *testing.T) {
	t.Parallel()
	subject := "notifications.github.acme.widgets.push"
	w := newWorld(t)
	w.list("ses_a", subject)
	stored := string(envelope(subject, "github_body", `{"ref":"main"}`, "github_event", "push"))
	want := string(envelope(subject, "github_event", "push"))
	for _, name := range []string{`"github_body"`, `"github\u005fbody"`} {
		v := w.apply(w.message(subject, []byte(strings.Replace(stored, `"github_body"`, name, 1))))
		if len(v.Copies) != 1 {
			t.Fatalf("copies %+v of a message with the field %s, want one", v.Copies, name)
		}
		if body := bodyOf(t, v.Copies[0]).Body; body != want {
			t.Errorf("the copy of a message with the field %s holds %s, want %s", name, body, want)
		}
	}
}

func kinds(v Verdict) []string {
	var kinds []string
	for _, c := range v.Copies {
		kinds = append(kinds, c.Kind)
	}
	return kinds
}

func paddedBy(t *testing.T, size int64, text func(pad string) []byte) []byte {
	t.Helper()
	bare, _ := copyrules.FinishedText(text(""))
	data := text(strings.Repeat("x", int(size-bare)))
	if got, _ := copyrules.FinishedText(data); got != size {
		t.Fatalf("the padded text measures %d, want %d", got, size)
	}
	return data
}

func paddedTo(t *testing.T, subject string, size int64, set ...any) []byte {
	t.Helper()
	return paddedBy(t, size, func(pad string) []byte { return envelope(subject, append(slices.Clone(set), "payload", pad)...) })
}

func TestTheSizeBoundMakesAWordInPlaceOfTheText(t *testing.T) {
	t.Parallel()
	subject := "notifications.dispatch.project.ACME.updated"
	t.Run("at the bound, the message", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_a", subject)
		v := w.apply(w.message(subject, paddedTo(t, subject, maxFinishedBody)))
		if len(v.Copies) != 1 || v.Copies[0].Kind != KindMessage {
			t.Fatalf("copies %+v, want one message", v.Copies)
		}
	})
	t.Run("one byte past it, the word", func(t *testing.T) {
		t.Parallel()
		w := newWorld(t)
		w.list("ses_a", subject)
		data := paddedTo(t, subject, maxFinishedBody+1)
		m := w.message(subject, data)
		v := w.apply(m)
		if len(v.Copies) != 1 || v.Copies[0].Kind != KindTooLarge || v.Copies[0].MessageID != idOf(t, m) {
			t.Fatalf("copies %+v, want one too_large word with the message's id", v.Copies)
		}
		body := bodyOf(t, v.Copies[0])
		if body.OriginProject != "ACME" || body.OriginSubject != subject || body.Publisher != "dispatch" {
			t.Errorf("word body %+v, want the message's own origin and publisher", body)
		}
		word := readWord(t, body.Body)
		if word.Source != "envoy" || word.Topic != subject {
			t.Errorf("word envelope %+v, want envoy's word on the message's topic", word)
		}
		payload := wordPayload(t, word)
		for name, want := range map[string]any{"reason": "too_large", "event_id": "evt-1", "original_topic": subject, "stream_seq": float64(m.Seq), "size": float64(len(data)), "frame_size": float64(maxFinishedBody + 1), "max_payload": float64(maxFinishedBody), "payload_summary": "a summary"} {
			if got := payload[name]; got != want {
				t.Errorf("word payload %s = %v, want %v", name, got, want)
			}
		}
	})
}

func TestTheWordTellsOfTheTextThatGoesOutAlone(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.acme.my_lib.push.branch.main"
	text := func(repo, pad string) []byte {
		return envelope(subject, "payload", `{"repo":"`+repo+`","text":"`+pad+`"}`, "mention_dedupe_keys", map[string]string{"ses_b": "mention-b", "no session": "mention-c"})
	}
	shown := paddedBy(t, maxFinishedBody+1, func(pad string) []byte { return text("acme/my.lib", pad) })
	pad := strings.Repeat("x", 2*maxFinishedBody)
	for _, row := range []struct {
		name   string
		answer Answer
		stored []byte
	}{
		{"the whole text", Whole, shown},
		{"a text without the body that GitHub sent", Whole, bytes.Replace(shown, []byte(`"issued_at"`), []byte(`"github_body":"`+pad+`","issued_at"`), 1)},
		{"the part that the session may see", Cut, text("acme/hidden", pad)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.list("ses_a", subject)
			w.vis.answers["ses_a"], w.vis.cut["ses_a"] = row.answer, shown
			v := w.apply(w.message(subject, row.stored))
			if len(v.Copies) != 1 || v.Copies[0].Kind != KindTooLarge {
				t.Fatalf("%s: copies of the kinds %v, want one word", row.name, kinds(v))
			}
			body := bodyOf(t, v.Copies[0])
			payload := wordPayload(t, readWord(t, body.Body))
			for name, want := range map[string]any{"size": float64(len(shown)), "frame_size": float64(maxFinishedBody + 1), "repo": "acme/my.lib"} {
				if got := payload[name]; got != want {
					t.Errorf("%s: the word's %s = %v, want %v", row.name, name, got, want)
				}
			}
			if !maps.Equal(body.MentionDedupeKeys, map[string]string{"ses_b": "mention-b"}) {
				t.Errorf("%s: the word's mention keys = %v, want the one of a session", row.name, body.MentionDedupeKeys)
			}
		})
	}
}

func readWord(t *testing.T, text string) contracts.Envelope {
	t.Helper()
	word, err := listenerwire.DecodeEnvelope([]byte(text))
	if err != nil {
		t.Fatalf("the word %s does not read: %v", text, err)
	}
	if err := word.Validate(); err != nil {
		t.Errorf("the word %s is no valid envelope: %v", text, err)
	}
	return word
}

func wordPayload(t *testing.T, word contracts.Envelope) map[string]any {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(word.Payload), &payload); err != nil {
		t.Fatalf("the word's payload %s does not read: %v", word.Payload, err)
	}
	return payload
}

func TestAMessageForASessionWithoutAListNamesWhomToWake(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		build   func(*world)
		subject string
		want    string
	}{
		{"never a list", func(*world) {}, dispatchA, "ses_a"},
		{"on its agent subject", func(*world) {}, agentA, "ses_a"},
		{"a list in force", func(w *world) { w.list("ses_a") }, dispatchA, ""},
		{"its own end", func(w *world) {
			w.list("ses_a")
			w.entry(entryText{Session: "ses_a", Kind: EntryOwnEnd})
		}, dispatchA, ""},
		{"a list that ended by its age", func(w *world) { w.list("ses_a"); w.at += entryLife }, dispatchA, "ses_a"},
		{"moved back", func(w *world) {
			w.list("ses_a")
			w.entry(entryText{Session: "ses_a", Kind: EntryMoveBackEnd})
		}, dispatchA, "ses_a"},
		{"replaced by one whose list has ended", func(w *world) {
			w.list("ses_b")
			w.list("ses_a")
			w.handover("ses_a", "ses_b")
			w.at += entryLife - 2*int64(time.Second)
		}, dispatchA, "ses_b"},
		{"a subagent's", func(*world) {}, subagentSubject("ses_a"), ""},
		{"on a topic", func(*world) {}, "notifications.team.alpha", ""},
		{"of another slice", func(w *world) { w.s.Owns(func(string) bool { return false }) }, dispatchA, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			c.build(w)
			if v := w.send(c.subject); v.NoList != c.want || c.want != "" && len(v.Copies) != 0 {
				t.Errorf("the message names %q to wake beside %d copies, want %q and no copy for it", v.NoList, len(v.Copies), c.want)
			}
		})
	}
}

func TestAMessageWithAFalseSourceWakesNobody(t *testing.T) {
	t.Parallel()
	w := newWorld(t, CheckSources())
	if v := w.send(agentA); v.NoList != "ses_a" {
		t.Fatalf("a message with no stated source names %q to wake, want ses_a", v.NoList)
	}
	v := w.apply(w.message(agentA, envelope(agentA, "source", "dispatch")))
	if v.Forged != native.ForgedSourceReason || v.NoList != "" || len(v.Copies) != 0 {
		t.Errorf("a message stated as Dispatch's off its lane: refused as %q with %q to wake and %d copies, want it refused as %q and nothing else", v.Forged, v.NoList, len(v.Copies), native.ForgedSourceReason)
	}
}
