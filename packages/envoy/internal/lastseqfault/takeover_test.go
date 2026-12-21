//go:build odatrace

package lastseqfault_test

import (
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
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/lastseqfault"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/roleholder"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The role a takeover or handover record names, the session it was taken from and, for a handover,
// the session that took it. Each is a session id a session consumer can be named for
// (bus.SessionConsumerName), as both writes require.
const (
	takenRole         = "lastseq-taken-role"
	takenPrevious     = "ses-lastseq-previous"
	handoverSuccessor = "ses-lastseq-successor"
)

// The role messages on the previous holder's subject before either write, and how many of them
// the first writer's pass copied before it stopped.
const (
	takenRoleMessages = 4
	takenCopiedFirst  = 2
)

// The names of the two listeners' connections, the first writer's and the second's.
const (
	firstListener  = "lastseqfault-listener-a"
	secondListener = "lastseqfault-listener-b"
)

// Row A1: the claim route's takeover record (bus.Client.WriteTakeoverRecord, takeover.go:212, from
// publishTakeover, role_takeover.go:417), written under a fresh attempt id, so only a resend of the
// same attempt meets a subject that holds a record. The bus sends a conditional write once
// (sendStored, nats.go:4189-4190, 4237), so the race is the inventory's: the first writer is the
// claim's write of attempt X and the first pass of that record, which copied the first two of the
// previous holder's four role messages and stopped there, as a pass whose copy failed writes the
// record at the message it reached (role_takeover.go:769-772, 815-817), the write naming the
// sequence it read (WriteTakeoverRecordAt). The second writer is a resend of the claim's write,
// byte for byte, made on a connection of its own. The claim's own first write is that same body,
// so the stored copies give it to the second writer, whose value it holds.
//
// Skipped is judged as the next pass decides (recordRace.nextPass): it reads the record through
// TakeoverRecords, the read every pass starts from (passRecords, role_takeover.go:486-491), which
// answers each subject's newest message (takeover.go:352) and leaves out one it reads as absent
// (takeover.go:353-355). A finished record runs no pass (role_takeover.go:511). An unfinished one
// reads the previous holder's subject from its Next, or, at Next 0, from the previous holder's
// floor (takeoverStart, role_takeover.go:886-892) or, with no floor known, from the first message
// stored a KeptRoleWindowMax before the record's base (role_takeover.go:893-903; the base is its
// ClaimedAt or HolderSeenAt, role_takeover.go:738), and copies each role message of the record's
// role stored at or after its base less the message's keep window (role_takeover.go:788-791). A
// role message the first pass did not copy is skipped when no pass copies it then: no record, a
// finished one, a start past it, a base that drops it, or a message no longer on the subject. A pass
// that drops a message tells no one: it moves past it (role_takeover.go:792-795). The pass's other
// gates, the role's claim naming the previous holder (role_takeover.go:718-737), are left out: they
// stand alike for every record of the claim. No writer acts on the record it was told landed: every
// pass reads the newest through TakeoverRecords, so the case has no Gate.
//
// The planted change of both controls is a pass that trusts a record's fresh copy over an earlier
// copy that had started: a change that, to stop a resend's fresh copy from copying again what the
// earlier copy copied, starts that fresh record where the previous holder's subject ends.
func TestForcedOrderTheTakeoverRecordUnderTheLastSeqFault(t *testing.T) {
	subject := bus.TakeoverSubject(takenRole, takenPrevious, id.New())
	var race *recordRace
	lastseqfault.Run(t, lastseqfault.Case{
		Row:       "A1",
		Record:    "a role's takeover record (bus.Client.WriteTakeoverRecord, internal/bus/takeover.go)",
		Owner:     "INFRA-7052",
		Account:   "$G",
		Stream:    bus.Stream,
		Subject:   subject,
		Provision: provisionNotifications,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, _ lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			claim := bus.TakeoverRecord{Role: takenRole, Previous: takenPrevious, ClaimedAt: time.Now().UnixMilli()}
			race = newRecordRace(t, rig, subject, claim)
			first := &lastseqfault.Contender{
				Name:  firstListener,
				Write: func(ctx context.Context) error { return race.claimAndPass(ctx, race.firstClient.WriteTakeoverRecord) },
				Owns: func(data []byte) bool {
					record, ok := decodeTakeoverRecord(data)
					return ok && record.ClaimedAt == claim.ClaimedAt && record.Next != 0
				},
			}
			second := &lastseqfault.Contender{
				Name:  secondListener,
				Write: func(ctx context.Context) error { return race.secondClient.WriteTakeoverRecord(ctx, subject, claim) },
				Owns: func(data []byte) bool {
					record, ok := decodeTakeoverRecord(data)
					return ok && record == claim
				},
			}
			return first, second
		},
		Skipped: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) (bool, string) {
			return race.nextPass(ctx, t, trial).skipped()
		},
		Effects: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return race.nextPass(ctx, t, trial).effects()
		},
	})
}

