package store_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestTheCatchUpPassWritesTheRowsOfWhatAnOlderBuildPublished(t *testing.T) {
	t.Parallel()

	t.Run("an older outbox's publish gets a row for each session it reached", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		event := aPersonsComment(t, database)
		published := publishAsAnOlderOutbox(t, database, event.ID,
			contracts.DispatchIssueSubject("TT", "T-1", event.Type),
			contracts.LegacyAgentSubject("session-a"),
			contracts.AgentSubject("TT", "session-b"),
			anIntentSubject(),
			contracts.RoleTopicPrefix+"reviewer")
		storetest.WaitPastTheCatchUpMargin(t, database, published)
		passOn(t, database)
		requirePublishedRows(t, database, event.ID, "session-a", "session-b")
	})

	t.Run("an event written before a pass and published after it gets its rows from the next pass", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		event := aPersonsComment(t, database)
		passOn(t, database)
		requireNoRows(t, database, event.ID, "after a pass before its publish")
		published := publishAsAnOlderOutbox(t, database, event.ID, contracts.LegacyAgentSubject("session-a"))
		storetest.WaitPastTheCatchUpMargin(t, database, published)
		passOn(t, database)
		requirePublishedRows(t, database, event.ID, "session-a")
	})

	t.Run("subjects recorded before a pass and after it get their rows from the pass that reaches the publish", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		event := aPersonsComment(t, database)
		recordSubjects(t, database, event.ID, contracts.LegacyAgentSubject("session-a"))
		passOn(t, database)
		recordSubjects(t, database, event.ID, contracts.LegacyAgentSubject("session-a"), contracts.LegacyAgentSubject("session-b"))
		published := publishAsAnOlderOutbox(t, database, event.ID,
			contracts.LegacyAgentSubject("session-a"), contracts.LegacyAgentSubject("session-b"))
		storetest.WaitPastTheCatchUpMargin(t, database, published)
		passOn(t, database)
		requirePublishedRows(t, database, event.ID, "session-a", "session-b")
	})

	t.Run("a publish open past the margin holds the cursor below its start and gets its rows once it commits", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		earlier := aPersonsComment(t, database)
		publishAsAnOlderOutbox(t, database, earlier.ID, contracts.LegacyAgentSubject("session-a"))
		event := aPersonsComment(t, database)
		open, start := beginOpenTransaction(t, database)
		publishIn(t, open, event.ID, contracts.LegacyAgentSubject("session-b"))
		storetest.WaitPastTheCatchUpMargin(t, database, start)
		passOn(t, database)
		requirePublishedRows(t, database, earlier.ID, "session-a")
		requireNoRows(t, database, event.ID, "while its publish is open")
		at, eventID := catchUpCursor(t, database)
		if at == nil || !at.Before(start) || *eventID != earlier.ID {
			t.Fatalf("the cursor is at %v, event %v; want it at event %d, below the open publish's start %s", at, eventID, earlier.ID, start)
		}
		if err := open.Commit(t.Context()); err != nil {
			t.Fatalf("commit the open publish: %v", err)
		}
		passOn(t, database)
		requirePublishedRows(t, database, event.ID, "session-b")
	})

	t.Run("an unpublished event that holds a session subject gets its row", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		event := aPersonsComment(t, database)
		recordSubjects(t, database, event.ID,
			contracts.DispatchIssueSubject("TT", "T-1", event.Type), contracts.LegacyAgentSubject("session-a"))
		passOn(t, database)
		requirePublishedRows(t, database, event.ID, "session-a")
	})

	t.Run("an event of owner and intent subjects alone is read once and the pass ends", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		event := aPersonsComment(t, database)
		published := publishAsAnOlderOutbox(t, database, event.ID,
			contracts.DispatchIssueSubject("TT", "T-1", event.Type), anIntentSubject())
		storetest.WaitPastTheCatchUpMargin(t, database, published)
		if first := passOn(t, database); first.Read != 1 || first.Written != 0 {
			t.Fatalf("the first pass read %d events and wrote %d rows; want the one event read and no row", first.Read, first.Written)
		}
		requireNoRows(t, database, event.ID, "after a pass")
		if second := passOn(t, database); second.Read != 0 {
			t.Fatalf("the next pass read %d events; want none, the cursor having passed the event", second.Read)
		}
	})

	t.Run("two passes at once on two stores write each row once", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		var ids []int64
		var published time.Time
		for range 3 {
			event := aPersonsComment(t, database)
			published = publishAsAnOlderOutbox(t, database, event.ID,
				contracts.LegacyAgentSubject("session-a"), contracts.LegacyAgentSubject("session-b"))
			ids = append(ids, event.ID)
		}
		storetest.WaitPastTheCatchUpMargin(t, database, published)
		results := make(chan passResult, 2)
		for _, db := range []*store.Store{database, storetest.SecondProcess(t, database)} {
			go func() {
				pass, err := runPass(t.Context(), db)
				results <- passResult{pass, err}
			}()
		}
		var written int64
		for range 2 {
			result := testwait.Receive(t, "a pass of the two", results)
			if result.err != nil {
				t.Fatalf("a pass of the two: %v", result.err)
			}
			written += result.pass.Written
		}
		if written != int64(2*len(ids)) {
			t.Fatalf("the two passes wrote %d rows; want each of the %d rows written once", written, 2*len(ids))
		}
		for _, id := range ids {
			requirePublishedRows(t, database, id, "session-a", "session-b")
		}
	})

	t.Run("a publish that commits between two batches of one is read by neither and by the next pass", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		held := aPersonsComment(t, database)
		open, start := beginOpenTransaction(t, database)
		publishIn(t, open, held.ID, contracts.LegacyAgentSubject("session-held"))
		ids, published := publishedPersonsComments(t, database, store.RecipientsCatchUpBatchForTest+1, "session-a")
		writing := holdPublishedRow(t, database, ids[0], "session-a")
		storetest.WaitPastTheCatchUpMargin(t, database, published)

		tries := &catchUpLockTries{}
		passing := storetest.TracedStore(t, database, tries)
		done := make(chan passResult, 1)
		go func() {
			pass, err := runPass(t.Context(), passing)
			done <- passResult{pass, err}
		}()
		awaitALockWait(t, database, "transactionid", "the first batch's write to wait for the held row")
		firstBatch := tries.count.Load()
		between, _ := beginOpenTransaction(t, database)
		locked := make(chan error, 1)
		go func() {
			_, err := between.Exec(context.Background(), `select pg_advisory_xact_lock(hashtext('dispatch-recipients-catch-up'), 0)`)
			locked <- err
		}()
		awaitALockWait(t, database, "advisory", "the pass's lock to be asked for behind the first batch")
		if err := writing.Rollback(t.Context()); err != nil {
			t.Fatalf("let the first batch's write go on: %v", err)
		}
		if err := testwait.Receive(t, "the pass's lock between the two batches", locked); err != nil {
			t.Fatalf("take the pass's lock between the two batches: %v", err)
		}
		tries.awaitARefusal(t, firstBatch, "the second batch to try again for the pass's lock")
		last, after := ids[len(ids)-2], ids[len(ids)-1]
		afterFirst := storetest.ReadRecipientRows(t, database, []int64{last, after})
		if len(afterFirst[last]) == 0 || len(afterFirst[after]) != 0 {
			t.Fatalf("after the first batch event %d holds %+v and event %d holds %+v; want the first batch to have read up to event %d and no further",
				last, afterFirst[last], after, afterFirst[after], last)
		}
		if err := open.Commit(t.Context()); err != nil {
			t.Fatalf("commit the open publish between the two batches: %v", err)
		}
		if err := between.Rollback(t.Context()); err != nil {
			t.Fatalf("let the second batch take the pass's lock: %v", err)
		}
		result := testwait.Receive(t, "the pass", done)
		if result.err != nil {
			t.Fatalf("the pass: %v", result.err)
		}
		if result.pass.Read != int64(len(ids)) {
			t.Fatalf("the pass read %d events; want the %d committed before it", result.pass.Read, len(ids))
		}
		requireEachPublishedRow(t, database, ids, "session-a")
		requireNoRows(t, database, held.ID, "after the pass its publish committed in")
		if at, eventID := catchUpCursor(t, database); at != nil && !at.Before(start) {
			t.Fatalf("the cursor is at %s, event %d; want none, or one below the open publish's start %s", at, *eventID, start)
		}
		passOn(t, database)
		requirePublishedRows(t, database, held.ID, "session-held")
	})

	t.Run("a second process's pass from no cursor reads from the cursor the first moved", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		ids, published := publishedPersonsComments(t, database, store.RecipientsCatchUpBatchForTest+1, "session-a")
		writing := holdPublishedRow(t, database, ids[0], "session-a")
		storetest.WaitPastTheCatchUpMargin(t, database, published)
		firstDone, secondDone := make(chan passResult, 1), make(chan passResult, 1)
		go func() {
			pass, err := runPass(t.Context(), database)
			firstDone <- passResult{pass, err}
		}()
		awaitALockWait(t, database, "transactionid", "the first pass's first batch to wait for the held row")
		tries := &catchUpLockTries{}
		other := storetest.TracedStore(t, database, tries)
		go func() {
			pass, err := runPass(t.Context(), other)
			secondDone <- passResult{pass, err}
		}()
		tries.awaitARefusal(t, 0, "the second pass to try again for the lock the first's batch holds")
		if err := writing.Rollback(t.Context()); err != nil {
			t.Fatalf("let the first batch's write go on: %v", err)
		}
		first := testwait.Receive(t, "the first pass", firstDone)
		second := testwait.Receive(t, "the second pass", secondDone)
		if first.err != nil || second.err != nil {
			t.Fatalf("the first pass answered %v, the second %v", first.err, second.err)
		}
		if first.pass.Read+second.pass.Read != int64(len(ids)) || second.pass.Read >= int64(len(ids)) {
			t.Fatalf("the first pass read %d events and the second %d; want the %d events read once, the second from the cursor the first's first batch moved",
				first.pass.Read, second.pass.Read, len(ids))
		}
		requireEachPublishedRow(t, database, ids, "session-a")
	})

	t.Run("a boot's pass and a tick wait for another process's batch and hold no connection while they wait", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		tries := &catchUpLockTries{}
		waiting := storetest.TracedStore(t, database, tries)
		behindABatch := func(ctx context.Context, what string, end func(batch pgx.Tx)) passResult {
			t.Helper()
			batch, _ := beginOpenTransaction(t, database)
			if _, err := batch.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext('dispatch-recipients-catch-up'), 0)`); err != nil {
				t.Fatalf("%s: hold the pass's lock as another process's batch does: %v", what, err)
			}
			before := tries.count.Load()
			done := make(chan passResult, 1)
			go func() {
				pass, err := runPass(ctx, waiting)
				done <- passResult{pass, err}
			}()
			tries.awaitARefusal(t, before, what+" to try again for the lock another process's batch holds")
			testwait.Until(t, what+" to hold no connection between two tries", func() (int32, bool) {
				held := waiting.Pool.Stat().AcquiredConns()
				return held, held == 0
			})
			select {
			case result := <-done:
				t.Fatalf("%s ended while another process's batch held the lock: %+v", what, result)
			default:
			}
			end(batch)
			result := testwait.Receive(t, what, done)
			_ = batch.Rollback(t.Context())
			return result
		}
		release := func(batch pgx.Tx) {
			if err := batch.Rollback(t.Context()); err != nil {
				t.Fatalf("end the other process's batch: %v", err)
			}
		}
		for _, what := range []string{"the boot's pass", "a tick"} {
			ids, published := publishedPersonsComments(t, database, 1, "session-a")
			storetest.WaitPastTheCatchUpMargin(t, database, published)
			if result := behindABatch(t.Context(), what, release); result.err != nil || result.pass.Written != 1 {
				t.Fatalf("%s answered %+v once the batch ended; want the row it waited to write", what, result)
			}
			requireEachPublishedRow(t, database, ids, "session-a")
		}
		ids, published := publishedPersonsComments(t, database, 1, "session-a")
		storetest.WaitPastTheCatchUpMargin(t, database, published)
		stopping, stop := context.WithCancel(t.Context())
		defer stop()
		if result := behindABatch(stopping, "a tick of a process that stops", func(pgx.Tx) { stop() }); !errors.Is(result.err, context.Canceled) {
			t.Fatalf("a tick whose process stops answered %+v while the batch held the lock; want its context's end", result)
		}
		requireNoRows(t, database, ids[0], "after the tick that stopped before it had the lock")
	})

	t.Run("a marked event an older outbox published keeps its rows and gains one for a session they do not name", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		event := aPersonsComment(t, database)
		recorded := []storetest.RecipientRow{
			{Kind: "session", Addressee: "session-route", Reason: "route", Place: 1, PersonWords: true, AtCommit: true},
			{Kind: "session", Addressee: "session-claimant", Reason: "claimant", Place: 2, PersonWords: true, AtCommit: true},
		}
		storetest.MarkWithRows(t, database, event.ID, model.PersonWordsEventTypesSQL, recorded)
		published := publishAsAnOlderOutbox(t, database, event.ID,
			contracts.DispatchIssueSubject("TT", "T-1", event.Type),
			contracts.LegacyAgentSubject("session-route"), contracts.LegacyAgentSubject("session-other"))
		storetest.WaitPastTheCatchUpMargin(t, database, published)
		passOn(t, database)
		var got []storetest.RecipientRow
		for _, row := range storetest.ReadRecipientRows(t, database, []int64{event.ID})[event.ID] {
			if row.Reason == "published" {
				row.Place = 0
			}
			got = append(got, row)
		}
		want := append(slices.Clone(recorded),
			storetest.RecipientRow{Kind: "session", Addressee: "session-other", Reason: "published", PersonWords: true})
		slices.SortFunc(got, func(a, b storetest.RecipientRow) int { return strings.Compare(a.Addressee, b.Addressee) })
		slices.SortFunc(want, func(a, b storetest.RecipientRow) int { return strings.Compare(a.Addressee, b.Addressee) })
		if !slices.Equal(got, want) {
			t.Fatalf("the event holds the rows %+v; want the write's rows as it recorded them and a published row for the session they do not name, %+v", got, want)
		}
	})

	t.Run("a later boot resumes from the cursor", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		var published time.Time
		for range 2 {
			event := aPersonsComment(t, database)
			published = publishAsAnOlderOutbox(t, database, event.ID, contracts.LegacyAgentSubject("session-a"))
		}
		storetest.WaitPastTheCatchUpMargin(t, database, published)
		if first := passOn(t, database); first.Read != 2 {
			t.Fatalf("the first boot's pass read %d events; want both", first.Read)
		}
		if at, _ := catchUpCursor(t, database); at == nil {
			t.Fatal("the first boot's pass left no cursor")
		}
		if later := passOn(t, storetest.SecondProcess(t, database)); later.Read != 0 {
			t.Fatalf("a later boot's pass read %d events; want none, both below the cursor", later.Read)
		}
	})

	t.Run("a boot that meets a hidden start serves, and its later passes read only above its last read until one computes a bound", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		ctx := t.Context()
		writer, writerPassword := createCatchUpLoginRole(t, database, "writer")
		older, olderPassword := createCatchUpLoginRole(t, database, "older")
		reader, readerPassword := createCatchUpLoginRole(t, database, "reader")
		for _, statement := range []string{
			`grant select, update on events to ` + writer,
			`grant select, update on events to ` + older,
			`grant select on event_delivery_rollout to ` + writer + `, ` + older,
			`grant select, insert, update, delete on event_delivery_state, event_delivery_queue, event_delivery_publications to ` + writer + `, ` + older,
			`grant select on event_delivery, event_delivery_published, event_delivery_outstanding to ` + reader,
			`grant ` + older + ` to ` + reader,
			`grant select on events to ` + reader,
			`grant select, insert, update, delete on event_recipients, event_recipients_written, event_recipients_catch_up to ` + reader,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		var readsStats, readsWriter, readsOlder bool
		if err := database.Pool.QueryRow(ctx, `
			select pg_has_role($1, 'pg_read_all_stats', 'USAGE'), pg_has_role($1, $2, 'USAGE'), pg_has_role($1, $3, 'USAGE')
		`, reader, writer, older).Scan(&readsStats, &readsWriter, &readsOlder); err != nil {
			t.Fatalf("read the reader's roles: %v", err)
		}
		if readsStats || readsWriter || !readsOlder {
			t.Fatalf("the reader has pg_read_all_stats: %t, the writer's privileges: %t, the older process's: %t; want only the older process's",
				readsStats, readsWriter, readsOlder)
		}
		asWriter := catchUpStoreAs(t, database, writer, writerPassword)
		asOlder := catchUpStoreAs(t, database, older, olderPassword)
		asReader := storetest.Reopened(t, database, func(config *pgxpool.Config) {
			config.ConnConfig.User, config.ConnConfig.Password = reader, readerPassword
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		})

		before := aPersonsComment(t, database)
		beforeAt := publishAsAnOlderOutbox(t, database, before.ID, contracts.LegacyAgentSubject("session-before"))
		hidden, _ := beginOpenTransaction(t, asWriter)
		var shown *time.Time
		if err := asReader.Pool.QueryRow(ctx, `
			select a.xact_start from pg_stat_activity a join pg_roles r on r.oid = a.usesysid
			 where r.rolname = $1 and a.datname = current_database()
		`, writer).Scan(&shown); err != nil {
			t.Fatalf("read the writer's backend as the reader: %v", err)
		}
		if shown != nil {
			t.Fatalf("the reader reads the writer's transaction start %s; want it hidden", shown)
		}
		storetest.WaitPastTheCatchUpMargin(t, database, beforeAt)
		boot := passOn(t, asReader)
		if !boot.Hidden || !boot.Bound.IsZero() {
			t.Fatalf("the boot's pass reports the bound %s, a hidden start: %t; want no bound for the hidden start", boot.Bound, boot.Hidden)
		}
		requirePublishedRows(t, database, before.ID, "session-before")
		if at, _ := catchUpCursor(t, database); at != nil {
			t.Fatalf("the boot's pass left a cursor at %s; want none while it computes no bound", at)
		}

		if quiet := passOn(t, asReader); !quiet.Hidden || quiet.Read != 0 {
			t.Fatalf("the first later pass read %d events, a hidden start: %t; want none read above the boot's read, under the hidden start", quiet.Read, quiet.Hidden)
		}

		late := aPersonsComment(t, database)
		lateTx, lateStart := beginOpenTransaction(t, asWriter)
		seen := aPersonsComment(t, database)
		publishing, publishStart := beginOpenTransaction(t, asOlder)
		publishIn(t, publishing, seen.ID, contracts.LegacyAgentSubject("session-seen"))
		publishIn(t, lateTx, late.ID, contracts.LegacyAgentSubject("session-late"))
		if across := passOn(t, asReader); !across.Hidden {
			t.Fatal("the pass across the older process's open publish computed a bound; want the hidden start to stop it")
		}
		requireNoRows(t, database, seen.ID, "while its publish is open")
		storetest.WaitPastTheCatchUpMargin(t, database, publishStart)
		readEnd := publishStart.Add(-time.Microsecond)
		if !lateStart.Before(readEnd) {
			t.Fatalf("the hidden publish starts at %s; want it below the prior read's end %s, held by the readable publish at %s", lateStart, readEnd, publishStart)
		}
		testwait.Until(t, "a pass over the hidden publish to end its read past the publish's start "+lateStart.Format(time.RFC3339Nano)+" (its read's end)", func() (time.Time, bool) {
			if met := passOn(t, asReader); !met.Hidden {
				t.Fatal("the pass over the hidden publish computed a bound; want the hidden starts to stop it")
			}
			end := store.RecipientsCatchUpReadEndForTest(asReader)
			return end, !end.Before(lateStart)
		})
		if err := lateTx.Commit(ctx); err != nil {
			t.Fatalf("commit the hidden publish: %v", err)
		}
		if missed := passOn(t, asReader); !missed.Hidden || missed.Read != 0 {
			t.Fatalf("the pass after the hidden publish at %s, below the prior read's end %s, read %d events, a hidden start: %t; want none",
				lateStart, readEnd, missed.Read, missed.Hidden)
		}
		requireNoRows(t, database, late.ID, "while a hidden start holds the bound back")

		if err := publishing.Commit(ctx); err != nil {
			t.Fatalf("commit the older process's publish: %v", err)
		}
		if after := passOn(t, asReader); after.Read != 1 {
			t.Fatalf("the pass after the older process's publish committed read %d events; want that one, above the read end its open start held back", after.Read)
		}
		requirePublishedRows(t, database, seen.ID, "session-seen")

		if err := hidden.Rollback(ctx); err != nil {
			t.Fatalf("end the hidden transaction: %v", err)
		}
		bounded := passOn(t, asReader)
		if bounded.Hidden || bounded.Bound.IsZero() || bounded.Read != 3 {
			t.Fatalf("the first pass past the hidden start read %d events, the bound %s, a hidden start: %t; want every one of the 3 published events read under a bound",
				bounded.Read, bounded.Bound, bounded.Hidden)
		}
		requirePublishedRows(t, database, late.ID, "session-late")
		if at, _ := catchUpCursor(t, database); at == nil {
			t.Fatal("the first pass that computed a bound left no cursor")
		}
		if resting := passOn(t, asReader); resting.Read != 0 {
			t.Fatalf("the pass after the cursor was set read %d events; want none below it", resting.Read)
		}
	})

	t.Run("with passes after the boot's, an older process's publishes get their rows", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		ctx := t.Context()
		open, _ := beginOpenTransaction(t, database)
		passOn(t, database)

		acrossTheMove := aPersonsComment(t, database)
		publishAsAnOlderOutbox(t, database, acrossTheMove.ID, contracts.LegacyAgentSubject("session-a"))
		passUntil(t, database, "the rows of a publish after a transaction open across the move", func() bool {
			return len(storetest.ReadRecipientRows(t, database, []int64{acrossTheMove.ID})[acrossTheMove.ID]) > 0
		})
		requirePublishedRows(t, database, acrossTheMove.ID, "session-a")
		if err := open.Rollback(ctx); err != nil {
			t.Fatalf("end the transaction open across the move: %v", err)
		}

		passOn(t, database)
		goneLive := aPersonsComment(t, database)
		publishAsAnOlderOutbox(t, database, goneLive.ID, contracts.LegacyAgentSubject("session-b"))
		passUntil(t, database, "the rows of a publish of a process that went live after the move", func() bool {
			return len(storetest.ReadRecipientRows(t, database, []int64{goneLive.ID})[goneLive.ID]) > 0
		})
		requirePublishedRows(t, database, goneLive.ID, "session-b")

		instance := uuid.NewString()
		if _, err := database.Pool.Exec(ctx, `
			insert into server_processes (instance, signing_keys, heartbeat_at, owner_lock_protocol)
			values ($1, '{fingerprint}', now() - interval '1 hour', $2)
		`, instance, store.OwnerLockProtocol); err != nil {
			t.Fatalf("register an older process whose heartbeat lapsed: %v", err)
		}
		live, err := processes.Live(ctx, database.Pool)
		if err != nil {
			t.Fatalf("read the live processes: %v", err)
		}
		if slices.ContainsFunc(live, func(p processes.Process) bool { return p.ID == instance }) {
			t.Fatalf("the live processes %+v list the older process %s, whose heartbeat lapsed", live, instance)
		}
		unlisted := aPersonsComment(t, database)
		publishAsAnOlderOutbox(t, database, unlisted.ID, contracts.LegacyAgentSubject("session-c"))
		passUntil(t, database, "the rows of a publish of a process the live list does not show", func() bool {
			return len(storetest.ReadRecipientRows(t, database, []int64{unlisted.ID})[unlisted.ID]) > 0
		})
		requirePublishedRows(t, database, unlisted.ID, "session-c")
	})

	t.Run("a process's next pass reads no event below the cursor", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		var published time.Time
		for range 2 {
			event := aPersonsComment(t, database)
			published = publishAsAnOlderOutbox(t, database, event.ID, contracts.LegacyAgentSubject("session-a"))
		}
		storetest.WaitPastTheCatchUpMargin(t, database, published)
		if first := passOn(t, database); first.Read != 2 {
			t.Fatalf("the first pass read %d events; want both", first.Read)
		}
		if at, _ := catchUpCursor(t, database); at == nil {
			t.Fatal("the first pass left no cursor")
		}
		if quiet := passOn(t, database); quiet.Read != 0 {
			t.Fatalf("a pass with nothing new read %d events; want none below the cursor", quiet.Read)
		}
	})

	t.Run("a null subject and an infinite time between good events stop no row and no cursor", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		ctx := t.Context()
		good := aPersonsComment(t, database)
		publishAsAnOlderOutbox(t, database, good.ID, contracts.LegacyAgentSubject("session-a"))
		nullSubject := aPersonsComment(t, database)
		if _, err := database.Pool.Exec(ctx, `
			update event_delivery_state set published_at = now(), published_destinations = array[null]::text[] where id = $1
		`, nullSubject.ID); err != nil {
			t.Fatalf("publish an event whose subjects hold null: %v", err)
		}
		endless := aPersonsComment(t, database)
		if _, err := database.Pool.Exec(ctx, `update events set created_at = 'infinity' where id = $1`, endless.ID); err != nil {
			t.Fatalf("give an event an infinite time: %v", err)
		}
		publishAsAnOlderOutbox(t, database, endless.ID, contracts.LegacyAgentSubject("session-b"))
		last := aPersonsComment(t, database)
		published := publishAsAnOlderOutbox(t, database, last.ID, contracts.LegacyAgentSubject("session-c"))
		storetest.WaitPastTheCatchUpMargin(t, database, published)
		passOn(t, database)
		requirePublishedRows(t, database, good.ID, "session-a")
		requireNoRows(t, database, nullSubject.ID, "for a null subject")
		requireNoRows(t, database, endless.ID, "for an event with no finite time")
		requirePublishedRows(t, database, last.ID, "session-c")
		if _, eventID := catchUpCursor(t, database); eventID == nil || *eventID != last.ID {
			t.Fatalf("the cursor is at event %v; want it past both, at event %d", eventID, last.ID)
		}
	})

	t.Run("a session past the session bound gets no row and one warning, and one at the bound gets its row", func(t *testing.T) {
		// Not parallel: it swaps the default logger, where the pass warns.
		logs := &logtest.Buffer{}
		logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
		database := catchUpDatabase(t)
		atBound := incompressibleSession(t, native.NativeSessionIDMaxBytes)
		pastBound := incompressibleSession(t, native.NativeSessionIDMaxBytes+1)
		event := aPersonsComment(t, database)
		published := publishAsAnOlderOutbox(t, database, event.ID,
			contracts.LegacyAgentSubject(pastBound), contracts.LegacyAgentSubject(atBound))
		storetest.WaitPastTheCatchUpMargin(t, database, published)
		passOn(t, database)
		passOn(t, database)
		requirePublishedRows(t, database, event.ID, atBound)
		lines := slices.Collect(strings.Lines(logs.Lines("past Envoy's bound")))
		if len(lines) != 1 || !strings.Contains(lines[0], fmt.Sprintf("event_id=%d reason=published bytes=%d", event.ID, len(pastBound))) ||
			strings.Contains(lines[0], pastBound[:64]) {
			t.Errorf("two passes name the left-out session in %.600q, want one line with the event and the length", lines)
		}
	})
}

type passResult struct {
	pass store.CatchUp
	err  error
}

// catchUpLockTries counts the tries for the catch-up pass's lock that the store it traces makes.
type catchUpLockTries struct{ count atomic.Int64 }

func (c *catchUpLockTries) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_try_advisory_xact_lock(hashtext('dispatch-recipients-catch-up')") {
		c.count.Add(1)
	}
	return ctx
}

func (*catchUpLockTries) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// awaitARefusal waits for the second try past before: only a refused try is followed by another
// while the lock is held.
func (c *catchUpLockTries) awaitARefusal(t *testing.T, before int64, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int64, bool) {
		tries := c.count.Load() - before
		return tries, tries >= 2
	})
}

func passOn(t *testing.T, db *store.Store) store.CatchUp {
	t.Helper()
	pass, err := runPass(t.Context(), db)
	if err != nil {
		t.Fatalf("a catch-up pass: %v", err)
	}
	return pass
}

func runPass(ctx context.Context, db *store.Store) (store.CatchUp, error) {
	return db.CatchUpRecipients(ctx, model.PersonWordsEventTypesSQL)
}

func passUntil(t *testing.T, db *store.Store, what string, holds func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (struct{}, bool) {
		passOn(t, db)
		return struct{}{}, holds()
	})
}

func catchUpDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := store.OpenTestStore(t)
	seedProjectAndIssues(t, t.Context(), database, "TT", "T-1")
	return database
}

func aPersonsComment(t *testing.T, database *store.Store) model.Event {
	t.Helper()
	event := model.Event{IssueKey: new("T-1"), Type: "comment.created"}
	if err := database.Pool.QueryRow(t.Context(), `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, (select last_seq + 1 from issues where key = $1), $2, '{"kind":"user","id":"alice"}',
			        jsonb_build_object('id', $3::text), true)
			returning id, seq
		), owner as (
			update issues set last_seq = appended.seq from appended where issues.key = $1
		)
		select id from appended
	`, *event.IssueKey, event.Type, uuid.NewString()).Scan(&event.ID); err != nil {
		t.Fatalf("insert a person's comment on %s: %v", *event.IssueKey, err)
	}
	return event
}

func anIntentSubject() string {
	return "intent:" + uuid.NewString()
}

func incompressibleSession(t *testing.T, length int) string {
	t.Helper()
	raw := make([]byte, (length+1)/2)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)[:length]
}

func publishAsAnOlderOutbox(t *testing.T, database *store.Store, eventID int64, subjects ...string) time.Time {
	t.Helper()
	var published time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		update event_delivery_state set published_at = now(), published_destinations = $2 where id = $1 returning published_at
	`, eventID, subjects).Scan(&published); err != nil {
		t.Fatalf("publish event %d to %v: %v", eventID, subjects, err)
	}
	return published
}

