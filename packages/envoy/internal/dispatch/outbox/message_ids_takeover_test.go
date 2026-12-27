package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// baseProcessCommit stands for the commit of the base's build on a baseProcess's registry row. The
// head reads no commit: a row with no message ID forms row is an earlier build to it.
var baseProcessCommit = strings.Repeat("ba5e", 10)

// baseProcess stands in for a Dispatch process of a build that keeps no message ID forms. It
// registers in the registry of processes as that build does from its start, with no message ID
// forms row, so the head's agreement, revert and forms write read an earlier build while its row
// stands, live or lapsed, until it deregisters or is pruned. Its outbox takes the publisher hold
// with that build's statement, a take that carries no build.
type baseProcess struct {
	database *store.Store
	instance uuid.UUID
	holder   uuid.UUID
}

const baseReleaseHold = `with released as (
		delete from duty_holds where name = $1 and holder = $2 returning name)
	select pg_notify('` + duty.HoldReleasedChannel + `', name) from released`

func registerBaseProcess(t *testing.T, database *store.Store) *baseProcess {
	t.Helper()
	base := &baseProcess{database: database, instance: uuid.New(), holder: uuid.New()}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into server_processes (instance, commit, owner_lock_protocol, heartbeat_at) values ($1, $2, $3, now() + interval '1 hour')
	`, base.instance, baseProcessCommit, store.OwnerLockProtocol); err != nil {
		t.Fatalf("register a process of the base's build: %v", err)
	}
	t.Cleanup(func() {
		_, _ = database.Pool.Exec(context.Background(), baseReleaseHold, publisherHold, base.holder)
		_, _ = database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1`, base.instance)
	})
	return base
}

// startBaseProcess registers a process of the base's build and has its outbox take the hold.
func startBaseProcess(t *testing.T, database *store.Store) *baseProcess {
	t.Helper()
	base := registerBaseProcess(t, database)
	base.takeHold(t)
	return base
}

// takeHold takes the publisher hold under the outbox's own holder with the base's statement, as
// the base's outbox does: the process's registry instance and its outbox's holder are two ids.
func (b *baseProcess) takeHold(t *testing.T) {
	t.Helper()
	dutytest.TakeHoldAsAnEarlierBuild(t, b.database.Pool, publisherHold, b.holder, time.Hour)
}

// releaseHold deletes the hold's row and wakes the standbys, as the base's outbox does when it
// stops.
func (b *baseProcess) releaseHold(t *testing.T) {
	t.Helper()
	if _, err := b.database.Pool.Exec(t.Context(), baseReleaseHold, publisherHold, b.holder); err != nil {
		t.Fatal(err)
	}
}

func (b *baseProcess) deregister(t *testing.T) {
	t.Helper()
	if _, err := b.database.Pool.Exec(t.Context(), `delete from server_processes where instance = $1`, b.instance); err != nil {
		t.Fatal(err)
	}
}

// stop ends the process as the base's shutdown does: its outbox releases the hold, then the
// process deregisters.
func (b *baseProcess) stop(t *testing.T) {
	t.Helper()
	b.releaseHold(t)
	b.deregister(t)
}

// die ends the process with no shutdown: the hold lapses at its TTL and the registry row stops
// heartbeating until it is older than processes.PruneAge, where the registry's prune deletes it
// (prune).
func (b *baseProcess) die(t *testing.T) {
	t.Helper()
	lapseMessageIDHold(t, b.database, b.holder)
	if _, err := b.database.Pool.Exec(t.Context(), `update server_processes set heartbeat_at = now() - interval '1 hour' where instance = $1`, b.instance); err != nil {
		t.Fatal(err)
	}
}

// stall stops the process's heartbeat and its outbox's renewal while it still serves: the hold
// lapses, and the registry row's heartbeat falls past processes.LiveWindow and short of
// processes.PruneAge, so the row stands.
func (b *baseProcess) stall(t *testing.T) {
	t.Helper()
	lapseMessageIDHold(t, b.database, b.holder)
	if _, err := b.database.Pool.Exec(t.Context(), `
		update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1
	`, b.instance, 2*processes.LiveWindow.Seconds()); err != nil {
		t.Fatal(err)
	}
}