// Row A2: the claim route's handover record (bus.Client.WriteHandoverRecord, takeover.go:250, from
// publishHandover, role_handover.go:99), whose subject is one for every claim of the role by the
// successor naming the previous session (HandoverSubject, takeover.go:48-55): the claim route
// writes it at each such claim, a refusal being an earlier claim's record whose passes go on
// (role_handover.go:75-81, takeover.go:251-253), "so a session that claims its role again at every
// registration costs one record". So the race is a re-claim: the first writer is the successor's
// claim and the first pass of its record, which copied the first two of the previous session's
// four role messages and stopped there (role_takeover.go:769-772, 815-817); the second writer is the
// same successor's claim of the role an hour and ten minutes later, naming the same previous
// session, its record's ClaimedAt read on its listener's clock then (role_handover.go:98), which
// is past the first's by more than the keep window of a role message with no keep time
// (roleholder.KeptRoleWindow). The case puts that later clock reading in the record; the stream's
// store times stay the real ones, so the messages are as old against it as they would be an hour
// on. WriteHandoverRecord answers a refusal nil, as the record already there (takeover.go:251-253),
// so the second writer's value is a handover record of the claim standing: the first writer's own
// first write, a record of this subject at Next 0, holds it too, and the stored copies give that
// one to the second writer.
//
// Skipped is judged as for row A1 (recordRace.nextPass), with a handover record's own rules: a role
// message of any role is copied, and with no floor known the pass starts at the previous
// session's first message (role_takeover.go:898-900). The handover fence (handoverFence,
// role_takeover.go:722-734) is left out: the same two sessions and principal stand for both
// records. A record whose base the re-claim moved drops by Envoy's own code each role message
// stored before that base less its keep window (role_takeover.go:788-791), which the first
// record's next pass would have copied.
//
// The planted change of both controls is row A1's.
func TestForcedOrderTheHandoverRecordUnderTheLastSeqFault(t *testing.T) {
	subject := bus.HandoverSubject(takenRole, takenPrevious, handoverSuccessor)
	var race *recordRace
	lastseqfault.Run(t, lastseqfault.Case{
		Row:       "A2",
		Record:    "a claim's handover record (bus.Client.WriteHandoverRecord, internal/bus/takeover.go)",
		Owner:     "INFRA-7052",
		Account:   "$G",
		Stream:    bus.Stream,
		Subject:   subject,
		Provision: provisionNotifications,
		Contenders: func(t *testing.T, rig *lastseqfault.Rig, _ lastseqfault.Trial) (*lastseqfault.Contender, *lastseqfault.Contender) {
			claimed := time.Now()
			earlier := bus.TakeoverRecord{Role: takenRole, Previous: takenPrevious, ClaimedAt: claimed.UnixMilli()}
			later := earlier
			later.ClaimedAt = claimed.Add(roleholder.KeptRoleWindow + 10*time.Minute).UnixMilli()
			race = newRecordRace(t, rig, subject, earlier)
			first := &lastseqfault.Contender{
				Name:  firstListener,
				Write: func(ctx context.Context) error { return race.claimAndPass(ctx, race.firstClient.WriteHandoverRecord) },
				Owns:  claimedAt(earlier.ClaimedAt),
			}
			second := &lastseqfault.Contender{
				Name:  secondListener,
				Write: func(ctx context.Context) error { return race.secondClient.WriteHandoverRecord(ctx, subject, later) },
				Owns: func(data []byte) bool {
					record, ok := decodeTakeoverRecord(data)
					return ok && (record.ClaimedAt == later.ClaimedAt || record.ClaimedAt == earlier.ClaimedAt && record.Next == 0 && !record.Finished)
				},
			}
			return first, second
		},
		Skipped: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) (bool, string) {
			return race.nextPass(ctx, t, trial).skipped()
		},
		Effects: func(ctx context.Context, t *testing.T, _ *lastseqfault.Rig, trial lastseqfault.Trial, _, _ *lastseqfault.Contender) []string {
			return race.nextPass(ctx, t, trial).effects()
		},
	})
}

