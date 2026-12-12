package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/softlimit"
	"github.com/sjawhar/envoy/listenerwire"
)

// fenceVersion is one stored version of a fence: its sequence and body.
type fenceVersion struct {
	seq   uint64
	fence listenerwire.FanoutFence
}

// install stores a new version of f for version's term and holder, in a fence's order of writes:
// it reads the fence's current version at the stream's leader, and refuses where that version is a
// higher term's (ErrSuperseded); deletes every version older than the current one (deleteOlder);
// stores the new version, naming the current one in fence_seq and carrying the fields of it that
// this release does not know, by compare-and-set on the subject's last sequence being the current
// one's, or no version at all where the fence holds none; and then deletes the version it replaced
// (deleteReplaced), or leaves it for the fence's next write, reported to log, where that delete
// fails. A store refused because the subject moved since the read reads again and writes again,
// maxAttempts times in all. It answers the sequence it stored.
//
// Each store is a settling write from the stream's reserve, admitted through admission, the
// owner's writer of f's stream: so at the stream's soft limit an owner still refreshes its fences
// before the copy fence ages out, and a contender still installs both, while every ordinary write
// of the partition waits. The store carries no Nats-Msg-Id and no TTL
// (bus.PublishIfLastSubjectSequence): a fence version must never be dropped as a duplicate of a
// message another writer stored under an id it could predict, nor expire out of ENVOY_MAILBOXES,
// which keeps every message without a TTL for ever.
//
// A Fence with no subject is one its holder does not hold, the router slot's mailbox fence:
// install stores nothing for it and answers 0.
func install(ctx context.Context, js jetstream.JetStream, f Fence, version listenerwire.FanoutFence, admission *softlimit.Writer, log *slog.Logger) (uint64, error) {
	if f.Subject == "" {
		return 0, nil
	}
	var moved error
	for range maxAttempts {
		current, err := currentVersion(ctx, js, f)
		if err != nil {
			return 0, err
		}
		version.FenceSeq, version.Unknown = 0, nil
		if current != nil {
			if current.fence.Term > version.Term {
				return 0, fmt.Errorf("%s holds term %d's version at %d: %w", f.Subject, current.fence.Term, current.seq, ErrSuperseded)
			}
			if err := deleteOlder(ctx, js, f, current.seq); err != nil {
				return 0, err
			}
			version.FenceSeq, version.Unknown = current.seq, current.fence.Unknown
		}
		body, err := listenerwire.EncodeFanout(version)
		if err != nil {
			return 0, err
		}
		admitted, err := admission.Admit(softlimit.Settling, "", conditionedSize(f, body, version.FenceSeq))
		if err != nil {
			return 0, fmt.Errorf("admit a version of %s: %w", f.Subject, err)
		}
		seq, err := bus.PublishIfLastSubjectSequence(ctx, js, f.Stream, &nats.Msg{Subject: f.Subject, Data: body}, "", version.FenceSeq)
		answer(admitted, err)
		if errors.Is(err, bus.ErrWrongLastSequence) {
			moved = err
			continue
		}
		if err != nil {
			return 0, err
		}
		if current != nil {
			if err := deleteReplaced(ctx, js, f, current.seq, seq); err != nil {
				log.Warn("a fence's replaced version stays until its next write deletes it",
					"fence", f.Subject, "stream", f.Stream, "replaced", current.seq, "stored", seq, "error", err)
			}
		}
		return seq, nil
	}
	return 0, fmt.Errorf("%s moved before each of %d stores: %w", f.Subject, maxAttempts, moved)
}

// conditionedSize is the stored size of body on f's subject with the headers
// bus.PublishIfLastSubjectSequence sends it under: the expected stream, and last, the expected last
// sequence of the subject.
func conditionedSize(f Fence, body []byte, last uint64) uint64 {
	return softlimit.StoredSize(f.Subject, nats.Header{
		jetstream.ExpectedStreamHeader:      {f.Stream},
		jetstream.ExpectedLastSubjSeqHeader: {strconv.FormatUint(last, 10)},
	}, body)
}

// answer reports a publication's answer, err, to its admission: stored where it was stored,
// not stored where the stream refused it (an API error, the wrong last sequence among them), and
// neither where no answer came, which leaves the write counted until its retry or a read-back
// resolves it.
func answer(admitted *softlimit.Write, err error) {
	var refusal *jetstream.APIError
	switch {
	case err == nil:
		admitted.Stored()
	case errors.As(err, &refusal):
		admitted.NotStored()
	}
}

// currentVersion is f's newest version, read at the stream's leader, or nil where the fence holds
// none. A message on the fence's subject that is no fence version refuses the read: no write of
// the fence goes on past what it cannot weigh.
func currentVersion(ctx context.Context, js jetstream.JetStream, f Fence) (*fenceVersion, error) {
	msg, err := bus.LastBySubject(ctx, js, f.Stream, f.Subject)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return versionOf(f, msg)
}

