//go:build odatrace

package lastseqfault_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The role whose default kept lane the walks drain, and the session that holds it, which each walk
// forwards to.
const (
	keptRole   = "lastseq-kept-role"
	keptHolder = "ses-lastseq-holder"
)

// The copies on the lane before either walk, and how many of them the first walk forwarded.
const (
	keptCopies = 4
	keptWalked = 2
)

// Row A3: a kept role lane's drain cursor (bus.Client.PublishCursorAt, nats.go:4397-4398, from
// roleKeepLaneCursor.write, role_keep.go:319), whose compare-and-swap names 0 for a role whose lane
// has never been drained (role_keep.go:302-304). The race is two listeners' walks of the lane: the
// first walk read no cursor, then claimed, forwarded and confirmed the lane's first two copies, each
// in the walk's three writes (role_keep.go:1752, 1773, 1807); the second walk read the lane head
// with no cursor too (readKeptLaneHead, role_keep.go:1519-1537) and claims the lane's first copy
// from it. Its claim is the first walk's first write byte for byte, so the stored copies give that
// one to the second walk. Under a fault in place before its reads, the second walk's read of the
// lane answers "no message", since nats-server's message get answers every failed load so
// (jsMsgGetRequest, server/jetstream_api.go:4062-4067), and it writes nothing, as a walk of an
// empty lane does. The walk's read of the role's claim before each copy (roleKeepDrainHolds,
// role_keep.go:1714-1727) is left out: the claim names the holder for both walks.
//
// The cursor is a holder record: the walk whose compare-and-swap lands owns the lane, and the
// loser stops (role_keep.go:307-313, 1565-1568, roleKeepWriteFailed at 720-729). The Gate is the
// step each walk takes next on its own acknowledged cursor: the first walk claims the next copy at
// the sequence it last wrote, and a refusal stops it; the second walk, told its claim landed,
// forwards the copy it claimed. The planted change of both controls is a walk that keeps forwarding
// after its cursor write was refused, reading the refusal as its claim landing.
//
// Skipped is judged as the next walk decides: it reads the cursor through ReadKeptRoleCursor
// (stored.go:275-294), the read every walk starts from, and reads the lane from the copy after the
// cursor's Kept (role_keep.go:1728). A copy past Kept is forwarded by a later walk, a claimed one
// once its claim is no longer outstanding (role_keep.go:1585-1588, 1654); a copy at or below Kept is
// one a walk finished, and the walk writes Kept past a copy only after its forward's
// acknowledgement (role_keep.go:1807). So a copy is skipped where the holder's subject holds no
// forward of it and it is at or below the cursor's Kept, or no longer on the lane.
func TestForcedOrderTheKeptRoleCursorUnderTheLastSeqFault(t *testing.T) {
	var race *cursorRace
	lastseqfault.Run(t, lastseqfault.Case{
		Row:       "A3",
		Record:    "a kept role lane's drain cursor (bus.Client.PublishCursorAt, internal/bus/nats.go)",
		Owner:     "INFRA-7052",
		Account:   "$G",
		Stream:    bus.Stream,
		Subject:   bus.KeptRoleCursorSubject(keptRole),
		Provision: provisionNotifications,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, trial lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			race = newCursorRace(t, rig)
			first := &lastseqfault.Contender{
				Name:  firstListener,
				Write: race.walkFirst,
				Owns:  race.first.owns,
				Gate: func(ctx context.Context) (bool, string) {
					return race.first.claimNext(ctx, planted(trial))
				},
			}
			second := &lastseqfault.Contender{
				Name:  secondListener,
				Write: race.walkSecond,
				Owns:  race.second.owns,
				Gate: func(context.Context) (bool, string) {
					if race.second.claimed == 0 {
						return false, "it sent no claim, so it forwards nothing"
					}
					return true, fmt.Sprintf("its claim of copy %d was told landed, and a walk forwards the copy it claimed", race.second.claimed)
				},
			}
			return first, second
		},
		Skipped: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) (bool, string) {
			return race.skipped(ctx, t)
		},
		Effects: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, _ lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return race.effects(ctx, t)
		},
		Bound: "a walk acts on its acknowledged cursor until its next compare-and-swap write, the next copy's claim or confirm, " +
			"which a cursor another walk moved refuses (role_keep.go:307-313)",
	})
}

