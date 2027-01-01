package followers

import (
	"fmt"
	"log/slog"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// Server answers each question on natsgrant.FanoutAsk from a Memory.
type Server struct {
	conn   *nats.Conn
	memory Memory
	now    func() Instant
	sub    *nats.Subscription

	mu     sync.Mutex
	closed bool
}

// Serve answers on conn, the connection of fan-out's answering login, from its return until Close or
// the end of conn. Each owned slice gives one answer to a question, on the question's reply subject,
// and a question that cannot be answered gets one with a Refusal, from a process that owns no slice
// too. Questions are answered one after the other. now is Now outside a test.
func Serve(conn *nats.Conn, memory Memory, now func() Instant) (*Server, error) {
	s := &Server{conn: conn, memory: memory, now: now}
	sub, err := conn.Subscribe(natsgrant.FanoutAsk, s.answer)
	if err != nil {
		return nil, fmt.Errorf("followers: hear %s: %w", natsgrant.FanoutAsk, err)
	}
	s.sub = sub
	if err := conn.Flush(); err != nil {
		s.Close()
		return nil, fmt.Errorf("followers: hear %s: %w", natsgrant.FanoutAsk, err)
	}
	return s, nil
}

// Close ends the answers. Once it returns, the Memory is read no more. A connection that has ended
// already leaves it nothing to unsubscribe.
func (s *Server) Close() {
	_ = s.sub.Unsubscribe()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
}

func (s *Server) answer(msg *nats.Msg) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || msg.Reply == "" {
		return
	}
	question, err := native.DecodeFanoutQuestion(msg.Data)
	if err != nil {
		body, err := refusal(native.FanoutRefusedBadRequest, "the text is no question that this build reads").Encode()
		s.send(msg.Reply, body, err)
		return
	}
	sees := make(map[string]bool, len(question.Requester.Projects))
	for _, project := range question.Requester.Projects {
		sees[project] = true
	}
	for _, slice := range s.memory.Slices() {
		body, err := s.answerOf(slice, question, sees).Encode()
		if limit := s.conn.MaxPayload(); int64(len(body)) > limit {
			body, err = refusal(native.FanoutRefusedAnswerTooLarge, "the answer of slice %d has %d bytes, and the server takes %d", slice, len(body), limit).Encode()
		}
		if !s.memory.Owned(slice) {
			continue
		}
		s.send(msg.Reply, body, err)
	}
}

func (s *Server) answerOf(slice int, question native.FanoutQuestion, sees map[string]bool) native.FanoutAnswer {
	reading := s.memory.Read(slice, question.Topic)
	list := s.memory.PrivateList()
	sight := sight{sees: question.Requester.Sees, projects: sees, private: list.Projects, doubt: list.doubt(s.now())}
	answer := native.FanoutAnswer{V: native.FanoutQuestionVersion, Slice: uint64(slice), LogID: reading.LogID, LogSeq: reading.LogSeq}
	if mailrules.ClosedLane(question.Topic) {
		return answer
	}
	for _, follower := range reading.Followers {
		if sight.session(follower.Projects) {
			answer.Followers = append(answer.Followers, native.FanoutFollower{Session: follower.Session, Topics: follower.Topics})
		}
	}
	if reading.Unresolved {
		answer.Incomplete = append(answer.Incomplete, native.FanoutIncompleteListUnresolved)
	}
	if sight.sees == native.FanoutSeesPublic && sight.doubt != "" {
		answer.Incomplete = append(answer.Incomplete, sight.doubt)
	}
	return answer
}

func (s *Server) send(reply string, body []byte, err error) {
	if err == nil {
		err = s.conn.Publish(reply, body)
	}
	if err != nil {
		slog.Warn("fanout: an answer to a question on followers was not sent", "error", err)
	}
}
