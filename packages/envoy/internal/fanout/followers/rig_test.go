//go:build natslive

package followers

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	rigLog        = "log-a"
	rigStart      = int64(1_798_000_000_000_000_000)
	rigMaxPayload = 64 << 10
)

type listText struct {
	Session   string             `json:"session"`
	Kind      string             `json:"kind"`
	Topics    []string           `json:"topics,omitempty"`
	Authority native.TokenAnswer `json:"authority"`
	Successor string             `json:"successor,omitempty"`
}

func listOf(session, owner string, projects, topics []string) listText {
	projects = slices.Compact(slices.Sorted(slices.Values(projects)))
	return listText{Session: session, Kind: route.EntryList, Topics: topics, Authority: native.TokenAnswer{
		Scope: native.RoleScopeNamed, Projects: projects, Owner: owner, OnBehalfOf: "service:rig",
	}}
}

type listRights struct {
	native.ContextAuthority
	context string
}

func (r listRights) Context() string { return r.context }

type sliceMemory struct {
	slice   int
	state   *route.State
	seq     uint64
	unknown map[string]bool
	topics  map[string][]string
	asked   string
	matched []Follower
	decoded map[string]route.ListEntry
}

func newSliceMemory(slice int) *sliceMemory {
	s := &sliceMemory{slice: slice, unknown: map[string]bool{}, topics: map[string][]string{}}
	s.state = route.New(s, s)
	s.state.Owns(func(session string) bool { return topology.FanoutSliceOf(session) == slice })
	return s
}

func (s *sliceMemory) DecodeList(subject string, _ map[string][]string, body []byte) (route.ListEntry, error) {
	entry, known := s.decoded[subject]
	if !known {
		var err error
		if entry, err = decodeList(body); err != nil {
			return route.ListEntry{}, err
		}
	}
	entry.WriteID = fmt.Sprint(s.seq)
	s.topics[entry.Session] = entry.Topics
	return entry, nil
}

func decodeList(body []byte) (route.ListEntry, error) {
	var text listText
	if err := json.Unmarshal(body, &text); err != nil {
		return route.ListEntry{}, err
	}
	context, err := text.Authority.ContextID(text.Session)
	if err != nil {
		return route.ListEntry{}, err
	}
	return route.ListEntry{
		Session: text.Session, Kind: text.Kind, Topics: text.Topics, Successor: text.Successor,
		Rights: listRights{text.Authority.Authority(), context},
	}, nil
}

func (s *sliceMemory) Judge(j route.Judgement) (route.Answer, []byte, error) {
	if !s.unknown[j.Session] {
		s.matched = append(s.matched, Follower{Session: j.Session, Topics: route.MatchingTopics(s.topics[j.Session], s.asked), Projects: j.Rights.Projects()})
	}
	return route.Withheld, nil, nil
}

func (s *sliceMemory) apply(subject string, body []byte) error {
	s.seq++
	_, err := s.state.Apply(route.Message{LogID: rigLog, Seq: s.seq, StoredAt: rigStart, Subject: subject, Data: body})
	return err
}

type memory struct {
	mu      sync.Mutex
	slices  map[int]*sliceMemory
	private PrivateList
	wide    []Follower
	onRead  func(slice int)
}

func newMemory(owned ...int) *memory {
	m := &memory{slices: map[int]*sliceMemory{}, private: PrivateList{Readable: true, Synced: true, ReadStart: Now()}}
	for _, slice := range owned {
		m.slices[slice] = newSliceMemory(slice)
	}
	return m
}

func (m *memory) Slices() []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	owned := make([]int, 0, len(m.slices))
	for slice := range m.slices {
		owned = append(owned, slice)
	}
	slices.Sort(owned)
	return owned
}

func (m *memory) Owned(slice int) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.slices[slice] != nil
}

func (m *memory) Read(slice int, topic string) Reading {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.slices[slice]
	s.asked, s.matched = topic, nil
	if _, err := s.state.Apply(route.Message{LogID: rigLog, Seq: s.seq, StoredAt: rigStart, Subject: topic}); err != nil {
		panic(err)
	}
	if m.onRead != nil {
		m.onRead(slice)
	}
	return Reading{LogID: rigLog, LogSeq: s.seq, Followers: append(s.matched, m.wide...), Unresolved: len(s.unknown) > 0}
}

func (m *memory) PrivateList() PrivateList {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.private
}

