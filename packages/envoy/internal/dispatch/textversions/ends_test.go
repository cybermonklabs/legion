package textversions

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const insertVersionSQL = `
	insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
	select r.kind, r.id, 'ACME-1', 'ACME', r.seq, r.seq, timestamptz '2026-11-01 10:00:00+00' + r.minute * interval '1 minute',
	       'version ' || r.seq, 'event', to_tsvector('english', 'version ' || r.seq)
	  from unnest($1::text[], $2::text[], $3::integer[], $4::integer[]) as r (kind, id, seq, minute)`

func insertVersion(ctx context.Context, q textversionstest.Execer, kind, id string, seq, minute int) error {
	_, err := q.Exec(ctx, insertVersionSQL, []string{kind}, []string{id}, []int{seq}, []int{minute})
	return err
}

type storedVersions struct {
	kinds, ids    []string
	seqs, minutes []int
}

func (v *storedVersions) add(kind, id string, seq, minute int) {
	v.kinds, v.ids = append(v.kinds, kind), append(v.ids, id)
	v.seqs, v.minutes = append(v.seqs, seq), append(v.minutes, minute)
}

func (v *storedVersions) store(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`alter table search_text_versions disable trigger search_text_versions_inserted`,
		insertVersionSQL,
		`alter table search_text_versions enable trigger search_text_versions_inserted`,
	} {
		var args []any
		if statement == insertVersionSQL {
			args = []any{v.kinds, v.ids, v.seqs, v.minutes}
		}
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("store the versions as the release before did (%s): %v", statement, err)
		}
	}
}

func storeWithoutEnds(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	var held storedVersions
	for item := range 60 {
		for seq := range 1 + item%7 {
			held.add([]string{"ask", "comment", "issue", "message"}[item%4], string(rune('a'+item/26))+string(rune('a'+item%26)), seq+1, (item*31+seq*47)%240)
		}
	}
	held.store(t, database)
	leaveEndsUnwritten(t, database)
	if textversionstest.WrongEnds(t, database) == 0 {
		t.Fatal("every version has its end already, so the pass has nothing to write")
	}
	return database
}

func leaveEndsUnwritten(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `insert into search_text_versions_fill (id, event_id, reach, rules, ends_written) values (1, 0, '2026-11-02', 2, false)`); err != nil {
		t.Fatalf("store the fill's row as the migration leaves it: %v", err)
	}
}

func wrongEndsOf(t *testing.T, database *store.Store, id string) (count int) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_text_versions v where v.id = $1
		and v.ended_at <> coalesce((select min(l.started_at) from search_text_versions l
		                             where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq), 'infinity')`, id).
		Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func rowsReadAndWritten(t *testing.T, tx pgx.Tx, table string, insert func()) (read, written int) {
	t.Helper()
	counts := func() (read, written int) {
		t.Helper()
		if err := tx.QueryRow(t.Context(), `select coalesce(sum(coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0)), 0), coalesce(sum(n_tup_upd), 0)
			from pg_stat_xact_user_tables where relid = $1::regclass`, table).Scan(&read, &written); err != nil {
			t.Fatal(err)
		}
		return read, written
	}
	readBefore, writtenBefore := counts()
	insert()
	read, written = counts()
	return read - readBefore, written - writtenBefore
}

func requireBothFormsAlike(t *testing.T, database *store.Store, wantMissing bool) {
	t.Helper()
	for minute := -1; minute <= 241; minute += 11 {
		at := time.Date(2026, 11, 1, 10, minute, 0, 0, time.UTC)
		versions, err := database.TextVersionsAt(t.Context(), at, store.RoleStatementTimeout)
		if err != nil {
			t.Fatal(err)
		}
		if versions.EndsMissing != wantMissing {
			t.Fatalf("at %s the relation has EndsMissing %t, want %t", at, versions.EndsMissing, wantMissing)
		}
		read := func(v store.TextVersions) string {
			var held string
			if err := database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(v.kind || v.id || v.event_seq, ' ' order by v.kind, v.id, v.event_seq), '')
				from `+v.SQL()+` v`).Scan(&held); err != nil {
				t.Fatal(err)
			}
			return held
		}
		if got, want := read(versions), read(store.TextVersions{Cut: at, EndsMissing: true}); got != want {
			t.Errorf("at %s the relation gives %s, and the look for a later version %s", at, got, want)
		}
	}
}

