package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestAWriteThatHidesAnOwnerMarksItsPartitionDirty holds every write that hides an owner from the
// readers of its project's partition of meaning_vectors to writing a dirty row of that project in
// its own transaction (migration 20261215200438), under the xid of the transaction that queued the
// owner's repair (queued_xid), counting the hidden owner's copies in that partition (copies, two
// windows here), so the share a search reads counts them until a rebuild passes the row; and holds
// the repair to removing the hidden copies and marking the partition again with a count of 0, since
// the hide counted them. Each case's control runs the same write with the trigger that writes the
// dirty row disabled, which writes none.
func TestAWriteThatHidesAnOwnerMarksItsPartitionDirty(t *testing.T) {
	t.Parallel()
	const (
		document = "51515151-5151-4515-8515-515151515151"
		comment  = "52525252-5252-4525-8525-525252525252"
		message  = "53535353-5353-4535-8535-535353535353"
		ask      = "54545454-5454-4545-8545-545454545454"
	)
	vector := `('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector`
	cases := []struct {
		name     string
		kind, id string
		table    string
		trigger  string
		write    string
	}{
		{"an issue moved to another project", "comment_block", "comment/" + comment + "#b1", "issues", "meaning_vectors_issue_hidden",
			`update issues set project_key = 'MVTO', number = 1000 where key = 'LABL-1'`},
		{"a comment moved to another project's issue", "comment_block", "comment/" + comment + "#b1", "comments", "meaning_vectors_comment_hidden",
			`update comments set issue_key = 'MVTO-1' where id = '` + comment + `'`},
		{"a comment soft-deleted", "comment_block", "comment/" + comment + "#b1", "comments", "meaning_vectors_comment_hidden",
			`update comments set deleted_at = now() where id = '` + comment + `'`},
		{"a comment deleted", "comment_block", "comment/" + comment + "#b1", "comments", "meaning_vectors_comment_hidden_delete",
			`delete from comments where id = '` + comment + `'`},
		{"a message soft-deleted", "message_block", "message/" + message + "#b1", "messages", "meaning_vectors_message_hidden",
			`update messages set deleted_at = now() where id = '` + message + `'`},
		{"an ask moved to another project's issue", "ask_part", "ask/" + ask + "#q", "asks", "meaning_vectors_ask_hidden",
			`update asks set issue_key = 'MVTO-1' where id = '` + ask + `'`},
		{"an ask deleted", "ask_part", "ask/" + ask + "#q", "asks", "meaning_vectors_ask_hidden_delete",
			`delete from asks where id = '` + ask + `'`},
		{"a document moved to another project", "document_block", document + "#b1", "artifacts", "meaning_vectors_artifact_hidden",
			`update artifacts set project_key = 'MVTO' where id = '` + document + `'`},
		{"a document that is no longer one", "document_block", document + "#b1", "artifacts", "meaning_vectors_artifact_hidden",
			`update artifacts set kind = 'file' where id = '` + document + `'`},
		{"a document deleted", "document_block", document + "#b1", "artifacts", "meaning_vectors_artifact_hidden_delete",
			`delete from artifacts where id = '` + document + `'`},
		{"a document marked deleted", "document_block", document + "#b1", "artifact_deletions", "meaning_vectors_document_marked",
			`insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ('` + document + `', now(), '{"kind":"user","id":"alice"}')`},
	}
	for _, tc := range cases {
		for _, control := range []bool{false, true} {
			name := tc.name
			if control {
				name += ", control: " + tc.trigger + " disabled"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := context.Background()
				exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
				exec("seed the destination", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@d.example')`)
				exec("seed the destination's issue", `insert into issues (key, project_key, number, title, created_by, rank)
					values ('MVTO-1', 'MVTO', 1, 'Destination', '{"kind":"user","id":"alice"}', '00000001')`)
				exec("seed the document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
					values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document)
				exec("seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, comment)
				exec("seed the message", `insert into messages (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Message')`, message)
				exec("seed the ask", `insert into asks (id, issue_key, author, question) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Question?')`, ask)
				exec("embed the source's two windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					values ($1, $2, 'text', 'h', 'h', `+vector+`, 'model', now()), ($1, $2 || '2', 'text', 'h', 'h', `+vector+`, 'model', now())`, tc.kind, tc.id)
				copies := func() int {
					t.Helper()
					var n int
					if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and kind = $1 and id in ($2, $2 || '2')`,
						tc.kind, tc.id).Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n
				}
				if n := copies(); n != 2 {
					t.Fatalf("before the write LABL holds %d copies of %s %s, want 2", n, tc.kind, tc.id)
				}
				exec("clear the fixture's repairs and dirty rows", `delete from meaning_vectors_owner_repairs; delete from meaning_vectors_dirty`)
				if control {
					exec("disable "+tc.trigger, `alter table `+tc.table+` disable trigger `+tc.trigger)
				}
				exec(tc.name, tc.write)
				// marks reads LABL's dirty rows: how many, the copies they count, whether one counts
				// none, and whether one was written in a transaction that queued an unswept repair.
				marks := func() (dirty int, counted int64, uncounted, covered bool) {
					t.Helper()
					if err := db.Pool.QueryRow(ctx, `select count(*), coalesce(sum(copies), 0), coalesce(bool_or(copies is null), false),
						coalesce(bool_or(exists (select from meaning_vectors_owner_repairs q where q.queued_xid = d.xid and q.swept_at is null)), false)
						from meaning_vectors_dirty d where d.project_key = 'LABL'`).Scan(&dirty, &counted, &uncounted, &covered); err != nil {
						t.Fatal(err)
					}
					return dirty, counted, uncounted, covered
				}
				dirty, counted, uncounted, covered := marks()
				switch {
				case control && dirty != 0:
					t.Errorf("with %s disabled the write left %d dirty rows of LABL, want none", tc.trigger, dirty)
				case !control && (dirty == 0 || !covered):
					t.Errorf("the write left %d dirty rows of LABL, one written in the transaction that queued an unswept repair: %t; want one", dirty, covered)
				case !control && (counted != 2 || uncounted):
					t.Errorf("the write's dirty rows of LABL count %d copies (one counts none: %t), want the hidden owner's 2", counted, uncounted)
				}
				if control {
					return
				}
				if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
					t.Fatal(err)
				}
				if n := copies(); n != 0 {
					t.Errorf("after the write's repair LABL holds %d copies of %s %s, want none", n, tc.kind, tc.id)
				}
				if repaired, total, none, _ := marks(); repaired <= dirty || total != 2 || none {
					t.Errorf("after the repair LABL holds %d dirty rows counting %d copies (one counts none: %t); want the repair's own row beside the write's, counting 0",
						repaired, total, none)
				}
			})
		}
	}
}

// TestAClearedMarkCopiesTheDocumentAgain holds a document's cleared deleted mark to queueing its
// repair, which copies its window into its partition again. The control is the document while
// marked: its repair removed its copy.
func TestAClearedMarkCopiesTheDocumentAgain(t *testing.T) {
	t.Parallel()
	const document = "55555555-5151-4515-8515-515151515151"
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
	vector := `('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector`
	exec("seed the document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document)
	exec("embed the document", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('document_block', $1 || '#b1', 'text', 'h', 'h', `+vector+`, 'model', now())`, document)
	copies := func() int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and kind = 'document_block' and id = $1 || '#b1'`,
			document).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	repair := func() {
		t.Helper()
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
			t.Fatal(err)
		}
	}
	exec("mark the document deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1::uuid, now(), '{"kind":"user","id":"alice"}')`, document)
	repair()
	if n := copies(); n != 0 {
		t.Fatalf("control: after its mark's repair the marked document holds %d copies, want none", n)
	}
	exec("clear the mark", `update artifact_deletions set deleted_at = null, deleted_by = null where artifact_id = $1::uuid`, document)
	repair()
	if n := copies(); n != 1 {
		t.Errorf("after the mark's clear and its repair the document holds %d copies, want 1", n)
	}
}

// TestADirtyPartitionWaitsOnlyForTheRepairsOfItsOwnWrites holds a dirty partition's wait to the
// repairs the transactions of its own dirty rows queued: OTHR's hiding write queues a repair that
// stays unswept, since another login holds its source row, and LABL's later hiding write queues
// its own; once LABL's repair has swept LABL's copy, LABL waits on no repair, though OTHR's older
// repair is still queued. OTHR, whose own repair is the unswept one, still waits on it: the
// control that the wait can be read.
func TestADirtyPartitionWaitsOnlyForTheRepairsOfItsOwnWrites(t *testing.T) {
	t.Parallel()
	const (
		othrComment = "57575757-5757-4575-8575-575757575757"
		lablComment = "58585858-5858-4585-8585-585858585858"
	)
	db := openLabelTestStore(t)
	ctx := context.Background()
	exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
	vector := `('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector`
	exec("seed OTHR", `insert into projects (key, name, default_assignee) values ('OTHR', 'Other', 'alice@d.example')`)
	exec("seed OTHR's issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('OTHR-1', 'OTHR', 1, 'Other', '{"kind":"user","id":"alice"}', '00000001')`)
	for _, c := range []struct{ id, issue string }{{othrComment, "OTHR-1"}, {lablComment, "LABL-1"}} {
		exec("seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'Comment')`, c.id, c.issue)
		exec("embed the comment", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
			values ('comment_block', 'comment/' || $1 || '#b1', 'text', 'h', 'h', `+vector+`, 'model', now())`, c.id)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
		t.Fatal(err)
	}
	exec("clear the fixture's repairs and dirty rows", `delete from meaning_vectors_owner_repairs; delete from meaning_vectors_dirty`)
	other := testdb.OtherLogin(t, db.Pool.Config().ConnConfig)
	exec("let the other login lock source rows", `grant select, update on embeddings to `+other.Config().User)
	hold, err := other.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(ctx) }()
	if _, err := hold.Exec(ctx, `select 1 from embeddings where kind = 'comment_block' and id = 'comment/' || $1 || '#b1' for update`, othrComment); err != nil {
		t.Fatalf("hold OTHR's source row: %v", err)
	}
	exec("hide OTHR's comment", `update comments set deleted_at = now() where id = $1::uuid`, othrComment)
	exec("hide LABL's comment", `update comments set deleted_at = now() where id = $1::uuid`, lablComment)
	var othrRepair, lablRepair int64
	if err := db.Pool.QueryRow(ctx, `select (select max(id) from meaning_vectors_owner_repairs where owner_id = 'comment/' || $1),
		(select max(id) from meaning_vectors_owner_repairs where owner_id = 'comment/' || $2)`, othrComment, lablComment).Scan(&othrRepair, &lablRepair); err != nil || othrRepair == 0 || othrRepair >= lablRepair {
		t.Fatalf("OTHR's repair is %d and LABL's %d (error %v); want OTHR's queued first", othrRepair, lablRepair, err)
	}
	lablCopies := func() int {
		t.Helper()
		var n int
		if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and owner_id = $1`, lablComment).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for deadline := time.Now().Add(time.Minute); lablCopies() != 0; time.Sleep(100 * time.Millisecond) {
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 20); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("LABL's repair never swept LABL's copy")
		}
	}
	read, err := ReadMeaningVectorIndexes(ctx, db.Pool, []string{"LABL", "OTHR"})
	if err != nil || len(read) != 2 {
		t.Fatalf("read the graphs: %v, %v", read, err)
	}
	for _, index := range read {
		if len(index.Dirty) == 0 {
			t.Fatalf("%s has no dirty row, so this reads nothing", index.Project)
		}
		switch {
		case index.Project == "OTHR" && !index.RepairsPending:
			t.Errorf("control: OTHR's own repair is unswept, yet OTHR waits on no repair")
		case index.Project == "LABL" && index.RepairsPending:
			t.Errorf("LABL's own repair has swept it, yet LABL waits on a repair: OTHR's older one")
		}
	}
}

// TestTheMigrationMarksEveryPartitionThatHasAGraph holds migration 20261216122529 to marking dirty,
// with no count, every named partition that has a graph, valid or not, and no other: a database at
// 20261215174226 built the graphs of LABL, NOGR and INVL, then a comment of LABL was soft-deleted
// and its copy deleted, as the repair of the release before did, leaving a dead graph entry no
// dirty row covers; NOGR's graph was dropped, and INVL's left invalid, as a build still running or
// failed leaves it. After the migration LABL and INVL each hold one uncounted row, LABL is
// out of search, and once a rebuild is recorded past the row's mark the clean deletes it; NOGR, with
// no graph, holds none, as its first build will hold no entry of a copy deleted before it. The
// control applies the migration without its last statement, the marking: LABL then has no dirty
// row, and a pass would record it walkable with the dead entry in its graph.
func TestTheMigrationMarksEveryPartitionThatHasAGraph(t *testing.T) {
	t.Parallel()
	const (
		before  = 20261215174226
		comment = "59595959-5959-4595-8595-595959595959"
		marking = "-- Every named partition that has a graph starts dirty"
	)
	for _, control := range []bool{false, true} {
		name := "the migration"
		if control {
			name = "control: the migration without its marking"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openMigratedTestStore(t, before)
			ctx := context.Background()
			exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
			exec("seed the projects", `insert into projects (key, name, default_assignee)
				values ('LABL', 'Label', 'alice@d.example'), ('NOGR', 'No graph', 'alice@d.example'), ('INVL', 'Invalid graph', 'alice@d.example')`)
			exec("seed the issue", `insert into issues (key, project_key, number, title, created_by, rank)
				values ('LABL-1', 'LABL', 1, 'An issue', '{"kind":"user","id":"alice"}', '00000001')`)
			exec("record the label fill finished", `update embeddings_project_key_backfill set done = true`)
			exec("seed the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, comment)
			exec("embed the comment", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
				values ('comment_block', 'comment/' || $1 || '#b1', 'text', 'h', 'h',
				        ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'model', now())`, comment)
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
				t.Fatal(err)
			}
			exec("drop NOGR's graph and leave INVL's invalid", `drop index meaning_vectors_p_nogr`+MeaningVectorGraphSuffix+`;
				update pg_index set indisvalid = false where indexrelid = 'meaning_vectors_p_invl`+MeaningVectorGraphSuffix+`'::regclass`)
			exec("soft-delete the comment", `update comments set deleted_at = now() where id = $1::uuid`, comment)
			exec("delete its copy, as the release before's repair did", `delete from meaning_vectors where owner_id = $1`, comment)
			migrations := slices.Clone(shippedMigrations(t))
			if control {
				for i, migration := range migrations {
					if migration.Version == 20261216122529 {
						at := strings.Index(migration.SQL, marking)
						if at < 0 {
							t.Fatalf("migration %s holds no %q", migration.Name, marking)
						}
						migration.SQL = migration.SQL[:at]
						migrations[i] = migration
					}
				}
			}
			applyAbove(t, db, migrations, before, latestVersion, nil)
			rows := map[string]int{}
			uncounted := map[string]int{}
			for _, project := range []string{"LABL", "NOGR", "INVL"} {
				var all, none int
				if err := db.Pool.QueryRow(ctx, `select count(*), count(*) filter (where copies is null) from meaning_vectors_dirty where project_key = $1`,
					project).Scan(&all, &none); err != nil {
					t.Fatal(err)
				}
				rows[project], uncounted[project] = all, none
			}
			if control {
				if rows["LABL"] != 0 {
					t.Errorf("control: without its marking the migration left LABL %d dirty rows", rows["LABL"])
				}
				return
			}
			if rows["LABL"] != 1 || uncounted["LABL"] != 1 || rows["INVL"] != 1 || uncounted["INVL"] != 1 || rows["NOGR"] != 0 {
				t.Fatalf("after the migration the dirty rows are %v, of which count no copies %v; want one row counting none of LABL and of INVL, and none of NOGR",
					rows, uncounted)
			}
			if index := labelIndex(t, db); !index.OutOfSearch || index.Resident {
				t.Fatalf("after the migration LABL reads out of search %t, resident %t; want it out of search", index.OutOfSearch, index.Resident)
			}
			// The soft delete queued its repair before 20261215200438 gave the queue queued_xid, so
			// every dirty partition waits for it until it runs.
			repairAll(t, db)
			cleanedPast(t, db)
		})
	}
}

// TestTheStaleCopyDeleteHoldsNoLockAWriterWaitsFor holds the migration that deletes the copies an
// earlier write left unreadable, a statement over every row of meaning_vectors that takes minutes
// at the store README's size, to a transaction holding no lock a read or write of the owner tables
// waits for: applied to a database at the version before it, in a transaction left open, it holds
// nothing on issues, artifacts, comments, messages, asks or artifact_deletions but ACCESS SHARE,
// and nothing on any table past ROW EXCLUSIVE. The control applies 20261215200438, which creates
// the hiding triggers, the same way: it holds SHARE ROW EXCLUSIVE on all six, which every write to
// them waits for, so a delete run inside it held those writes for as long as it ran.
func TestTheStaleCopyDeleteHoldsNoLockAWriterWaitsFor(t *testing.T) {
	t.Parallel()
	const marker = "-- The copies an earlier write left unreadable"
	owners := []string{"artifact_deletions", "artifacts", "asks", "comments", "issues", "messages"}
	migrations := shippedMigrations(t)
	var deleting []int
	for i, migration := range migrations {
		if strings.Contains(migration.SQL, marker) {
			deleting = append(deleting, i)
		}
	}
	if len(deleting) != 1 || deleting[0] == 0 {
		t.Fatalf("migrations %v hold %q; want one, after another", deleting, marker)
	}
	// locks applies migration to a database at the version before it, in a transaction left open,
	// and answers the modes its backend then holds on each table of the public schema.
	locks := func(t *testing.T, at int) map[string][]string {
		t.Helper()
		db := openMigratedTestStore(t, migrations[at-1].Version)
		ctx := context.Background()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := tx.Exec(ctx, migrations[at].SQL); err != nil {
			t.Fatalf("apply %s: %v", migrations[at].Name, err)
		}
		rows, err := tx.Query(ctx, `select c.relname::text, l.mode from pg_locks l join pg_class c on c.oid = l.relation
			where l.pid = pg_backend_pid() and l.locktype = 'relation' and c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
			order by 1, 2`)
		if err != nil {
			t.Fatal(err)
		}
		held := map[string][]string{}
		for rows.Next() {
			var table, mode string
			if err := rows.Scan(&table, &mode); err != nil {
				t.Fatal(err)
			}
			held[table] = append(held[table], mode)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return held
	}
	t.Run("the stale copies' migration", func(t *testing.T) {
		t.Parallel()
		held := locks(t, deleting[0])
		if len(held) == 0 {
			t.Fatalf("%s held no lock on any table, so this reads nothing", migrations[deleting[0]].Name)
		}
		for table, modes := range held {
			allowed := []string{"AccessShareLock", "RowShareLock", "RowExclusiveLock"}
			if slices.Contains(owners, table) {
				allowed = []string{"AccessShareLock"}
			}
			for _, mode := range modes {
				if !slices.Contains(allowed, mode) {
					t.Errorf("%s holds %s on %s while its delete runs", migrations[deleting[0]].Name, mode, table)
				}
			}
		}
	})
	t.Run("control: 20261215200438", func(t *testing.T) {
		t.Parallel()
		at := slices.IndexFunc(migrations, func(migration pgmigrate.Migration) bool { return migration.Version == 20261215200438 })
		if at <= 0 {
			t.Fatal("no migration 20261215200438 after another")
		}
		held := locks(t, at)
		for _, table := range owners {
			if !slices.Contains(held[table], "ShareRowExclusiveLock") {
				t.Errorf("control: 20261215200438 holds %v on %s, want SHARE ROW EXCLUSIVE", held[table], table)
			}
		}
	})
}

// TestAMovedArtifactThatIsNoDocumentQueuesItsCommentsAndAsksRepairs holds the move of an artifact
// that is no document on either side to queueing the repairs of the comment and the ask it owns
// (meaning_vectors_owner_hidden, migration 20261215200438), in the transaction that marks the old project's partition dirty with
// the two copies it hides there, so the repairs take their copies out of LABL.
// meaning_vectors_artifact_changed follows a document's project alone and queues none for such a
// move. The control runs the same move with meaning_vectors_artifact_hidden disabled: no repair is
// queued and LABL keeps both copies.
func TestAMovedArtifactThatIsNoDocumentQueuesItsCommentsAndAsksRepairs(t *testing.T) {
	t.Parallel()
	const (
		artifact = "61616161-6161-4616-8616-616161616161"
		comment  = "62626262-6262-4626-8626-626262626262"
		ask      = "63636363-6363-4636-8636-636363636363"
	)
	vector := `('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector`
	for _, control := range []bool{false, true} {
		name := "the move"
		if control {
			name = "control: meaning_vectors_artifact_hidden disabled"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := context.Background()
			exec := func(what, sql string, arguments ...any) { t.Helper(); execFixture(t, ctx, db, what, sql, arguments...) }
			exec("seed the destination", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@d.example')`)
			exec("seed the artifact", `insert into artifacts (id, project_key, slug, name, kind, created_by)
				values ($1::uuid, 'LABL', 'file', 'File', 'file', '{"kind":"user","id":"alice"}')`, artifact)
			exec("seed its comment", `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', 'Comment')`, comment, artifact)
			exec("seed its ask", `insert into asks (id, artifact_id, author, question) values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', 'Question?')`, ask, artifact)
			exec("take away the windows the fixture's triggers owed", `delete from embeddings where kind in ('comment_block', 'ask_part')`)
			for _, w := range []struct{ kind, id string }{{"comment_block", "comment/" + comment + "#b1"}, {"ask_part", "ask/" + ask + "#q"}} {
				exec("embed "+w.id, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					values ($1, $2, 'text', 'h', 'h', `+vector+`, 'model', now())`, w.kind, w.id)
			}
			if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := db.BuildMeaningVectorIndexes(ctx); err != nil {
				t.Fatal(err)
			}
			copies := func(project string) int {
				t.Helper()
				var n int
				if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = $1 and owner_id in ($2, $3)`,
					project, comment, ask).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			if n := copies("LABL"); n != 2 {
				t.Fatalf("before the move LABL holds %d of the comment's and the ask's copies, want 2", n)
			}
			exec("forget the fixture's dirty rows and repairs", `delete from meaning_vectors_dirty; delete from meaning_vectors_owner_repairs`)
			if control {
				exec("disable meaning_vectors_artifact_hidden", `alter table artifacts disable trigger meaning_vectors_artifact_hidden`)
			}
			exec("move the artifact to MVTO", `update artifacts set project_key = 'MVTO' where id = $1::uuid`, artifact)
			var queued int
			var counted int64
			if err := db.Pool.QueryRow(ctx, `select (select count(*) from meaning_vectors_owner_repairs q
				where q.owner_id in ('comment/' || $1, 'ask/' || $2)
				  and exists (select from meaning_vectors_dirty d where d.project_key = 'LABL' and d.xid = q.queued_xid)),
				(select coalesce(sum(copies), -1) from meaning_vectors_dirty where project_key = 'LABL')`, comment, ask).Scan(&queued, &counted); err != nil {
				t.Fatal(err)
			}
			if !control && counted != 2 {
				t.Errorf("the move's dirty row of LABL counts %d copies, want the comment's and the ask's 2", counted)
			}
			repairAll(t, db)
			if control {
				if queued != 0 || copies("LABL") != 2 {
					t.Errorf("control: with the trigger disabled the move queued %d repairs and LABL holds %d copies, want 0 and 2", queued, copies("LABL"))
				}
				return
			}
			if queued != 2 {
				t.Errorf("the move queued %d repairs of the comment and the ask in the transaction that marked LABL dirty, want 2", queued)
			}
			if l, m := copies("LABL"), copies("MVTO"); l != 0 || m != 2 {
				t.Errorf("after the repairs LABL holds %d copies and MVTO %d, want 0 and 2", l, m)
			}
		})
	}
}

// TestARepairOfNoQueuedXidIsWaitedOnByEveryDirtyPartition holds a repair queued before migration
// 20261215200438, which carries no queued_xid, to being one every dirty partition waits on until
// it is swept: no transaction names it, so the pass cannot tell whose copies it still has to take
// out. The control is the same partition once that repair has run: it waits on none.
func TestARepairOfNoQueuedXidIsWaitedOnByEveryDirtyPartition(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	if index := labelGraph(t, db, nil); index.RepairsPending {
		t.Fatalf("before the old repair LABL waits on a repair: %+v", index)
	}
	execFixture(t, ctx, db, "queue a repair as the release before did", `insert into meaning_vectors_owner_repairs (kind, owner_id, queued_xid)
		values ('comment_block', 'comment/64646464-6464-4646-8646-646464646464', null)`)
	if index := labelIndex(t, db); !index.RepairsPending {
		t.Errorf("with a repair of no queued_xid unswept, LABL (dirty rows %v) waits on no repair", index.Dirty)
	}
	repairAll(t, db)
	if index := labelIndex(t, db); index.RepairsPending {
		t.Errorf("control: once the old repair ran, LABL still waits on a repair")
	}
}