func (m *memory) with(change func()) {
	m.mu.Lock()
	defer m.mu.Unlock()
	change()
}

type rig struct {
	t       testing.TB
	uri     string
	asker   *nats.Conn
	servers []*Server
	inbox   string
	answers *nats.Subscription
	asked   int
	all     []*memory
}

func quotedSubjects(subjects []string) string {
	quoted := make([]string, len(subjects))
	for i, subject := range subjects {
		quoted[i] = fmt.Sprintf("%q", subject)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func newRig(t testing.TB, memories ...*memory) *rig {
	t.Helper()
	grant := natsgrant.FanoutAnswer()
	_, uri := testnats.StartConfig(t, fmt.Sprintf(`max_payload: %d
authorization { users = [
  { user: asker, password: asker },
  { user: answering, password: answering, permissions: { publish: { allow: %s, deny: %s }, subscribe: { allow: %s, deny: %s } } },
] }
`, rigMaxPayload, quotedSubjects(grant.Publish), quotedSubjects(grant.PublishDeny), quotedSubjects(grant.Subscribe), quotedSubjects(grant.SubscribeDeny)), nil, false)
	r := &rig{t: t, uri: uri, inbox: natsgrant.FanoutDispatchAnswers + ".rig", all: memories}
	r.asker = r.connect("asker")
	var err error
	if r.answers, err = r.asker.SubscribeSync(r.inbox + ".>"); err != nil {
		t.Fatal(err)
	}
	if err := r.asker.Flush(); err != nil {
		t.Fatal(err)
	}
	for _, m := range memories {
		server, err := Serve(r.connect("answering"), m, Now)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(server.Close)
		r.servers = append(r.servers, server)
	}
	return r
}

func (r *rig) connect(user string) *nats.Conn {
	r.t.Helper()
	conn, err := testnats.AwaitConnectSeed(r.t, r.uri, "", nats.UserInfo(user, user), nats.Name(user),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { r.t.Errorf("the connection of %s: %v", user, err) }))
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(conn.Close)
	return conn
}

func (r *rig) list(entry listText) {
	r.t.Helper()
	body, err := json.Marshal(entry)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, m := range r.all {
		m.with(func() {
			for slice, s := range m.slices {
				if err := s.apply(native.SessionListPrefix+entry.Session, body); err != nil {
					r.t.Fatalf("slice %d: %v", slice, err)
				}
			}
		})
	}
}

func (r *rig) ask(question native.FanoutQuestion) []native.FanoutAnswer {
	r.t.Helper()
	question.V = native.FanoutQuestionVersion
	body, err := question.Encode()
	if err != nil {
		r.t.Fatal(err)
	}
	return r.askRaw(body)
}

func (r *rig) askRaw(body []byte) []native.FanoutAnswer {
	r.t.Helper()
	r.asked++
	reply := fmt.Sprintf("%s.%d", r.inbox, r.asked)
	fence := reply + ".fence"
	err := errors.Join(
		r.asker.PublishRequest(natsgrant.FanoutAsk, reply, body),
		r.asker.PublishRequest(natsgrant.FanoutAsk, fence, []byte("no question")),
	)
	if err != nil {
		r.t.Fatal(err)
	}
	ctx := testnats.Context(r.t)
	var answers []native.FanoutAnswer
	for fences := 0; fences < len(r.servers); {
		msg, err := r.answers.NextMsgWithContext(ctx)
		if err != nil {
			r.t.Fatalf("%d of %d servers refused the question that is none: %v", fences, len(r.servers), err)
		}
		answer, err := native.DecodeFanoutAnswer(msg.Data)
		if err != nil {
			r.t.Fatalf("an answer that does not read: %v", err)
		}
		if msg.Subject == fence {
			fences++
			continue
		}
		answers = append(answers, answer)
	}
	slices.SortFunc(answers, func(a, b native.FanoutAnswer) int { return cmp.Compare(a.Slice, b.Slice) })
	return answers
}

func sessionOf(slice int, name string) string {
	for i := 0; ; i++ {
		if session := fmt.Sprintf("ses_%s_%d", name, i); topology.FanoutSliceOf(session) == slice {
			return session
		}
	}
}

func followersOf(answers []native.FanoutAnswer) []string {
	var followers []string
	for _, answer := range answers {
		for _, follower := range answer.Followers {
			followers = append(followers, follower.Session)
		}
	}
	slices.Sort(followers)
	return followers
}