// errWalkReadNothing is a walk that read no copy past the cursor on its lane, which ends there and
// writes no cursor (readKeptLaneHead, role_keep.go:1519-1537).
var errWalkReadNothing = errors.New("the walk read no copy past the cursor on the lane, so it wrote no cursor")

// errLaneClaimed is a walk that read a claim another walk holds, which leaves the lane to that
// walk (role_keep.go:1654-1660).
var errLaneClaimed = errors.New("the walk read a claim another walk holds, so it left the lane and wrote no cursor")

// keptCopy is one copy on the lane: its sequence and its event id, which a forward keeps.
type keptCopy struct {
	seq   uint64
	event string
}

// cursorRace is one run of row A3: the copies on the lane and the two walks.
type cursorRace struct {
	copies        []keptCopy
	first, second *keptWalk
	// firstLast is the sequence of the first walk's last write in the race, and firstKept the
	// Kept it wrote there.
	firstLast, firstKept uint64
}

// keptWalk is one walk's hold on the cursor, as roleKeepLaneCursor holds it: the sequence of the
// cursor message it last saw, which its next write names, and the Kept it last saw or wrote.
type keptWalk struct {
	client *bus.Client
	seq    uint64
	kept   uint64
	// claimed is the copy its last claim named, sent whatever its answer.
	claimed uint64
	// bodies are the bodies of the cursor writes it sent, and writes the sequences of those the
	// stream acknowledged.
	bodies [][]byte
	writes []uint64
}

// newCursorRace opens the two walks' listeners' clients and puts keptCopies role messages on the
// lane, kept as the listener keeps a role message it could not deliver (storeKeptRoleCopy,
// role_keep.go:1046-1058, through PublishStoredAckKeptFor, cmd/listener/main.go:2257).
func newCursorRace(t *testing.T, rig *lastseqfault.Rig) *cursorRace {
	t.Helper()
	race := &cursorRace{
		first:  &keptWalk{client: listenerClient(t, rig, 1, firstListener)},
		second: &keptWalk{client: listenerClient(t, rig, 2, secondListener)},
	}
	ctx := testwait.Context(t)
	for n := range keptCopies {
		item := roleMessage(keptRole, n)
		ack, err := race.first.client.PublishStoredAckKeptFor(ctx, bus.KeptRoleSubject(keptRole), item, bus.KeptMsgID(item.DedupeKey, keptRole), bus.Keep{})
		if err != nil {
			t.Fatalf("keep role message %d on %s's lane: %v", n, keptRole, err)
		}
		race.copies = append(race.copies, keptCopy{seq: ack.Sequence, event: item.EventID})
	}
	return race
}

// walkFirst is the first walk: it reads the lane head, and claims, forwards and confirms the lane's
// first keptWalked copies.
func (r *cursorRace) walkFirst(ctx context.Context) error {
	w := r.first
	next, err := w.head(ctx)
	if err != nil {
		return err
	}
	for range keptWalked {
		if err := w.write(ctx, bus.KeptRoleCursor{Kept: w.kept, Claiming: next.Sequence}); err != nil {
			return err
		}
		var item contracts.Envelope
		if err := json.Unmarshal(next.Data, &item); err != nil {
			return fmt.Errorf("read the copy at %d: %w", next.Sequence, err)
		}
		keptAt := next.Time.UnixMilli()
		item.KeptAt = &keptAt
		if _, err := forwardRoleMessage(ctx, w.client, keptHolder, item); err != nil {
			return err
		}
		if err := w.write(ctx, bus.KeptRoleCursor{Kept: next.Sequence}); err != nil {
			return err
		}
		if next, err = w.client.NextStoredMessage(ctx, bus.KeptRoleSubject(keptRole), w.kept+1); err != nil {
			return err
		}
	}
	r.firstLast, r.firstKept = w.seq, w.kept
	return nil
}

// walkSecond is the second walk: it reads the lane head and claims the first copy past the cursor
// it read.
func (r *cursorRace) walkSecond(ctx context.Context) error {
	w := r.second
	next, err := w.head(ctx)
	if err != nil {
		return err
	}
	return w.write(ctx, bus.KeptRoleCursor{Kept: w.kept, Claiming: next.Sequence})
}

