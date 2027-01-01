//go:build natslive

package look

import (
	"bytes"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/unanswered"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	noMessage  = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`
	unreadable = `{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":500,"err_code":10051,"description":"message not read"}}`
)

func (s liveStore) answering(t *testing.T, wrong string, times int) *StreamLeader {
	t.Helper()
	prefix, conn := "answers-"+rand.Text(), s.rig.js.Conn()
	var first []byte
	relay, err := conn.Subscribe(prefix+".>", func(m *nats.Msg) {
		api := "$JS.API" + strings.TrimPrefix(m.Subject, prefix)
		if strings.HasPrefix(api, "$JS.API.STREAM.MSG.GET.") && times > 0 && (first == nil || bytes.Equal(first, m.Data)) {
			first = m.Data
			times--
			_ = m.Respond([]byte(wrong))
			return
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
		if got, err := c.read(s.answering(t, string(other.Data), 1)); !errors.Is(err, bus.ErrOtherAnswer) {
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
