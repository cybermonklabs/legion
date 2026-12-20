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
	"github.com/sjawhar/envoy/listenerwire/native"
)

// fenceVersion is one stored version of a fence: its sequence and body.
type fenceVersion struct {
	seq   uint64
	fence listenerwire.FanoutFence
}

// install stores a new version of f for version's term and holder, in a fence's order of writes:
// it reads the fence's current version at the stream's leader, and refuses where that version is a
// higher term's (ErrSuperseded); deletes every version older than the current one (deleteOlder), a
// crashed owner's leftover among them; stores the new version, naming the current one in fence_seq
// and carrying the fields of it that this release does not know, by compare-and-set on the
// subject's last sequence being the current one's, or no version at all where the fence holds none;
// and then deletes the version it replaced (deleteReplaced), never the current one, or leaves it
// for the fence's next write, reported to log, where that delete fails. So a fence never holds a
// third version. A store refused because the subject moved since the read reads again and writes
// again, maxAttempts times in all. It answers the sequence it stored. Each delete before a store,
// and each delete no answer comes back for, is spent from budget, which one takeover attempt's or
// one refresh's installs share: past MaxLostDeleteAnswers the install fails unavailable
// (ErrUnavailable) and sends no further delete, the replaced version's delete among them.
//
// Each store is a settling write from the stream's reserve, admitted through admission, the
// owner's writer of f's stream: so at the stream's soft limit an owner still refreshes its fences
// before the copy fence ages out, and a contender still installs both, while every ordinary write
// of the partition waits. The store carries no Nats-Msg-Id and no TTL
// (bus.Client.PublishIfLastSubjectSequence): a fence version must never be dropped as a duplicate
// of a message another writer stored under an id it could predict, nor expire out of
// ENVOY_MAILBOXES, which keeps every message without a TTL for ever.
//
// Each delete of a mailbox-fence version is sent only on ENVOY_MAILBOXES under identity, the
// stream identity its holder took at its activation, or at its last recovery in place
// (deleteVersion): a restore since then may hold another message at the version's sequence, and
// stops the install restored (ErrRestored) with no delete sent. A copy-fence delete takes no such
// read.
//
// A Fence with no subject is one its holder does not hold, the router slot's mailbox fence:
// install stores nothing for it and answers 0.
func install(ctx context.Context, h handles, f Fence, identity string, version listenerwire.FanoutFence, admission *softlimit.Writer, budget *deleteBudget, log *slog.Logger) (uint64, error) {
	if f.Subject == "" {
		return 0, nil
	}
	var moved error
	for range maxAttempts {
		current, err := currentVersion(ctx, h.client, f)
		if err != nil {
			return 0, err
		}
		version.FenceSeq, version.Unknown = 0, nil
		if current != nil {
			if current.fence.Term > version.Term {
				return 0, fmt.Errorf("%s holds term %d's version at %d: %w", f.Subject, current.fence.Term, current.seq, ErrSuperseded)
			}
			if err := deleteOlder(ctx, h, f, identity, current.seq, budget); err != nil {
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
		seq, err := h.client.PublishIfLastSubjectSequence(ctx, f.Stream, bus.SubjectWrite{Subject: f.Subject, Data: body}, "", version.FenceSeq)
		answer(admitted, err)
		if errors.Is(err, bus.ErrWrongLastSequence) {
			moved = err
			continue
		}
		if err != nil {
			return 0, err
		}
		if current != nil {
			if err := deleteReplaced(ctx, h, f, identity, current.seq, seq, budget); err != nil {
				if errors.Is(err, ErrUnavailable) || errors.Is(err, ErrRestored) {
					return 0, err
				}
				log.Warn("a fence's replaced version stays until its next write deletes it",
					"fence", f.Subject, "stream", f.Stream, "replaced", current.seq, "stored", seq, "error", err)
			}
		}
		return seq, nil
	}
	return 0, fmt.Errorf("%s moved before each of %d stores: %w", f.Subject, maxAttempts, moved)
}

// conditionedSize is the stored size of body on f's subject with the headers
// bus.Client.PublishIfLastSubjectSequence sends it under: the expected stream, and last, the
// expected last sequence of the subject.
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
func currentVersion(ctx context.Context, client *bus.Client, f Fence) (*fenceVersion, error) {
	msg, err := client.LastBySubject(ctx, f.Stream, f.Subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return versionOf(f, msg)
}

// versionOf is msg as a version of f: a message on f's own subject whose body is a fence version.
func versionOf(f Fence, msg bus.SubjectMessage) (*fenceVersion, error) {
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
// version of this fence is deleted, and each is spent from budget before it is sent. The reads end
// only at an answer at or past below, the version the read before them returned: a "no message"
// answer before it decides nothing (ErrUndecided), and the install that called it stores nothing,
// as after a delete no answer comes back for, so a fence never holds a third version.
func deleteOlder(ctx context.Context, h handles, f Fence, identity string, below uint64, budget *deleteBudget) error {
	for next := uint64(0); next < below; {
		msg, err := h.client.NextBySubject(ctx, f.Stream, f.Subject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return fmt.Errorf("%w: the read of %s's versions from %d answered no message below its current version at %d: %w", ErrUndecided, f.Subject, next, below, err)
		}
		if err != nil {
			return err
		}
		if msg.Sequence >= below {
			return nil
		}
		if err := budget.spend(f, msg.Sequence, errBeforeStore); err != nil {
			return err
		}
		if err := deleteVersion(ctx, h, f, identity, msg, budget); err != nil {
			return err
		}
		next = msg.Sequence + 1
	}
	return nil
}

// deleteReplaced deletes the version of f at replaced, the one a store at stored replaced, once a
// read at the stream's leader shows it still there; a version already gone needs nothing.
func deleteReplaced(ctx context.Context, h handles, f Fence, identity string, replaced, stored uint64, budget *deleteBudget) error {
	msg, err := h.client.NextBySubject(ctx, f.Stream, f.Subject, replaced)
	if errors.Is(err, bus.ErrNoMessage) {
		return nil
	}
	if err != nil {
		return err
	}
	if msg.Sequence != replaced || msg.Sequence >= stored {
		return nil
	}
	return deleteVersion(ctx, h, f, identity, msg, budget)
}

// deleteVersion deletes msg, which a read at the stream's leader answered on f's subject, by its
// sequence, once its body shows a version of the fence and, for a mailbox fence, once a read of
// ENVOY_MAILBOXES at its leader answers identity (sameIdentity). A delete no answer comes back for
// is spent from budget and, within it, sent again, since a second delete of a sequence the first
// removed is answered "not found"; it is sent with no identity read of its own, since a read of a
// stream whose leader does not answer would wait the client's request bound rather than
// DeleteTimeout, and the budget would no longer bound the takeover. A delete the stream refuses
// because the message is gone already, another owner's cleanup or a delete whose answer was lost
// having taken it, is no failure: the read at the leader that follows a refused delete decides.
func deleteVersion(ctx context.Context, h handles, f Fence, identity string, msg bus.SubjectMessage, budget *deleteBudget) error {
	if _, err := versionOf(f, msg); err != nil {
		return err
	}
	if f.Stream == native.MailboxStream {
		if err := sameIdentity(ctx, h.client, f, identity, msg.Sequence); err != nil {
			return err
		}
	}
	for {
		err := deleteBySequence(ctx, h.js, f.Stream, msg.Sequence)
		if err == nil {
			return nil
		}
		if errors.Is(err, errNoAnswer) && ctx.Err() == nil {
			if err := budget.spend(f, msg.Sequence, err); err != nil {
				return err
			}
			continue
		}
		again, readErr := h.client.NextBySubject(ctx, f.Stream, f.Subject, msg.Sequence)
		if errors.Is(readErr, bus.ErrNoMessage) || readErr == nil && again.Sequence != msg.Sequence {
			return nil
		}
		return fmt.Errorf("delete the version at %d of %s: %w", msg.Sequence, f.Subject, err)
	}
}

// sameIdentity reads f's stream's information at its leader and answers ErrRestored unless the
// stream's identity is identity, the one f's holder holds: a restore since its holder took it may
// hold another message at seq, the version the holder would delete.
func sameIdentity(ctx context.Context, client *bus.Client, f Fence, identity string, seq uint64) error {
	status, err := client.StreamStatus(ctx, f.Stream, "")
	if err != nil {
		return fmt.Errorf("read the identity of %s before the delete of %s's version at %d: %w", f.Stream, f.Subject, seq, err)
	}
	if status.ID != identity {
		return fmt.Errorf("%w: the identity of %s is %q, not %q, the one %s's holder holds; its version at %d is not deleted",
			ErrRestored, f.Stream, status.ID, identity, f.Subject, seq)
	}
	return nil
}

// deleteBudget counts the fence deletes of one takeover attempt, or of one refresh, that can each
// cost it a DeleteTimeout beyond the deletes of the versions its installs replace: each delete sent
// before a store, and each delete no answer came back for.
type deleteBudget struct{ n int }

// spend counts a delete of the version at seq of f, before a store or left unanswered as why says,
// and fails it unavailable once more than MaxLostDeleteAnswers were counted.
func (b *deleteBudget) spend(f Fence, seq uint64, why error) error {
	b.n++
	if b.n > MaxLostDeleteAnswers {
		return fmt.Errorf("%w: %d fence deletes came before a store or went unanswered, past the %d tolerated; the last was of the version at %d of %s: %w",
			ErrUnavailable, b.n, MaxLostDeleteAnswers, seq, f.Subject, why)
	}
	return nil
}

// errBeforeStore marks a delete an install sends before its store, of a version older than the
// fence's current one.
var errBeforeStore = errors.New("a delete before a store")

// errNoAnswer marks a delete that no answer came back for within DeleteTimeout: the stream may have
// committed it or not.
var errNoAnswer = errors.New("no answer came")

// deleteRequest is JetStream's request to delete one stored message by its sequence. no_erase
// leaves the message's bytes for the store to reuse, as nats.go's Stream.DeleteMsg asks: a fence
// version holds nothing to wipe.
type deleteRequest struct {
	Seq     uint64 `json:"seq"`
	NoErase bool   `json:"no_erase"`
}

// deleteBySequence deletes the message of stream at seq: one request to
// $JS.API.STREAM.MSG.DELETE.<stream>, the delete a fan-out storage connection is granted for both of
// its streams, which the stream's leader answers. It waits DeleteTimeout at most for the answer, or
// until ctx ends first, and fails errNoAnswer where none came.
func deleteBySequence(ctx context.Context, js jetstream.JetStream, stream string, seq uint64) error {
	body, err := json.Marshal(deleteRequest{Seq: seq, NoErase: true})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, DeleteTimeout)
	defer cancel()
	reply, err := js.Conn().RequestWithContext(ctx, "$JS.API.STREAM.MSG.DELETE."+stream, body)
	if err != nil {
		return fmt.Errorf("%w: %w", errNoAnswer, bus.Reconnecting(err))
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