func TestTheFillWritesTheEndsOfTheVersionsStoredBefore(t *testing.T) {
	t.Parallel()
	for _, bound := range []struct {
		name     string
		versions int
		bytes    int64
		inItem   bool
	}{
		{"by its versions, fewer than an item can have", 5, endsBytes, true},
		{"by the bytes of the words that it writes", endsVersions, 500, true},
		{"by both, to one version", 1, 1, true},
		{"by neither", endsVersions, endsBytes, false},
	} {
		t.Run(bound.name, func(t *testing.T) {
			t.Parallel()
			database := storeWithoutEnds(t)
			fill := testFiller(database, nil, io.Discard)
			fill.maxEndsVersions, fill.maxEndsBytes = bound.versions, bound.bytes
			var stored int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_text_versions`).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			pass := func() (batches, versions, inItem int, rows int64) {
				t.Helper()
				for before, done := pastEveryVersion, false; !done; batches++ {
					result, err := fill.endsBatch(t.Context(), before, 1)
					if err != nil || result.reset || !result.done && result.versions == 0 {
						t.Fatalf("a batch before %v did %+v, %v", before, result, err)
					}
					if batches%16 == 0 || result.done {
						requireBothFormsAlike(t, database, !result.done)
					}
					var left bool
					if err := database.Pool.QueryRow(t.Context(), `select exists (select from search_text_versions where kind = $1 and id = $2 and event_seq < $3)`,
						result.last.Kind, result.last.ID, result.last.EventSeq).Scan(&left); err != nil {
						t.Fatal(err)
					}
					if left {
						inItem++
					}
					versions, rows = versions+result.versions, rows+result.rows
					before, done = result.last, result.done
				}
				return batches, versions, inItem, rows
			}

			batches, versions, inItem, rows := pass()
			if versions != stored || rows == 0 || (inItem > 0) != bound.inItem {
				t.Errorf("the pass read %d of %d versions and wrote %d ends in %d batches, %d of which ended inside an item; want every version read, and a batch that ends inside an item: %t",
					versions, stored, rows, batches, inItem, bound.inItem)
			}
			if wrong := textversionstest.WrongEnds(t, database); wrong != 0 {
				t.Errorf("%d versions have a wrong end once the pass is over", wrong)
			}
			if again, err := fill.endsBatch(t.Context(), pastEveryVersion, 1); err != nil || !again.done || again.versions != 0 {
				t.Errorf("a pass over a table with its ends did %+v, %v; want it done with no version read", again, err)
			}
			if _, err := database.Pool.Exec(t.Context(), `update search_text_versions_fill set ends_written = false`); err != nil {
				t.Fatal(err)
			}
			if _, versions, _, rows := pass(); versions != stored || rows != 0 {
				t.Errorf("a pass that starts again read %d of %d versions and wrote %d ends; want every version read and none written", versions, stored, rows)
			}
		})
	}
}

func TestAVersionInsertedBesideTheFirstWriteLeavesEachEndRight(t *testing.T) {
	t.Parallel()
	const written, half, unreached = "written", "written to its middle", "not reached"
	const stored = 8
	inserts := []struct {
		name        string
		seq, minute int
		again       bool
		writes      map[string]int
	}{
		{"a new newest version", 90, 200, false, map[string]int{written: 1, half: 1, unreached: 1}},
		{"a new newest version that starts before all others", 90, 1, false, map[string]int{written: stored, half: stored / 2, unreached: 1}},
		{"a version between two written ones", 65, 55, false, map[string]int{written: 0, half: 0, unreached: 0}},
		{"a version between two written ones that starts before all others", 65, 1, false, map[string]int{written: 6, half: 2, unreached: 0}},
		{"a version right below the last written one", 45, 1, false, map[string]int{written: 4, half: 0, unreached: 0}},
		{"a version in the unwritten part", 25, 1, false, map[string]int{written: 2, half: 0, unreached: 0}},
		{"a version that is stored already, with another start", 80, 1, true, map[string]int{written: 0, half: 0, unreached: 0}},
	}
	database := storetest.Open(t)
	var held storedVersions
	states := []string{unreached, half, written}
	id := func(state string, insert int) string { return fmt.Sprintf("%d %s, %d", len(state), state, insert) }
	for _, state := range states {
		for insert := range inserts {
			for seq := 1; seq <= stored; seq++ {
				held.add("issue", id(state, insert), seq*10, 10+(seq*7+insert)%40)
			}
		}
	}
	held.store(t, database)
	leaveEndsUnwritten(t, database)
	fill := testFiller(database, nil, io.Discard)
	fill.maxEndsVersions = stored / 2

	insert := func(state string, index int) {
		t.Helper()
		version, item := inserts[index], id(state, index)
		before := wrongEndsOf(t, database, item)
		tx, _ := textversionstest.BeginTransaction(t, database)
		if _, err := fill.lockCursor(t.Context(), tx); err != nil {
			t.Fatal(err)
		}
		statement := insertVersionSQL
		if version.again {
			statement += insertAgainSQL
		}
		_, ends := rowsReadAndWritten(t, tx, "search_text_versions", func() {
			tag, err := tx.Exec(t.Context(), statement, []string{"issue"}, []string{item}, []int{version.seq}, []int{version.minute})
			if err != nil || (tag.RowsAffected() == 0) != version.again {
				t.Fatalf("%s, item %s: the insert wrote %d rows, %v", version.name, state, tag.RowsAffected(), err)
			}
		})
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if ends > version.writes[state] {
			t.Errorf("%s, item %s: the insert wrote %d ends of stored versions, want at most %d", version.name, state, ends, version.writes[state])
		}
		if wrong := wrongEndsOf(t, database, item); state == written && wrong != 0 || state == unreached && before == 0 {
			t.Errorf("%s, item %s: %d wrong ends before the insert and %d after it", version.name, state, before, wrong)
		}
	}
	reached := map[string]int{}
	for before, done := pastEveryVersion, false; !done; {
		result, err := fill.endsBatch(t.Context(), before, 1)
		if err != nil || result.reset {
			t.Fatalf("a batch before %v did %+v, %v", before, result, err)
		}
		if before == pastEveryVersion {
			for index := range inserts {
				insert(unreached, index)
			}
		}
		for index := range inserts {
			for _, state := range []string{half, written} {
				if result.last.ID != id(state, index) {
					continue
				}
				reached[result.last.ID]++
				if state == half && result.last.EventSeq == 50 || state == written && result.last.EventSeq == 10 {
					insert(state, index)
				}
			}
		}
		before, done = result.last, result.done
	}
	for index, version := range inserts {
		for _, state := range states {
			if wrong := wrongEndsOf(t, database, id(state, index)); wrong != 0 {
				t.Errorf("%s, item %s: %d versions have a wrong end once the first write is over", version.name, state, wrong)
			}
		}
		if reached[id(half, index)] < 2 || reached[id(written, index)] < 2 {
			t.Errorf("%s: the batches ended %d times in the half-written item and %d times in the written one, want two each", version.name, reached[id(half, index)], reached[id(written, index)])
		}
	}
}

func TestAnInsertReadsAsManyVersionsOfALargeItemAsOfASmallOne(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var held storedVersions
	for _, size := range []int{400, 1400} {
		for seq := range size {
			held.add("issue", fmt.Sprint("of ", size), seq+1, seq)
			held.add("issue", fmt.Sprint("without ends, of ", size), seq+1, seq)
		}
	}
	held.store(t, database)
	if _, err := database.Pool.Exec(t.Context(), `update search_text_versions set ended_at = started_at + interval '1 minute' where id like 'of %' and event_seq < substring(id from '[0-9]+')::integer`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"of ", "without ends, of "} {
		var reads []int
		for _, size := range []int{400, 1400} {
			tx, _ := textversionstest.BeginTransaction(t, database)
			read, written := rowsReadAndWritten(t, tx, "search_text_versions", func() {
				if err := insertVersion(t.Context(), tx, "issue", fmt.Sprint(name, size), size+1, size); err != nil {
					t.Fatal(err)
				}
			})
			if err := tx.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if written != 1 {
				t.Errorf("an insert into the item %s%d wrote %d ends, want one", name, size, written)
			}
			reads = append(reads, read)
		}
		if reads[0] == 0 || reads[1] != reads[0] {
			t.Errorf("an insert into an item %s400 versions read %d rows, and into one of 1400 it read %d; want the same number", name, reads[0], reads[1])
		}
	}
}

func TestTheWriteOfAnEndPassesNoPlannerSettingOn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const comments = 2000
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('PLAN', 'Plans', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('PLAN-1', 'PLAN', 1, 'Plans', '{"kind":"user","id":"alice"}', 'a')`,
		`alter table comments disable trigger user`,
		`insert into comments (issue_key, author, body) select 'PLAN-1', '{"kind":"user","id":"alice"}', 'text ' || n from generate_series(1, ` + strconv.Itoa(comments) + `) n`,
		`alter table comments enable trigger user`,
		`analyze comments`,
		`create table public.settings_seen (name text)`,
		`create function settings_beside() returns trigger language plpgsql as $$ begin
			insert into public.settings_seen select s.name from pg_settings s where s.name like 'enable\_%' and s.setting <> s.reset_val; return null; end $$`,
		`create trigger settings_beside after update on search_text_versions for each row execute function settings_beside()`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%.80s: %v", statement, err)
		}
	}
	tx, _ := textversionstest.BeginTransaction(t, database)
	defer func() { _ = tx.Rollback(context.Background()) }()
	var comment string
	if err := tx.QueryRow(t.Context(), `select id::text from comments order by id desc limit 1`).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	if err := insertVersion(t.Context(), tx, "comment", comment, 1, 1); err != nil {
		t.Fatal(err)
	}
	read, _ := rowsReadAndWritten(t, tx, "comments", func() {
		if _, written := rowsReadAndWritten(t, tx, "search_text_versions", func() {
			if err := insertVersion(t.Context(), tx, "comment", comment, 2, 2); err != nil {
				t.Fatal(err)
			}
		}); written != 1 {
			t.Errorf("the insert of a second version wrote %d ends, want one", written)
		}
	})
	const most = 10
	if read == 0 || read > most {
		t.Errorf("the insert of a comment's second version read %d of the %d comments, want at least one and at most %d", read, comments, most)
	}
	var unfilled bool
	var settings []string
	if err := tx.QueryRow(t.Context(), `select (select bool_or(subject_project is null) from search_text_versions where id = $1), (select array_agg(name) from settings_seen)`, comment).
		Scan(&unfilled, &settings); err != nil {
		t.Fatal(err)
	}
	if !unfilled {
		t.Error("each version of the comment has its project, so row security looks for none")
	}
	if len(settings) != 0 {
		t.Errorf("what the write of an end starts runs under %v, want none", settings)
	}
}

func TestAnInsertOfSeveralVersionsWritesEachRowOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var several []version
	for seq := range int32(6) {
		several = append(several, version{Kind: "comment", ID: "several", ProjectKey: "ACME", EventID: int64(seq + 1), EventSeq: seq + 1,
			StartedAt: time.Date(2026, 11, 1, 10, int(seq), 0, 0, time.UTC), Body: fmt.Sprint("version ", seq), BodyFrom: "event"})
	}
	tx, _ := textversionstest.BeginTransaction(t, database)
	_, written := rowsReadAndWritten(t, tx, "search_text_versions", func() {
		if err := insertVersions(t.Context(), tx, versionReadsOf(versions.HeadForm), several, false); err != nil {
			t.Fatal(err)
		}
	})
	if written != 0 {
		t.Errorf("the insert of %d versions wrote %d of its rows again, want none", len(several), written)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if wrong := textversionstest.WrongEnds(t, database); wrong != 0 {
		t.Errorf("%d of the inserted versions have a wrong end", wrong)
	}
}

func TestABatchThatRunsOutOfItsTimeGoesOnWithFewerVersions(t *testing.T) {
	t.Parallel()
	database := storeWithoutEnds(t)
	const mostAtOnce = 20
	if _, err := database.Pool.Exec(t.Context(), fmt.Sprintf(`
		create function public.too_slow_for_many() returns trigger language plpgsql as $$
		begin
		  if (select count(*) from written) > %d then
		    raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
		  end if;
		  return null;
		end $$;
		create trigger too_slow_for_many after update on public.search_text_versions
		  referencing new table as written for each statement execute function public.too_slow_for_many()`, mostAtOnce)); err != nil {
		t.Fatal(err)
	}
	fill := startFill(t, database, nil, true)
	fill.AwaitLine(t, halvedEndsMessage)
	fill.AwaitLine(t, wroteEndsMessage)
	if wrong := textversionstest.WrongEnds(t, database); wrong != 0 {
		t.Errorf("%d versions have a wrong end once the fill has logged that it wrote them", wrong)
	}
}

func TestAWakeAtTheEndOfARestOfTheEndsStartsAFillPass(t *testing.T) {
	t.Parallel()
	const rest = 100 * time.Millisecond
	database := storeWithoutEnds(t)
	textversionstest.SeedIssue(t, database)
	fake := clocktest.New(fakeStart)
	var rested atomic.Int64
	waits, goOn := make(chan struct{}), make(chan struct{})
	fill := startFillWith(t, database, nil, true, func(config *Config) {
		config.Clock = clocktest.WithNow(fake, func() time.Time { return fake.Now().Add(time.Duration(rested.Load())) })
		config.endsVersions = 5
		config.EndsRest = func(time.Duration, int64) time.Duration { return rest }
		config.Pause = func(context.Context) error { return nil }
		setBeforeWait(t, config, func(time.Duration) {
			select {
			case waits <- struct{}{}:
			case <-t.Context().Done():
				return
			}
			select {
			case <-goOn:
			case <-t.Context().Done():
			}
		})
	})
	testwait.Receive(t, "the rest after the first batch of ends", waits)
	comment := commitComment(t, database, events.NewBroker(), textversionstest.Project+"-1")
	rested.Store(int64(rest))
	fill.Wake()
	goOn <- struct{}{}
	testwait.Receive(t, "the rest after the next batch of ends", waits)
	var written bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from search_text_versions where event_id = $1 and length(id) = 36)`, comment.id).Scan(&written); err != nil {
		t.Fatal(err)
	}
	if !written {
		t.Error("the fill wrote another batch of ends before the version of a comment whose only wake came as a rest ended")
	}
	if left := textversionstest.WrongEnds(t, database); left == 0 {
		t.Fatal("every end is written at the second rest, so nothing shows which the fill wrote first")
	}
}

func TestTheFillOfTheEndsRestsForItsLogAndGivesWayToEvents(t *testing.T) {
	t.Parallel()
	const rest = 100 * time.Millisecond
	database := storeWithoutEnds(t)
	textversionstest.SeedIssue(t, database)
	fake := clocktest.New(fakeStart)
	rests := make(chan struct{}, 1)
	fill := startFillWith(t, database, nil, true, func(config *Config) {
		config.Clock, config.endsVersions = fake, 5
		config.EndsRest = func(_ time.Duration, walBytes int64) time.Duration {
			if walBytes == 0 {
				return 0
			}
			return rest
		}
		config.Pause = func(context.Context) error { return nil }
		setBeforeWait(t, config, func(time.Duration) {
			select {
			case rests <- struct{}{}:
			default:
			}
		})
	})
	stored := textversionstest.WrongEnds(t, database)
	<-rests
	left := textversionstest.WrongEnds(t, database)
	if left == 0 || left > stored {
		t.Fatalf("%d of %d ends are unwritten at the first rest, want some written and some not", left, stored)
	}
	comment := commitComment(t, database, events.NewBroker(), textversionstest.Project+"-1")
	testwait.Eventually(t, "the fill to write the version of a comment that came during the rest", func() bool {
		fill.Wake()
		var written bool
		err := database.Pool.QueryRow(t.Context(), `select exists (select from search_text_versions where event_id = $1 and length(id) = 36)`, comment.id).Scan(&written)
		return err == nil && written
	})
	if got := textversionstest.WrongEnds(t, database); got != left {
		t.Errorf("%d ends are unwritten after the event and %d before it, want no batch before the rest is over", got, left)
	}
	testwait.Eventually(t, "the fill to write every end once its rests are over", func() bool {
		fake.Advance(rest)
		return fill.Logged(t, wroteEndsMessage)
	})
	if wrong := textversionstest.WrongEnds(t, database); wrong != 0 {
		t.Errorf("%d versions have a wrong end once the fill has logged that it wrote them", wrong)
	}
}

func noteLockWaits(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create table public.lock_waits (allowed interval, deadlock_looked_for interval);
		create function public.note_lock_wait() returns trigger language plpgsql as $$
		begin
		  insert into public.lock_waits values (current_setting('lock_timeout')::interval, current_setting('deadlock_timeout')::interval);
		  return null;
		end $$;
		create trigger note_lock_wait after update of ended_at on public.search_text_versions
		  for each statement execute function public.note_lock_wait()`); err != nil {
		t.Fatal(err)
	}
}