// prune deletes the process's row as the registry's prune does, once its heartbeat is older than
// processes.PruneAge: the process has left.
func (b *baseProcess) prune(t *testing.T) {
	t.Helper()
	pruned, err := b.database.Pool.Exec(t.Context(), `
		delete from server_processes where instance = $1 and heartbeat_at < now() - make_interval(secs => $2)
	`, b.instance, processes.PruneAge.Seconds())
	if err != nil {
		t.Fatal(err)
	}
	if pruned.RowsAffected() != 1 {
		t.Fatal("the base's process is not past the registry's prune age")
	}
}

// publishMessageIDToday stores written's topic sends as an earlier build's outbox sends them,
// through the bus's own derivation, with no mark.
func publishMessageIDToday(t *testing.T, scene *laneScene, written []model.Event) {
	t.Helper()
	window := scene.client.WindowUntil(nil)
	for _, event := range written {
		item, subjects, err := Envelope(event, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, subject := range subjects {
			item.Topic = subject
			if err := testwait.Receive(t, "the earlier build's stored, unmarked send", window.PublishAsync(item)); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func stopHeadWithAnUnsentNewFormSuffix(t *testing.T, scene *laneScene, lapse bool) []model.Event {
	t.Helper()
	commitMessageIDCutoff(t, scene.database)
	scene.proxy.SetLatency(10 * time.Millisecond)
	scene.publisher.firstGate = make(chan struct{})
	written := scene.append(t, 20, 0, 0, 0)
	held := scene.proxy.Withhold(laneSubjects()[0], "lane-event-005-only")
	defer held.Drop()
	hold := takeMessageIDHold(t, scene.outbox)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		scene.outbox.publish(ctx, hold)
	}()
	stop := func() {
		cancel()
		testwait.Receive(t, "the head's interrupted publisher turn ending", done)
	}
	defer stop()
	testwait.Receive(t, "the head's fifth event withheld inside its fast batch", held.Held())
	call := testwait.Until(t, "the head's fast batch stopping at the missing fifth event", func() (laneBatchCall, bool) {
		calls, _ := scene.publisher.snapshot()
		if len(calls) != 0 && calls[0].answered {
			return calls[0], true
		}
		return laneBatchCall{}, false
	})
	if !errors.Is(call.outcome.Err, bus.ErrBatchStopped) || call.outcome.Sent < 16 || call.outcome.Stored > 8 {
		t.Fatalf("the head's interrupted batch = %+v, want a stopped batch with a sent prefix and no coverage past the fourth event", call.outcome)
	}
	scene.assertStored(t, written[:4], "")
	scene.publisher.releaseFirst()
	testwait.Until(t, "the head retrying the fifth event alone before its window stops", func() (int, bool) {
		count := held.Count()
		return count, count >= 2
	})
	if lapse {
		if err := hold.Lapse(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	scene.assertStored(t, written[:4], "")
	scene.assertPublishedWithoutAttempts(t, written[:4])
	assertMessageIDForms(t, scene.database, eventMessageIDs(written), idFormNew)
	for _, event := range written[4:] {
		if row := readEventRow(t, scene.database, event.ID); row.publishedAt != nil || row.attempts != 0 || row.nextAttempt != nil {
			t.Fatalf("event %d has published_at %v, attempt_count %d and next_attempt_at %v, want the head's unpublished, released suffix",
				event.ID, row.publishedAt, row.attempts, row.nextAttempt)
		}
	}
	return written
}

func TestATakeOverFromAnEarlierBuildRevertsTheUnsentNewForm(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"the earlier build's hold lapses", "the earlier build releases its hold", "a head takes and dies before its revert", "the earlier build takes a head's lapsed hold"} {
		t.Run(end, func(t *testing.T) {
			t.Parallel()
			acknowledgements := clocktest.New(time.Now())
			scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(acknowledgements))
			written := stopHeadWithAnUnsentNewFormSuffix(t, scene, end == "the earlier build takes a head's lapsed hold")
			base := startBaseProcess(t, scene.database)
			suffix := written[4:]
			publishMessageIDToday(t, scene, suffix[:len(suffix)-1])
			item, subjects, err := Envelope(suffix[len(suffix)-1], "")
			if err != nil {
				t.Fatal(err)
			}
			window := scene.client.WindowUntil(nil)
			item.Topic = subjects[0]
			if err := testwait.Receive(t, "the earlier build's last event on its first subject", window.PublishAsync(item)); err != nil {
				t.Fatal(err)
			}
			held := scene.proxy.WithholdPublishAck(bus.Stream, 40)
			defer held.Drop()
			item.Topic = subjects[1]
			answer := window.PublishAsync(item)
			testwait.Receive(t, "the earlier build's final send stored with its answer withheld", held.Held())
			held.Drop()
			err = testwait.Until(t, "the earlier build's dropped publish answer timing out", func() (error, bool) {
				fireArmed(acknowledgements)
				select {
				case err := <-answer:
					return err, true
				default:
					return nil, false
				}
			})
			if !errors.Is(err, bus.ErrNotAcknowledged) {
				t.Fatalf("the earlier build's dropped answer = %v, want %v", err, bus.ErrNotAcknowledged)
			}
			scene.assertStored(t, written, "")
			assertMessageIDForms(t, scene.database, eventMessageIDs(suffix), idFormNew)
			for _, event := range suffix {
				if publishedAt(t, scene.database, event.ID) != nil {
					t.Fatalf("the earlier build marked event %d published despite leaving its suffix unmarked", event.ID)
				}
			}
			if end == "the earlier build's hold lapses" || end == "the earlier build takes a head's lapsed hold" {
				base.die(t)
				base.prune(t)
			} else {
				base.stop(t)
			}
			next := New(scene.outbox.deps)
			if end == "a head takes and dies before its revert" {
				if err := takeMessageIDHold(t, next).Lapse(t.Context()); err != nil {
					t.Fatal(err)
				}
				next = New(scene.outbox.deps)
			}
			runMessageIDSuccessor(t, next, scene, written)
			scene.assertStored(t, written, "")
			last := written[len(written)-1].ID
			if cutoff := readMessageIDCutoff(t, scene.database); cutoff == nil || *cutoff != last {
				t.Fatalf("the head's revert once the base's process had left recorded the cutoff %s, want %d", cutoffText(cutoff), last)
			}
			assertMessageIDForms(t, scene.database, eventMessageIDs(written[:4]), idFormNew)
			assertMessageIDForms(t, scene.database, eventMessageIDs(suffix), idFormToday)
			forms := readMessageIDRows(t, scene.database, eventMessageIDs(written))
			for _, message := range streamMessages(t, scene.conn) {
				var item contracts.Envelope
				if err := json.Unmarshal(message.Data, &item); err != nil {
					t.Fatal(err)
				}
				row := forms[sourceEventID(t, item)]
				if got, want := message.Header.Get(natsgo.MsgIdHdr), topicSendID(row, item); got != want {
					t.Fatalf("event %s on %s has message id %q, want its recorded form's %q", item.SourceEventID, message.Subject, got, want)
				}
			}
		})
	}
	t.Run("an earlier build still registered clears the cutoff", func(t *testing.T) {
		t.Parallel()
		scene := newLaneScene(t)
		commitMessageIDCutoff(t, scene.database)
		base := registerBaseProcess(t, scene.database)
		first := scene.append(t, 1, 0, 0, 0)
		lapseMessageIDHold(t, scene.database, scene.outbox.instance)
		base.takeHold(t)
		publishMessageIDToday(t, scene, first)
		if _, err := scene.database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() + interval '1 hour' where id = $1`, first[0].ID); err != nil {
			t.Fatal(err)
		}
		base.releaseHold(t)
		next := New(scene.outbox.deps)
		stop := runOn(t, next)
		defer stop()
		waitFor(t, "the head's revert naming its build", func() bool { return holdNamesItsHolder(t, scene.database, next.instance) })
		if cutoff := readMessageIDCutoff(t, scene.database); cutoff != nil {
			t.Fatalf("the revert left the cutoff at %d while an earlier build is registered, want it cleared", *cutoff)
		}
		assertMessageIDForms(t, scene.database, eventMessageIDs(first), idFormToday)
		second := scene.append(t, 1, 1, 0, 0)
		base.deregister(t)
		waitFor(t, "the head holding the second row back behind the first", func() bool {
			var held bool
			if err := scene.database.Pool.QueryRow(t.Context(), `select next_attempt_at is not null from events where id = $1`, second[0].ID).Scan(&held); err != nil {
				t.Fatal(err)
			}
			return held
		})
		if row := readMessageIDRows(t, scene.database, eventMessageIDs(second))[second[0].ID]; row.form != idFormUnset {
			t.Fatalf("the head recorded form %d for the row held behind the backed-off one, want it unset until that one is due", row.form)
		}
		if _, err := scene.database.Pool.Exec(t.Context(), `update events set next_attempt_at = now() where id = any($1)`, []int64{first[0].ID, second[0].ID}); err != nil {
			t.Fatal(err)
		}
		next.signal()
		written := append(first, second...)
		waitFor(t, "both rows published", func() bool {
			return publishedAt(t, scene.database, first[0].ID) != nil && publishedAt(t, scene.database, second[0].ID) != nil
		})
		scene.assertStored(t, written, "")
		assertMessageIDHeaders(t, scene, written, idFormToday)
	})
}

func TestARowSentWhileAnEarlierBuildsLapsedRowStandsIsStoredOnce(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(laneAckWait(300*time.Millisecond)))
	lapseMessageIDHold(t, scene.database, scene.outbox.instance)
	base := startBaseProcess(t, scene.database)
	base.stall(t)
	head := New(scene.outbox.deps)
	stop := runOn(t, head)
	waitFor(t, "the head's revert naming its build", func() bool { return holdNamesItsHolder(t, scene.database, head.instance) })
	held := scene.proxy.WithholdPublishAck(bus.Stream, 40)
	written := scene.append(t, 20, 0, 0, 0)
	testwait.Receive(t, "the head's lane stored with its answer withheld", held.Held())
	stop()
	held.Release()
	base.takeHold(t)
	publishMessageIDToday(t, scene, written)
	base.releaseHold(t)
	runMessageIDSuccessor(t, New(scene.outbox.deps), scene, written)
	scene.assertStored(t, written, "")
	assertMessageIDHeaders(t, scene, written, idFormToday)
}

func TestARowAnEarlierBuildSentGoesAloneAfterTheTakeOver(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	lapseMessageIDHold(t, scene.database, scene.outbox.instance)
	base := startBaseProcess(t, scene.database)
	written := scene.append(t, 20, 0, 0, 0)
	publishMessageIDToday(t, scene, written)
	assertMessageIDForms(t, scene.database, eventMessageIDs(written), idFormUnset)
	base.stop(t)
	runMessageIDSuccessor(t, New(scene.outbox.deps), scene, written)
	scene.assertStored(t, written, "")
	assertMessageIDHeaders(t, scene, written, idFormToday)
	calls, singles := scene.publisher.snapshot()
	for _, call := range calls {
		for _, item := range call.items {
			t.Errorf("event %s, which the earlier build sent, went in a fast batch on %s after the take-over's revert", item.Item.SourceEventID, item.Item.Topic)
		}
	}
	sent := map[string]int{}
	for _, item := range singles {
		sent[item.SourceEventID]++
	}
	for _, event := range written {
		if got := sent[fmt.Sprint(event.ID)]; got < len(laneSubjects()) {
			t.Errorf("the head sent event %d alone %d times, want it on each of its %d subjects", event.ID, got, len(laneSubjects()))
		}
	}
}

func TestATakeOverBetweenTwoProcessesOfThisBuildRevertsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		end   string
		setup func(t *testing.T, scene *laneScene) []model.Event
	}{
		{"the first dies between its answer and its mark", firstDiesBetweenItsAnswerAndItsMark},
		{"the first stops cleanly", firstStopsCleanly},
		{"the second takes and dies", secondTakesAndDies},
		{"a head that took from the base dies with its first send stored and unmarked", headThatTookFromTheBaseDiesUnmarked},
	} {
		t.Run(row.end, func(t *testing.T) {
			t.Parallel()
			scene := newLaneScene(t, bus.WithPublishAcknowledgementClock(laneAckWait(300*time.Millisecond)))
			written := row.setup(t, scene)
			runMessageIDSuccessor(t, New(scene.outbox.deps), scene, written)
			scene.assertStored(t, written, "")
			assertMessageIDHeaders(t, scene, written, idFormNew)
		})
	}
}

func firstDiesBetweenItsAnswerAndItsMark(t *testing.T, scene *laneScene) []model.Event {
	t.Helper()
	return stopHeadWithUnmarkedMessageIDs(t, scene, true)
}

func firstStopsCleanly(t *testing.T, scene *laneScene) []model.Event {
	t.Helper()
	return stopHeadWithUnmarkedMessageIDs(t, scene, false)
}

func stopHeadWithUnmarkedMessageIDs(t *testing.T, scene *laneScene, lapse bool) []model.Event {
	t.Helper()
	commitMessageIDCutoff(t, scene.database)
	scene.publisher.firstGate = make(chan struct{})
	held := scene.proxy.WithholdPublishAck(bus.Stream, 40)
	defer held.Drop()
	written := scene.append(t, 20, 0, 0, 0)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hold := takeMessageIDHold(t, scene.outbox)
	done := make(chan struct{})
	var end holdEnd
	go func() {
		defer close(done)
		end = scene.outbox.publish(ctx, hold)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the head's publisher turn ending", done)
	}()
	testwait.Receive(t, "the head's new-form lane stored before its final answer or mark", held.Held())
	held.Drop()
	wantEnd := stopping
	if lapse {
		if err := hold.Lapse(t.Context()); err != nil {
			t.Fatal(err)
		}
		scene.publisher.releaseFirst()
		wantEnd = holdLost
	} else {
		cancel()
	}
	testwait.Receive(t, "the head stopping with its final send unmarked", done)
	if end != wantEnd {
		t.Fatalf("the head's publisher turn ended %q, want %q", end, wantEnd)
	}
	calls, _ := scene.publisher.snapshot()
	if len(calls) != 1 || !calls[0].answered || calls[0].outcome.Sent != 40 {
		t.Fatalf("the head's batches = %+v, want its forty new-form topic sends in one fast batch", calls)
	}
	assertMessageIDForms(t, scene.database, eventMessageIDs(written), idFormNew)
	if at := publishedAt(t, scene.database, written[len(written)-1].ID); at != nil {
		t.Fatalf("the head marked its final event published at %s without its answer", at)
	}
	return written
}

func secondTakesAndDies(t *testing.T, scene *laneScene) []model.Event {
	t.Helper()
	written := firstDiesBetweenItsAnswerAndItsMark(t, scene)
	second := New(scene.outbox.deps)
	takeMessageIDHold(t, second)
	lapseMessageIDHold(t, scene.database, second.instance)
	return written
}

func headThatTookFromTheBaseDiesUnmarked(t *testing.T, scene *laneScene) []model.Event {
	t.Helper()
	lapseMessageIDHold(t, scene.database, scene.outbox.instance)
	startBaseProcess(t, scene.database).stop(t)
	scene.publisher.firstGate = make(chan struct{})
	head := New(scene.outbox.deps)
	stop := runOn(t, head)
	waitFor(t, "the head's revert recording the cutoff", func() bool { return readMessageIDCutoff(t, scene.database) != nil })
	held := scene.proxy.WithholdPublishAck(bus.Stream, 40)
	written := scene.append(t, 20, 0, 0, 0)
	testwait.Receive(t, "the head's first send after its take stored with its answer withheld", held.Held())
	stop()
	held.Release()
	assertMessageIDForms(t, scene.database, eventMessageIDs(written), idFormNew)
	return written
}

func TestAFormsWriteOpenAcrossATakeOverEndsToday(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	commitMessageIDCutoff(t, scene.database)
	written := scene.append(t, 20, 0, 0, 0)
	ids := eventMessageIDs(written)
	forms := readMessageIDRows(t, scene.database, ids)
	formsPID := backendMatching("update event_message_ids m set message_id_form")
	first := scene.outbox.deps
	first.Store = tracedStore(t, scene.database, backendPIDTrace{formsPID})
	updated, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	first.beforeFormsCommit = func() {
		close(updated)
		<-release
	}
	type answer struct {
		mine bool
		err  error
	}
	firstDone := make(chan answer, 1)
	go func() {
		mine, err := recordForms(context.Background(), first, scene.outbox.instance, forms)
		firstDone <- answer{mine, err}
	}()
	testwait.Receive(t, "the first holder's forms written and not committed", updated)
	lapseMessageIDHold(t, scene.database, scene.outbox.instance)
	base := startBaseProcess(t, scene.database)
	publishMessageIDToday(t, scene, written)
	base.stop(t)
	revertPID := backendMatching("update event_message_ids m set message_id_form")
	nextDeps := scene.outbox.deps
	nextDeps.Store = tracedStore(t, scene.database, backendPIDTrace{revertPID})
	next := New(nextDeps)
	hold := takeMessageIDHold(t, next)
	if hold.BuildNamed() {
		t.Fatal("the take after an earlier build named this build")
	}
	reverted := make(chan error, 1)
	go func() { reverted <- revertAfterTake(context.Background(), next.deps, next.instance) }()
	waitFor(t, "the revert waiting for the open forms' write", func() bool {
		select {
		case err := <-reverted:
			t.Fatalf("the revert committed (%v) while the first holder's forms' write was open", err)
		default:
		}
		return backendWaitsOn(t, scene.database, revertPID.pid.Load(), formsPID.pid.Load())
	})
	unblock()
	if got := testwait.Receive(t, "the first holder's forms' commit", firstDone); got.err != nil || !got.mine {
		t.Fatalf("the first holder's forms' write answered %+v, want it committed under its hold", got)
	}
	for id, row := range forms {
		if row.form != idFormNew {
			t.Fatalf("the first holder recorded event %d as form %d, want new", id, row.form)
		}
	}
	if err := testwait.Receive(t, "the revert's commit", reverted); err != nil {
		t.Fatal(err)
	}
	assertMessageIDForms(t, scene.database, ids, idFormToday)
	if got := next.scan(t.Context(), hold); got.failed || got.fenced || got.natsLost {
		t.Fatalf("the next holder's scan ended %+v", got)
	}
	scene.assertStored(t, written, "")
	assertMessageIDHeaders(t, scene, written, idFormToday)
}

func TestARevertRechecksPublicationAfterWaitingForACompanion(t *testing.T) {
	t.Parallel()
	scene := newLaneScene(t)
	commitMessageIDCutoff(t, scene.database)
	written := scene.append(t, 1, 0, 0, 0)
	id := written[0].ID
	before := readMessageIDRows(t, scene.database, []int64{id})[id].value
	recorder, err := scene.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer recorder.Rollback(context.Background())
	var recorderPID uint32
	if err := recorder.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&recorderPID); err != nil {
		t.Fatal(err)
	}
	if _, err := recorder.Exec(t.Context(), `update event_message_ids set message_id_form = $2 where event_id = $1`, id, int16(idFormNew)); err != nil {
		t.Fatal(err)
	}
	revertPID := backendMatching("update event_message_ids m set message_id_form")
	deps := scene.outbox.deps
	deps.Store = tracedStore(t, scene.database, backendPIDTrace{revertPID})
	done := make(chan error, 1)
	go func() { done <- revertAfterTake(context.Background(), deps, scene.outbox.instance) }()
	waitFor(t, "the revert waiting for the companion write", func() bool {
		select {
		case err := <-done:
			t.Fatalf("the revert returned %v before the companion write ended", err)
		default:
		}
		return backendWaitsOn(t, scene.database, revertPID.pid.Load(), recorderPID)
	})
	if _, err := recorder.Exec(t.Context(), `update events set published_at = now() where id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if err := recorder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the revert after publication committed", done); err != nil {
		t.Fatal(err)
	}
	row := readMessageIDRows(t, scene.database, []int64{id})[id]
	if row.form != idFormNew || row.value != before {
		t.Fatalf("the revert changed the published event's companion to %+v, want its new form and unchanged value", row)
	}
}
