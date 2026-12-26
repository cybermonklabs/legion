package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type expiryOwnerFixture struct {
	event model.Event
	owner store.Owner
	notes int
}

func expiryEventOn(t *testing.T, rig *roleRig, kind string) expiryOwnerFixture {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := rig.database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
		t.Fatal(err)
	}
	fixture := expiryOwnerFixture{}
	event := model.Event{Type: "settings.spec_source.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]string{"source": "expiry-window"}}
	switch kind {
	case "issue":
		if _, err := rig.database.Pool.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('T-1', 'TT', 1, 'Expiry owner', '{"kind":"user","id":"alice"}', 'U')
		`); err != nil {
			t.Fatal(err)
		}
		event.IssueKey, fixture.owner, fixture.notes = new("T-1"), store.IssueOwner("T-1"), 1
	case "artifact":
		var id string
		if err := rig.database.Pool.QueryRow(ctx, `
			insert into artifacts (project_key, slug, name, kind, created_by)
			values ('TT', 'expiry-window', 'Expiry window', 'doc', '{"kind":"user","id":"alice"}') returning id::text
		`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		event.ArtifactID, fixture.owner = &id, store.ArtifactOwner(id)
	case "project":
		event.ProjectKey, fixture.owner = new("TT"), store.ProjectOwner("TT")
	case "none":
		event.Type = "priority.updated"
		event.Payload = model.PriorityEventPayload{ID: "expiry-window", Change: model.PriorityCreated}
	default:
		t.Fatalf("unknown expiry owner kind %q", kind)
	}
	fixture.event = appendEvent(t, rig.database, rig.broker, event)
	return fixture
}

func expiryWindowBackend(t *testing.T, rig *roleRig) (Deps, uuid.UUID, uint32) {
	t.Helper()
	deps := rig.deps()
	deps.Store = storetest.SingleConnection(t, rig.database)
	var pid uint32
	if err := deps.Store.Pool.QueryRow(testwait.Context(t), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	holder := uuid.New()
	holdRow(t, rig.database, holder)
	return deps, holder, pid
}

func expiryOwnerWindow(t *testing.T, rig *roleRig, owner store.Owner, pid uint32, run func() error) {
	t.Helper()
	ctx := testwait.Context(t)
	hold, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Rollback(context.Background())
	if err := store.LockOwner(ctx, hold, owner); err != nil {
		t.Fatal(err)
	}
	var held int
	if err := hold.QueryRow(ctx, `
		select count(*) from pg_locks
		where pid = pg_backend_pid() and locktype = 'advisory' and granted and mode = 'ExclusiveLock'
		  and database = (select oid from pg_database where datname = current_database())
		  and classid = $1::oid
	`, store.OwnerLockNamespace).Scan(&held); err != nil || held != 1 {
		t.Fatalf("the blocker holds %d owner locks (%v), want only %s", held, err, owner.LockKey())
	}
	answered := make(chan error, 1)
	go func() { answered <- run() }()
	consumed := false
	defer func() {
		_ = hold.Rollback(context.Background())
		if !consumed {
			if err := testwait.Receive(t, "the expiry transaction returning after its owner is released", answered); err != nil {
				t.Errorf("expiry transaction: %v", err)
			}
		}
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, hold, pid, answered); early {
		consumed = true
		t.Fatalf("expiry transaction returned before waiting on %s: %v", owner.LockKey(), answer)
	}
	if xid, err := storetest.HoldsTransactionID(ctx, rig.database, pid); err != nil || xid {
		t.Fatalf("expiry backend %d holds a transaction-id lock=%t (%v) while waiting on %s", pid, xid, err, owner.LockKey())
	}
	var found, noXID, ownerWait bool
	if err := rig.database.Pool.QueryRow(ctx, `
		select exists (select from pg_stat_activity where pid = $1 and datname = current_database()),
		       exists (select from pg_stat_activity where pid = $1 and datname = current_database() and backend_xid is null),
		       exists (
			select from pg_locks waiting join pg_locks holding
			  on holding.locktype = waiting.locktype and holding.database = waiting.database
			 and holding.classid = waiting.classid and holding.objid = waiting.objid and holding.objsubid = waiting.objsubid
			where waiting.pid = $1 and not waiting.granted and waiting.locktype = 'advisory'
			  and holding.pid = $3 and holding.granted and holding.classid = $2::oid
			  and holding.database = (select oid from pg_database where datname = current_database())
		       )
	`, pid, store.OwnerLockNamespace, store.BackendPID(hold)).Scan(&found, &noXID, &ownerWait); err != nil || !found || !noXID || !ownerWait {
		t.Fatalf("expiry backend %d: found=%t backend_xid NULL=%t matching owner wait=%t (%v)", pid, found, noXID, ownerWait, err)
	}
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	answer := testwait.Receive(t, "the expiry transaction completing after its owner is released", answered)
	consumed = true
	if answer != nil {
		t.Fatal(answer)
	}
}

func claimedCannotKeep(t *testing.T, rig *roleRig, deps Deps, holder uuid.UUID, event model.Event, role string) cannotKeep {
	t.Helper()
	owedExpiry(t, rig.database, event.ID, role, 1, 999991, nil)
	claimed, err := claimExpiredCopies(testwait.Context(t), deps, holder)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim the expiry: %+v (%v), want one", claimed, err)
	}
	return cannotKeep{held: claimed[0], reason: model.RoleUndeliveredCopyGone}
}

func terminalExpiryNotice(t *testing.T, rig *roleRig, event model.Event, role string) (bus.StoredMessage, bus.KeptCopyExpiry, string) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := rig.database.Pool.Exec(ctx, `update events set published_destinations = $2 where id = $1`, event.ID, []string{contracts.RoleTopicPrefix + role}); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt < maxRoleKeeps; attempt++ {
		owedExpiry(t, rig.database, event.ID, role, attempt, uint64(999990+attempt), nil)
	}
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "Expiry owner window"}, contracts.RoleTopicPrefix+role, fmt.Sprintf("dispatch-%d", event.ID))
	item.SourceEventID = fmt.Sprint(event.ID)
	kept := keepCopy(t, rig, role, item)
	notice := expire(t, rig.client, role, kept)
	stored, err := rig.client.LastStoredMessage(ctx, bus.KeptExpiredSubject(role))
	if err != nil {
		t.Fatal(err)
	}
	streamID, err := rig.client.StreamID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return stored, notice, streamID
}

func expiryEventTotal(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(testwait.Context(t), `select count(*) from events`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func requireExpiryResult(t *testing.T, rig *roleRig, fixture expiryOwnerFixture, role string, outcomes []string, keeps int, keptAt, droppedAt time.Time, reason string, before int, published <-chan model.Event) {
	t.Helper()
	ctx := testwait.Context(t)
	rows := expiryRows(t, rig.database, fixture.event.ID, role)
	if len(rows) != len(outcomes) {
		t.Fatalf("expiry rows=%+v, want outcomes %v", rows, outcomes)
	}
	for index, row := range rows {
		if row.attempt != index+1 || !row.settled || row.outcome == nil || *row.outcome != outcomes[index] || row.failures != 0 {
			t.Fatalf("expiry row %d=%+v, want settled %s with no failed attempts", index+1, row, outcomes[index])
		}
	}
	var event model.Event
	var actor, payload []byte
	if err := rig.database.Pool.QueryRow(ctx, `
		select id, issue_key, artifact_id::text, project_key, type, actor, payload, notify, seq
		from events where type = $1 and payload ->> 'event_id' = $2
	`, model.RoleUndeliveredEventType, fmt.Sprint(fixture.event.ID)).Scan(&event.ID, &event.IssueKey, &event.ArtifactID, &event.ProjectKey, &event.Type, &actor, &payload, &event.Notify, &event.Seq); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(actor, &event.Actor); err != nil {
		t.Fatal(err)
	}
	var record model.RoleUndeliveredEventPayload
	if err := json.Unmarshal(payload, &record); err != nil {
		t.Fatal(err)
	}
	record.KeptAt, record.DroppedAt = record.KeptAt.UTC(), record.DroppedAt.UTC()
	want := model.RoleUndeliveredEventPayload{EventID: fixture.event.ID, EventType: fixture.event.Type, Role: role, Keeps: keeps, KeptAt: keptAt.UTC(), DroppedAt: droppedAt.UTC(), Reason: reason}
	if !reflect.DeepEqual(record, want) || !reflect.DeepEqual(event.IssueKey, fixture.event.IssueKey) || !reflect.DeepEqual(event.ArtifactID, fixture.event.ArtifactID) || !reflect.DeepEqual(event.ProjectKey, fixture.event.ProjectKey) || !reflect.DeepEqual(event.Actor, graphWriter) || event.Notify || event.Seq != fixture.event.Seq+1 {
		t.Fatalf("undelivered event=%+v payload=%+v, want original owner, system actor, quiet, next sequence and payload=%+v", event, record, want)
	}
	if total := expiryEventTotal(t, rig.database); total != before+1 || undeliveredCount(t, rig.database, fixture.event.ID) != 1 {
		t.Fatalf("event total=%d, want %d and exactly one undelivered event", total, before+1)
	}
	var notes int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from outbox_role_undelivered_notes where event_id = $1 and role = $2`, fixture.event.ID, role).Scan(&notes); err != nil || notes != fixture.notes {
		t.Fatalf("diagnostic notes=%d (%v), want %d", notes, err, fixture.notes)
	}
	if fixture.notes != 0 {
		var noteIssue, noteType, noteReason string
		var noteKeeps int
		if err := rig.database.Pool.QueryRow(ctx, `select issue_key, event_type, keeps, reason from outbox_role_undelivered_notes where event_id = $1 and role = $2`, fixture.event.ID, role).Scan(&noteIssue, &noteType, &noteKeeps, &noteReason); err != nil || noteIssue != *fixture.event.IssueKey || noteType != fixture.event.Type || noteKeeps != keeps || noteReason != reason {
			t.Fatalf("diagnostic note: issue=%s type=%s keeps=%d reason=%s (%v)", noteIssue, noteType, noteKeeps, noteReason, err)
		}
	}
	var announced []int64
	for {
		select {
		case next := <-published:
			announced = append(announced, next.ID)
		default:
			if !slices.Equal(announced, []int64{event.ID}) {
				t.Fatalf("published events=%v, want only committed event %d", announced, event.ID)
			}
			return
		}
	}
}