// versionOf is msg as a version of f: a message on f's own subject whose body is a fence version.
func versionOf(f Fence, msg *jetstream.RawStreamMsg) (*fenceVersion, error) {
	if msg.Subject != f.Subject {
		return nil, fmt.Errorf("the message at %d of %s is on %s, not the fence's subject %s", msg.Sequence, f.Stream, msg.Subject, f.Subject)
	}
	fence, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](msg.Data)
	if err != nil {
		return nil, fmt.Errorf("the message at %d on %s is no fence version: %w", msg.Sequence, f.Subject, err)
	}
	return &fenceVersion{seq: msg.Sequence, fence: fence}, nil
}

// deleteOlder deletes each version of f stored below sequence below, the fence's current version,
// oldest first: a version a former owner stored and did not delete, or one whose delete after a
// store failed. Each is read at the stream's leader by the fence's own subject first, so only a
// version of this fence is deleted.
func deleteOlder(ctx context.Context, js jetstream.JetStream, f Fence, below uint64) error {
	for next := uint64(0); next < below; {
		msg, err := bus.NextBySubject(ctx, js, f.Stream, f.Subject, next)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if msg.Sequence >= below {
			return nil
		}
		if err := deleteVersion(ctx, js, f, msg); err != nil {
			return err
		}
		next = msg.Sequence + 1
	}
	return nil
}

// deleteReplaced deletes the version of f at replaced, the one a store at stored replaced, once a
// read at the stream's leader shows it still there; a version already gone needs nothing.
func deleteReplaced(ctx context.Context, js jetstream.JetStream, f Fence, replaced, stored uint64) error {
	msg, err := bus.NextBySubject(ctx, js, f.Stream, f.Subject, replaced)
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if msg.Sequence != replaced || msg.Sequence >= stored {
		return nil
	}
	return deleteVersion(ctx, js, f, msg)
}

// deleteVersion deletes msg, which a read at the stream's leader answered on f's subject, by its
// sequence, once its body shows a version of the fence. A delete the stream refuses because the
// message is gone already, another owner's cleanup having taken it, is no failure: the read at the
// leader that follows a refused delete decides.
func deleteVersion(ctx context.Context, js jetstream.JetStream, f Fence, msg *jetstream.RawStreamMsg) error {
	if _, err := versionOf(f, msg); err != nil {
		return err
	}
	err := deleteBySequence(ctx, js, f.Stream, msg.Sequence)
	if err == nil {
		return nil
	}
	again, readErr := bus.NextBySubject(ctx, js, f.Stream, f.Subject, msg.Sequence)
	if errors.Is(readErr, jetstream.ErrMsgNotFound) || readErr == nil && again.Sequence != msg.Sequence {
		return nil
	}
	return fmt.Errorf("delete the version at %d of %s: %w", msg.Sequence, f.Subject, err)
}

// deleteRequest is JetStream's request to delete one stored message by its sequence. no_erase
// leaves the message's bytes for the store to reuse, as nats.go's Stream.DeleteMsg asks: a fence
// version holds nothing to wipe.
type deleteRequest struct {
	Seq     uint64 `json:"seq"`
	NoErase bool   `json:"no_erase"`
}

// deleteBySequence deletes the message of stream at seq: one request to
// $JS.API.STREAM.MSG.DELETE.<stream>, the delete a fan-out storage connection is granted for both of
// its streams, which the stream's leader answers. ctx bounds it; one carrying no deadline is
// bounded by js's DefaultTimeout.
func deleteBySequence(ctx context.Context, js jetstream.JetStream, stream string, seq uint64) error {
	body, err := json.Marshal(deleteRequest{Seq: seq, NoErase: true})
	if err != nil {
		return err
	}
	ctx, cancel := bounded(ctx, js)
	defer cancel()
	reply, err := js.Conn().RequestWithContext(ctx, "$JS.API.STREAM.MSG.DELETE."+stream, body)
	if err != nil {
		return bus.Reconnecting(err)
	}
	var answer struct {
		Success bool                `json:"success"`
		Error   *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		return fmt.Errorf("decode the stream's answer to a delete: %w", err)
	}
	if answer.Error != nil {
		return answer.Error
	}
	if !answer.Success {
		return fmt.Errorf("the stream answered the delete of %d with no success", seq)
	}
	return nil
}

// bounded is ctx, or, where it carries no deadline, ctx bounded by js's DefaultTimeout, as nats.go
// bounds every request of js: a request nats.go sends refuses a context with no deadline.
func bounded(ctx context.Context, js jetstream.JetStream) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, js.Options().DefaultTimeout)
}
