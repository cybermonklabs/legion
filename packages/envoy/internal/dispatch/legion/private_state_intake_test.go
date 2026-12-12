package legion

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTheLegionStateIntakeReadsThePrivateForm: Dispatch's Legion state intake reads a daemon's
// state lane in a private project's form on a durable of its own, legion-state-private-events,
// whose one filter is private.*.notifications.legion.*.state, and records a state it reads there
// for its project exactly as it records one of the public lane; the public durable,
// legion-state-events, keeps its one filter notifications.legion.*.state and reads public state
// messages. Neither durable is handed the other form. A
// project's starting point runs on the durable of its form as the database holds it, and a whole
// read whose snapshot a message applied on the other durable has passed records nothing.
func TestTheLegionStateIntakeReadsThePrivateForm(t *testing.T) {
	t.Run("private_state_read", func(t *testing.T) {
		rig := newIntakeRig(t)
		daemon := newFakeDaemon(t, daemonState("PRIV", 10, planning("PRIV")))
		seedLegionProject(t, rig.database, "PRIV", daemon.URL)
		makePrivate(t, rig.database, "PRIV")
		rig.start()
		rig.awaitStartingRead("PRIV")
		private := rig.durableInfo(bus.DispatchLegionStatePrivateDurable)
		if private.Config.FilterSubject != "private.*.notifications.legion.*.state" || len(private.Config.FilterSubjects) != 0 {
			t.Fatalf("%s filters %q and %v, want the one filter private.*.notifications.legion.*.state",
				bus.DispatchLegionStatePrivateDurable, private.Config.FilterSubject, private.Config.FilterSubjects)
		}

		subject := contracts.PrivateSubject("PRIV", contracts.LegionStateSubject("priv"))
		if subject != "private.PRIV.notifications.legion.priv.state" {
			t.Fatalf("PRIV's state lane in the private form is %q, want private.PRIV.notifications.legion.priv.state", subject)
		}
		at := time.Now().UTC().Truncate(time.Microsecond)
		rig.publishOn(subject, "PRIV", statePayload("PRIV", rig.run, rigStateID, at, false,
			change(11, "PRIV-1", moved("phase", "implementing"))))
		seq := rig.lastStreamSeq()
		rig.awaitAcknowledgedOn(bus.DispatchLegionStatePrivateDurable, seq)

		requireLastSeq(t, rig.database, "PRIV", 11)
		if phase := currentValues(t, rig.database, "PRIV")["PRIV-1/phase"]; phase != `"implementing"` {
			t.Errorf("PRIV-1's phase is %s after the private state, want \"implementing\": the state is recorded for PRIV", phase)
		}
		reads := readRecords(t, rig.database, "PRIV")
		if len(reads) != 2 || reads[1].kind != readKindEvents || !reads[1].ok || !reads[1].readAt.Equal(at) {
			t.Errorf("PRIV's legion_reads = %v, want the starting read and the private state's `events` row at %s", reads, at.Format(time.RFC3339Nano))
		}
		if public := rig.durableInfo(bus.DispatchLegionStateDurable); public.Delivered.Stream >= seq {
			t.Errorf("%s was delivered stream sequence %d, the private state: its filter takes the public form alone", bus.DispatchLegionStateDurable, public.Delivered.Stream)
		}
	})

	t.Run("public_durable_unchanged", func(t *testing.T) {
		rig := newIntakeRig(t)
		daemon := newFakeDaemon(t, daemonState("PUB", 10, planning("PUB")))
		seedLegionProject(t, rig.database, "PUB", daemon.URL)
		rig.start()
		rig.awaitStartingRead("PUB")
		public := rig.durableInfo(bus.DispatchLegionStateDurable)
		if public.Config.FilterSubject != "notifications.legion.*.state" || len(public.Config.FilterSubjects) != 0 {
			t.Fatalf("%s filters %q and %v, want the one filter notifications.legion.*.state",
				bus.DispatchLegionStateDurable, public.Config.FilterSubject, public.Config.FilterSubjects)
		}

		at := rig.publish("PUB", change(11, "PUB-1", moved("phase", "implementing")))
		seq := rig.lastStreamSeq()
		rig.awaitAcknowledgedOn(bus.DispatchLegionStateDurable, seq)

		requireLastSeq(t, rig.database, "PUB", 11)
		if phase := currentValues(t, rig.database, "PUB")["PUB-1/phase"]; phase != `"implementing"` {
			t.Errorf("PUB-1's phase is %s after the public state, want \"implementing\"", phase)
		}
		reads := readRecords(t, rig.database, "PUB")
		if len(reads) != 2 || reads[1].kind != readKindEvents || !reads[1].ok || !reads[1].readAt.Equal(at) {
			t.Errorf("PUB's legion_reads = %v, want the starting read and the public state's `events` row at %s", reads, at.Format(time.RFC3339Nano))
		}
		if private := rig.durableInfo(bus.DispatchLegionStatePrivateDurable); private.Delivered.Consumer != 0 {
			t.Errorf("%s was delivered %d messages, want none: its filter takes the private form alone", bus.DispatchLegionStatePrivateDurable, private.Delivered.Consumer)
		}
	})

	t.Run("starting_point_on_the_projects_form", func(t *testing.T) {
		rig := newIntakeRig(t)
		seedLegionProject(t, rig.database, "PRIV", newFakeDaemon(t, daemonState("PRIV", 10, planning("PRIV"))).URL)
		seedLegionProject(t, rig.database, "PUB", newFakeDaemon(t, daemonState("PUB", 10, planning("PUB"))).URL)
		makePrivate(t, rig.database, "PRIV")
		rig.start()
		rig.awaitWholeReads(2)
		rig.clock.advance(ReadRetryAfter + time.Second)

		// Each project's runner is held on the durable its form names, and each setting is written
		// again, to a daemon at another URL, which owes each project a starting read.
		privGate, pubGate := rig.holdRunnerOf(rig.intake.private, "PRIV"), rig.holdRunnerOf(rig.intake.public, "PUB")
		for _, project := range []string{"PRIV", "PUB"} {
			moved := newFakeDaemon(t, daemonState(project, 20, planning(project)))
			if _, err := PutSettings(t.Context(), rig.database.Pool, project, moved.URL, model.Actor{Kind: "user", ID: "alice@example.com"}); err != nil {
				t.Fatalf("point %s at another daemon: %v", project, err)
			}
		}
		rig.wake <- struct{}{}

		// PUB's starting read waits for its runner of the public durable, and PRIV's for its runner
		// of the private durable: each begins only once the test lets that runner go. A starting
		// point queued on the other durable would have begun at the wake, before either was let go.
		pubReleased := rig.clock.peek().UTC().Truncate(time.Microsecond)
		close(pubGate)
		rig.awaitReadsOf("PUB", 2)
		if started := readStartedAt(t, rig.database, "PUB"); started.Before(pubReleased) {
			t.Fatalf("PUB's starting read began at %s, before its runner of the public durable was let go at %s", started, pubReleased)
		}
		if reads := wholeReadsOf(t, rig.database, "PRIV"); len(reads) != 1 {
			t.Fatalf("PRIV's whole reads = %v while its runner of the private durable is held, want the take-over's alone", reads)
		}
		privReleased := rig.clock.peek().UTC().Truncate(time.Microsecond)
		close(privGate)
		rig.awaitReadsOf("PRIV", 2)
		if started := readStartedAt(t, rig.database, "PRIV"); started.Before(privReleased) {
			t.Fatalf("PRIV's starting read began at %s, before its runner of the private durable was let go at %s", started, privReleased)
		}
		requireLastSeq(t, rig.database, "PRIV", 20)
		requireLastSeq(t, rig.database, "PUB", 20)
	})

	t.Run("stale_read_records_nothing", func(t *testing.T) {
		rig := newIntakeRig(t)
		daemon := newFakeDaemon(t, daemonState("PRIV", 10, planning("PRIV")))
		seedLegionProject(t, rig.database, "PRIV", daemon.URL)
		makePrivate(t, rig.database, "PRIV")
		rig.start()
		rig.awaitStartingRead("PRIV")

		// The daemon now serves sequence 11 and holds its answers. A message in the public form
		// past the next sequence calls for a gap read on the public durable, which waits on the daemon.
		daemon.serves(daemonState("PRIV", 11, strings.Replace(planning("PRIV"), `"planning"`, `"implementing"`, 1)))
		release := daemon.holds(t)
		rig.publish("PRIV", change(15, "PRIV-1", moved("phase", "merging")))
		rig.waitFor(10*time.Second, func() bool { return daemon.served() >= 2 }, func() string {
			return fmt.Sprintf("the daemon served %d reads, want the gap read's to have begun", daemon.served())
		})

		// Meanwhile the private durable applies 11 and 12, past the snapshot the read will answer.
		subject := contracts.PrivateSubject("PRIV", contracts.LegionStateSubject("priv"))
		at := time.Now().UTC().Truncate(time.Microsecond)
		rig.publishOn(subject, "PRIV", statePayload("PRIV", rig.run, rigStateID, at, false, change(11, "PRIV-1", moved("phase", "testing"))))
		rig.publishOn(subject, "PRIV", statePayload("PRIV", rig.run, rigStateID, at, false, change(12, "PRIV-1", moved("phase", "reviewing"))))
		rig.awaitAcknowledgedOn(bus.DispatchLegionStatePrivateDurable, rig.lastStreamSeq())
		requireLastSeq(t, rig.database, "PRIV", 12)

		// The read answers sequence 11 of the same store and run: it records nothing.
		release()
		line := rig.awaitLogRecords(staleReadLine, 1)[0]
		if line["project"] != "PRIV" || line["stateSeq"] != float64(11) {
			t.Fatalf("the stale read's line = %v, want PRIV's read at stateSeq 11", line)
		}
		requireLastSeq(t, rig.database, "PRIV", 12)
		if reads := wholeReadsOf(t, rig.database, "PRIV"); len(reads) != 1 {
			t.Errorf("PRIV's whole reads = %v, want the starting read alone: the stale read records no row", reads)
		}
		if phase := currentValues(t, rig.database, "PRIV")["PRIV-1/phase"]; phase != `"reviewing"` {
			t.Errorf("PRIV-1's phase is %s, want \"reviewing\", the message's: the stale snapshot writes no value", phase)
		}
	})
}