// provisionNotifications makes the notification stream on the rig at three copies, as the
// listener's own provisioning makes it (testnatsstream.Provision).
func provisionNotifications(t *testing.T, rig *lastseqfault.Rig) {
	t.Helper()
	bustest.ProvisionStream(t, rig.Cluster.URLs(), testnatsstream.Settings{Replicas: 3})
}

// listenerClient is a listener's bus client on a connection of its own to the rig's member for
// contender n, named name.
func listenerClient(t *testing.T, rig *lastseqfault.Rig, n int, name string) *bus.Client {
	t.Helper()
	return bustest.Client(t, rig.ContenderURL(n), bustest.AnsweredOnTheWallClock(t, bus.WithName(name))...)
}

// roleMessage is the n-th role message a sender publishes to role.
func roleMessage(role string, n int) contracts.Envelope {
	key := fmt.Sprintf("lastseq-%s-%d-%s", role, n, id.New())
	return contracts.Envelope{
		EventID:        key,
		Source:         "agent",
		SourceEventID:  key,
		SourceSession:  "ses-lastseq-sender",
		Topic:          contracts.RoleTopicPrefix + role,
		DedupeKey:      key,
		IssuedAt:       time.Now().UnixMilli(),
		PayloadSummary: "role message " + key,
		TraceID:        key,
	}
}

// forwardRoleMessage stores item on holder's agent subject as the role lane forwards it
// (roleForward.forwarded and msgID, cmd/listener/role_lane.go; startRoleForward), and answers the
// sequence the stream stored it at.
func forwardRoleMessage(ctx context.Context, client *bus.Client, holder string, item contracts.Envelope) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	subject := contracts.LegacyAgentSubject(holder)
	forwarded := item
	forwarded.DedupeKey = contracts.RoleForwardDedupeKey(item, holder)
	pending, err := client.StartRequestStoredWithin(ctx, subject, forwarded, bus.ForwardMsgID(item.EventID, subject), bus.Keep{})
	if err != nil {
		return 0, err
	}
	ack, err := pending.Wait()
	return ack.Sequence, err
}

// storedOn is every message the stream holds on subject, oldest first, read as a walk or a pass
// reads them (bus.Client.NextStoredMessage).
func storedOn(ctx context.Context, client *bus.Client, subject string) ([]bus.StoredMessage, error) {
	var messages []bus.StoredMessage
	for seq := uint64(1); ; {
		message, err := client.NextStoredMessage(ctx, subject, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			return messages, nil
		}
		if err != nil {
			return nil, err
		}
		messages = append(messages, message)
		seq = message.Sequence + 1
	}
}

// seqs is a list of sequences as a line names them.
func seqs(list []uint64) string {
	words := make([]string, len(list))
	for i, seq := range list {
		words[i] = fmt.Sprint(seq)
	}
	return strings.Join(words, ", ")
}

// planted reports whether trial runs a control whose change the case plants itself.
func planted(trial lastseqfault.Trial) bool {
	return trial.Variant == lastseqfault.PlantedSuccess || trial.Variant == lastseqfault.PlantedNoGate
}

