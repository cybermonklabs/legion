package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/state"
	"github.com/sjawhar/envoy/internal/fanout/unanswered"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// StoredCopy is one entry of a session's mailbox: the context whose rights it was stored under, its number
// there, and the number and time at which the log stored its message, which a gap can lack.
type StoredCopy struct {
	Session  string
	Context  string
	Seq      uint64
	Kind     string
	LogSeq   uint64
	LogTime  int64
	StoredAt int64
}

func mailboxOf(subject string) (session, context string) {
	session, context, _ = strings.Cut(strings.TrimPrefix(subject, native.SessionMailboxPrefix), ".")
	return session, context
}

// ReadCopies reads every entry of ENVOY_MAILBOXES past the number after, and refuses a mailbox that
// discarded one.
func ReadCopies(ctx context.Context, urls []string, after uint64) ([]StoredCopy, error) {
	conn, err := nats.Connect(strings.Join(urls, ","), nats.Name("fanout-pace judge"))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, err
	}
	stream, err := openRead(ctx, js, native.MailboxStream)
	if err != nil {
		return nil, err
	}
	held := stream.CachedInfo().State
	if held.Msgs != held.LastSeq {
		return nil, fmt.Errorf("%s holds %d of the %d entries written to it, so the copies it lost cannot be judged", native.MailboxStream, held.Msgs, held.LastSeq)
	}
	return readCopies(ctx, stream, after, held.LastSeq)
}

func readCopies(ctx context.Context, mailboxes readStream, after, last uint64) ([]StoredCopy, error) {
	if last <= after {
		return nil, nil
	}
	copies := make([]StoredCopy, 0, last-after)
	err := mailboxes.eachHeader(ctx, after+1, last, func(entry jetstream.Msg, meta *jetstream.MsgMetadata) error {
		header, err := native.ParseCopyHeader(entry.Headers())
		if err != nil {
			return fmt.Errorf("entry %d of %s: %w", meta.Sequence.Stream, native.MailboxStream, err)
		}
		session, context := mailboxOf(entry.Subject())
		if context == "" {
			return fmt.Errorf("entry %d of %s is under %s, which names no context", meta.Sequence.Stream, native.MailboxStream, entry.Subject())
		}
		copies = append(copies, StoredCopy{Session: session, Context: context, Seq: meta.Sequence.Stream, Kind: header.Kind, LogSeq: header.LogSeq, LogTime: header.LogTime, StoredAt: meta.Timestamp.UnixNano()})
		return nil
	})
	return copies, err
}

// readStream is a stream to read from number to number. Its consumers stand on any of its servers, and one that lags
// ends before the newest entries, so only the leader's word ends a read.
type readStream struct {
	jetstream.Stream
	leader *look.StreamLeader
	within time.Duration
}

func openRead(ctx context.Context, js jetstream.JetStream, name string) (readStream, error) {
	stream, err := openStream(ctx, js, name)
	return readStream{Stream: stream, leader: look.NewStreamLeader(js, name), within: js.Options().DefaultTimeout}, err
}

// ofLeader asks for the stream's state once. While the stream has no leader another of its servers answers, with its own
// clock and with the entries that it has itself.
func (s readStream) ofLeader(ctx context.Context) (*jetstream.StreamInfo, error) {
	info, err := s.Info(ctx)
	if err == nil {
		err = bus.AnsweredByLeader(info.Cluster, info.Config.Replicas)
	}
	return info, err
}

// state waits up to answerWithin for the leader's answer: a stream has none for some seconds after its server stopped, and
// one lost answer must not cost a play.
func (s readStream) state(ctx context.Context) (*jetstream.StreamInfo, error) {
	ctx, stop := context.WithTimeout(ctx, answerWithin)
	defer stop()
	return untilAnswered(ctx, s.within, s.ofLeader)
}

// silentWithin is how long a server that gives entries may say nothing before the read takes its consumer for lost. A
// consumer goes without a word with its server or its stream.
const silentWithin = 4 * time.Second

type takeEntry = func(jetstream.Msg, *jetstream.MsgMetadata) error

func (s readStream) eachHeader(ctx context.Context, from, to uint64, take takeEntry) error {
	return s.eachEntry(ctx, jetstream.OrderedConsumerConfig{HeadersOnly: true, FilterSubjects: []string{">"}}, from, to, take)
}

// eachEntry gives take the entries under the one subject of of.FilterSubjects, each once. It reads on past a lost answer,
// and ends with it where no entry came for answerWithin. By itself the client makes a lost consumer again for as long as
// that fails, whatever ctx says, so each try here is one of the read's own.
func (s readStream) eachEntry(ctx context.Context, of jetstream.OrderedConsumerConfig, from, to uint64, take takeEntry) error {
	of.MaxResetAttempts = 1
	for came := time.Now(); from <= to; {
		next, err := s.entriesOfOneServer(ctx, of, from, to, take)
		if next > from {
			came = time.Now()
		}
		if from = next; err == nil && from <= to {
			if next, err = s.leader.Next(ctx, of.FilterSubjects[0], from); err == nil {
				from = next
			}
		}
		isLost := unanswered.Is(err) || errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			return nil
		case err != nil && (!isLost || time.Since(came) > answerWithin):
			return fmt.Errorf("read the entries of %s from %d on: %w", s.CachedInfo().Config.Name, from, err)
		case from > to:
			return nil
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return fmt.Errorf("read the entries of %s from %d on: %w", s.CachedInfo().Config.Name, from, errors.Join(err, ctx.Err()))
		}
	}
	return nil
}