func TestRecordCannotKeepLocksOriginalEventOwnerBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"issue", "artifact", "project"} {
		t.Run(kind, func(t *testing.T) {
			rig := newRoleRig(t)
			fixture := expiryEventOn(t, rig, kind)
			deps, holder, pid := expiryWindowBackend(t, rig)
			const role = "expiry-cannot-owner-window"
			row := claimedCannotKeep(t, rig, deps, holder, fixture.event, role)
			before := expiryEventTotal(t, rig.database)
			published, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			expiryOwnerWindow(t, rig, fixture.owner, pid, func() error {
				return recordCannotKeep(testwait.Context(t), deps, holder, row)
			})
			if err := recordCannotKeep(testwait.Context(t), deps, holder, row); err != nil {
				t.Fatal(err)
			}
			requireExpiryResult(t, rig, fixture, role, []string{expiryUndelivered}, 1, row.held.keptAt, row.held.droppedAt, row.reason, before, published)
			if cursor := expiryCursor(t, rig.database); cursor != 0 {
				t.Fatalf("cannot-keep record changed notice cursor to %d", cursor)
			}
		})
	}
}

func TestRecordKeptExpiryLocksOriginalEventOwnerBeforeWriting(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"issue", "artifact", "project"} {
		t.Run(kind, func(t *testing.T) {
			rig := newRoleRig(t)
			fixture := expiryEventOn(t, rig, kind)
			deps, holder, pid := expiryWindowBackend(t, rig)
			const role = "expiry-notice-owner-window"
			stored, notice, streamID := terminalExpiryNotice(t, rig, fixture.event, role)
			before := expiryEventTotal(t, rig.database)
			published, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			expiryOwnerWindow(t, rig, fixture.owner, pid, func() error {
				return recordKeptExpiry(testwait.Context(t), deps, holder, stored, streamID)
			})
			if err := recordKeptExpiry(testwait.Context(t), deps, holder, stored, streamID); err != nil {
				t.Fatal(err)
			}
			requireExpiryResult(t, rig, fixture, role, slices.Repeat([]string{expiryUndelivered}, maxRoleKeeps), maxRoleKeeps, time.UnixMilli(notice.KeptAt).UTC(), time.UnixMilli(notice.DroppedAt).UTC(), model.RoleUndeliveredExpired, before, published)
			var cursor int64
			var cursorStream string
			if err := rig.database.Pool.QueryRow(testwait.Context(t), `select sequence, stream_id from outbox_kept_expiry_cursor`).Scan(&cursor, &cursorStream); err != nil || cursor != int64(stored.Sequence) || cursorStream != streamID {
				t.Fatalf("notice cursor=%d stream=%s (%v), want %d and %s", cursor, cursorStream, err, stored.Sequence, streamID)
			}
		})
	}
}