func requireShortLockWaits(t *testing.T, database *store.Store) {
	t.Helper()
	var batches, tooLong int
	if err := database.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where allowed = '0' or allowed > deadlock_looked_for / 2) from public.lock_waits`).
		Scan(&batches, &tooLong); err != nil {
		t.Fatal(err)
	}
	if batches == 0 || tooLong != 0 {
		t.Errorf("%d of %d batches wait for a row until the server looks for a deadlock or longer", tooLong, batches)
	}
}

func TestTheFillOfTheEndsGivesWayToAWriterBeforeTheServerLooksForADeadlock(t *testing.T) {
	t.Parallel()
	database := storeWithoutEnds(t)
	noteLockWaits(t, database)
	writer, _ := textversionstest.BeginTransaction(t, database)
	if _, err := writer.Exec(t.Context(), `select from search_text_versions where ended_at = 'infinity' and event_seq = 1 for update`); err != nil {
		t.Fatal(err)
	}
	gaveWay := make(chan struct{}, 1)
	fill := startFillWith(t, database, nil, true, func(config *Config) {
		config.EndsRest = func(elapsed time.Duration, _ int64) time.Duration {
			select {
			case gaveWay <- struct{}{}:
			default:
			}
			return elapsed
		}
	})
	<-gaveWay
	if err := writer.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	fill.AwaitLine(t, wroteEndsMessage)
	requireShortLockWaits(t, database)
	if wrong := textversionstest.WrongEnds(t, database); wrong != 0 {
		t.Errorf("%d versions have a wrong end once the fill has logged that it wrote them", wrong)
	}
}

func TestABatchOfEventsGivesWayToAWriterBeforeTheServerLooksForADeadlock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	noteLockWaits(t, database)
	broker, comment := events.NewBroker(), uuid.NewString()
	write := func(eventType, body string) (event int64) {
		textversionstest.Commit(t, database, func(tx pgx.Tx) {
			event = appendCommentEvent(t, tx, broker, eventType, comment, body, textversionstest.TransactionStart(t, tx))
		})
		return event
	}
	created := write("comment.created", "The signing keys rotate on Monday.")
	fill := startFill(t, database, nil, true)
	textversionstest.AwaitRows(t, database, []int64{created}, nil)
	writer, _ := textversionstest.BeginTransaction(t, database)
	if _, err := writer.Exec(t.Context(), `select from search_text_versions where id = $1 for update`, comment); err != nil {
		t.Fatal(err)
	}
	edited := write("comment.edited", "The signing keys rotate on Friday.")
	fill.Wake()
	fill.AwaitLine(t, gaveWayMessage)
	if err := writer.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	textversionstest.AwaitRows(t, database, []int64{edited}, nil)
	requireShortLockWaits(t, database)
	if wrong := textversionstest.WrongEnds(t, database); wrong != 0 {
		t.Errorf("%d versions have a wrong end after the batch gave way", wrong)
	}
}

func TestAnInsertOfTheReleaseBeforeGivesWayToAWriterBeforeTheServerLooksForADeadlock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	noteLockWaits(t, database)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('SAVE', 'Saves', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('SAVE-1', 'SAVE', 1, 'Saves', '{"kind":"user","id":"alice"}', 'a')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%.80s: %v", statement, err)
		}
	}
	var comment string
	if err := database.Pool.QueryRow(t.Context(), `insert into comments (issue_key, author, body) values ('SAVE-1', '{"kind":"user","id":"alice"}', 'text') returning id::text`).
		Scan(&comment); err != nil {
		t.Fatal(err)
	}
	const shorterThanItsOwnLockWait = "3s"
	insert := func(seq int) error {
		tx, _ := textversionstest.BeginTransaction(t, database)
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(t.Context(), batchBoundsQuery, shorterThanItsOwnLockWait); err != nil {
			t.Fatal(err)
		}
		if err := insertVersion(t.Context(), tx, "comment", comment, seq, seq); err != nil {
			return err
		}
		return tx.Commit(t.Context())
	}
	for seq := range 2 {
		if err := insert(seq + 1); err != nil {
			t.Fatal(err)
		}
	}
	save, _ := textversionstest.BeginTransaction(t, database)
	defer func() { _ = save.Rollback(context.Background()) }()
	if _, err := save.Exec(t.Context(), `select from comments where id = $1::uuid for update`, comment); err != nil {
		t.Fatal(err)
	}
	if err := insert(3); !lockNotAvailable(err) {
		t.Errorf("an insert beside a save that holds its comment ends with %v, want it to give way", err)
	}
	if _, err := save.Exec(t.Context(), `select from search_text_versions where kind = 'comment' and id = $1 for update nowait`, comment); err != nil {
		t.Errorf("the save cannot take the comment's versions after the insert gave way: %v", err)
	}
	if err := save.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := insert(3); err != nil {
		t.Errorf("the insert after the save ended: %v", err)
	}
	requireShortLockWaits(t, database)
	if wrong := textversionstest.WrongEnds(t, database); wrong != 0 {
		t.Errorf("%d versions have a wrong end", wrong)
	}
}

func TestTwoWritersOfOneItemLeaveEachVersionItsEnd(t *testing.T) {
	t.Parallel()
	database := storeWithoutEnds(t)
	fill := testFiller(database, nil, io.Discard)
	insert := func(id string, seq, minute int, locks bool) func(tx pgx.Tx) error {
		return func(tx pgx.Tx) error {
			if locks {
				if _, err := fill.lockCursor(t.Context(), tx); err != nil {
					return err
				}
			}
			return insertVersion(t.Context(), tx, "comment", id, seq, minute)
		}
	}
	const inserts, insertsNoLock = "two inserts", "two inserts without the cursor's lock"
	const batch, batchNoLock = "an insert and a batch of the pass", "an insert and the batch's statement without the cursor's lock"
	for _, row := range []struct {
		id          string
		endsWritten bool
		first       func(tx pgx.Tx) error
		second      func(tx pgx.Tx) error
		waits       bool
		wrong       int
	}{
		{inserts, true, insert(inserts, 3, 2, true), insert(inserts, 4, 4, true), true, 0},
		{insertsNoLock, true, insert(insertsNoLock, 3, 2, false), insert(insertsNoLock, 4, 4, false), true, 2},
		{batch, false, insert(batch, 3, 2, true), func(pgx.Tx) error {
			result, err := fill.endsBatch(t.Context(), pastEveryVersion, 1)
			if err == nil && result.rows == 0 {
				err = fmt.Errorf("the batch did %+v; want it to write the ends of the stored versions", result)
			}
			return err
		}, true, 0},
		{batchNoLock, false, insert(batchNoLock, 3, 2, true), func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), writeEndsQuery, "comment", batchNoLock, 9, 2, endsBytes)
			return err
		}, false, 1},
	} {
		var stored storedVersions
		stored.add("comment", row.id, 1, 1)
		stored.add("comment", row.id, 2, 3)
		stored.store(t, database)
		if row.endsWritten {
			if _, err := database.Pool.Exec(t.Context(), `update search_text_versions set ended_at = '2026-11-01 10:03:00+00' where id = $1 and event_seq = 1`, row.id); err != nil {
				t.Fatal(err)
			}
			if wrong := wrongEndsOf(t, database, row.id); wrong != 0 {
				t.Fatalf("%s start with %d wrong ends", row.id, wrong)
			}
		}
		one, _ := textversionstest.BeginTransaction(t, database)
		two, _ := textversionstest.BeginTransaction(t, database)
		if err := row.first(one); err != nil {
			t.Fatal(err)
		}
		second := make(chan error, 1)
		go func() { second <- row.second(two) }()
		if row.waits {
			testwait.Eventually(t, "the second writer to wait for the first", func() bool {
				var waits bool
				err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity
					where datname = current_database() and wait_event_type = 'Lock')`).Scan(&waits)
				return err == nil && waits
			})
		} else if err := <-second; err != nil {
			t.Fatal(err)
		}
		if err := one.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if row.waits {
			if err := <-second; err != nil {
				t.Fatal(err)
			}
		}
		if err := two.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := wrongEndsOf(t, database, row.id); got != row.wrong {
			t.Errorf("%s leave %d versions with a wrong end, want %d", row.id, got, row.wrong)
		}
	}
}