// entriesOfOneServer reads until that server has nothing more, and returns the number after the last one it gave.
func (s readStream) entriesOfOneServer(ctx context.Context, of jetstream.OrderedConsumerConfig, from, to uint64, take takeEntry) (uint64, error) {
	of.DeliverPolicy, of.OptStartSeq = jetstream.DeliverByStartSequencePolicy, from
	consumer, err := unanswered.Ask(ctx, s.within, func(ctx context.Context) (jetstream.Consumer, error) { return s.OrderedConsumer(ctx, of) })
	if err != nil || consumer.CachedInfo().NumPending == 0 {
		return from, err
	}
	entries, err := consumer.Messages(jetstream.PullHeartbeat(silentWithin / 2))
	if err != nil {
		return from, err
	}
	defer entries.Stop()
	for from <= to {
		entry, err := entries.Next(jetstream.NextContext(ctx))
		if err != nil {
			return from, err
		}
		meta, err := entry.Metadata()
		if err != nil {
			return from, err
		}
		if from = meta.Sequence.Stream + 1; from > to+1 {
			return from, nil
		}
		if err := take(entry, meta); err != nil {
			return from, err
		}
		if meta.NumPending == 0 {
			return from, nil
		}
	}
	return from, nil
}

// AwaitPlaces returns once the place of every slice is at or past seq.
func AwaitPlaces(ctx context.Context, urls []string, seq uint64) error {
	conn, err := nats.Connect(strings.Join(urls, ","), nats.Name("fanout-pace places"))
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	kv, err := openBucket(ctx, conn, js)
	if err != nil {
		return err
	}
	states := state.New(kv)
	for slice := 0; slice < native.FanoutSlices; {
		place, _, err := states.ReadPlace(ctx, slice)
		if err == nil && place.LogSeq >= seq {
			slice++
			continue
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return fmt.Errorf("slice %d's place is at %d, want %d (%v): %w", slice, place.LogSeq, seq, err, ctx.Err())
		}
	}
	return nil
}

// ReadLogTimes reads when the log stored each of its numbers from from to to, or to its last one where that
// comes sooner, in nanoseconds since 1970.
func ReadLogTimes(ctx context.Context, urls []string, from, to uint64) ([]int64, error) {
	conn, err := nats.Connect(strings.Join(urls, ","), nats.Name("fanout-pace log times"))
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return nil, err
	}
	log, err := openRead(ctx, js, bus.Stream)
	if err != nil {
		return nil, err
	}
	if to = min(to, log.CachedInfo().State.LastSeq); to < from {
		return nil, nil
	}
	times, seen := make([]int64, 0, to-from+1), from
	err = log.eachHeader(ctx, from, to, func(_ jetstream.Msg, meta *jetstream.MsgMetadata) error {
		if meta.Sequence.Stream != seen {
			return fmt.Errorf("%s gave %d in place of %d", bus.Stream, meta.Sequence.Stream, seen)
		}
		times, seen = append(times, meta.Timestamp.UnixNano()), seen+1
		return nil
	})
	return times, err
}

// RequireNoCopies is an error where the mailboxes hold a copy.
func RequireNoCopies(ctx context.Context, urls []string) error {
	conn, err := nats.Connect(strings.Join(urls, ","), nats.Name("fanout-pace empty mailboxes"))
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	mailboxes, err := openStream(ctx, js, native.MailboxStream)
	if err != nil {
		return err
	}
	if held := mailboxes.CachedInfo().State; held.LastSeq != 0 {
		return fmt.Errorf("%s has taken %d entries, and the replica's plan knows of none", native.MailboxStream, held.LastSeq)
	}
	return nil
}

// TakeSlices gives each slice to process. The replica that had it then ends the slice by itself, with its
// next write of its place, and keeps the record of what it did.
func TakeSlices(ctx context.Context, urls []string, process string) error {
	conn, err := nats.Connect(strings.Join(urls, ","), nats.Name("fanout-pace stop"))
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	kv, err := openBucket(ctx, conn, js)
	if err != nil {
		return err
	}
	states := state.New(kv)
	for slice := 0; slice < native.FanoutSlices; {
		owner, err := states.ReadOwner(ctx, slice)
		if err == nil {
			var answer state.Answer
			if _, answer, err = states.TakeOwner(ctx, slice, process, owner.Revision); err == nil && answer.Outcome == state.Stored {
				slice++
				continue
			}
		}
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
			return fmt.Errorf("take slice %d: %w", slice, errors.Join(err, ctx.Err()))
		}
	}
	return nil
}
