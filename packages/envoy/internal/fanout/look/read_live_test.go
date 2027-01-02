//go:build natslive

package look

import (
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	noMessage  = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`
	unreadable = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":500,"err_code":10051,"description":"message not read"}}`
)

func (s liveStore) answering(t *testing.T, wrong string, times int) *StreamLeader {
	t.Helper()
	var first string
	return s.relayed(t, func(request string) string {
		if times == 0 || first != "" && first != request {
			return ""
		}
		first = request
		times--
		return wrong
	})
}

// relayed is the leader behind a relay. For each read of a message, instead gives an answer, or none so that the server
// answers.
func (s liveStore) relayed(t *testing.T, instead func(request string) string) *StreamLeader {
	t.Helper()
	prefix, conn := "answers-"+rand.Text(), s.rig.js.Conn()
	relay, err := conn.Subscribe(prefix+".>", func(m *nats.Msg) {
		api := "$JS.API" + strings.TrimPrefix(m.Subject, prefix)
		if instead != nil && strings.HasPrefix(api, "$JS.API.STREAM.MSG.GET.") {
			if answer := instead(string(m.Data)); answer != "" {
				_ = m.Respond([]byte(answer))
				return
			}
		}
		if answer, err := conn.Request(api, m.Data, 10*time.Second); err == nil {
			_ = m.Respond(answer.Data)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relay.Unsubscribe() })
	js, err := jetstream.NewWithAPIPrefix(conn, prefix)
	if err != nil {
		t.Fatal(err)
	}
	return NewStreamLeader(js, s.name)
}

func TestAReadWithoutAnAnswerEndsAtTheClientsOwnLimit(t *testing.T) {
	conn := newRig(t).js.Conn()
	prefix := "silent-" + rand.Text()
	silent, err := conn.Subscribe(prefix+".>", func(*nats.Msg) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Unsubscribe() })
	js, err := jetstream.NewWithAPIPrefix(conn, prefix, jetstream.WithDefaultTimeout(50*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	s, ctx := NewStreamLeader(js, "READS"), testwait.Context(t)
	for name, read := range map[string]func() error{
		"of the state":  func() error { _, err := s.Info(ctx); return err },
		"by number":     func() error { _, err := s.Get(ctx, 1); return err },
		"by time":       func() error { _, err := s.Since(ctx, time.Now()); return err },
		"of the newest": func() error { _, err := s.Newest(ctx, "reads.>"); return err },
		"of the next":   func() error { _, err := s.Next(ctx, "reads.>", 1); return err },
	} {
		if err := read(); !errors.Is(err, unanswered.ErrLimit) {
			t.Errorf("a read %s that nobody answers gave %v, want %v", name, err, unanswered.ErrLimit)
		}
	}
}

func TestAReadWhoseFirstQuestionHasNoAnswerIsAskedAgain(t *testing.T) {
	s := newRig(t).store(t, "READS", "reads", 0, 2)
	infos := testnats.StartUnansweredRelayOn(t, s.rig.js.Conn().ConnectedUrl(), "$JS.API.STREAM.INFO."+s.name)
	gets := testnats.StartUnansweredRelayOn(t, infos.URL(), "$JS.API.STREAM.MSG.GET."+s.name)
	conn := testnats.Connect(t, gets.URL())
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn, jetstream.WithDefaultTimeout(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	leader, ctx := NewStreamLeader(js, s.name), testwait.Context(t)
	reads := map[string]func() error{
		"of the state":                 func() error { _, err := leader.Info(ctx); return err },
		"by number":                    func() error { _, err := leader.Get(ctx, 1); return err },
		"by number, where none stands": func() error { _, err := leader.Get(ctx, 3); return err },
		"by time":                      func() error { _, err := leader.Since(ctx, time.Unix(0, 0)); return err },
		"of the newest":                func() error { _, err := leader.Newest(ctx, "reads.>"); return err },
		"of the next":                  func() error { _, err := leader.Next(ctx, "reads.>", 1); return err },
	}
	infos.Arm(2)
	gets.Arm(len(reads) - 1)
	type back struct {
		name string
		err  error
	}
	ended := make(chan back, len(reads))
	for name, read := range reads {
		go func() { ended <- back{name, read()} }()
	}
	const within = 10 * time.Second
	late := time.After(within)
	for range len(reads) {
		select {
		case got := <-ended:
			if got.err != nil && !errors.Is(got.err, nats.ErrMsgNotFound) {
				t.Errorf("a read %s: %v", got.name, got.err)
			}
			delete(reads, got.name)
		case <-late:
			t.Fatalf("after %s these reads wait for the answer to their first question: %v", within, slices.Collect(maps.Keys(reads)))
		}
	}
}

func TestASingleReadBelievesNoWrongAnswer(t *testing.T) {
	s := newRig(t).store(t, "READS", strings.TrimSuffix(native.SessionListPrefix, "."), 0, 0)
	ctx := testwait.Context(t)
	s.publish(t, "other")
	s.publish(t, "asked")
	stands := s.publish(t, "asked")
	other, err := s.rig.js.Conn().RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+s.name, []byte(`{"seq":1}`))
	if err != nil {
		t.Fatal(err)
	}
	filter := s.subject + ".asked"
	numberOf := func(m route.Message, err error) (uint64, error) { return m.Seq, err }
	for _, c := range []struct {
		name         string
		read, beyond func(*StreamLeader) (uint64, error)
	}{
		{
			"by number",
			func(l *StreamLeader) (uint64, error) { return numberOf(l.Get(ctx, stands.Seq)) },
			func(l *StreamLeader) (uint64, error) { return numberOf(l.Get(ctx, stands.Seq+1)) },
		},
		{
			"by time",
			func(l *StreamLeader) (uint64, error) { return numberOf(l.Since(ctx, time.Unix(0, stands.StoredAt))) },
			func(l *StreamLeader) (uint64, error) { return numberOf(l.Since(ctx, time.Unix(0, stands.StoredAt+1))) },
		},
		{
			"of the newest",
			func(l *StreamLeader) (uint64, error) { return numberOf(l.Newest(ctx, filter)) },
			func(l *StreamLeader) (uint64, error) { return numberOf(l.Newest(ctx, s.subject+".none")) },
		},
		{
			"of the next",
			func(l *StreamLeader) (uint64, error) { return l.Next(ctx, filter, stands.Seq) },
			func(l *StreamLeader) (uint64, error) { return l.Next(ctx, filter, stands.Seq+1) },
		},
	} {
		if got, err := c.read(s.answering(t, noMessage, 1)); err != nil || got != stands.Seq {
			t.Errorf("a read %s that found nothing once gives message %d (%v), want %d", c.name, got, err, stands.Seq)
		}
		if got, err := c.read(s.answering(t, string(other.Data), 2)); !errors.Is(err, bus.ErrOtherAnswer) {
			t.Errorf("a read %s with the answer of another request gives message %d (%v), want %v", c.name, got, err, bus.ErrOtherAnswer)
		}
		for _, answer := range []string{noMessage, unreadable} {
			if got, err := c.read(s.answering(t, answer, 2)); !errors.Is(err, bus.ErrUnreadableSubject) || errors.Is(err, nats.ErrMsgNotFound) {
				t.Errorf("a read %s of a message that stands and is never found gives message %d (%v) after %s, want %v", c.name, got, err, answer, bus.ErrUnreadableSubject)
			}
		}
		if got, err := c.beyond(s.leader()); !errors.Is(err, nats.ErrMsgNotFound) {
			t.Errorf("a read %s where nothing stands gives message %d (%v), want %v", c.name, got, err, nats.ErrMsgNotFound)
		}
	}
	if found, err := s.answering(t, noMessage, 1).AnyEntry(ctx); err != nil || !found {
		t.Errorf("one read that found no list entry says that one stands: %t (%v), want true", found, err)
	}
}

func TestAReadByTimeGivesTheFirstMessageFromThere(t *testing.T) {
	s := newRig(t).store(t, "READS", strings.TrimSuffix(native.SessionListPrefix, "."), 0, 0)
	ctx := testwait.Context(t)
	endBefore := func(seq uint64) {
		if err := s.stream.Purge(ctx, jetstream.WithPurgeSequence(seq)); err != nil {
			t.Error(err)
		}
	}
	endBefore(1_000_000)
	first, before, asked, later := s.publish(t, "one"), s.publish(t, "one"), s.publish(t, "one"), s.publish(t, "one")
	answerOf := func(seq uint64) string {
		answer, err := s.rig.js.Conn().RequestWithContext(ctx, "$JS.API.STREAM.MSG.GET."+s.name, fmt.Appendf(nil, `{"seq":%d}`, seq))
		if err != nil {
			t.Fatal(err)
		}
		return string(answer.Data)
	}
	ofLater, ofFirst := answerOf(later.Seq), answerOf(first.Seq)
	at, readOfBefore := time.Unix(0, asked.StoredAt), fmt.Sprintf(`{"seq":%d}`, before.Seq)
	for _, c := range []struct {
		name    string
		at      time.Time
		prepare func()
		instead func(request string) string
		want    uint64
		err     error
	}{
		{name: "with the answer of a later message", at: at, err: bus.ErrOtherAnswer, instead: func(request string) string {
			if strings.Contains(request, "start_time") {
				return ofLater
			}
			return ""
		}},
		{name: "where the one before it is answered with an older message", at: at, err: bus.ErrOtherAnswer, instead: func(request string) string {
			if request == readOfBefore {
				return ofFirst
			}
			return ""
		}},
		{name: "from before a million that ended", at: time.Unix(0, 0), want: first.Seq},
		{name: "past one that nobody can read", at: at, want: asked.Seq, instead: func(request string) string {
			if request == readOfBefore {
				return unreadable
			}
			return ""
		}},
		{name: "past one that is missing", at: at, want: asked.Seq, prepare: func() {
			if err := s.stream.DeleteMsg(ctx, before.Seq); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "while all before it end", at: at, want: asked.Seq, instead: func(request string) string {
			if request == readOfBefore {
				endBefore(asked.Seq)
			}
			return ""
		}},
		{name: "while it ends itself", at: at, want: asked.Seq, instead: func(request string) string {
			if !strings.Contains(request, "start_time") {
				endBefore(later.Seq + 1)
			}
			return ""
		}},
	} {
		if c.prepare != nil {
			c.prepare()
		}
		got, err := s.relayed(t, c.instead).Since(ctx, c.at)
		if got.Seq != c.want || !errors.Is(err, c.err) {
			t.Errorf("a read by time %s gives message %d (%v), want %d (%v)", c.name, got.Seq, err, c.want, c.err)
		}
	}
}
