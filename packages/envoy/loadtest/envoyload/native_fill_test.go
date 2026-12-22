package envoyload

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// After the full-store phase the guard holds every sequence gone from each stream during it: the
// deleted_details entries it did not list before the lowering edit, and every sequence below the
// new first_seq that the old first_seq still held, since a delete of the oldest message moves
// first_seq instead of listing it. On ENVOY_MAILBOXES a gone sequence is excused where a replica's
// request trace deleted it ($JS.API.STREAM.MSG.DELETE.ENVOY_MAILBOXES), and any other fails the
// run, named; on ENVOY_NOTIFICATIONS nothing may go, whatever the trace holds.
func TestTheFullStoreGuardExcusesOnlyTheSequencesTheTraceDeleted(t *testing.T) {
	t.Parallel()
	read := func(stream string, first uint64, deleted ...uint64) FullStoreStreamRead {
		return FullStoreStreamRead{Stream: stream, FirstSeq: first, LastSeq: 20, Deleted: deleted}
	}
	mailboxes, notifications := native.MailboxStream, bus.Stream
	for _, row := range []struct {
		name          string
		before, after []FullStoreStreamRead
		traced        []uint64
		gone          []FullStoreGone
		refused       []string
	}{
		{"interior deletes the trace made", []FullStoreStreamRead{read(mailboxes, 1, 3), read(notifications, 1)},
			[]FullStoreStreamRead{read(mailboxes, 1, 3, 5, 9), read(notifications, 1)}, []uint64{5, 9},
			[]FullStoreGone{{Stream: mailboxes, Gone: []uint64{5, 9}, Excused: []uint64{5, 9}}, {Stream: notifications, Gone: []uint64{}, Excused: []uint64{}}}, nil},
		{"an interior delete the trace did not make", []FullStoreStreamRead{read(mailboxes, 1, 3), read(notifications, 1)},
			[]FullStoreStreamRead{read(mailboxes, 1, 3, 5, 9), read(notifications, 1)}, []uint64{5},
			[]FullStoreGone{{Stream: mailboxes, Gone: []uint64{5, 9}, Excused: []uint64{5}}, {Stream: notifications, Gone: []uint64{}, Excused: []uint64{}}}, []string{"ENVOY_MAILBOXES lost sequence 9"}},
		{"the oldest messages, deleted by the trace", []FullStoreStreamRead{read(mailboxes, 1, 2), read(notifications, 1)},
			[]FullStoreStreamRead{read(mailboxes, 4), read(notifications, 1)}, []uint64{1, 3},
			[]FullStoreGone{{Stream: mailboxes, Gone: []uint64{1, 3}, Excused: []uint64{1, 3}}, {Stream: notifications, Gone: []uint64{}, Excused: []uint64{}}}, nil},
		{"an oldest message the trace did not delete", []FullStoreStreamRead{read(mailboxes, 1, 2), read(notifications, 1)},
			[]FullStoreStreamRead{read(mailboxes, 4), read(notifications, 1)}, []uint64{1},
			[]FullStoreGone{{Stream: mailboxes, Gone: []uint64{1, 3}, Excused: []uint64{1}}, {Stream: notifications, Gone: []uint64{}, Excused: []uint64{}}}, []string{"ENVOY_MAILBOXES lost sequence 3"}},
		{"a notification deleted, whatever the trace holds", []FullStoreStreamRead{read(mailboxes, 1), read(notifications, 1)},
			[]FullStoreStreamRead{read(mailboxes, 1), read(notifications, 1, 7)}, []uint64{7},
			[]FullStoreGone{{Stream: mailboxes, Gone: []uint64{}, Excused: []uint64{}}, {Stream: notifications, Gone: []uint64{7}, Excused: []uint64{}}}, []string{"ENVOY_NOTIFICATIONS lost sequence 7"}},
		{"notifications' first sequence moved", []FullStoreStreamRead{read(mailboxes, 1), read(notifications, 1)},
			[]FullStoreStreamRead{read(mailboxes, 1), read(notifications, 3)}, nil,
			[]FullStoreGone{{Stream: mailboxes, Gone: []uint64{}, Excused: []uint64{}}, {Stream: notifications, Gone: []uint64{1, 2}, Excused: []uint64{}}},
			[]string{"ENVOY_NOTIFICATIONS lost sequence 1", "ENVOY_NOTIFICATIONS lost sequence 2"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			traced := map[uint64]bool{}
			for _, seq := range row.traced {
				traced[seq] = true
			}
			gone, err := fullStoreGuard(row.before, row.after, traced)
			if !reflect.DeepEqual(gone, row.gone) {
				t.Errorf("the guard reads gone %+v, want %+v", gone, row.gone)
			}
			if (err != nil) != (len(row.refused) > 0) {
				t.Fatalf("the guard answers %v, want a refusal naming %v", err, row.refused)
			}
			for _, want := range row.refused {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the guard's refusal %q names no %q", err, want)
				}
			}
		})
	}
}

