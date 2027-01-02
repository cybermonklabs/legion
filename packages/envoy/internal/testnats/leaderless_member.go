package testnats

import (
	"encoding/json"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// Unavailable is a server's answer that JetStream is temporarily unavailable, error code 10008.
const Unavailable = `{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`

// Answering is which questions of one kind a LeaderlessMember answers in place of the server.
type Answering int

const (
	// AnswersNever leaves each question to the server.
	AnswersNever Answering = iota
	// AnswersFirst takes the first asking of each question, and leaves the next one to the server, in turn, as
	// a client of a healthy server can meet it.
	AnswersFirst
	// AnswersAlone takes each question, as the broken server's own client meets it.
	AnswersAlone
	// AnswersOnce takes the first asking of each question, and no later one is answered at all.
	AnswersOnce
	// AnswersLate takes each question, and says after LateAnswer that JetStream is unavailable, as a server does
	// that knows no leader of JetStream itself.
	AnswersLate
)

// LateAnswer is how long a server waits before it says that JetStream has no leader.
const LateAnswer = 500 * time.Millisecond

const stateSubjects = "$JS.API.STREAM.INFO."

// LeaderlessMember stands between a client and its server as a member of one stream's copies that had a write
// error does: it stays in the group, knows no leader and answers at once. It answers for the stream's state
// with one that names no leader and lacks the two newest writes, and for a stored message that JetStream is
// unavailable. A JetStream server hands a client one answer to a request, so each question gets the member's
// or the server's own, never both. Every other request passes to the server.
type LeaderlessMember struct {
	url string

	mu            sync.Mutex
	states, reads Answering
	newest        bool
	before        func()
	asked         map[string]int
}

// StartLeaderlessMember starts the member before target for the questions about stream. It answers the first
// asking of each.
func StartLeaderlessMember(t testing.TB, target, stream string) *LeaderlessMember {
	t.Helper()
	return StartLeaderlessMemberAs(t, target, target, stream)
}

// StartLeaderlessMemberAs is StartLeaderlessMember where the member asks the server at the URL own.
func StartLeaderlessMemberAs(t testing.TB, own, target, stream string) *LeaderlessMember {
	t.Helper()
	m := &LeaderlessMember{url: target, states: AnswersFirst, reads: AnswersFirst, asked: map[string]int{}}
	conn, ctx := Connect(t, own), Context(t)
	t.Cleanup(conn.Close)
	for _, question := range []struct {
		subject, asked, kind string
		answering            *Answering
		answer               func(leaders []byte) ([]byte, error)
	}{
		{stateSubjects + stream, "test.leaderless.state." + stream, "stream_info_response", &m.states, m.stateWithoutLeader},
		{"$JS.API.STREAM.MSG.GET." + stream, "test.leaderless.read." + stream, "stream_msg_get_response", &m.reads, nil},
	} {
		unavailable := []byte(`{"type":"io.nats.jetstream.api.v1.` + question.kind + `",` + Unavailable[1:])
		if _, err := conn.Subscribe(question.asked, func(request *natsgo.Msg) {
			members, silent, late := m.takes(question.answering, question.subject+string(request.Data))
			if late {
				time.AfterFunc(LateAnswer, func() { _ = request.Respond(unavailable) })
			}
			if silent || late {
				return
			}
			leaders, err := conn.RequestWithContext(ctx, question.subject, request.Data)
			if err != nil {
				return
			}
			answer := leaders.Data
			if members && question.answer == nil {
				answer = unavailable
			} else if members {
				if answer, err = question.answer(answer); err != nil {
					t.Errorf("answer for %s as a member that knows no leader: %v", stream, err)
					return
				}
			}
			_ = request.Respond(answer)
		}); err != nil {
			t.Fatalf("subscribe the leaderless member of %s: %v", stream, err)
		}
		relay := StartUnansweredRelayOn(t, m.url, question.subject)
		relay.Misdirect(0, math.MaxInt, question.asked)
		m.url = relay.URL()
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the leaderless member of %s: %v", stream, err)
	}
	return m
}

func (m *LeaderlessMember) URL() string { return m.url }

// Answers sets how the member answers from now on: for the stream's state and list of subjects, and for a
// stored message. Each question counts as not asked yet.
func (m *LeaderlessMember) Answers(states, reads Answering) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.states, m.reads, m.asked = states, reads, map[string]int{}
}

// StatesAsked is how many questions for the stream's state or its list of subjects have come since the last
// Answers.
func (m *LeaderlessMember) StatesAsked() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	total := 0
	for question, asked := range m.asked {
		if strings.HasPrefix(question, stateSubjects) {
			total += asked
		}
	}
	return total
}

// HoldsNewest has the member's state hold the newest write too.
func (m *LeaderlessMember) HoldsNewest() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.newest = true
}

// Before runs hook at each question, before its answer.
func (m *LeaderlessMember) Before(hook func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.before = hook
}

// Asked is how many questions were asked since the last Answers.
func (m *LeaderlessMember) Asked() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	asked := 0
	for _, times := range m.asked {
		asked += times
	}
	return asked
}

func (m *LeaderlessMember) takes(answering *Answering, question string) (members, silent, late bool) {
	m.mu.Lock()
	hook, how, asked := m.before, *answering, m.asked[question]
	m.asked[question]++
	m.mu.Unlock()
	if hook != nil {
		hook()
	}
	switch how {
	case AnswersFirst:
		return asked%2 == 0, false, false
	case AnswersAlone:
		return true, false, false
	case AnswersOnce:
		return asked == 0, asked > 0, false
	case AnswersLate:
		return false, false, true
	}
	return false, false, false
}

func (m *LeaderlessMember) stateWithoutLeader(leaders []byte) ([]byte, error) {
	var answer map[string]any
	if err := json.Unmarshal(leaders, &answer); err != nil {
		return nil, err
	}
	m.mu.Lock()
	newest := m.newest
	m.mu.Unlock()
	answer["cluster"] = map[string]any{"name": "hub", "replicas": []any{map[string]any{"name": "other"}}}
	if state, ok := answer["state"].(map[string]any); ok && !newest {
		if last, _ := state["last_seq"].(float64); last > 0 {
			state["last_seq"] = max(last-2, 0)
		}
	}
	return json.Marshal(answer)
}