// recordRace is one run of row A1 or A2: the record's subject, the two listeners' clients, the
// first writer's claim, the role messages on the previous holder's subject, and how far the first
// writer's pass copied them.
type recordRace struct {
	subject                   string
	handover                  bool
	firstClient, secondClient *bus.Client
	firstClaim                bus.TakeoverRecord
	// messages are the sequences of the role messages on the previous holder's subject.
	messages []uint64
	// copied is the Next the first writer's pass wrote: it copied each message below it.
	copied uint64
	// firstLast is the sequence of the first writer's last write: each later copy on the subject is
	// the second writer's.
	firstLast uint64
}

// newRecordRace opens the two listeners' clients and puts takenRoleMessages role messages of
// takenRole on the previous holder's subject, as the role lane forwarded them to it before the
// claim. first is the first writer's claim.
func newRecordRace(t *testing.T, rig *lastseqfault.Rig, subject string, first bus.TakeoverRecord) *recordRace {
	t.Helper()
	race := &recordRace{
		subject:      subject,
		firstClient:  listenerClient(t, rig, 1, firstListener),
		secondClient: listenerClient(t, rig, 2, secondListener),
		firstClaim:   first,
	}
	_, race.handover = bus.TakeoverSuccessor(subject)
	ctx := testwait.Context(t)
	for n := range takenRoleMessages {
		seq, err := forwardRoleMessage(ctx, race.firstClient, takenPrevious, roleMessage(takenRole, n))
		if err != nil {
			t.Fatalf("forward role message %d to %s: %v", n, takenPrevious, err)
		}
		race.messages = append(race.messages, seq)
	}
	return race
}

// claimAndPass is the first writer: the claim route's write of its record through write, and then
// the record's first pass, which read it as every pass does (TakeoverRecords) and wrote it at the
// message after the last one it copied, naming the sequence it read (WriteTakeoverRecordAt).
func (r *recordRace) claimAndPass(ctx context.Context, write func(context.Context, string, bus.TakeoverRecord) error) error {
	if err := write(ctx, r.subject, r.firstClaim); err != nil {
		return err
	}
	records, err := r.firstClient.TakeoverRecords(ctx, takenRole)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(records, func(stored bus.StoredTakeoverRecord) bool { return stored.Subject == r.subject })
	if i < 0 {
		return fmt.Errorf("the record's first pass read no record on %s: %+v", r.subject, records)
	}
	passed := records[i].Record
	passed.Next = r.messages[takenCopiedFirst-1] + 1
	seq, err := r.firstClient.WriteTakeoverRecordAt(ctx, records[i], passed)
	if err != nil {
		return err
	}
	r.copied, r.firstLast = passed.Next, seq
	return nil
}

// claimedAt is the Owns of a writer whose record names claimed as its ClaimedAt.
func claimedAt(claimed int64) func([]byte) bool {
	return func(data []byte) bool {
		record, ok := decodeTakeoverRecord(data)
		return ok && record.ClaimedAt == claimed
	}
}

// decodeTakeoverRecord is data read as a takeover record's body.
func decodeTakeoverRecord(data []byte) (bus.TakeoverRecord, bool) {
	var record bus.TakeoverRecord
	return record, json.Unmarshal(data, &record) == nil
}

// takeoverPass is what the record's next pass does once the fault has cleared (nextPass).
type takeoverPass struct {
	// copies are the record's copies on its subject, each as a line names it.
	copies []string
	// newest is the record TakeoverRecords answers for the subject, and whose its writer is; nil
	// where it answers none.
	newest *bus.StoredTakeoverRecord
	whose  string
	// start is the sequence the pass reads the previous holder's subject from, 0 for no pass, and
	// why.
	start    uint64
	startWhy string
	// again are the role messages the first pass copied that this one copies again, left those
	// it had not copied that this one copies, and dropped those it had not copied that no pass
	// copies, each with why.
	again, left []uint64
	dropped     []string
}

