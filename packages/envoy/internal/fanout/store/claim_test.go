package store

// The check of a validation record that expects 0 (checkZeroClaim, ValidationClaims) against a
// scripted leader: a next read that passes over a message whose load fails, a read by sequence
// that answers no message for a message the stream holds, a message that leaves by age during the
// scan, and the stream's settings, none of which a live server makes on cue.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

// claimSubject is the subject of the scripted streams, and otherSubject one beside it.
const (
	claimSubject = "notifications.envoy.authority.repository.acme.pub"
	otherSubject = "notifications.envoy.authority.index"
)

// scriptedLeader is ENVOY_NOTIFICATIONS' leader as a validation record's check reads it
// (claimReads): the subject of each message it holds by sequence, its identity and settings, and
// the faults a test scripts.
type scriptedLeader struct {
	identity             string
	denyDelete, allowTTL bool
	denyPurge            bool
	held                 map[uint64]string
	// passOver is how many more next reads pass over the message at each sequence, as a read of a
	// next message passes over one whose load fails; loadErrors how many more reads by sequence
	// answer no message for the message at each sequence.
	passOver, loadErrors map[uint64]int
	// afterNext runs after each next read, with the count of next reads so far; lands stores a
	// message of another subject before each reading, so each reading's last sequence is higher.
	afterNext func(nexts int)
	lands     bool
	// nexts is the count of next reads, scans the count of those from sequence 0, each the start of
	// a scan, and readings the count of STREAM.INFO reads.
	nexts, scans, readings int
}

// leaderOf is a scripted leader of identity that denies deletes, purges and per-message TTLs and
// holds each message of subjects, by sequence.
func leaderOf(identity string, held map[uint64]string) *scriptedLeader {
	return &scriptedLeader{identity: identity, denyDelete: true, denyPurge: true, held: held, passOver: map[uint64]int{}, loadErrors: map[uint64]int{}}
}

func (s *scriptedLeader) NextBySubject(_ context.Context, _, filter string, seq uint64) (bus.SubjectMessage, error) {
	s.nexts++
	if seq == 0 {
		s.scans++
	}
	if s.afterNext != nil {
		defer s.afterNext(s.nexts)
	}
	for _, at := range slices.Sorted(maps.Keys(s.held)) {
		if at < seq || s.held[at] != filter {
			continue
		}
		if s.passOver[at] > 0 {
			s.passOver[at]--
			continue
		}
		return bus.SubjectMessage{Subject: filter, Sequence: at}, nil
	}
	return bus.SubjectMessage{}, bus.ErrNoMessage
}

func (s *scriptedLeader) MessageAt(_ context.Context, _ string, seq uint64) (bus.SubjectMessage, error) {
	subject, ok := s.held[seq]
	if s.loadErrors[seq] > 0 {
		s.loadErrors[seq]--
		ok = false
	}
	if !ok {
		return bus.SubjectMessage{}, bus.ErrNoMessage
	}
	return bus.SubjectMessage{Subject: subject, Sequence: seq}, nil
}

func (s *scriptedLeader) StreamStatus(_ context.Context, _, filter string) (bus.StreamStatus, error) {
	s.readings++
	if s.lands {
		s.held[slices.Max(slices.Collect(maps.Keys(s.held)))+1] = otherSubject
	}
	var count, last uint64
	first := uint64(math.MaxUint64)
	for seq, on := range s.held {
		first, last = min(first, seq), max(last, seq)
		if on == filter {
			count++
		}
	}
	return bus.StreamStatus{ID: s.identity, FirstSequence: first, LastSequence: last, DeniesDeletes: s.denyDelete, DeniesPurges: s.denyPurge, AllowsMessageTTL: s.allowTTL, Subjects: map[string]uint64{filter: count}}, nil
}

// unreadableCount is what registry's envoy_unreadable_subject_total holds for ENVOY_NOTIFICATIONS
// under fan-out's writer label, 0 where it holds no such series.
func unreadableCount(t *testing.T, registry *metrics.Registry) int64 {
	t.Helper()
	const name = "envoy_unreadable_subject_total"
	series := fmt.Sprintf("%s{stream=%q,writer=%q} ", name, bus.Stream, guardWriter)
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if value, ok := strings.CutPrefix(line, series); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return count
		}
	}
	return 0
}

// The B9a shape: the current owner's record S at 3, then a validation record at 9 that expects 0,
// stored over S as a deposed owner's is under the server's fault, and the reader's own validation
// record at 11; each between them is a message of another subject.
func raceLeader() *scriptedLeader {
	return leaderOf("notifications-1", map[uint64]string{
		1: otherSubject, 3: claimSubject, 5: otherSubject, 9: claimSubject, 10: otherSubject, 11: claimSubject,
	})
}