// Where the full-store phase's drain did not finish, a delivery its settle still finds without a
// frame is owed, not lost, when its source is above the committed checkpoint of its recipient's
// partition, and on the read-once arm above the router's own checkpoint too, since such a source
// has no partition yet; every other delivery without a frame is lost. A finished drain owes none.
func TestAnUnfinishedDrainOwesTheDeliveriesAboveTheirCheckpoints(t *testing.T) {
	t.Parallel()
	const partitions = 4
	var sessions [partitions]string
	for i := 0; len(sessions[partitions-1]) == 0 || slicesHasEmpty(sessions[:]); i++ {
		sid := "ses_owed_" + string(rune('a'+i%26)) + strings.Repeat("x", i/26)
		if p := native.FanoutPartition(sid, partitions); sessions[p] == "" {
			sessions[p] = sid
		}
	}
	lost := func(p int, seq uint64) LostDelivery {
		return LostDelivery{SessionID: sessions[p] + "/ctx_1", StreamSeq: seq}
	}
	checkpoints := map[uint32]uint64{0: 10, 1: 20, 2: 30, 3: 40}
	for _, row := range []struct {
		name     string
		drain    FullStoreDrain
		delivery LostDelivery
		owed     bool
	}{
		{"above its partition's checkpoint", FullStoreDrain{Finished: false, Checkpoints: checkpoints}, lost(1, 21), true},
		{"at its partition's checkpoint", FullStoreDrain{Finished: false, Checkpoints: checkpoints}, lost(1, 20), false},
		{"below another partition's checkpoint and above its own", FullStoreDrain{Finished: false, Checkpoints: checkpoints}, lost(0, 15), true},
		{"after a finished drain", FullStoreDrain{Finished: true, Checkpoints: checkpoints}, lost(3, 41), false},
		{"above the router's checkpoint, below its partition's", FullStoreDrain{Finished: false, Checkpoints: checkpoints, Router: new(uint64(5))}, lost(2, 7), true},
		{"below both on the read-once arm", FullStoreDrain{Finished: false, Checkpoints: checkpoints, Router: new(uint64(50))}, lost(2, 25), false},
	} {
		if got := row.drain.owes(row.delivery, partitions); got != row.owed {
			t.Errorf("%s: %+v owes %+v %t, want %t", row.name, row.drain, row.delivery, got, row.owed)
		}
	}
	counts := (DeliveryAccounting{Owed: func(l LostDelivery) bool { return l.StreamSeq > 1 }}).CountStorageToReceipt(
		[]StoredMessage{{StreamSeq: 1, Subject: "notifications.team.a"}, {StreamSeq: 2, Subject: "notifications.team.a"}},
		staticEligibility{"ses_a/ctx_1"}, nil, nil)
	if counts.Lost != 1 || counts.Owed == nil || *counts.Owed != 1 {
		t.Errorf("the count is %+v, want one delivery lost and one owed", counts)
	}
	if counts := (DeliveryAccounting{}).CountStorageToReceipt([]StoredMessage{{StreamSeq: 1}}, staticEligibility{"ses_a/ctx_1"}, nil, nil); counts.Owed != nil {
		t.Errorf("a count with no owing rule reads owed %d, want none", *counts.Owed)
	}
}

// slicesHasEmpty reports whether ss holds an empty string.
func slicesHasEmpty(ss []string) bool {
	for _, s := range ss {
		if s == "" {
			return true
		}
	}
	return false
}

// staticEligibility gives every stored message the same session recipients.
type staticEligibility []string

func (s staticEligibility) EligibleRecipients(StoredMessage) EligibleResult {
	result := EligibleResult{ByKind: map[string]int{}}
	for _, id := range s {
		result.add(RecipientSession, id)
	}
	return result
}