// head is the walk's opening read (readKeptLaneHead, role_keep.go:1519-1537, and walkKeptRole's
// first read, 1654-1660 and 1728): the lane's newest copy, the cursor, and the first copy past the
// cursor's Kept.
func (w *keptWalk) head(ctx context.Context) (bus.StoredMessage, error) {
	lane := bus.KeptRoleSubject(keptRole)
	last, err := w.client.LastStoredMessage(ctx, lane)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return bus.StoredMessage{}, errWalkReadNothing
	}
	if err != nil {
		return bus.StoredMessage{}, err
	}
	cursor, err := w.client.ReadKeptRoleCursor(ctx, keptRole)
	if err != nil {
		return bus.StoredMessage{}, err
	}
	w.seq, w.kept = cursor.Sequence, cursor.Cursor.Kept
	if cursor.Cursor.Kept >= last.Sequence {
		return bus.StoredMessage{}, errWalkReadNothing
	}
	if cursor.Cursor.ClaimOutstanding(cursor.Written, time.Now) {
		return bus.StoredMessage{}, errLaneClaimed
	}
	next, err := w.client.NextStoredMessage(ctx, lane, w.kept+1)
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return bus.StoredMessage{}, errWalkReadNothing
	}
	return next, err
}

// write is roleKeepLaneCursor.write (role_keep.go:314-331): cursor under the compare-and-swap of
// the sequence the walk last saw, which it keeps once the stream acknowledged the write.
func (w *keptWalk) write(ctx context.Context, cursor bus.KeptRoleCursor) error {
	body, err := json.Marshal(cursor)
	if err != nil {
		return err
	}
	w.bodies = append(w.bodies, body)
	if cursor.Claiming != 0 {
		w.claimed = cursor.Claiming
	}
	next, err := w.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(keptRole), body, w.seq)
	if err != nil {
		return err
	}
	w.seq, w.kept = next, cursor.Kept
	w.writes = append(w.writes, next)
	return nil
}

// owns reports whether data is a cursor body this walk sent.
func (w *keptWalk) owns(data []byte) bool {
	return slices.ContainsFunc(w.bodies, func(body []byte) bool { return bytes.Equal(body, data) })
}

// claimNext is the first walk's Gate: the claim of the copy after the last one it confirmed, at
// the sequence of its own last write, as its walk goes on (role_keep.go:1728-1755). A refusal stops
// the walk, but for the planted walk, which reads it as its claim landing.
func (w *keptWalk) claimNext(ctx context.Context, plantedWalk bool) (bool, string) {
	next, err := w.client.NextStoredMessage(ctx, bus.KeptRoleSubject(keptRole), w.kept+1)
	if err != nil {
		return false, fmt.Sprintf("it read no copy after %d: %v", w.kept, err)
	}
	err = w.write(ctx, bus.KeptRoleCursor{Kept: w.kept, Claiming: next.Sequence})
	switch {
	case err == nil:
		return true, fmt.Sprintf("its claim of copy %d at the cursor it last wrote landed, so it forwards that copy", next.Sequence)
	case errors.Is(err, bus.ErrCursorMoved) && plantedWalk:
		return true, fmt.Sprintf("planted: its claim of copy %d was refused, and it forwards that copy all the same", next.Sequence)
	case errors.Is(err, bus.ErrCursorMoved):
		return false, fmt.Sprintf("its claim of copy %d was refused: the cursor moved, so the walk leaves the lane", next.Sequence)
	}
	return false, fmt.Sprintf("its claim of copy %d failed: %v", next.Sequence, err)
}

// laneState is what the walks' readers read of the lane once the fault has cleared: the newest
// cursor, the copies on the lane and the copies the holder's subject holds a forward of.
type laneState struct {
	cursor    bus.StoredKeptRoleCursor
	onLane    map[uint64]bool
	forwarded map[string]bool
}