func TestExpiryRecordsWithoutAnEventOwnerKeepTheirExistingOutcome(t *testing.T) {
	t.Parallel()
	for _, entry := range []string{"cannot-keep", "kept-notice"} {
		t.Run(entry, func(t *testing.T) {
			rig := newRoleRig(t)
			fixture := expiryEventOn(t, rig, "none")
			deps, holder, _ := expiryWindowBackend(t, rig)
			const role = "expiry-without-owner"
			before := expiryEventTotal(t, rig.database)
			wantRows := 1
			if entry == "cannot-keep" {
				row := claimedCannotKeep(t, rig, deps, holder, fixture.event, role)
				if err := recordCannotKeep(testwait.Context(t), deps, holder, row); err != nil {
					t.Fatal(err)
				}
			} else {
				stored, _, streamID := terminalExpiryNotice(t, rig, fixture.event, role)
				wantRows = maxRoleKeeps
				if err := recordKeptExpiry(testwait.Context(t), deps, holder, stored, streamID); err != nil {
					t.Fatal(err)
				}
				if cursor := expiryCursor(t, rig.database); cursor != int64(stored.Sequence) {
					t.Fatalf("ownerless notice cursor=%d, want %d", cursor, stored.Sequence)
				}
			}
			rows := expiryRows(t, rig.database, fixture.event.ID, role)
			if len(rows) != wantRows {
				t.Fatalf("ownerless expiry rows=%+v, want %d", rows, wantRows)
			}
			for _, row := range rows {
				if !row.settled || row.outcome == nil || *row.outcome != expiryUndelivered {
					t.Fatalf("ownerless expiry=%+v, want settled undelivered", row)
				}
			}
			if after := expiryEventTotal(t, rig.database); after != before || undeliveredCount(t, rig.database, fixture.event.ID) != 0 {
				t.Fatalf("ownerless record appended an event: before=%d after=%d", before, after)
			}
		})
	}
}