func TestTheWriteOfAnEndStaysInItsPage(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const writeVersions = `
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
		select 'comment', $1 || item, 'ACME-1', 'ACME', item * 10 + $2::integer, $2::integer, timestamptz '2026-11-01 10:00:00+00' + $2::integer * interval '1 minute',
		       text.body, 'event', to_tsvector('english', text.body)
		  from generate_series(1, 400, $3::integer) item,
		       lateral (select string_agg('word' || item * 7 + place, ' ') as body from generate_series(1, 30) place) text`
	const edits, everyItem, oneItemAPage = 20, 1, 20
	for _, table := range []struct {
		name, setting string
		stay          bool
	}{
		{"as migrated", `select 1`, true},
		{"with full pages", `alter table search_text_versions set (fillfactor = 100)`, false},
	} {
		if _, err := database.Pool.Exec(t.Context(), table.setting); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Pool.Exec(t.Context(), writeVersions, table.name, 1, everyItem); err != nil {
			t.Fatal(err)
		}
		tx, _ := textversionstest.BeginTransaction(t, database)
		updates := func() (all, inPage int) {
			if err := tx.QueryRow(t.Context(), `select pg_stat_get_xact_tuples_updated(t), pg_stat_get_xact_tuples_hot_updated(t)
				from (select 'search_text_versions'::regclass::oid as t) versions`).Scan(&all, &inPage); err != nil {
				t.Fatal(err)
			}
			return all, inPage
		}
		allBefore, inPageBefore := updates()
		if _, err := tx.Exec(t.Context(), writeVersions, table.name, 2, oneItemAPage); err != nil {
			t.Fatal(err)
		}
		ended, stayed := updates()
		ended, stayed = ended-allBefore, stayed-inPageBefore
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		if ended != edits || (stayed == ended) != table.stay {
			t.Errorf("%s, %d of %d ends were written in the page of their version, want all: %t", table.name, stayed, ended, table.stay)
		}
	}
}

func TestABatchThatFailsForAnotherReasonThanItsTimeIsNotHalved(t *testing.T) {
	t.Parallel()
	database := storeWithoutEnds(t)
	if _, err := database.Pool.Exec(t.Context(), `
		create function public.refuse_the_ends() returns trigger language plpgsql as $$
		begin
		  raise exception 'refused by the test' using errcode = 'check_violation';
		end $$;
		create trigger refuse_the_ends after update on public.search_text_versions
		  for each statement execute function public.refuse_the_ends()`); err != nil {
		t.Fatal(err)
	}
	fill := startFill(t, database, nil, true)
	fill.AwaitLine(t, "dispatch: a batch of the keyword versions' ends failed")
	if halved := fill.Lines(t, halvedEndsMessage); len(halved) != 0 {
		t.Errorf("the fill halved its batch %d times for a failure that is no timeout", len(halved))
	}
}