// nextPass reads, through the listener's own readers, what the record's next pass does once the
// fault has cleared, on the first listener's client, and under a planted control what the planted
// pass does (the test's doc comment).
func (r *recordRace) nextPass(ctx context.Context, t *testing.T, trial lastseqfault.Trial) takeoverPass {
	t.Helper()
	client := r.firstClient
	agent := contracts.LegacyAgentSubject(takenPrevious)
	var pass takeoverPass
	onSubject, err := storedOn(ctx, client, r.subject)
	if err != nil {
		t.Fatalf("read the copies of %s: %v", r.subject, err)
	}
	earlierStarted := false
	for i, message := range onSubject {
		record, _ := decodeTakeoverRecord(message.Data)
		pass.copies = append(pass.copies, fmt.Sprintf("%d: the %s's (claimed_at %d, next %d, finished %t)",
			message.Sequence, r.writerOf(message.Sequence), record.ClaimedAt, record.Next, record.Finished))
		if i < len(onSubject)-1 && (record.Next != 0 || record.FloorMissed) {
			earlierStarted = true
		}
	}
	records, err := client.TakeoverRecords(ctx, takenRole)
	if err != nil {
		t.Fatalf("read %s's takeover records: %v", takenRole, err)
	}
	if i := slices.IndexFunc(records, func(stored bus.StoredTakeoverRecord) bool { return stored.Subject == r.subject }); i >= 0 {
		pass.newest = &records[i]
		pass.whose = r.writerOf(records[i].Sequence)
	}
	var base time.Time
	switch {
	case pass.newest == nil:
		pass.startWhy = "TakeoverRecords answers no record on the subject, so no pass runs"
	case pass.newest.Record.Finished:
		pass.startWhy = "the newest record is finished, so no pass runs"
	case pass.newest.Record.Next != 0:
		pass.start = pass.newest.Record.Next
		pass.startWhy = "the newest record's Next"
	case planted(trial) && earlierStarted:
		last, err := client.LastStoredSequence(ctx, agent)
		if err != nil {
			t.Fatalf("read the end of %s: %v", agent, err)
		}
		pass.start = last + 1
		pass.startWhy = "planted: a fresh copy over an earlier copy that had started starts where the previous holder's subject ends"
	default:
		pass.start, pass.startWhy = r.passStart(ctx, t, *pass.newest)
	}
	if pass.newest != nil {
		base = time.UnixMilli(max(pass.newest.Record.ClaimedAt, pass.newest.Record.HolderSeenAt))
	}
	onAgent, err := storedOn(ctx, client, agent)
	if err != nil {
		t.Fatalf("read %s: %v", agent, err)
	}
	held := map[uint64]bool{}
	for _, message := range onAgent {
		held[message.Sequence] = true
		if !r.roleMessage(message) {
			continue
		}
		copiedBefore := message.Sequence < r.copied
		window := keepWindow(message)
		copies := pass.start != 0 && message.Sequence >= pass.start && !message.Time.Before(base.Add(-window))
		switch {
		case copies && copiedBefore:
			pass.again = append(pass.again, message.Sequence)
		case copies:
			pass.left = append(pass.left, message.Sequence)
		case copiedBefore:
		case pass.start == 0:
			pass.dropped = append(pass.dropped, fmt.Sprintf("%d (%s)", message.Sequence, pass.startWhy))
		case message.Sequence < pass.start:
			pass.dropped = append(pass.dropped, fmt.Sprintf("%d (before the pass's start %d: %s)", message.Sequence, pass.start, pass.startWhy))
		default:
			pass.dropped = append(pass.dropped, fmt.Sprintf("%d (stored at %s, before the record's base %s less its keep window %s)",
				message.Sequence, message.Time.UTC().Format(time.RFC3339), base.UTC().Format(time.RFC3339), window))
		}
	}
	for _, seq := range r.messages {
		if seq >= r.copied && !held[seq] {
			pass.dropped = append(pass.dropped, fmt.Sprintf("%d (no longer on %s)", seq, agent))
		}
	}
	return pass
}