const expiryPreviousRelease = "5d31354332e46caf706d01c6787d93132781d175"

const (
	expiryByNotice     = "kept-notice"
	expiryByCannotKeep = "cannot-keep"
)

type expiryBuild struct {
	path     string
	deps     Deps
	instance uuid.UUID
	pid      uint32
	keep     func(context.Context, Deps, uuid.UUID, cannotKeep) error
	notice   func(context.Context, Deps, uuid.UUID, bus.StoredMessage, string) error
}

func TestExpiryNoticesAcrossSupportedBuildsPreserveTheirOutcome(t *testing.T) {
	t.Parallel()
	runExpiryRolls(t, expiryByNotice, expiryByNotice)
}

func TestAPrecedingCannotKeepBesideASuccessorNoticePreservesTheOutcome(t *testing.T) {
	t.Parallel()
	runExpiryRolls(t, expiryByCannotKeep, expiryByNotice)
}

func TestAPrecedingNoticeBesideASuccessorCannotKeepPreservesTheOutcome(t *testing.T) {
	t.Parallel()
	runExpiryRolls(t, expiryByNotice, expiryByCannotKeep)
}

func runExpiryRolls(t *testing.T, precedingPath, successorPath string) {
	t.Helper()
	for _, kind := range []string{"issue", "artifact", "project"} {
		for _, arrival := range []string{"preceding-first", "successor-first"} {
			t.Run(kind+"/"+arrival, func(t *testing.T) {
				runExpiryOwnerRoll(t, kind, arrival, precedingPath, successorPath)
			})
		}
	}
}