func publishedPersonsComments(t *testing.T, database *store.Store, n int, session string) ([]int64, time.Time) {
	t.Helper()
	var ids []int64
	var published time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		with appended as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select i.key, i.last_seq + n, 'comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', gen_random_uuid()::text), true
			  from issues i, generate_series(1, $2::int) n
			 where i.key = $1
			returning id, seq
		), delivered as (
			insert into event_delivery_state (id, published_at, published_destinations)
			select id, now(), array[$3::text] from appended
			returning id, published_at
		), owner as (
			update issues set last_seq = (select max(seq) from appended) where key = $1
		)
		select array_agg(id order by id), max(published_at) from delivered
	`, "T-1", n, contracts.LegacyAgentSubject(session)).Scan(&ids, &published); err != nil {
		t.Fatalf("insert %d person's comments on T-1 published to %s: %v", n, session, err)
	}
	return ids, published
}

func holdPublishedRow(t *testing.T, database *store.Store, eventID int64, session string) pgx.Tx {
	t.Helper()
	tx, _ := beginOpenTransaction(t, database)
	if _, err := tx.Exec(t.Context(), `
		insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
		select id, 'session', $2, 'published', 1, true, false, created_at from events where id = $1
	`, eventID, session); err != nil {
		t.Fatalf("hold event %d's row for %s in an open transaction: %v", eventID, session, err)
	}
	return tx
}

func awaitALockWait(t *testing.T, database *store.Store, locktype, what string) {
	t.Helper()
	testwait.Until(t, what, func() (struct{}, bool) {
		var waiting bool
		if err := database.Pool.QueryRow(t.Context(), `
			select exists (select from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn(locktype)+`)
		`).Scan(&waiting); err != nil {
			t.Fatalf("read whether a backend waits on a %s lock: %v", locktype, err)
		}
		return struct{}{}, waiting
	})
}

