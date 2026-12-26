package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// fenceVersion is one stored version of a fence: its sequence and body.
type fenceVersion struct {
	seq   uint64
	fence listenerwire.FanoutFence
}

// install stores a new version of f for version's term and holder: it reads the fence's current
// version at the stream's leader, and refuses where that version is a higher term's
// (ErrSuperseded); then stores the new version, naming the current one in fence_seq and carrying
// the fields of it that this release does not know, by compare-and-set on the subject's last
// sequence being the current one's. Where that read finds no version, the store goes through the
// expect-empty guard (bus.CreateIfAbsent): it expects the last sequence the stream's leader holds
// on the subject, 0 where its index lists none, and a version the guard finds there
// (bus.ErrSubjectExists) is read again; over a record the leader lists and cannot read it stores
// nothing and answers ErrKeyUnavailable, reported to log as an alert. A store refused because the
// subject moved since the read reads again and writes again, maxAttempts times in all. A refusal
// while another write of the subject is still being applied proves no other version
// (writeInProcess): within the same attempt the store is read and sent again each retryEvery on
// clk, for at most takeoverRequestWait, which also bounds each store's wait for its answer. It
// answers the sequence it stored. The store carries no Nats-Msg-Id and no TTL
// (bus.Client.PublishIfLastSubjectSequence): a fence version must never be dropped as a duplicate
// of a message another writer stored under an id it could predict, nor expire out of
// ENVOY_MAILBOXES, which keeps every message without a TTL for ever.
//
// A copy-fence write deletes nothing. Every write the copy fence guards expects the subject's last
// sequence, so an older version refuses it as surely as a deleted one, and each older version
// leaves ENVOY_NOTIFICATIONS at the stream's age.
//
// A mailbox fence, whose versions ENVOY_MAILBOXES would keep for ever, never holds a third version:
// before its store, install deletes every version older than the current one (deleteOlder), a
// crashed owner's leftover among them, and the version a takeover replaced where its owner's
// cleanup has not deleted it yet. The current one, the version the store replaces, it leaves
// stored, and answers its sequence, 0 where it replaced none: its delete is the caller's
// (deleteReplaced), a refresh's at once and a takeover's owner's after the partition's first copy
// (Owner.CleanUpFence), so no delete wait comes before that copy but a leftover's. Each delete
// before a store, and each delete no answer comes back for, is spent from budget, which one
// takeover attempt's or one refresh's installs share: past MaxLostDeleteAnswers the install fails
// unavailable (ErrUnavailable) and sends no further delete. Each delete is sent only under identity,
// the stream identity the fence's holder took at its activation, or at its last recovery in place
// (deleteVersion): a restore since then may hold another message at the version's sequence, and
// stops the install restored (ErrRestored) with no delete sent.
//
// A Fence with no subject is one its holder does not hold, the router slot's mailbox fence:
// install stores nothing for it and answers 0.
func install(ctx context.Context, h handles, log *slog.Logger, clk clock.Clock, f Fence, identity string, version listenerwire.FanoutFence, budget *deleteBudget) (stored, replaced uint64, err error) {
	if f.Subject == "" {
		return 0, 0, nil
	}
	deletes := f.Stream == native.MailboxStream
	var moved error
	attemptAt := clk.Now()
	for attempt := 0; attempt < maxAttempts; {
		current, err := currentVersion(ctx, h, log, f)
		if err != nil {
			return 0, 0, err
		}
		version.FenceSeq, version.Unknown = 0, nil
		if current != nil {
			if current.fence.Term > version.Term {
				return 0, 0, fmt.Errorf("%s holds term %d's version at %d: %w", f.Subject, current.fence.Term, current.seq, ErrSuperseded)
			}
			if deletes {
				if err := deleteOlder(ctx, h, f, identity, current.seq, budget); err != nil {
					return 0, 0, err
				}
			}
			version.FenceSeq, version.Unknown = current.seq, current.fence.Unknown
		}
		body, err := listenerwire.EncodeFanout(version)
		if err != nil {
			return 0, 0, err
		}
		store := func(ctx context.Context, last uint64) (uint64, error) {
			if err := h.mayServe(ctx); err != nil {
				return 0, err
			}
			return h.client.PublishIfLastSubjectSequence(ctx, f.Stream, bus.SubjectWrite{Subject: f.Subject, Data: body}, "", last)
		}
		var seq uint64
		write, cancel := context.WithTimeout(ctx, takeoverRequestWait)
		if current == nil {
			seq, err = bus.CreateIfAbsent(write, h.api, f.Stream, f.Subject, guardWriter, store)
		} else {
			seq, err = store(write, version.FenceSeq)
		}
		cancel()
		switch {
		case errors.Is(err, bus.ErrUnreadableSubject):
			return 0, 0, keyUnavailable(log, f.Stream, f.Subject, err)
		case writeInProcess(err) && clk.Now().Sub(attemptAt) < takeoverRequestWait:
			if err := clk.Sleep(ctx, retryEvery); err != nil {
				return 0, 0, err
			}
			continue
		case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrSubjectExists):
			moved = err
			attempt++
			attemptAt = clk.Now()
			continue
		case err != nil:
			return 0, 0, err
		}
		if deletes {
			replaced = version.FenceSeq
		}
		return seq, replaced, nil
	}
	return 0, 0, fmt.Errorf("%s moved before each of %d stores: %w", f.Subject, maxAttempts, moved)
}