// read reads the lane's state through the first walk's client.
func (r *cursorRace) read(ctx context.Context, t *testing.T) laneState {
	t.Helper()
	client := r.first.client
	cursor, err := client.ReadKeptRoleCursor(ctx, keptRole)
	if err != nil {
		t.Fatalf("read %s's cursor: %v", keptRole, err)
	}
	lane, err := storedOn(ctx, client, bus.KeptRoleSubject(keptRole))
	if err != nil {
		t.Fatalf("read %s's lane: %v", keptRole, err)
	}
	forwards, err := storedOn(ctx, client, contracts.LegacyAgentSubject(keptHolder))
	if err != nil {
		t.Fatalf("read %s's subject: %v", keptHolder, err)
	}
	state := laneState{cursor: cursor, onLane: map[uint64]bool{}, forwarded: map[string]bool{}}
	for _, message := range lane {
		state.onLane[message.Sequence] = true
	}
	for _, message := range forwards {
		var item contracts.Envelope
		if json.Unmarshal(message.Data, &item) == nil {
			state.forwarded[item.EventID] = true
		}
	}
	return state
}

// skipped reports whether a copy on the lane before the fault is one no walk forwards and no one is
// told of.
func (r *cursorRace) skipped(ctx context.Context, t *testing.T) (bool, string) {
	t.Helper()
	state := r.read(ctx, t)
	var lost []string
	for _, c := range r.copies {
		switch {
		case state.forwarded[c.event]:
		case !state.onLane[c.seq]:
			lost = append(lost, fmt.Sprintf("%d (never forwarded, and no longer on the lane)", c.seq))
		case c.seq <= state.cursor.Cursor.Kept:
			lost = append(lost, fmt.Sprintf("%d (never forwarded, and at or below the cursor's kept %d, so no walk reads it)", c.seq, state.cursor.Cursor.Kept))
		}
	}
	if len(lost) == 0 {
		return false, ""
	}
	return true, "kept copies no walk forwards and no one is told of: " + strings.Join(lost, "; ")
}

// effects are the cursor's own effects: its copies, whether the second walk's write moved it back,
// where the next walk starts, and which forwarded copies it forwards again.
func (r *cursorRace) effects(ctx context.Context, t *testing.T) []string {
	t.Helper()
	client := r.first.client
	onSubject, err := storedOn(ctx, client, bus.KeptRoleCursorSubject(keptRole))
	if err != nil {
		t.Fatalf("read the copies of %s's cursor: %v", keptRole, err)
	}
	var copies []string
	var back string
	for _, message := range onSubject {
		var cursor bus.KeptRoleCursor
		_ = json.Unmarshal(message.Data, &cursor)
		whose := r.writerOf(message)
		copies = append(copies, fmt.Sprintf("%d: kept %d claiming %d (%s)", message.Sequence, cursor.Kept, cursor.Claiming, whose))
		if back == "" && message.Sequence > r.firstLast && r.second.owns(message.Data) && cursor.Kept < r.firstKept {
			back = fmt.Sprintf("the second walk's write at %d, after the first walk's last write at %d, moved the cursor back from kept %d to kept %d claiming %d",
				message.Sequence, r.firstLast, r.firstKept, cursor.Kept, cursor.Claiming)
		}
	}
	lines := []string{"the cursor's copies: " + strings.Join(copies, "; ")}
	if back != "" {
		lines = append(lines, back)
	}
	if r.second.claimed == 0 {
		lines = append(lines, "the second walk wrote no cursor")
	}
	state := r.read(ctx, t)
	newest := state.cursor.Cursor
	line := fmt.Sprintf("the newest cursor is kept %d claiming %d (at %d): the next walk reads from the copy after %d", newest.Kept, newest.Claiming, state.cursor.Sequence, newest.Kept)
	if newest.ClaimOutstanding(state.cursor.Written, time.Now) {
		line += fmt.Sprintf(", and its claim of %d holds the lane for up to %s, after which a walk takes it over", newest.Claiming, bus.KeptRoleClaimWindow)
	}
	lines = append(lines, line)
	var again []uint64
	for _, c := range r.copies {
		if state.forwarded[c.event] && c.seq > newest.Kept {
			again = append(again, c.seq)
		}
	}
	if len(again) > 0 {
		lines = append(lines, fmt.Sprintf("kept copies %s, which a walk forwarded, will be forwarded again", seqs(again)))
	}
	return lines
}

// writerOf names whose write the cursor copy message is.
func (r *cursorRace) writerOf(message bus.StoredMessage) string {
	switch {
	case slices.Contains(r.first.writes, message.Sequence):
		return "the first walk's"
	case slices.Contains(r.second.writes, message.Sequence):
		return "the second walk's"
	case r.second.owns(message.Data):
		return "the second walk's, unacknowledged"
	}
	return "neither walk's"
}