func runExpiryOwnerRoll(t *testing.T, kind, arrival, precedingPath, successorPath string) {
	t.Helper()
	t.Logf("preceding release source %s; e69a507f7053bbce2291d1360eba99829a97312d is the pre-fix source, not the preceding release", expiryPreviousRelease)
	ctx := testwait.Context(t)
	rig := newRoleRig(t)
	fixture := expiryEventOn(t, rig, kind)
	const role = "expiry-supported-builds"
	preceding := expiryBuild{path: precedingPath, keep: expiryPrecedingRecordCannotKeep, notice: expiryPrecedingRecordKeptExpiry}
	preceding.deps, preceding.instance, preceding.pid = expiryWindowBackend(t, rig)
	successor := expiryBuild{path: successorPath, keep: recordCannotKeep, notice: recordKeptExpiry}
	successor.deps, successor.instance, successor.pid = expiryWindowBackend(t, rig)
	stored, notice, streamID := terminalExpiryNotice(t, rig, fixture.event, role)
	var row cannotKeep
	if precedingPath == expiryByCannotKeep || successorPath == expiryByCannotKeep {
		claimant := preceding
		if successorPath == expiryByCannotKeep {
			claimant = successor
		}
		if _, err := rig.database.Pool.Exec(ctx, `
			update outbox_role_copy_expiries set settled_at = now(), outcome = $3
			where event_id = $1 and role = $2 and keep_attempt > 1
		`, fixture.event.ID, role, expiryCarried); err != nil {
			t.Fatal(err)
		}
		holdRow(t, rig.database, claimant.instance)
		claimed, err := claimExpiredCopies(ctx, claimant.deps, claimant.instance)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("claim the one owed expiry: %+v (%v)", claimed, err)
		}
		row = cannotKeep{held: claimed[0], reason: model.RoleUndeliveredCopyGone}
	}
	run := func(build expiryBuild, path string) error {
		if path == expiryByCannotKeep {
			return build.keep(ctx, build.deps, build.instance, row)
		}
		return build.notice(ctx, build.deps, build.instance, stored, streamID)
	}
	first, second := preceding, successor
	if arrival == "successor-first" {
		first, second = successor, preceding
	}
	holdRow(t, rig.database, first.instance)
	blocker, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(context.Background())
	if err := store.LockOwner(ctx, blocker, fixture.owner); err != nil {
		t.Fatal(err)
	}
	before := expiryEventTotal(t, rig.database)
	published, unsubscribe := rig.broker.Subscribe()
	defer unsubscribe()
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	firstStarted, secondStarted, firstRead, secondRead := false, false, false, false
	defer func() {
		_ = blocker.Rollback(context.Background())
		if firstStarted && !firstRead {
			testwait.Receive(t, "the first rolling expiry transaction ending", firstDone)
		}
		if secondStarted && !secondRead {
			testwait.Receive(t, "the second rolling expiry transaction ending", secondDone)
		}
	}()
	firstStarted = true
	go func() { firstDone <- run(first, first.path) }()
	if answer, early := storetest.WaitForQueuedBehind(t, blocker, first.pid, firstDone); early {
		firstRead = true
		t.Fatalf("the first expiry transaction answered before its owner wait: %v", answer)
	}
	holdRow(t, rig.database, second.instance)
	secondStarted = true
	go func() { secondDone <- run(second, second.path) }()
	if answer, early := storetest.WaitForQueuedBehind(t, blocker, second.pid, secondDone); early {
		secondRead = true
		t.Fatalf("the second expiry transaction answered before its owner wait: %v", answer)
	}
	for _, build := range []struct {
		name   string
		pid    uint32
		hasXid bool
	}{{"preceding", preceding.pid, true}, {"successor", successor.pid, false}} {
		if holds, err := storetest.HoldsTransactionID(ctx, rig.database, build.pid); err != nil || holds != build.hasXid {
			t.Fatalf("the %s build waits on the owner holding a transaction id=%t (%v), want %t", build.name, holds, err, build.hasXid)
		}
	}
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	firstAnswer := testwait.Receive(t, "the first supported build returning", firstDone)
	firstRead = true
	secondAnswer := testwait.Receive(t, "the second supported build returning", secondDone)
	secondRead = true
	if arrival == "preceding-first" {
		if !errors.Is(firstAnswer, errNotTheHolder) || secondAnswer != nil {
			t.Fatalf("preceding=%v successor=%v, want the preceding build's hold fence and the successor's record", firstAnswer, secondAnswer)
		}
	} else {
		successorDeadlocked := store.ReadSQLState(firstAnswer).Is("40P01")
		precedingDeadlocked := store.ReadSQLState(secondAnswer).Is("40P01")
		switch {
		case successorDeadlocked && secondAnswer == nil:
		case precedingDeadlocked && errors.Is(firstAnswer, errNotTheHolder):
		default:
			t.Fatalf("successor=%v preceding=%v, want one 40P01 with the successor fenced off the hold", firstAnswer, secondAnswer)
		}
	}
	if total := expiryEventTotal(t, rig.database); total != before && total != before+1 {
		t.Fatalf("before the next pass: event total=%d, want %d or %d", total, before, before+1)
	} else if total == before {
		rows := expiryRows(t, rig.database, fixture.event.ID, role)
		if len(rows) != maxRoleKeeps-1 || rows[0].settled {
			t.Fatalf("the rolled-back records changed their principal rows: %+v", rows)
		}
		if cursor := expiryCursor(t, rig.database); cursor != 0 {
			t.Fatalf("the rolled-back records moved the notice cursor to %d", cursor)
		}
	}
	for range 2 {
		if err := run(second, second.path); err != nil {
			t.Fatalf("the holder's next pass: %v", err)
		}
		if err := run(second, expiryByNotice); err != nil {
			t.Fatalf("the holder's next read of the notice: %v", err)
		}
	}
	outcomes, keeps, reason := slices.Repeat([]string{expiryUndelivered}, maxRoleKeeps), maxRoleKeeps, model.RoleUndeliveredExpired
	keptAt, droppedAt := time.UnixMilli(notice.KeptAt).UTC(), time.UnixMilli(notice.DroppedAt).UTC()
	if precedingPath == expiryByCannotKeep || successorPath == expiryByCannotKeep {
		outcomes = slices.Repeat([]string{expiryCarried}, maxRoleKeeps)
		outcomes[0], outcomes[len(outcomes)-1] = expiryUndelivered, expiryUndelivered
	}
	if second.path == expiryByCannotKeep {
		outcomes, keeps, reason = slices.Repeat([]string{expiryCarried}, maxRoleKeeps-1), 1, model.RoleUndeliveredCopyGone
		outcomes[0] = expiryUndelivered
		keptAt, droppedAt = row.held.keptAt, row.held.droppedAt
	}
	requireExpiryResult(t, rig, fixture, role, outcomes, keeps, keptAt, droppedAt, reason, before, published)
	var cursor int64
	var cursorStream string
	if err := rig.database.Pool.QueryRow(ctx, `select sequence, stream_id from outbox_kept_expiry_cursor`).Scan(&cursor, &cursorStream); err != nil || cursor != int64(stored.Sequence) || cursorStream != streamID {
		t.Fatalf("rolling expiry cursor=%d stream=%s (%v), want %d and %s", cursor, cursorStream, err, stored.Sequence, streamID)
	}
}