// The full-store phase settles until the later of its drain's end and the run's settle bound after
// the phase ends, so a copy stored and checkpointed in the phase's last second still gets the usual
// wait for its receipt.
func TestTheFullStorePhaseSettlesUntilTheLaterOfItsDrainAndItsBound(t *testing.T) {
	t.Parallel()
	ended := time.Date(2026, 12, 21, 1, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		drainEnded, want time.Time
	}{{ended.Add(-time.Minute), ended.Add(2 * time.Minute)}, {ended.Add(5 * time.Minute), ended.Add(5 * time.Minute)}} {
		if got := fullStoreSettleUntil(FullStoreDrain{EndedAt: row.drainEnded}, ended, 2*time.Minute); !got.Equal(row.want) {
			t.Errorf("a drain ended at %s settles until %s, want %s", row.drainEnded, got, row.want)
		}
	}
}

// The burst's Batch is the run's fan-out setting ENVOY_FANOUT_BATCH where its fanoutproto build
// sets one, which the replicas run with, and scan.DefaultBatch otherwise; a setting that is no
// positive count is refused.
func TestTheFullStoreBurstReadsBatchFromTheRunsFanoutSettings(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		settings map[string]string
		want     int
		refused  bool
	}{
		{nil, scan.DefaultBatch, false},
		{map[string]string{"ENVOY_FANOUT_DRAIN_LIMIT": "30s"}, scan.DefaultBatch, false},
		{map[string]string{fanoutBatchSetting: "128"}, 128, false},
		{map[string]string{fanoutBatchSetting: "0"}, 0, true},
		{map[string]string{fanoutBatchSetting: "many"}, 0, true},
	} {
		builds := []BuildSpec{{Program: "nats-server", Settings: map[string]string{fanoutBatchSetting: "7"}}, {Program: programFanout, Settings: row.settings}}
		got, err := fanoutBatch(builds)
		if got != row.want || (err != nil) != row.refused {
			t.Errorf("settings %v give Batch %d (%v), want %d and a refusal %t", row.settings, got, err, row.want, row.refused)
		}
	}
}

// Each partition's largest count above its committed checkpoint inside the full-store phase is
// the largest that a replica's "fan-out prototype window counts" line reported for it over a
// window that lies inside the phase: begun at or after its start and ended, at the line's time, at
// or before its end. A larger count of a window before the phase, as a takeover's catch-up leaves,
// one of a window that began before the phase and ended inside it, and one after it are not the
// phase's; the router's own count, under its slot's key, is the router's. Where no line's window
// lies inside the phase the phase has no reading.
func TestTheFullStoreWindowCountIsTheLargestOfTheWindowsInsideThePhase(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	to := from.Add(time.Minute)
	line := func(start, end time.Time, counts string) string {
		return `{"time":"` + end.Format(time.RFC3339Nano) + `","level":"INFO","msg":"fan-out prototype window counts","window_start":"` +
			start.Format(time.RFC3339Nano) + `","window_max_above_checkpoint":` + counts + "}\n"
	}
	at := func(d time.Duration) time.Time { return from.Add(d) }
	first := line(at(-2*time.Second), at(-time.Second), `{"0":256,"1":256}`) +
		line(at(-500*time.Millisecond), at(500*time.Millisecond), `{"0":200}`) +
		line(at(time.Second), at(2*time.Second), `{"0":7,"1":3}`) +
		`{"time":"` + at(3*time.Second).Format(time.RFC3339Nano) + `","msg":"fan-out prototype counts","max_above_checkpoint":{"0":256}}` + "\n" +
		"a line that is no JSON\n" +
		line(at(2*time.Second), at(3*time.Second), `{"0":9}`) +
		line(at(59*time.Second), at(61*time.Second), `{"0":100}`)
	second := line(at(10*time.Second), at(11*time.Second), `{"1":4,"4294967295":12}`) +
		line(at(time.Minute), at(time.Minute+time.Second), `{"1":99}`)
	got := fullStoreWindowMaxima(from, to, []byte(first), []byte(second))
	if want := map[string]int{"0": 9, "1": 4, "router": 12}; !reflect.DeepEqual(got, want) {
		t.Errorf("the phase's largest counts are %v, want %v", got, want)
	}
	if got := fullStoreWindowMaxima(at(30*time.Second), at(40*time.Second), []byte(first), []byte(second)); got != nil {
		t.Errorf("a phase no window lies inside reads %v, want no reading", got)
	}
}