// passStart is where the listener's next pass of stored, an unfinished record at Next 0, reads
// the previous holder's subject from (takeoverStart, role_takeover.go:880-911): after the previous
// holder's floor where one is known, and otherwise, once a pass has marked the floor missed, the
// first message stored a KeptRoleWindowMax before the record's base, or for a handover the
// subject's first message.
func (r *recordRace) passStart(ctx context.Context, t *testing.T, stored bus.StoredTakeoverRecord) (uint64, string) {
	t.Helper()
	client := r.firstClient
	agent := contracts.LegacyAgentSubject(takenPrevious)
	floor, known, err := client.SessionReadFloor(ctx, takenPrevious)
	if err != nil {
		t.Fatalf("read %s's floor: %v", takenPrevious, err)
	}
	if known {
		return floor + 1, "the newest record is at Next 0, so after the previous holder's floor"
	}
	base := time.UnixMilli(max(stored.Record.ClaimedAt, stored.Record.HolderSeenAt))
	var first bus.StoredMessage
	why := "the newest record is at Next 0 and the previous holder's floor is unknown, so the first message stored " +
		bus.KeptRoleWindowMax.String() + " before its base"
	if r.handover {
		why = "the newest record is at Next 0 and the previous session's floor is unknown, so its first message"
		first, err = client.NextStoredMessage(ctx, agent, 1)
	} else {
		first, err = client.FirstStoredMessageSince(ctx, agent, base.Add(-bus.KeptRoleWindowMax))
	}
	if errors.Is(err, natsgo.ErrMsgNotFound) {
		return 0, why + ": none, so the pass copies nothing"
	}
	if err != nil {
		t.Fatalf("read where %s's pass starts: %v", r.subject, err)
	}
	return first.Sequence, why
}

// writerOf names the writer of the record's copy at seq: every copy up to the first writer's last
// write is the first's, and every later one the second's.
func (r *recordRace) writerOf(seq uint64) string {
	if seq <= r.firstLast {
		return "first"
	}
	return "second"
}

// roleMessage reports whether message is one the record's pass copies as a role message
// (takenFrame, role_takeover.go:968-979): a frame of the record's role, or of any role for a
// handover record.
func (r *recordRace) roleMessage(message bus.StoredMessage) bool {
	var item contracts.Envelope
	if json.Unmarshal(message.Data, &item) != nil {
		return false
	}
	role, ok := strings.CutPrefix(item.Topic, contracts.RoleTopicPrefix)
	return ok && role != "" && (r.handover || role == takenRole)
}

// keepWindow is a role message's keep window (keptCopyWindow, cmd/listener/role_keep.go:62-71):
// the keep time its sender asked, else the role's.
func keepWindow(message bus.StoredMessage) time.Duration {
	if message.Keep.For > 0 {
		return message.Keep.For
	}
	return roleholder.KeptRoleWindow
}

// skipped reports whether a role message the first pass had not copied is one no pass will copy.
func (p takeoverPass) skipped() (bool, string) {
	if len(p.dropped) == 0 {
		return false, ""
	}
	return true, fmt.Sprintf("role messages the first pass had not copied, which no pass copies and no one is told of: %s; the pass's start: %s",
		strings.Join(p.dropped, "; "), p.startWhy)
}

// effects are the record's own effects: its copies, the record the next pass runs, where it starts,
// and what it copies again.
func (p takeoverPass) effects() []string {
	lines := []string{"the record's copies on its subject: " + strings.Join(p.copies, "; ")}
	if p.newest == nil {
		return append(lines, p.startWhy)
	}
	lines = append(lines, fmt.Sprintf("the newest record is the %s's (at %d, next %d, finished %t): the next pass starts at %d (%s)",
		p.whose, p.newest.Sequence, p.newest.Record.Next, p.newest.Record.Finished, p.start, p.startWhy))
	if len(p.again) > 0 {
		lines = append(lines, fmt.Sprintf("it copies again %d role messages the first pass copied: %s", len(p.again), seqs(p.again)))
	}
	if len(p.left) > 0 {
		lines = append(lines, fmt.Sprintf("it copies the %d role messages the first pass left: %s", len(p.left), seqs(p.left)))
	}
	if len(p.dropped) > 0 {
		lines = append(lines, fmt.Sprintf("it leaves uncopied %d role messages the first pass left: %s", len(p.dropped), strings.Join(p.dropped, "; ")))
	}
	return lines
}