// currentVersion is f's newest version, read at the stream's leader, or nil where the fence holds
// none, which a "no message" shows only where the leader lists no message on its subject
// (newestOrNone). A message on the fence's subject that is no fence version refuses the read: no
// write of the fence goes on past what it cannot weigh.
func currentVersion(ctx context.Context, h handles, log *slog.Logger, f Fence) (*fenceVersion, error) {
	msg, found, err := newestOrNone(ctx, h.client, h.api.Unreadable, f.Stream, f.Subject)
	if errors.Is(err, bus.ErrUnreadableSubject) {
		return nil, keyUnavailable(log, f.Stream, f.Subject, err)
	}
	if err != nil || !found {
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
// only at an answer at or past below, the version the read before them returned: a read that
// returns no message before it (ReadNoMessage) decides nothing (ErrUndecided), and the install that
// called it stores nothing, as after a delete no answer comes back for, so a fence never holds a
// third version. Where a refused delete's read of the versions from the one it deleted on shows
// that one gone, that read's answer is the next read's (deleteVersion).
func deleteOlder(ctx context.Context, h handles, f Fence, identity string, below uint64, budget *deleteBudget) error {
	var read *versionsRead
	for next := uint64(0); next < below; {
		if read == nil {
			read = &versionsRead{}
			read.msg, read.err = h.client.NextBySubject(ctx, f.Stream, f.Subject, next)
			read.err = CountUnreadable(h.api.Unreadable, f.Stream, read.err)
		}
		msg, err := read.msg, read.err
		if ReadNoMessage(err) {
			return fmt.Errorf("%w: the read of %s's versions from %d returned no message below its current version at %d: %w", ErrUndecided, f.Subject, next, below, err)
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
		if read, err = deleteVersion(ctx, h, f, identity, msg, budget); err != nil {
			return err
		}
		next = msg.Sequence + 1
	}
	return nil
}

// versionsRead is the answer to a read at the stream's leader of a fence's versions from a sequence
// on (bus.Client.NextBySubject): the first version at or after it, or the read's error.
type versionsRead struct {
	msg bus.SubjectMessage
	err error
}

// deleteReplaced deletes the version of f at replaced, the one a store at stored replaced, once a
// read at the stream's leader shows it still there; a version already gone needs nothing. The read
// ends only at an answer at or past replaced: the version at stored is above it, so a read that
// returns no message (ReadNoMessage) decides nothing (ErrUndecided).
func deleteReplaced(ctx context.Context, h handles, f Fence, identity string, replaced, stored uint64, budget *deleteBudget) error {
	msg, err := h.client.NextBySubject(ctx, f.Stream, f.Subject, replaced)
	err = CountUnreadable(h.api.Unreadable, f.Stream, err)
	if ReadNoMessage(err) {
		return fmt.Errorf("%w: the read of %s's versions from %d returned no message below its version at %d: %w", ErrUndecided, f.Subject, replaced, stored, err)
	}
	if err != nil {
		return err
	}
	if msg.Sequence != replaced || msg.Sequence >= stored {
		return nil
	}
	_, err = deleteVersion(ctx, h, f, identity, msg, budget)
	return err
}

// deleteVersion deletes msg, which a read at the stream's leader answered on f's subject, by its
// sequence, once its body shows a version of the fence and a read of the stream at its leader
// answers identity (sameIdentity). A delete no answer comes back for is spent from budget and,
// within it, sent again, since a second delete of a sequence the first removed is answered "not
// found"; it is sent with no identity read of its own, since a read of a stream whose leader does
// not answer would wait the client's request bound rather than DeleteTimeout, and the budget would
// no longer bound the takeover. A delete the stream refuses because the message is gone already,
// another owner's cleanup or a delete whose answer was lost having taken it, is no failure: the
// read at the leader of the versions from msg on that follows a refused delete decides, and where
// it shows msg gone, deleteVersion answers it, the first version past msg or no message, which is
// what a read from the sequence after msg answers.
func deleteVersion(ctx context.Context, h handles, f Fence, identity string, msg bus.SubjectMessage, budget *deleteBudget) (*versionsRead, error) {
	if _, err := versionOf(f, msg); err != nil {
		return nil, err
	}
	if err := sameIdentity(ctx, h, f, identity, msg.Sequence); err != nil {
		return nil, err
	}
	for {
		if err := h.mayServe(ctx); err != nil {
			return nil, err
		}
		err := deleteBySequence(ctx, h.js, f.Stream, msg.Sequence)
		if err == nil {
			return nil, nil
		}
		if errors.Is(err, errNoAnswer) && ctx.Err() == nil {
			if err := budget.spend(f, msg.Sequence, err); err != nil {
				return nil, err
			}
			continue
		}
		again, readErr := h.client.NextBySubject(ctx, f.Stream, f.Subject, msg.Sequence)
		readErr = CountUnreadable(h.api.Unreadable, f.Stream, readErr)
		if ReadNoMessage(readErr) || readErr == nil && again.Sequence != msg.Sequence {
			return &versionsRead{msg: again, err: readErr}, nil
		}
		return nil, fmt.Errorf("delete the version at %d of %s: %w", msg.Sequence, f.Subject, err)
	}
}

// sameIdentity reads f's stream's information at its leader and answers ErrRestored unless the
// stream's identity is identity, the one f's holder holds: a restore since its holder took it may
// hold another message at seq, the version the holder would delete.
func sameIdentity(ctx context.Context, h handles, f Fence, identity string, seq uint64) error {
	status, err := h.status(ctx, f.Stream, "")
	if err != nil {
		return fmt.Errorf("read the identity of %s before the delete of %s's version at %d: %w", f.Stream, f.Subject, seq, err)
	}
	if status.ID != identity {
		return fmt.Errorf("%w: the identity of %s is %q, not %q, the one %s's holder holds; its version at %d is not deleted",
			ErrRestored, f.Stream, status.ID, identity, f.Subject, seq)
	}
	return nil
}

// deleteBudget counts the fence deletes of one takeover attempt, of one refresh, or of one attempt
// of an owner's cleanup (Owner.CleanUpFence), that can each cost it a DeleteTimeout: each delete
// sent before a store, and each delete no answer came back for. A delete of the version a store
// replaced, answered, counts for nothing.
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
// $JS.API.STREAM.MSG.DELETE.<stream>, which the stream's leader answers. It waits DeleteTimeout at
// most for the answer, or until ctx ends first, and fails errNoAnswer where none came.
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