// A validation record that expects 0 and is its subject's first message holds: the check answers
// no message before it, from one scan.
func TestAValidationRecordExpectingNothingHoldsWhereItsSubjectHoldsNoMessageBeforeIt(t *testing.T) {
	leader := leaderOf("notifications-1", map[uint64]string{2: otherSubject, 9: claimSubject, 11: claimSubject})
	before, identity, err := checkZeroClaim(context.Background(), leader, nil, claimSubject, 9)
	if err != nil || before != 0 || identity != "notifications-1" || leader.scans != 1 {
		t.Fatalf("the check of the record at 9 = %d under %q, %v after %d scans; want 0, its claim held, under notifications-1 after one scan", before, identity, err, leader.scans)
	}
}

// A validation record that expects 0 stored over a message is a race write, and the check answers
// the subject's last real message before it.
func TestAValidationRecordExpectingNothingOverAMessageIsARaceWriteOverIt(t *testing.T) {
	leader := raceLeader()
	before, _, err := checkZeroClaim(context.Background(), leader, nil, claimSubject, 9)
	if err != nil || before != 3 {
		t.Fatalf("the check of the race write at 9 = %d, %v; want 3, the record it was stored over", before, err)
	}
}

// One next read passes over S, as a read of a next message passes over one whose load fails once,
// and a later read finds it. The claim and its completeness come from one scan: the scan that
// passed over S falls short of the subject's count and is made again, and the second finds S, so
// the record at 9 is a race write over S. A reader that took the claim from a separate next read
// from 1 and the completeness from a later scan would take the claim, and its walk would hide S.
func TestARecordPassedOverOnceBeforeTheValidationRecordIsFoundOnTheSecondScan(t *testing.T) {
	leader := raceLeader()
	leader.passOver[3] = 1
	before, _, err := checkZeroClaim(context.Background(), leader, nil, claimSubject, 9)
	if err != nil || before != 3 {
		t.Fatalf("the check of the race write at 9 over S, once passed over = %d, %v; want 3: the walk must reach S", before, err)
	}
	if leader.scans != 2 {
		t.Fatalf("the check made %d scans, want 2: the one that fell short of the count, and the one that read S", leader.scans)
	}
}

// A race write's real predecessor comes from a complete scan too: the subject holds W at 3 and Y
// at 5 before the record at 9 that expects 0, and one next read passes over Y. The scan that
// passed over Y finds W before the record, but falls short of the count, so the check scans again
// and answers Y; a walk that went on from W would hide Y.
func TestARaceWriteWhoseScanPassesOverTheCurrentOwnersRecordReachesIt(t *testing.T) {
	leader := raceLeader()
	leader.held[5] = claimSubject
	leader.passOver[5] = 1
	before, _, err := checkZeroClaim(context.Background(), leader, nil, claimSubject, 9)
	if err != nil || before != 5 || leader.scans != 2 {
		t.Fatalf("the check of the race write at 9 over W and Y, Y once passed over = %d, %v after %d scans; want 5, Y, after two scans", before, err, leader.scans)
	}
}

// A lasting fault: every next read passes over S, as over a record on a block the leader cannot
// load, while a message of another subject lands before each reading, so its last sequence L moves
// every time. Each scan falls short of the subject's count, and the third in a row answers
// ErrClaimUnavailable whatever L does, counted once as an unreadable subject, and nothing takes the
// claim.
func TestALastingFaultAnswersUnavailableAfterThreeShortfallsWhileLMoves(t *testing.T) {
	leader := raceLeader()
	leader.passOver[3] = 100
	leader.lands = true
	registry := metrics.New()
	unreadable := bus.RegisterUnreadableSubjects(registry)
	before, _, err := checkZeroClaim(context.Background(), leader, unreadable, claimSubject, 9)
	if !errors.Is(err, ErrClaimUnavailable) {
		t.Fatalf("the check of the race write at 9 over an unreadable S while L moves = %d, %v; want ErrClaimUnavailable", before, err)
	}
	if leader.scans != claimShortfalls {
		t.Fatalf("the check made %d scans, want %d: one for each shortfall", leader.scans, claimShortfalls)
	}
	if got := unreadableCount(t, registry); got != 1 {
		t.Fatalf("envoy_unreadable_subject_total of %s under writer %s is %d, want 1", bus.Stream, guardWriter, got)
	}
}