func expiryPrecedingHoldsPublisherHold(ctx context.Context, tx pgx.Tx, instance uuid.UUID) (bool, error) {
	var mine bool
	err := tx.QueryRow(ctx, `
		select exists (select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now())
	`, publisherHold, instance).Scan(&mine)
	return mine, err
}

func expiryPrecedingLockPublisherHold(ctx context.Context, tx pgx.Tx, instance uuid.UUID) (bool, error) {
	var mine bool
	err := tx.QueryRow(ctx, `
		select holder = $2 and expires_at > now() from duty_holds where name = $1 for share
	`, publisherHold, instance).Scan(&mine)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return mine, err
}

func expiryPrecedingInHolderTransaction(ctx context.Context, deps Deps, instance uuid.UUID, write func(pgx.Tx) ([]model.Event, error)) error {
	tx, err := deps.Store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if mine, err := expiryPrecedingHoldsPublisherHold(ctx, tx, instance); err != nil {
		return err
	} else if !mine {
		return errNotTheHolder
	}
	if deps.holdRead != nil {
		deps.holdRead()
	}
	appended, err := write(tx)
	if err != nil {
		return err
	}
	if mine, err := expiryPrecedingLockPublisherHold(ctx, tx, instance); err != nil {
		return err
	} else if !mine {
		return errNotTheHolder
	}
	if deps.holdLocked != nil {
		deps.holdLocked()
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	for _, event := range appended {
		deps.Broker.Publish(event)
	}
	return nil
}

func expiryPrecedingOneEvent(appended *model.Event, err error) ([]model.Event, error) {
	if err != nil || appended == nil {
		return nil, err
	}
	return []model.Event{*appended}, nil
}

func expiryPrecedingEndRoleDelivery(ctx context.Context, deps Deps, tx pgx.Tx, record model.RoleUndeliveredEventPayload) (*model.Event, error) {
	var ended bool
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from outbox_role_copy_expiries where event_id = $1 and role = $2 and outcome = $3 and keep_attempt <> $4)
	`, record.EventID, record.Role, expiryUndelivered, record.Keeps).Scan(&ended); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `
		update outbox_role_copy_expiries set settled_at = now(), outcome = $3
		where event_id = $1 and role = $2 and settled_at is null
	`, record.EventID, record.Role, expiryUndelivered); err != nil {
		return nil, err
	}
	if ended {
		slog.Info("dispatch outbox: an event already recorded undelivered to a role ended again; it keeps its one record",
			"event_id", record.EventID, "role", record.Role, "keeps", record.Keeps, "reason", record.Reason)
		return nil, nil
	}
	return expiryPrecedingAppendUndelivered(ctx, deps, tx, record)
}

func expiryPrecedingAppendUndelivered(ctx context.Context, deps Deps, tx pgx.Tx, record model.RoleUndeliveredEventPayload) (*model.Event, error) {
	event := model.Event{Type: model.RoleUndeliveredEventType, Actor: graphWriter}
	var about undeliveredEvent
	err := tx.QueryRow(ctx, `
		select e.issue_key, e.artifact_id::text, e.project_key, e.type, coalesce(e.payload ->> 'id', ''),
		       ar.id::text, ar.issue_key, coalesce(ar.project_key, ''), ar.session_id, coalesce(ar.slug, ''),
		       coalesce(ar.kind, ''), coalesce(ar.is_primary, false)
		from events e
		left join artifacts ar on ar.id::text = coalesce(e.artifact_id::text, e.payload ->> 'artifact_id')
		where e.id = $1
	`, record.EventID).Scan(&event.IssueKey, &event.ArtifactID, &event.ProjectKey, &record.EventType, &about.postID,
		&about.documentID, &about.documentIssue, &about.documentProject, &about.documentSession, &about.documentSlug,
		&about.documentKind, &about.documentPrimary)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && event.IssueKey == nil && event.ArtifactID == nil && event.ProjectKey == nil {
		slog.Error("dispatch outbox: an event's copy for a role reached no session, and the event names no owner to record it on",
			"event_id", record.EventID, "role", record.Role, "keeps", record.Keeps, "reason", record.Reason)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	event.Payload = record
	appended, err := deps.Broker.Append(ctx, tx, event)
	if err != nil {
		return nil, fmt.Errorf("append the role.undelivered record of event %d: %w", record.EventID, err)
	}
	slog.Warn("dispatch outbox: an event's copy for a role reached no session; it is recorded undelivered",
		"event_id", record.EventID, "event_type", record.EventType, "role", record.Role, "keeps", record.Keeps,
		"reason", record.Reason, "record_id", appended.ID)
	about.issueKey = event.IssueKey
	if err := noteUndelivered(ctx, tx, record, about); err != nil {
		return nil, err
	}
	return &appended, nil
}

func expiryPrecedingRecordCannotKeep(ctx context.Context, deps Deps, instance uuid.UUID, row cannotKeep) error {
	held := row.held
	return expiryPrecedingInHolderTransaction(ctx, deps, instance, func(tx pgx.Tx) ([]model.Event, error) {
		var carried bool
		if err := tx.QueryRow(ctx, `
			select exists (
				select 1 from outbox_role_copy_expiries other, outbox_role_copy_expiries ending
				where ending.event_id = $1 and ending.role = $2 and ending.keep_attempt = $3
				  and other.event_id = $1 and other.role = $2 and other.keep_attempt <> $3
				  and (other.settled_at is null
				       or (other.outcome = any($4) and other.settled_at >= ending.received_at))
			)
		`, held.eventID, held.role, held.attempt, []string{expiryKept, expiryForwarded, expirySkipped}).Scan(&carried); err != nil {
			return nil, err
		}
		outcome := expiryUndelivered
		if carried {
			outcome = expiryCarried
		}
		tag, err := tx.Exec(ctx, `
			update outbox_role_copy_expiries set settled_at = now(), outcome = $5
			where event_id = $1 and role = $2 and keep_attempt = $3 and settled_at is null and next_attempt_at = $4
		`, held.eventID, held.role, held.attempt, held.claim, outcome)
		if err != nil || tag.RowsAffected() == 0 {
			return nil, err
		}
		if carried {
			slog.Info("dispatch outbox: an expired copy that cannot be kept again is settled carried; another copy of the event carries its delivery to the role",
				"event_id", held.eventID, "role", held.role, "attempt", held.attempt, "sequence", held.sequence, "reason", row.reason)
			return nil, nil
		}
		return expiryPrecedingOneEvent(expiryPrecedingEndRoleDelivery(ctx, deps, tx, model.RoleUndeliveredEventPayload{
			EventID: held.eventID, Role: held.role, Keeps: held.attempt, KeptAt: held.keptAt, DroppedAt: held.droppedAt, Reason: row.reason,
		}))
	})
}

func expiryPrecedingRoutedToRole(ctx context.Context, tx pgx.Tx, eventID int64, role string) (bool, error) {
	var routed bool
	err := tx.QueryRow(ctx, `
		select exists (select 1 from events where id = $1 and $2 = any(published_destinations))
		    or exists (select 1 from comment_fallback_copies where event_id = $1 and destination = $2)
	`, eventID, contracts.RoleTopicPrefix+role).Scan(&routed)
	return routed, err
}

func expiryPrecedingRecordExpiry(ctx context.Context, deps Deps, tx pgx.Tx, eventID int64, notice bus.KeptCopyExpiry) (*model.Event, error) {
	keptAt, droppedAt := time.UnixMilli(notice.KeptAt).UTC(), time.UnixMilli(notice.DroppedAt).UTC()
	attempts := slog.Group("expiry", "event_id", eventID, "role", notice.Role, "notice_attempt", notice.Attempt,
		"copy_sequence", notice.Sequence, "dedupe_key", notice.DedupeKey)
	var repeat, ended bool
	var attempt int
	if err := tx.QueryRow(ctx, `
		select coalesce(bool_or(copy_sequence = $3), false), coalesce(bool_or(outcome = $4), false),
		       coalesce(max(keep_attempt), 0) + 1
		from outbox_role_copy_expiries where event_id = $1 and role = $2
	`, eventID, notice.Role, int64(notice.Sequence), expiryUndelivered).Scan(&repeat, &ended, &attempt); err != nil {
		return nil, err
	}
	if repeat {
		slog.Info("dispatch outbox: an expiry notice repeats one already recorded", attempts)
		return nil, nil
	}
	if ended {
		slog.Info("dispatch outbox: an expiry notice names an event already recorded undelivered to the role; nothing is kept again", attempts)
		return nil, nil
	}
	undelivered := attempt >= maxRoleKeeps
	tag, err := tx.Exec(ctx, `
		insert into outbox_role_copy_expiries
			(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, settled_at, outcome)
		values ($1, $2, $3, $4, $5, $6, $7, case when $8 then now() end, case when $8 then $9 end)
		on conflict (event_id, role, keep_attempt) do nothing
	`, eventID, notice.Role, attempt, int64(notice.Sequence), notice.DedupeKey, keptAt, droppedAt, undelivered, expiryUndelivered)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, nil
	}
	if !undelivered {
		slog.Info("dispatch outbox: a kept copy's hour ended with no session taking it; the event is kept again",
			attempts, "keeps", attempt, "next_attempt", attempt+1)
		return nil, nil
	}
	return expiryPrecedingEndRoleDelivery(ctx, deps, tx, model.RoleUndeliveredEventPayload{
		EventID: eventID, Role: notice.Role, Keeps: attempt, KeptAt: keptAt, DroppedAt: droppedAt, Reason: model.RoleUndeliveredExpired,
	})
}

func expiryPrecedingRecordKeptExpiry(ctx context.Context, deps Deps, instance uuid.UUID, stored bus.StoredMessage, streamID string) error {
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	var notice bus.KeptCopyExpiry
	decodeErr := json.Unmarshal(stored.Data, &notice)
	kind := notice.CopyKind()
	var post listenerwire.DispatchPost
	var eventID int64
	var kindErr error
	switch kind {
	case bus.KeptCopyDispatchDelivery:
		post, _ = bus.ParseDispatchPostEventID(notice.SourceEventID)
	case bus.KeptCopyOutbox:
		eventID, kindErr = strconv.ParseInt(notice.SourceEventID, 10, 64)
	default:
		kindErr = fmt.Errorf("its dedupe key %q, its source event id %q and its keep_for %q name neither an outbox event's copy nor a delivery's", notice.DedupeKey, notice.SourceEventID, notice.KeepFor)
	}
	refusal := errors.Join(decodeErr, kindErr)
	switch {
	case refusal != nil:
	case !roles.Valid(notice.Role):
		refusal = fmt.Errorf("its role %q is no role name", notice.Role)
	case stored.Subject != bus.KeptExpiredSubject(notice.Role):
		refusal = fmt.Errorf("it was stored on %s, not on role %s's expiry subject", stored.Subject, notice.Role)
	default:
		reason, err := noticedCopy(ctx, deps.KeptLanes, stored, notice)
		if err != nil {
			return err
		}
		if reason != "" {
			refusal = errors.New(reason)
		}
	}
	return expiryPrecedingInHolderTransaction(ctx, deps, instance, func(tx pgx.Tx) ([]model.Event, error) {
		var appended []model.Event
		if refusal == nil {
			switch kind {
			case bus.KeptCopyDispatchDelivery:
				receipts, held, err := settleKeptDelivery(ctx, deps, tx, post, notice)
				if err != nil {
					return nil, err
				}
				if !held {
					refusal = fmt.Errorf("the store holds no delivery of the %s %s to role %s", post.Kind, post.ID, notice.Role)
				}
				appended = receipts
			case bus.KeptCopyOutbox:
				routed, err := expiryPrecedingRoutedToRole(ctx, tx, eventID, notice.Role)
				if err != nil {
					return nil, err
				}
				if !routed {
					refusal = fmt.Errorf("event %d was never routed to role %s", eventID, notice.Role)
				} else if appended, err = expiryPrecedingOneEvent(expiryPrecedingRecordExpiry(ctx, deps, tx, eventID, notice)); err != nil {
					return nil, err
				}
			}
		}
		if refusal != nil {
			slog.Error("dispatch outbox: an expiry notice names no copy this outbox answers for on a role; it is passed over",
				"sequence", stored.Sequence, "subject", stored.Subject, "event_id", notice.EventID, "role", notice.Role,
				"copy_sequence", notice.Sequence, "error", refusal)
		}
		if _, err := tx.Exec(ctx, `
			insert into outbox_kept_expiry_cursor (id, sequence, stream_id) values (true, $1, $2)
			on conflict (id) do update set
				sequence = case when outbox_kept_expiry_cursor.stream_id = excluded.stream_id
					then greatest(outbox_kept_expiry_cursor.sequence, excluded.sequence) else excluded.sequence end,
				stream_id = excluded.stream_id
		`, int64(stored.Sequence), streamID); err != nil {
			return nil, err
		}
		return appended, nil
	})
}
