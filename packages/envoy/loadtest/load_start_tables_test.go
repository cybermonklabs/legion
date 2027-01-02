package main

import (
	"bytes"
	"context"
	"log"
	"slices"
	"strings"
	"testing"
	"time"
)

func (r *startTablesRig) loadStart(wait time.Duration) (t *loadStartTables, said string) {
	r.t.Helper()
	var lines bytes.Buffer
	t = readLoadStartTables(context.Background(), r.clk, r.pool.Config().ConnString(), wait, log.New(&lines, "", 0))
	return t, lines.String()
}

func TestTheLoadsStartWaitsShortlyForTheUnwrittenRowsAndRecordsWhatStands(t *testing.T) {
	r := newUnwrittenRig(t, searchUnwrittenMoved, unwrittenRowsSQL("501"))
	cleared := make(chan *loadStartTables, 1)
	go func() {
		read, _ := r.loadStart(time.Minute)
		cleared <- read
	}()
	r.clk.AwaitArmed(t, "the wait for the next count of 501 rows", 1)
	r.exec(`delete from search_items_unwritten where id = 'NEW-1'`)
	r.clk.Advance(startTablesPoll)
	if read := <-cleared; read.Unwritten.Rows != 500 || read.Unwritten.FirstRows != 501 || read.Unwritten.ReachedAt == nil || read.Unread != "" {
		t.Errorf("a table that came down to 500 rows within the wait is recorded as %+v (%s)", read.Unwritten, read.Unread)
	}

	r.exec(`insert into search_items_unwritten (kind, id, written) values ('issue', 'NEW-1', pg_current_xact_id())`)
	began := r.clk.Now()
	r.clk.MoveAtEachArm(t)
	read, said := r.loadStart(time.Minute)
	if read.Unwritten.Rows != 501 || read.Unwritten.ReachedAt != nil || !strings.Contains(read.Unread, "501 rows after 1m0s") || !read.At.Equal(began.Add(time.Minute)) {
		t.Errorf("a table that no worker clears is recorded as %+v at %s (%s), want its 501 rows after one minute", read.Unwritten, read.At, read.Unread)
	}
	if !strings.Contains(said, "holds 501 rows") || !strings.Contains(said, "read ") {
		t.Errorf("the run's log says %q, want the rows that stood and that the reads went on", said)
	}

	arms := r.clk.Arms()
	if read, _ := r.loadStart(0); r.clk.Arms() != arms || read.Unwritten.Rows != 501 || read.Unwritten.NotWaited == "" || read.Unread != "" {
		t.Errorf("with no wait the record is %+v (%s) after %d waits, want one count", read.Unwritten, read.Unread, r.clk.Arms()-arms)
	}
}