func publishIn(t *testing.T, tx pgx.Tx, eventID int64, subjects ...string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `
		update event_delivery_state set published_at = now(), published_destinations = $2 where id = $1
	`, eventID, subjects); err != nil {
		t.Fatalf("publish event %d to %v in an open transaction: %v", eventID, subjects, err)
	}
}

func recordSubjects(t *testing.T, database *store.Store, eventID int64, subjects ...string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		update event_delivery_state set published_destinations = $2 where id = $1
	`, eventID, subjects); err != nil {
		t.Fatalf("record the subjects %v of event %d: %v", subjects, eventID, err)
	}
}

func beginOpenTransaction(t *testing.T, database *store.Store) (pgx.Tx, time.Time) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	var start time.Time
	if err := tx.QueryRow(t.Context(), `select now()`).Scan(&start); err != nil {
		t.Fatalf("read the transaction's start: %v", err)
	}
	return tx, start
}

func catchUpCursor(t *testing.T, database *store.Store) (*time.Time, *int64) {
	t.Helper()
	var at time.Time
	var eventID int64
	err := database.Pool.QueryRow(t.Context(), `select published_at, event_id from event_recipients_catch_up`).Scan(&at, &eventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		t.Fatalf("read the catch-up's cursor: %v", err)
	}
	return &at, &eventID
}

func requirePublishedRows(t *testing.T, database *store.Store, eventID int64, sessions ...string) {
	t.Helper()
	var got []string
	for _, row := range storetest.ReadRecipientRows(t, database, []int64{eventID})[eventID] {
		if row.Kind != "session" || row.Reason != "published" || row.AtCommit || !row.PersonWords {
			t.Fatalf("event %d holds the row %+v; want a session's published row of a person's words, not written at the commit", eventID, row)
		}
		got = append(got, row.Addressee)
	}
	if !slices.Equal(got, sessions) {
		t.Fatalf("event %d's rows name %v; want %v", eventID, got, sessions)
	}
}

func requireEachPublishedRow(t *testing.T, database *store.Store, ids []int64, session string) {
	t.Helper()
	rows := storetest.ReadRecipientRows(t, database, ids)
	for _, id := range ids {
		if got := rows[id]; len(got) != 1 || got[0].Kind != "session" || got[0].Addressee != session || got[0].Reason != "published" || got[0].AtCommit || !got[0].PersonWords {
			t.Fatalf("event %d holds the rows %+v; want one session's published row of a person's words for %s, not written at the commit", id, got, session)
		}
	}
}

func requireNoRows(t *testing.T, database *store.Store, eventID int64, when string) {
	t.Helper()
	if rows := storetest.ReadRecipientRows(t, database, []int64{eventID})[eventID]; len(rows) != 0 {
		t.Fatalf("%s event %d holds the rows %+v; want none", when, eventID, rows)
	}
}

func createCatchUpLoginRole(t *testing.T, database *store.Store, kind string) (string, string) {
	t.Helper()
	name := "recipients_catch_up_" + kind + "_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	password := strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := database.Pool.Exec(t.Context(), "create role "+name+" login password '"+password+"'"); err != nil {
		t.Fatalf("create role %s: the database refused it (%v); this test needs a role that may create roles (CREATEROLE) or a superuser", name, err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, statement := range []string{
			`revoke all on all tables in schema public from ` + name,
			`drop role ` + name,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Errorf("%s: %v", statement, err)
			}
		}
	})
	return name, password
}

func catchUpStoreAs(t *testing.T, database *store.Store, role, password string) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.User, config.ConnConfig.Password = role, password
		config.MinConns, config.MinIdleConns = 0, 0
	})
}

// A subject names the session whose own subject it is: the agent prefix and one literal session,
// the prefix, a project and that session, or one of that session's per-session forms. A wildcard, a
// dotted name, an empty session, a malformed form and a subject of another family name none.
func TestASubjectNamesTheSessionWhoseOwnSubjectItIs(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		subject, session string
		ok               bool
	}{
		{"notifications.agent.ses-1", "ses-1", true},
		{"notifications.agent.LINUX.ses-1", "ses-1", true},
		{"notifications.agent._.ses-1", "ses-1", true},
		{"notifications.dispatch.agent.LINUX.ses-1", "ses-1", true},
		{"notifications.dispatch.agent._.ses-1", "ses-1", true},
		{"notifications.github._._.merge_state.ses-1.acme.widgets.7", "ses-1", true},
		{"notifications.envoy.brokerwake.ses-1", "ses-1", true},
		{"notifications.envoy.notice.LINUX.ses-1", "ses-1", true},
		{"notifications.dispatch.agent.LINUX.ses-1.more", "", false},
		{"notifications.dispatch.agent.LINUX.*", "", false},
		{"notifications.dispatch.agent.ses-1", "", false},
		{"notifications.agent.*", "", false},
		{"notifications.agent.>", "", false},
		{"notifications.agent.LINUX.*", "", false},
		{"notifications.agent.LINUX.>", "", false},
		{"notifications.agent.ses.dotted", "", false},
		{"notifications.agent.LINUX.ses.dotted", "", false},
		{"notifications.agent.", "", false},
		{"notifications.agent.LINUX.", "", false},
		{"notifications.role.lead", "", false},
		{"notifications.role.LINUX.lead", "", false},
		{"notifications.dispatch.issue.LINUX-1.comment.created", "", false},
		{"intent:6b0c7a8e-0f4e-4d3c-9b2a-7d1e5f3a2c10", "", false},
	} {
		session, ok := store.SessionOfSubject(row.subject)
		if session != row.session || ok != row.ok {
			t.Errorf("SessionOfSubject(%q) = %q, %v; want %q, %v", row.subject, session, ok, row.session, row.ok)
		}
	}
}

// Each read of the catch-up pass costs its own range, however many persons' events were published
// before: the first page and the next look up the batch's events, the page past the last publish
// none, and the read of the unpublished events the outstanding ones, each once by its id through
// the primary keys of events and event_delivery_state (looksUpItsOwnEvents). The statements are
// those a pass sent, explained as they ran under the plan for their values and under the generic
// one, with the planner's own settings, after two batches of published events and after eight. The
// pass itself writes each event's row once and leaves its cursor at the last publish, which the
// fixture gives the lowest id.
func TestEachCatchUpReadLooksUpTheEventsOfItsOwnRangeAlone(t *testing.T) {
	t.Parallel()
	const batch, unpublished = store.RecipientsCatchUpBatchForTest, 40
	for _, history := range []int{2 * batch, 8 * batch} {
		t.Run(fmt.Sprintf("after %d published events", history), func(t *testing.T) {
			t.Parallel()
			database := catchUpDatabase(t)
			ctx := t.Context()
			published := publishedInReverse(t, database, history, "comment.created", 0, "session-a")
			backedOff := backedOffComments(t, database, unpublished, "session-a")
			if _, err := database.Pool.Exec(ctx, `analyze events, event_delivery_state, event_delivery_queue, event_delivery_publications`); err != nil {
				t.Fatalf("analyze events and delivery state: %v", err)
			}
			statements := &storetest.StatementArgsRecorder{}
			pass := passOn(t, storetest.TracedStore(t, database, statements))
			if pass.Read != int64(history) || pass.Written != int64(history+unpublished) {
				t.Fatalf("the pass read %d published events and wrote %d rows; want the %d published read and a row for each of them and of the %d unpublished",
					pass.Read, pass.Written, history, unpublished)
			}
			requireEachPublishedRow(t, database, published, "session-a")
			requireEachPublishedRow(t, database, backedOff, "session-a")
			requireCursorAt(t, database, published[history-1])
			pages := statements.Matching("from event_delivery_published")
			outstanding := statements.Matching("from event_delivery_outstanding")
			if len(pages) != history/batch+1 || len(outstanding) != 1 {
				t.Fatalf("the pass read %d pages of published events and the unpublished ones %d times; want %d pages, the last one empty, and one read",
					len(pages), len(outstanding), history/batch+1)
			}
			reads := []struct {
				name      string
				statement explaintest.Statement
				own       int
			}{
				{"the first page", explaintest.Statement(pages[0]), batch},
				{"the next page", explaintest.Statement(pages[1]), batch},
				{"the unpublished events", explaintest.Statement(outstanding[0]), unpublished},
				{"the page past the last publish", explaintest.Statement(pages[len(pages)-1]), 0},
			}
			for _, read := range reads {
				for _, mode := range explaintest.PlanCacheModes {
					subject := fmt.Sprintf("the read of %s under %s", read.name, mode)
					looksUpItsOwnEvents(t, explaintest.ExplainBuffered(t, ctx, database.Pool, read.statement, mode, "json"), subject, read.own)
				}
			}
		})
	}
}

// A batch counts the events of the types the pass is asked for alone: with one more message than a
// batch holds, published turn about with as many comments, a pass over messages reads every message
// in two pages, writes a row for each and none for a comment, published or not, and leaves its
// cursor at the last message. A page cut to the batch's size before its events' types are read
// would hold messages for half of it, and so end the pass there.
func TestACatchUpBatchCountsTheEventsOfItsTypesAlone(t *testing.T) {
	t.Parallel()
	const asked = store.RecipientsCatchUpBatchForTest + 1
	database := catchUpDatabase(t)
	comments := publishedInReverse(t, database, asked, "comment.created", 0, "session-a")
	messages := publishedInReverse(t, database, asked, "message.created", time.Second, "session-a")
	comments = append(comments, backedOffComments(t, database, 1, "session-a")...)
	overMessages := func(what string, want int64) {
		t.Helper()
		pass, err := database.CatchUpRecipients(t.Context(), "('message.created')")
		if err != nil {
			t.Fatalf("%s over messages: %v", what, err)
		}
		if pass.Read != want || pass.Written != want {
			t.Fatalf("%s over messages read %d events and wrote %d rows; want %d of each", what, pass.Read, pass.Written, want)
		}
	}
	overMessages("the first pass", asked)
	requireEachPublishedRow(t, database, messages, "session-a")
	if rows := storetest.ReadRecipientRows(t, database, comments); len(rows) != 0 {
		t.Fatalf("the pass over messages wrote rows for %d comments; want none", len(rows))
	}
	requireCursorAt(t, database, messages[asked-1])
	overMessages("the next pass", 0)
}

func looksUpItsOwnEvents(t testing.TB, plan json.RawMessage, subject string, own int) {
	t.Helper()
	keys := map[string]string{"events": "events_pkey", "event_delivery_state": "event_delivery_state_pkey"}
	read := map[string]float64{}
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Node.Loops == 0 {
			continue
		}
		read[scan.Relation] += scan.RowsRead
		key, keyed := keys[scan.Relation]
		if keyed && (scan.Node.Index != key || !explaintest.CondNamesFirstKey(scan.Node.IndexCond, "id")) {
			t.Errorf("%s: %s under `%s`, want each row looked up by its id through %s:\n%s", subject, scan, scan.Node.IndexCond, key, plan)
		}
	}
	for relation := range keys {
		if read[relation] != float64(own) {
			t.Errorf("%s reads %.0f rows of %s, want the %d of its own range:\n%s", subject, read[relation], relation, own, plan)
		}
	}
	if publications := read["event_delivery_publications"]; publications > float64(own) {
		t.Errorf("%s reads %.0f publications, want at most the %d of its own range:\n%s", subject, publications, own, plan)
	}
}

func requireCursorAt(t *testing.T, database *store.Store, want int64) {
	t.Helper()
	at, eventID := catchUpCursor(t, database)
	if eventID == nil {
		t.Fatalf("the pass left no cursor; want it at the last publish it read, event %d", want)
	}
	if *eventID != want {
		t.Fatalf("the cursor is at event %d, published at %s; want it at the last publish the pass read, event %d", *eventID, at, want)
	}
}

func publishedInReverse(t *testing.T, database *store.Store, count int, eventType string, earlier time.Duration, session string) []int64 {
	t.Helper()
	var ids []int64
	if err := database.Pool.QueryRow(t.Context(), `
		with appended as (
			insert into events (seq, type, actor, payload, notify, created_at)
			select 0, $2::text, '{"kind":"user","id":"alice"}', jsonb_build_object('id', gen_random_uuid()::text), false,
			       publish.at
			  from generate_series(1, $1::int) n
			  cross join lateral (select now() - interval '1 hour' - make_interval(secs => $3::float8) - n * interval '2 seconds' as at) publish
			 order by n
			returning id, created_at
		), delivered as (
			insert into event_delivery_state (id, published_at, published_destinations)
			select id, created_at, array[$4::text] from appended
			returning id, published_at
		)
		select array_agg(id order by published_at, id) from delivered
	`, count, eventType, earlier.Seconds(), contracts.LegacyAgentSubject(session)).Scan(&ids); err != nil {
		t.Fatalf("insert %d %s events published to %s, the first of them last: %v", count, eventType, session, err)
	}
	return ids
}

func backedOffComments(t *testing.T, database *store.Store, count int, session string) []int64 {
	t.Helper()
	var ids []int64
	if err := database.Pool.QueryRow(t.Context(), `
		with appended as (
			insert into events (seq, type, actor, payload, notify)
			select 0, 'comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', gen_random_uuid()::text), false
			  from generate_series(1, $1::int)
			returning id
		), appended_delivery as (
			insert into event_delivery_state (id, next_attempt_at, published_destinations) select id, now() + interval '1 hour', array[$2::text] from appended
		)
		select array_agg(id order by id) from appended
	`, count, contracts.LegacyAgentSubject(session)).Scan(&ids); err != nil {
		t.Fatalf("insert %d unpublished comments backed off after they reached %s: %v", count, session, err)
	}
	return ids
}