// durableInfo is the state of durable on the rig's server.
func (r *intakeRig) durableInfo(durable string) *natsgo.ConsumerInfo {
	r.t.Helper()
	info, err := r.publisher.JS().ConsumerInfo(bus.Stream, durable)
	if err != nil {
		r.t.Fatalf("read %s: %v", durable, err)
	}
	return info
}

// makePrivate makes project private in the database, the form its messages travel in.
func makePrivate(t *testing.T, database *store.Store, project string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update projects set visibility = 'private' where key = $1`, project); err != nil {
		t.Fatalf("make %s private: %v", project, err)
	}
}

// holdRunnerOf holds project's runner of durable on until the test closes the gate it answers, or
// ends. It is the rig's holdRunner for a runner of either durable.
func (r *intakeRig) holdRunnerOf(on *formDurable, project string) chan struct{} {
	r.t.Helper()
	gate := make(chan struct{})
	held := make(chan struct{})
	if !on.durable.Queue(project, func(ctx context.Context) {
		close(held)
		select {
		case <-gate:
		case <-ctx.Done():
		}
	}) {
		r.t.Fatalf("the intake took no work on %s's runner", project)
	}
	r.t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
	})
	<-held
	return gate
}

// awaitReadsOf waits for want whole reads of project to be recorded.
func (r *intakeRig) awaitReadsOf(project string, want int) {
	r.t.Helper()
	var reads []readRecord
	r.waitFor(20*time.Second, func() bool {
		reads = wholeReadsOf(r.t, r.database, project)
		return len(reads) >= want
	}, func() string { return fmt.Sprintf("%s's whole reads = %v, want %d", project, reads, want) })
}

// readStartedAt is when project's newest whole read began (last_read_started_at).
func readStartedAt(t *testing.T, database *store.Store, project string) time.Time {
	t.Helper()
	var started time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select last_read_started_at from legion_event_cursors where project = $1`, project).Scan(&started); err != nil {
		t.Fatalf("read when %s's newest whole read began: %v", project, err)
	}
	return started
}

// awaitAcknowledgedOn waits for durable to have acknowledged every message through stream sequence
// seq, with nothing left pending or awaiting its acknowledgement: the intake acknowledges a message
// once its batch has committed.
func (r *intakeRig) awaitAcknowledgedOn(durable string, seq uint64) {
	r.t.Helper()
	var info *natsgo.ConsumerInfo
	var err error
	r.waitFor(20*time.Second, func() bool {
		info, err = r.publisher.JS().ConsumerInfo(bus.Stream, durable)
		return err == nil && info.AckFloor.Stream >= seq && info.NumAckPending == 0 && info.NumPending == 0
	}, func() string {
		return fmt.Sprintf("%s has not acknowledged through stream sequence %d: %+v, %v", durable, seq, info, err)
	})
}
