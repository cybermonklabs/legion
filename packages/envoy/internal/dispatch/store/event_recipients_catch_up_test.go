package store_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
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
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// catchUpOptions are the store's seams of the catch-up pass that a test sets: its batch size
// (zero is the store's own), its margin (zero is catchUpMargin), and a call after each batch's
// rows and cursor move and before its commit.
type catchUpOptions struct {
	Batch      int
	Margin     time.Duration
	AfterBatch func()
}

// catchUpMargin is the margin every pass here runs with, short so that a test waits little for
// the database's clock to pass a publish by it (pastTheCatchUpMargin).
const catchUpMargin = 100 * time.Millisecond

// TestTheCatchUpPassWritesTheRowsOfWhatAnOlderBuildPublished: the catch-up pass writes a
// `published` row for each session subject of a person's event that an outbox with no rows
// published, or recorded before it published, wherever the pass's cursor and margin stood when
// the publish happened, once, and never in place of a row the write recorded; its cursor passes
// only what every pass has read; and a process's later pass, the one its tick runs, while a
// transaction start it cannot read stops the cursor, reads only above its process's last read
// until it can compute a bound again.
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
		pastTheCatchUpMargin(t, database, published)
		passOn(t, database, catchUpOptions{})
		requirePublishedRows(t, database, event.ID, "session-a", "session-b")
	})

	t.Run("an event written before a pass and published after it gets its rows from the next pass", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		event := aPersonsComment(t, database)
		passOn(t, database, catchUpOptions{})
		requireNoRows(t, database, event.ID, "after a pass before its publish")
		published := publishAsAnOlderOutbox(t, database, event.ID, contracts.LegacyAgentSubject("session-a"))
		pastTheCatchUpMargin(t, database, published)
		passOn(t, database, catchUpOptions{})
		requirePublishedRows(t, database, event.ID, "session-a")
	})

	t.Run("subjects recorded before a pass and after it get their rows from the pass that reaches the publish", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		event := aPersonsComment(t, database)
		recordSubjects(t, database, event.ID, contracts.LegacyAgentSubject("session-a"))
		passOn(t, database, catchUpOptions{})
		recordSubjects(t, database, event.ID, contracts.LegacyAgentSubject("session-a"), contracts.LegacyAgentSubject("session-b"))
		published := publishAsAnOlderOutbox(t, database, event.ID,
			contracts.LegacyAgentSubject("session-a"), contracts.LegacyAgentSubject("session-b"))
		pastTheCatchUpMargin(t, database, published)
		passOn(t, database, catchUpOptions{})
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
		pastTheCatchUpMargin(t, database, start)
		passOn(t, database, catchUpOptions{})
		requirePublishedRows(t, database, earlier.ID, "session-a")
		requireNoRows(t, database, event.ID, "while its publish is open")
		at, eventID := catchUpCursor(t, database)
		if at == nil || !at.Before(start) || *eventID != earlier.ID {
			t.Fatalf("the cursor is at %v, event %v; want it at event %d, below the open publish's start %s", at, eventID, earlier.ID, start)
		}
		if err := open.Commit(t.Context()); err != nil {
			t.Fatalf("commit the open publish: %v", err)
		}
		passOn(t, database, catchUpOptions{})
		requirePublishedRows(t, database, event.ID, "session-b")
	})

	t.Run("an unpublished event that holds a session subject gets its row", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		event := aPersonsComment(t, database)
		recordSubjects(t, database, event.ID,
			contracts.DispatchIssueSubject("TT", "T-1", event.Type), contracts.LegacyAgentSubject("session-a"))
		passOn(t, database, catchUpOptions{})
		requirePublishedRows(t, database, event.ID, "session-a")
	})

	t.Run("an event of owner and intent subjects alone is read once and the pass ends", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		event := aPersonsComment(t, database)
		published := publishAsAnOlderOutbox(t, database, event.ID,
			contracts.DispatchIssueSubject("TT", "T-1", event.Type), anIntentSubject())
		pastTheCatchUpMargin(t, database, published)
		if first := passOn(t, database, catchUpOptions{}); first.Read != 1 || first.Written != 0 {
			t.Fatalf("the first pass read %d events and wrote %d rows; want the one event read and no row", first.Read, first.Written)
		}
		requireNoRows(t, database, event.ID, "after a pass")
		if second := passOn(t, database, catchUpOptions{}); second.Read != 0 {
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
		pastTheCatchUpMargin(t, database, published)
		results := make(chan passResult, 2)
		for _, db := range []*store.Store{database, storetest.SecondProcess(t, database)} {
			go func() {
				pass, err := runPass(t.Context(), db, catchUpOptions{})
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
		first := aPersonsComment(t, database)
		publishAsAnOlderOutbox(t, database, first.ID, contracts.LegacyAgentSubject("session-a"))
		second := aPersonsComment(t, database)
		published := publishAsAnOlderOutbox(t, database, second.ID, contracts.LegacyAgentSubject("session-b"))
		pastTheCatchUpMargin(t, database, published)

		observer := storetest.SecondProcess(t, database)
		var batches int
		var commitErr error
		var afterFirst map[int64][]catchUpRow
		pass := passOn(t, database, catchUpOptions{Batch: 1, AfterBatch: func() {
			batches++
			switch batches {
			case 1:
				commitErr = open.Commit(context.Background())
			case 2:
				afterFirst = readCatchUpRows(t, observer, []int64{first.ID, second.ID})
			}
		}})
		if commitErr != nil {
			t.Fatalf("commit the open publish after the first batch: %v", commitErr)
		}
		if len(afterFirst[first.ID]) == 0 || len(afterFirst[second.ID]) != 0 {
			t.Fatalf("after the first batch event %d holds %+v and event %d holds %+v; want the first batch to have read event %d alone",
				first.ID, afterFirst[first.ID], second.ID, afterFirst[second.ID], first.ID)
		}
		if pass.Read != 2 {
			t.Fatalf("the pass read %d events; want the two committed before it", pass.Read)
		}
		requirePublishedRows(t, database, first.ID, "session-a")
		requirePublishedRows(t, database, second.ID, "session-b")
		requireNoRows(t, database, held.ID, "after the pass its publish committed in")
		if at, eventID := catchUpCursor(t, database); at != nil && !at.Before(start) {
			t.Fatalf("the cursor is at %s, event %d; want none, or one below the open publish's start %s", at, *eventID, start)
		}
		passOn(t, database, catchUpOptions{})
		requirePublishedRows(t, database, held.ID, "session-held")
	})

	t.Run("a second process's pass from no cursor reads from the cursor the first moved", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		var ids []int64
		var published time.Time
		for range 3 {
			event := aPersonsComment(t, database)
			published = publishAsAnOlderOutbox(t, database, event.ID, contracts.LegacyAgentSubject("session-a"))
			ids = append(ids, event.ID)
		}
		pastTheCatchUpMargin(t, database, published)
		held, release := make(chan struct{}), make(chan struct{})
		releaseFirst := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseFirst)
		holdFirstBatch := sync.OnceFunc(func() {
			close(held)
			<-release
		})
		firstDone, secondDone := make(chan passResult, 1), make(chan passResult, 1)
		go func() {
			pass, err := runPass(t.Context(), database, catchUpOptions{Batch: 1, AfterBatch: holdFirstBatch})
			firstDone <- passResult{pass, err}
		}()
		testwait.Receive(t, "the first pass holding its first batch open", held)
		other := storetest.SecondProcess(t, database)
		go func() {
			pass, err := runPass(t.Context(), other, catchUpOptions{})
			secondDone <- passResult{pass, err}
		}()
		testwait.Until(t, "the second pass waiting for the first's batch", func() (struct{}, bool) {
			var waiting bool
			if err := database.Pool.QueryRow(t.Context(), `
				select exists (select from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+`)
			`).Scan(&waiting); err != nil {
				t.Fatalf("read whether a backend waits on an advisory lock: %v", err)
			}
			return struct{}{}, waiting
		})
		releaseFirst()
		first := testwait.Receive(t, "the first pass", firstDone)
		second := testwait.Receive(t, "the second pass", secondDone)
		if first.err != nil || second.err != nil {
			t.Fatalf("the first pass answered %v, the second %v", first.err, second.err)
		}
		if first.pass.Read+second.pass.Read != int64(len(ids)) || second.pass.Read >= int64(len(ids)) {
			t.Fatalf("the first pass read %d events and the second %d; want the %d events read once, the second from the cursor the first's first batch moved",
				first.pass.Read, second.pass.Read, len(ids))
		}
		for _, id := range ids {
			requirePublishedRows(t, database, id, "session-a")
		}
	})

	t.Run("a marked event an older outbox published keeps its rows and gains one for a session they do not name", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		event := aPersonsComment(t, database)
		recorded := []catchUpRow{
			{kind: "session", addressee: "session-route", reason: "route", place: 1, personWords: true, atCommit: true},
			{kind: "session", addressee: "session-claimant", reason: "claimant", place: 2, personWords: true, atCommit: true},
		}
		markWithRows(t, database, event.ID, recorded)
		published := publishAsAnOlderOutbox(t, database, event.ID,
			contracts.DispatchIssueSubject("TT", "T-1", event.Type),
			contracts.LegacyAgentSubject("session-route"), contracts.LegacyAgentSubject("session-other"))
		pastTheCatchUpMargin(t, database, published)
		passOn(t, database, catchUpOptions{})
		var got []catchUpRow
		for _, row := range readCatchUpRows(t, database, []int64{event.ID})[event.ID] {
			if row.reason == "published" {
				row.place = 0
			}
			got = append(got, row)
		}
		want := append(slices.Clone(recorded),
			catchUpRow{kind: "session", addressee: "session-other", reason: "published", personWords: true})
		slices.SortFunc(got, func(a, b catchUpRow) int { return strings.Compare(a.addressee, b.addressee) })
		slices.SortFunc(want, func(a, b catchUpRow) int { return strings.Compare(a.addressee, b.addressee) })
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
		pastTheCatchUpMargin(t, database, published)
		if first := passOn(t, database, catchUpOptions{}); first.Read != 2 {
			t.Fatalf("the first boot's pass read %d events; want both", first.Read)
		}
		if at, _ := catchUpCursor(t, database); at == nil {
			t.Fatal("the first boot's pass left no cursor")
		}
		if later := passOn(t, storetest.SecondProcess(t, database), catchUpOptions{}); later.Read != 0 {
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
		asReader := catchUpStoreAs(t, database, reader, readerPassword)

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
		pastTheCatchUpMargin(t, database, beforeAt)
		boot := passOn(t, asReader, catchUpOptions{})
		if !boot.Hidden || !boot.Bound.IsZero() {
			t.Fatalf("the boot's pass reports the bound %s, a hidden start: %t; want no bound for the hidden start", boot.Bound, boot.Hidden)
		}
		requirePublishedRows(t, database, before.ID, "session-before")
		if at, _ := catchUpCursor(t, database); at != nil {
			t.Fatalf("the boot's pass left a cursor at %s; want none while it computes no bound", at)
		}

		if quiet := passOn(t, asReader, catchUpOptions{}); !quiet.Hidden || quiet.Read != 0 {
			t.Fatalf("the first later pass read %d events, a hidden start: %t; want none read above the boot's read, under the hidden start", quiet.Read, quiet.Hidden)
		}

		seen := aPersonsComment(t, database)
		publishing, publishStart := beginOpenTransaction(t, asOlder)
		publishIn(t, publishing, seen.ID, contracts.LegacyAgentSubject("session-seen"))
		if across := passOn(t, asReader, catchUpOptions{}); !across.Hidden {
			t.Fatal("the pass across the older process's open publish computed a bound; want the hidden start to stop it")
		}
		requireNoRows(t, database, seen.ID, "while its publish is open")
		if err := publishing.Commit(ctx); err != nil {
			t.Fatalf("commit the older process's publish: %v", err)
		}
		pastTheCatchUpMargin(t, database, publishStart)
		if after := passOn(t, asReader, catchUpOptions{}); after.Read != 1 {
			t.Fatalf("the pass after the older process's publish committed read %d events; want that one, above the read end its open start held back", after.Read)
		}
		requirePublishedRows(t, database, seen.ID, "session-seen")

		late := aPersonsComment(t, database)
		lateTx, lateStart := beginOpenTransaction(t, asWriter)
		publishIn(t, lateTx, late.ID, contracts.LegacyAgentSubject("session-late"))
		pastTheCatchUpMargin(t, database, lateStart)
		if met := passOn(t, asReader, catchUpOptions{}); !met.Hidden {
			t.Fatal("the pass over the hidden publish computed a bound; want the hidden starts to stop it")
		}
		if err := lateTx.Commit(ctx); err != nil {
			t.Fatalf("commit the hidden publish: %v", err)
		}
		if missed := passOn(t, asReader, catchUpOptions{}); !missed.Hidden || missed.Read != 0 {
			t.Fatalf("the pass after a hidden publish below the last read's end read %d events, a hidden start: %t; want none, under the hidden start",
				missed.Read, missed.Hidden)
		}
		requireNoRows(t, database, late.ID, "while a hidden start holds the bound back")

		if err := hidden.Rollback(ctx); err != nil {
			t.Fatalf("end the hidden transaction: %v", err)
		}
		bounded := passOn(t, asReader, catchUpOptions{})
		if bounded.Hidden || bounded.Bound.IsZero() || bounded.Read != 3 {
			t.Fatalf("the first pass past the hidden start read %d events, the bound %s, a hidden start: %t; want every one of the 3 published events read under a bound",
				bounded.Read, bounded.Bound, bounded.Hidden)
		}
		requirePublishedRows(t, database, late.ID, "session-late")
		if at, _ := catchUpCursor(t, database); at == nil {
			t.Fatal("the first pass that computed a bound left no cursor")
		}
		if resting := passOn(t, asReader, catchUpOptions{}); resting.Read != 0 {
			t.Fatalf("the pass after the cursor was set read %d events; want none below it", resting.Read)
		}
	})

	t.Run("with passes after the boot's, an older process's publishes get their rows", func(t *testing.T) {
		t.Parallel()
		database := catchUpDatabase(t)
		ctx := t.Context()
		open, _ := beginOpenTransaction(t, database)
		passOn(t, database, catchUpOptions{})

		acrossTheMove := aPersonsComment(t, database)
		publishAsAnOlderOutbox(t, database, acrossTheMove.ID, contracts.LegacyAgentSubject("session-a"))
		passUntil(t, database, "the rows of a publish after a transaction open across the move", func() bool {
			return len(readCatchUpRows(t, database, []int64{acrossTheMove.ID})[acrossTheMove.ID]) > 0
		})
		requirePublishedRows(t, database, acrossTheMove.ID, "session-a")
		if err := open.Rollback(ctx); err != nil {
			t.Fatalf("end the transaction open across the move: %v", err)
		}

		passOn(t, database, catchUpOptions{})
		goneLive := aPersonsComment(t, database)
		publishAsAnOlderOutbox(t, database, goneLive.ID, contracts.LegacyAgentSubject("session-b"))
		passUntil(t, database, "the rows of a publish of a process that went live after the move", func() bool {
			return len(readCatchUpRows(t, database, []int64{goneLive.ID})[goneLive.ID]) > 0
		})
		requirePublishedRows(t, database, goneLive.ID, "session-b")

		instance := uuid.NewString()
		if _, err := database.Pool.Exec(ctx, `
			insert into server_processes (instance, signing_keys, heartbeat_at) values ($1, '{fingerprint}', now() - interval '1 hour')
		`, instance); err != nil {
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
			return len(readCatchUpRows(t, database, []int64{unlisted.ID})[unlisted.ID]) > 0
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
		pastTheCatchUpMargin(t, database, published)
		if first := passOn(t, database, catchUpOptions{}); first.Read != 2 {
			t.Fatalf("the first pass read %d events; want both", first.Read)
		}
		if at, _ := catchUpCursor(t, database); at == nil {
			t.Fatal("the first pass left no cursor")
		}
		if quiet := passOn(t, database, catchUpOptions{}); quiet.Read != 0 {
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
			update events set published_at = now(), published_destinations = array[null]::text[] where id = $1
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
		pastTheCatchUpMargin(t, database, published)
		passOn(t, database, catchUpOptions{})
		requirePublishedRows(t, database, good.ID, "session-a")
		requireNoRows(t, database, nullSubject.ID, "for a null subject")
		requireNoRows(t, database, endless.ID, "for an event with no finite time")
		requirePublishedRows(t, database, last.ID, "session-c")
		if _, eventID := catchUpCursor(t, database); eventID == nil || *eventID != last.ID {
			t.Fatalf("the cursor is at event %v; want it past both, at event %d", eventID, last.ID)
		}
	})
}

type passResult struct {
	pass store.CatchUp
	err  error
}

// passOn runs one pass on db with opts and fails the test on its error.
func passOn(t *testing.T, db *store.Store, opts catchUpOptions) store.CatchUp {
	t.Helper()
	pass, err := runPass(t.Context(), db, opts)
	if err != nil {
		t.Fatalf("a catch-up pass: %v", err)
	}
	return pass
}

// runPass is passOn for a goroutine of its own, which answers the error.
func runPass(ctx context.Context, db *store.Store, opts catchUpOptions) (store.CatchUp, error) {
	db.RecipientsCatchUpBatch, db.RecipientsCatchUpMargin = opts.Batch, cmp.Or(opts.Margin, catchUpMargin)
	db.RecipientsCatchUpAfterBatch = opts.AfterBatch
	return db.CatchUpRecipients(ctx, model.PersonWordsEventTypesSQL)
}

// passUntil runs pass after pass on db until holds is true after one. Its one bound is the shared
// wait's.
func passUntil(t *testing.T, db *store.Store, what string, holds func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (struct{}, bool) {
		passOn(t, db, catchUpOptions{})
		return struct{}{}, holds()
	})
}

// catchUpDatabase is a database of the test's own holding the issue T-1, which every event of the
// catch-up's tests is on.
func catchUpDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := store.OpenLatestMigratedTestStore(t)
	seedProjectAndIssues(t, t.Context(), database, "TT", "T-1")
	return database
}

// aPersonsComment writes a person's comment.created on T-1 as a build before the static
// recipients writes it: the event's row alone, at the issue's next seq, with no mark and no row.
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

// anIntentSubject is a destination of the form an outbox gives an intent's copy (outbox's
// intentSubject), which names no session.
func anIntentSubject() string {
	return "intent:" + uuid.NewString()
}

// publishAsAnOlderOutbox publishes eventID to subjects as an outbox with no rows records it, in a
// statement of its own, and answers its published_at.
func publishAsAnOlderOutbox(t *testing.T, database *store.Store, eventID int64, subjects ...string) time.Time {
	t.Helper()
	var published time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		update events set published_at = now(), published_destinations = $2 where id = $1 returning published_at
	`, eventID, subjects).Scan(&published); err != nil {
		t.Fatalf("publish event %d to %v: %v", eventID, subjects, err)
	}
	return published
}

// publishIn publishes eventID to subjects in tx, as an older outbox's record does, at tx's start.
func publishIn(t *testing.T, tx pgx.Tx, eventID int64, subjects ...string) {
	t.Helper()
	if _, err := tx.Exec(t.Context(), `
		update events set published_at = now(), published_destinations = $2 where id = $1
	`, eventID, subjects); err != nil {
		t.Fatalf("publish event %d to %v in an open transaction: %v", eventID, subjects, err)
	}
}

// recordSubjects records subjects as the ones eventID reached, the event still unpublished, as
// an older outbox records the destinations of an event it backs off.
func recordSubjects(t *testing.T, database *store.Store, eventID int64, subjects ...string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		update events set published_destinations = $2 where id = $1
	`, eventID, subjects); err != nil {
		t.Fatalf("record the subjects %v of event %d: %v", subjects, eventID, err)
	}
}

// beginOpenTransaction begins a transaction on database and answers it with its start, which is
// the published_at of whatever it publishes; the test's end rolls it back where it is still open.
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

// pastTheCatchUpMargin waits until the database's clock is past at by 1.1 × catchUpMargin, so a
// pass that starts then reads what was published at at, its margin before its start. Its one
// bound is the shared wait's.
func pastTheCatchUpMargin(t *testing.T, database *store.Store, at time.Time) {
	t.Helper()
	past := at.Add(catchUpMargin * 11 / 10)
	testwait.Until(t, fmt.Sprintf("the database's clock to pass %s", past.Format(time.RFC3339Nano)), func() (time.Time, bool) {
		var now time.Time
		if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&now); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		return now, now.After(past)
	})
}

// catchUpCursor is the catch-up's cursor, nil and nil where no pass has set one.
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

// catchUpRow is one event_recipients row, as a test of the catch-up reads and writes it.
type catchUpRow struct {
	kind, addressee, reason string
	place                   int64
	personWords, atCommit   bool
}

// readCatchUpRows reads the event_recipients rows of ids, each event's in place order.
func readCatchUpRows(t *testing.T, database *store.Store, ids []int64) map[int64][]catchUpRow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select event_id, addressee_kind, addressee, reason, place, person_words, at_commit
		from event_recipients where event_id = any($1::bigint[])
		order by event_id, place
	`, ids)
	if err != nil {
		t.Fatalf("read the event_recipients rows of %d events: %v", len(ids), err)
	}
	defer rows.Close()
	recorded := map[int64][]catchUpRow{}
	for rows.Next() {
		var eventID int64
		var row catchUpRow
		if err := rows.Scan(&eventID, &row.kind, &row.addressee, &row.reason, &row.place, &row.personWords, &row.atCommit); err != nil {
			t.Fatalf("read an event_recipients row: %v", err)
		}
		recorded[eventID] = append(recorded[eventID], row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the event_recipients rows of %d events: %v", len(ids), err)
	}
	return recorded
}

// markWithRows writes eventID's mark and rows as a write records them at its commit: each row
// written at the commit, with its event's time and whether its event is a person's words
// (model.PersonWordsEventTypesSQL).
func markWithRows(t *testing.T, database *store.Store, eventID int64, rows []catchUpRow) {
	t.Helper()
	batch := &pgx.Batch{}
	batch.Queue(`insert into event_recipients_written (event_id) values ($1)`, eventID)
	for _, row := range rows {
		batch.Queue(`
			insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
			select id, $2, $3, $4, $5, actor->>'kind' = 'user' and type in `+model.PersonWordsEventTypesSQL+`, true, created_at
			from events where id = $1
		`, eventID, row.kind, row.addressee, row.reason, row.place)
	}
	if err := database.Pool.SendBatch(t.Context(), batch).Close(); err != nil {
		t.Fatalf("write the mark and the rows of event %d: %v", eventID, err)
	}
}

// requirePublishedRows fails unless eventID's rows are one published row for each of sessions, in
// that place order, each of a person's words and none written at the commit.
func requirePublishedRows(t *testing.T, database *store.Store, eventID int64, sessions ...string) {
	t.Helper()
	var got []string
	for _, row := range readCatchUpRows(t, database, []int64{eventID})[eventID] {
		if row.kind != "session" || row.reason != "published" || row.atCommit || !row.personWords {
			t.Fatalf("event %d holds the row %+v; want a session's published row of a person's words, not written at the commit", eventID, row)
		}
		got = append(got, row.addressee)
	}
	if !slices.Equal(got, sessions) {
		t.Fatalf("event %d's rows name %v; want %v", eventID, got, sessions)
	}
}

func requireNoRows(t *testing.T, database *store.Store, eventID int64, when string) {
	t.Helper()
	if rows := readCatchUpRows(t, database, []int64{eventID})[eventID]; len(rows) != 0 {
		t.Fatalf("%s event %d holds the rows %+v; want none", when, eventID, rows)
	}
}

// createCatchUpLoginRole creates a login role named for kind with a password of its own, as
// textversions' reach tests create theirs, and drops it once the test ends, its privileges on this
// database's tables revoked first. A database that refuses to create it fails the test, naming
// what the test needs.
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

// catchUpStoreAs is a store on database's own database that connects as role, closed once the
// test ends, before role is dropped.
func catchUpStoreAs(t *testing.T, database *store.Store, role, password string) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.User, config.ConnConfig.Password = role, password
		config.MinConns, config.MinIdleConns = 0, 0
	})
}