func TestTheLoadsStartTimesRandomBlocksOfEachRelationOfSearchItems(t *testing.T) {
	r, _, _ := newSearchReadRig(t)
	r.exec(`insert into search_items (kind, id, project_key, author, written_at, node_kind, node_id, name, text, search)
		select 'message', 'NEW-' || n, 'LNG', '{}', now(), 'message', 'NEW-' || n, '', repeat(md5(n::text) || ' ', 40), to_tsvector('simple', md5(n::text)) from generate_series(1, 3000) n`,
		`drop extension if exists pg_prewarm`)
	read, _ := r.loadStart(0)
	if !strings.Contains(read.Reads.Unread, "pg_prewarm is not installed") || read.Reads.Blocks != 0 || len(read.Reads.Relations) == 0 {
		t.Errorf("without pg_prewarm the reads are %+v, want the relations' sizes and why no block was read", read.Reads)
	}

	r.exec(`create table blocks_read (relation oid, mode text, fork text, first bigint, last bigint)`,
		`create function pg_prewarm(relation regclass, mode text, fork text, first_block bigint, last_block bigint) returns bigint language sql as
			'insert into blocks_read values (relation, mode, fork, first_block, last_block); select 1::bigint'`)
	read, said := r.loadStart(0)
	if read.Unwritten.Table || read.Reads.Unread != "" {
		t.Fatalf("a database without the table of unwritten rows gives %+v and the reads %+v", read.Unwritten, read.Reads)
	}
	all := 0
	for i, relation := range read.Reads.Relations {
		n, held := len(relation.TimesUs), int(relation.Bytes/prewarmBlockBytes)
		all += n
		if n < min(loadStartBlocksMin, held) || n > held || !slices.IsSorted(relation.TimesUs) || relation.TimesUs != nil && relation.P95Us < relation.MedianUs {
			t.Errorf("relation %d is %+v: want at least 10 of its %d blocks, sorted", i, relation, held)
		}
	}
	first := read.Reads.Relations[0]
	if first.Name != "table" || len(first.TimesUs) < 50 || all != read.Reads.Blocks || all < loadStartBlocks/2 {
		t.Errorf("%d blocks were read, %d of them of %s; want about %d by size, most of the table and its largest index", all, len(first.TimesUs), first.Name, loadStartBlocks)
	}
	var calls, different, wrong int
	if err := r.pool.QueryRow(t.Context(), `select count(*), count(distinct (relation, first)),
		count(*) filter (where mode <> 'read' or fork <> 'main' or first <> last or first < 0 or first >= pg_relation_size(relation) / 8192) from blocks_read`).Scan(&calls, &different, &wrong); err != nil {
		t.Fatal(err)
	}
	if calls != all+1 || different < all || wrong != 0 {
		t.Errorf("pg_prewarm was called %d times for %d different blocks, %d of them no single block that the relation holds, past shared buffers; want %d blocks and one call before the first time", calls, different, wrong, all)
	}
	for _, index := range []string{"search_items_search", "index of the long texts"} {
		if !slices.ContainsFunc(read.Reads.Relations, func(relation loadStartRelation) bool { return relation.Name == index }) {
			t.Errorf("the reads leave out %s: %s", index, said)
		}
	}

	t.Run("with the extension itself", func(t *testing.T) {
		var superuser bool
		if err := r.pool.QueryRow(t.Context(), `select rolsuper from pg_roles where rolname = current_user`).Scan(&superuser); err != nil {
			t.Fatal(err)
		}
		if !superuser {
			t.Skip("the test's login is no superuser, so it cannot create pg_prewarm, which is not trusted")
		}
		if _, err := r.pool.Exec(t.Context(), `drop function pg_prewarm(regclass, text, text, bigint, bigint); create extension pg_prewarm`); err != nil {
			t.Fatal(err)
		}
		if read, said := r.loadStart(0); read.Reads.Unread != "" || read.Reads.Blocks != all {
			t.Errorf("the extension's own reads took %d blocks (%s), want %d: %s", read.Reads.Blocks, read.Reads.Unread, all, said)
		}
	})
}

func TestTheLoadsStartSharesItsBlocksByTheRelationsSizes(t *testing.T) {
	const block = prewarmBlockBytes
	got := blocksByRelation([]loadStartRelation{{Bytes: 750_000 * block}, {Bytes: 249_000 * block}, {Bytes: 1_000 * block}, {Bytes: 3 * block}, {}})
	if want := []int{150, 50, 10, 3, 0}; !slices.Equal(got, want) {
		t.Errorf("the blocks by relation are %v, want %v: by size, at least 10, at most what it holds", got, want)
	}
}

func TestRunRefusesAReadingAtTheLoadsStartWithoutAMix(t *testing.T) {
	for _, args := range [][]string{{"-" + loadStartTablesFlag, "60s"}, {"-source", "mix", "-" + loadStartTablesFlag, "-1s"}} {
		if err := runLoad(args); err == nil || !strings.Contains(err.Error(), loadStartTablesFlag) {
			t.Errorf("loadgen run %v answered %v, want a refusal that names the flag", args, err)
		}
	}
}