// The subject's oldest message leaves by age while the scan reads on, with the stream's first
// message before it: the reading after the scan no longer counts it, and the read by sequence that
// finds the front answers no message for it below the stream's first sequence, so the front is the
// next scanned message, the count matches the scan from there, and the check completes in one
// scan.
func TestAValidationRecordsCheckCompletesWhereTheFrontAgesOutDuringItsScan(t *testing.T) {
	leader := raceLeader()
	leader.held[2] = claimSubject
	leader.afterNext = func(nexts int) {
		if nexts == 1 {
			delete(leader.held, 1)
			delete(leader.held, 2)
		}
	}
	before, _, err := checkZeroClaim(context.Background(), leader, nil, claimSubject, 9)
	if err != nil || before != 3 || leader.scans != 1 {
		t.Fatalf("the check of the race write at 9 while the message at 2 ages out = %d, %v after %d scans; want 3 after one scan", before, err, leader.scans)
	}
}

// The read by sequence that finds the front answers no message once for S, which the stream holds,
// as a load error does: the front moves past S, the scan falls short of the count, and the check
// reads again, finding S the second time, so the record at 9 is still a race write over S.
func TestAValidationRecordsCheckReadsAgainWhereTheFrontsReadMeetsALoadError(t *testing.T) {
	leader := raceLeader()
	leader.loadErrors[3] = 1
	before, _, err := checkZeroClaim(context.Background(), leader, nil, claimSubject, 9)
	if err != nil || before != 3 || leader.scans != 2 {
		t.Fatalf("the check of the race write at 9 whose front read failed once = %d, %v after %d scans; want 3 after two scans", before, err, leader.scans)
	}
}

// A message stored on the subject after the scan's last read and before the reading after it is
// counted by that reading, below its last sequence of the stream: the scan reads on through that
// sequence and reads it, so the check completes in one scan.
func TestAValidationRecordsScanReadsOnThroughTheReadingsLastSequence(t *testing.T) {
	leader := raceLeader()
	leader.afterNext = func(nexts int) {
		if nexts == 4 {
			leader.held[13] = claimSubject
		}
	}
	before, _, err := checkZeroClaim(context.Background(), leader, nil, claimSubject, 9)
	if err != nil || before != 3 || leader.scans != 1 {
		t.Fatalf("the check of the race write at 9 while a message lands at 13 = %d, %v after %d scans; want 3 after one scan", before, err, leader.scans)
	}
}

// A validation record that expects a message, the record at 11 expecting the race write at 9,
// stands as stored where the stream's reading denies deletes, purges and per-message TTLs: one
// reading of the stream, and no scan.
func TestAValidationRecordExpectingAMessageStandsOnAStreamThatDeniesDeletesAndTTLs(t *testing.T) {
	leader := raceLeader()
	next, identity, err := checkClaim(context.Background(), leader, nil, claimSubject, 11, 9)
	if err != nil || next != 9 || identity != "notifications-1" || leader.readings != 1 || leader.nexts != 0 {
		t.Fatalf("the check of the record at 11 expecting 9 = %d under %q, %v after %d readings and %d next reads; want 9 after one reading and none",
			next, identity, err, leader.readings, leader.nexts)
	}
}

// Where a message can leave a subject other than by age, neither the server's check of a record's
// expectation nor a scan's front holds: under a reading that allows deletes, one that allows
// purges, or one that allows per-message TTLs, a record that expects 0 and one that expects a
// message each answer ErrClaimUnavailable, and the second is not taken as it stands.
func TestAValidationRecordsClaimIsUnavailableWhereTheStreamLetsAMessageLeaveElsewhere(t *testing.T) {
	for _, row := range []struct {
		name                            string
		denyDelete, denyPurge, allowTTL bool
	}{
		{"deletes allowed", false, true, false},
		{"purges allowed", true, false, false},
		{"per-message TTLs allowed", true, true, true},
	} {
		for _, record := range []struct{ x, expected uint64 }{{9, 0}, {11, 9}} {
			t.Run(fmt.Sprintf("%s, the record at %d expecting %d", row.name, record.x, record.expected), func(t *testing.T) {
				leader := raceLeader()
				leader.denyDelete, leader.denyPurge, leader.allowTTL = row.denyDelete, row.denyPurge, row.allowTTL
				if next, _, err := checkClaim(context.Background(), leader, nil, claimSubject, record.x, record.expected); !errors.Is(err, ErrClaimUnavailable) {
					t.Fatalf("the check under %s = %d, %v; want ErrClaimUnavailable", row.name, next, err)
				}
			})
		}
	}
}

// A record's check is kept by the stream's identity and its sequence: a second read of the same
// record makes no scan and no reading, a read under another identity checks again, and a check
// that read another identity than the one the reader began under keeps nothing.
func TestAValidationRecordsCheckIsKeptByStreamIdentityAndSequence(t *testing.T) {
	var claims ValidationClaims
	leader := raceLeader()
	for read := range 2 {
		next, err := claims.next(context.Background(), leader, nil, "notifications-1", claimSubject, 9, 0)
		if err != nil || next != 3 || leader.scans != 1 {
			t.Fatalf("read %d of the record at 9 = %d, %v after %d scans; want 3 after one scan", read+1, next, err, leader.scans)
		}
	}
	for read := range 2 {
		next, err := claims.next(context.Background(), leader, nil, "notifications-1", claimSubject, 11, 9)
		if err != nil || next != 9 || leader.readings != 2 {
			t.Fatalf("read %d of the record at 11 expecting 9 = %d, %v after %d readings; want 9 after the scan's and one more", read+1, next, err, leader.readings)
		}
	}
	leader.held[13] = claimSubject
	leader.identity = "notifications-2"
	if next, err := claims.next(context.Background(), leader, nil, "notifications-1", claimSubject, 13, 0); !errors.Is(err, ErrUndecided) || leader.scans != 2 {
		t.Fatalf("a check begun under notifications-1 that read notifications-2 = %d, %v after %d scans; want ErrUndecided after a second scan", next, err, leader.scans)
	}
	if next, err := claims.next(context.Background(), leader, nil, "notifications-2", claimSubject, 9, 0); err != nil || next != 3 || leader.scans != 3 {
		t.Fatalf("the record at 9 under the new identity = %d, %v after %d scans; want 3 after a third scan", next, err, leader.scans)
	}
	if next, err := claims.next(context.Background(), leader, nil, "", claimSubject, 13, 0); err != nil || next != 11 || leader.scans != 4 {
		t.Fatalf("a writer's check of its record at 13 = %d, %v after %d scans; want 11 after a fourth scan", next, err, leader.scans)
	}
	if next, err := claims.next(context.Background(), leader, nil, "notifications-2", claimSubject, 13, 0); err != nil || next != 11 || leader.scans != 4 {
		t.Fatalf("a reader's read of the record at 13 its writer checked = %d, %v after %d scans; want 11 with no scan", next, err, leader.scans)
	}
}

// blockingLeader is a scripted leader whose first next read waits for release, once it has said so
// on reading.
type blockingLeader struct {
	*scriptedLeader
	reading, release chan struct{}
}

func (b blockingLeader) NextBySubject(ctx context.Context, stream, filter string, seq uint64) (bus.SubjectMessage, error) {
	if b.nexts == 0 {
		close(b.reading)
		<-b.release
	}
	return b.scriptedLeader.NextBySubject(ctx, stream, filter, seq)
}

// A read of a record whose check is under way answers ErrClaimUnavailable at once, and makes no
// scan of its own.
func TestAReadOfAValidationRecordWhoseCheckIsUnderWayIsUnavailable(t *testing.T) {
	var claims ValidationClaims
	leader := blockingLeader{scriptedLeader: raceLeader(), reading: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := claims.next(context.Background(), leader, nil, "notifications-1", claimSubject, 9, 0)
		done <- err
	}()
	<-leader.reading
	if next, err := claims.next(context.Background(), raceLeader(), nil, "notifications-1", claimSubject, 9, 0); !errors.Is(err, ErrClaimUnavailable) {
		t.Fatalf("a read while the record's check is under way = %d, %v; want ErrClaimUnavailable", next, err)
	}
	close(leader.release)
	if err := <-done; err != nil {
		t.Fatalf("the check under way: %v", err)
	}
}

// A check that answers ErrClaimUnavailable keeps nothing, since only a settled claim, held or
// failed, holds for good: while every scan passes over S, the read of the record at 9 answers
// unavailable after claimShortfalls scans; the next read scans again and, the fault gone, takes
// the record as a race write over S; and the read after that makes no scan.
func TestAnUnavailableCheckIsNotKeptAndTheNextReadScansAgain(t *testing.T) {
	var claims ValidationClaims
	leader := raceLeader()
	leader.passOver[3] = claimShortfalls
	if next, err := claims.next(context.Background(), leader, nil, "notifications-1", claimSubject, 9, 0); !errors.Is(err, ErrClaimUnavailable) || leader.scans != claimShortfalls {
		t.Fatalf("the read while every scan passes over S = %d, %v after %d scans; want ErrClaimUnavailable after %d", next, err, leader.scans, claimShortfalls)
	}
	for _, want := range []int{claimShortfalls + 1, claimShortfalls + 1} {
		if next, err := claims.next(context.Background(), leader, nil, "notifications-1", claimSubject, 9, 0); err != nil || next != 3 || leader.scans != want {
			t.Fatalf("a read once the fault is gone = %d, %v after %d scans; want 3, S, after %d", next, err, leader.scans, want)
		}
	}
}
