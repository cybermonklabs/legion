package store

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// vectorLocks is what one transaction holds when it is read: every relation lock of the
// transaction, those on meaning_vectors' tree (the table, its partitions and their indexes), and
// those on a partition other than LABL's or an index of one.
type vectorLocks struct {
	Total, Vectors, OtherPartitions int
}

// readVectorLocks reads tx's own relation locks (vectorLocks). It lists the partitions from
// pg_inherits: pg_partition_tree takes a lock on every partition it lists, which the reading
// would then count whenever the plan ran it before reading pg_locks.
func readVectorLocks(t *testing.T, tx pgx.Tx) vectorLocks {
	t.Helper()
	var locks vectorLocks
	if err := tx.QueryRow(testwait.Context(t), `
		with tree as (
			select 'public.meaning_vectors'::regclass::oid as relid
			union all
			select inhrelid from pg_inherits where inhparent = 'public.meaning_vectors'::regclass),
		locked as (
			select coalesce(i.indrelid, l.relation) as owner
			  from pg_locks l left join pg_index i on i.indexrelid = l.relation
			 where l.pid = pg_backend_pid() and l.locktype = 'relation'
			   and l.database = (select oid from pg_database where datname = current_database()))
		select count(*),
		       count(*) filter (where owner in (select relid from tree)),
		       count(*) filter (where owner in (select relid from tree)
		         and owner not in ('public.meaning_vectors'::regclass, 'public.meaning_vectors_p_labl'::regclass))
		  from locked`).Scan(&locks.Total, &locks.Vectors, &locks.OtherPartitions); err != nil {
		t.Fatalf("read the transaction's relation locks: %v", err)
	}
	return locks
}

// A text edit takes no lock on meaning_vectors, and a vector write, a source delete or a vector
// clear locks only the partition of the source's own project, and also the one its project_key
// names where that differs, with 31 named partitions and the default in the table. Each write runs
// eight times on one connection, past the fifth run after which PostgreSQL prices a generic plan
// for a statement. The controls show the reading sees the locks it is meant to: the trigger
// without its WHEN clause, whose text edit locks the table again; the delete the sync ran before,
// which reads every partition; and the sync and the statement-level triggers under the default
// plan cache mode, whose generic plans lock every partition once.
func TestMeaningVectorWritesLockOnlyTheirOwnPartition(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into projects (key, name, default_assignee)
		select 'LOCK' || g, 'Lock ' || g, 'alice@d.example' from generate_series(1, 30) g`)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	var partitions int
	if err := db.Pool.QueryRow(ctx, `select count(*) from pg_inherits where inhparent = 'public.meaning_vectors'::regclass`).Scan(&partitions); err != nil || partitions != 32 {
		t.Fatalf("meaning_vectors has %d partitions (%v), want 31 named and the default", partitions, err)
	}
	exec(`select embeddings_enqueue('issue', 'LABL-1', 'The first text')`)
	exec(`update embeddings set embedding = ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector,
		model = 'test', embedded_hash = content_hash, embedded_at = now() where kind = 'issue' and id = 'LABL-1'`)
	var copies int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors_p_labl where kind = 'issue' and id = 'LABL-1'`).Scan(&copies); err != nil || copies != 1 {
		t.Fatalf("LABL-1 has %d copies in its partition (%v), want 1", copies, err)
	}

	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	measure := func(what string, write func(tx pgx.Tx, run int)) []vectorLocks {
		t.Helper()
		var readings []vectorLocks
		for run := range 8 {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			write(tx, run)
			readings = append(readings, readVectorLocks(t, tx))
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("%s: relation locks of each run (total, on meaning_vectors, on another partition): %v", what, readings)
		return readings
	}
	txExec := func(tx pgx.Tx, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	for _, reading := range measure("a text edit", func(tx pgx.Tx, run int) {
		txExec(tx, `select embeddings_enqueue('issue', 'LABL-1', 'An edited text ' || $1::int)`, run)
	}) {
		if reading.Vectors != 0 {
			t.Errorf("a text edit held %d locks on meaning_vectors, want none: the sync ran", reading.Vectors)
		}
	}
	vectorWrite := func(tx pgx.Tx, run int) {
		txExec(tx, `update embeddings set embedding = ('[' || array_to_string(array_fill((0.02 + $1::int * 0.001)::real, array[1536]), ',') || ']')::vector,
			model = 'test', embedded_hash = content_hash where kind = 'issue' and id = 'LABL-1'`, run)
		var value float64
		if err := tx.QueryRow(ctx, `select (embedding::real[])[1] from meaning_vectors_p_labl where kind = 'issue' and id = 'LABL-1'`).Scan(&value); err != nil {
			t.Fatalf("read the copy the vector write left: %v", err)
		}
		if want := 0.02 + float64(run)*0.001; value < want-1e-3 || value > want+1e-3 {
			t.Fatalf("the copy holds %v after the vector write, want about %v", value, want)
		}
	}
	for _, reading := range measure("a vector write", vectorWrite) {
		if reading.Vectors == 0 || reading.OtherPartitions != 0 {
			t.Errorf("a vector write held %d locks on meaning_vectors, %d of them on other partitions; want some, none on another partition", reading.Vectors, reading.OtherPartitions)
		}
	}
	sourceDelete := func(tx pgx.Tx, _ int) {
		txExec(tx, `delete from embeddings where kind = 'issue' and id = 'LABL-1'`)
		// The read names the project, so it takes no lock on another partition itself.
		var left int
		if err := tx.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and kind = 'issue' and id = 'LABL-1'`).Scan(&left); err != nil || left != 0 {
			t.Fatalf("the source delete left %d copies (%v), want none", left, err)
		}
	}
	vectorClear := func(tx pgx.Tx, _ int) {
		txExec(tx, `update embeddings set embedding = null, model = null where kind = 'issue' and id = 'LABL-1'`)
		var left int
		if err := tx.QueryRow(ctx, `select count(*) from meaning_vectors where project_key = 'LABL' and kind = 'issue' and id = 'LABL-1'`).Scan(&left); err != nil || left != 0 {
			t.Fatalf("the vector clear left %d copies (%v), want none", left, err)
		}
	}
	for what, write := range map[string]func(pgx.Tx, int){"a source delete": sourceDelete, "a vector clear": vectorClear} {
		for _, reading := range measure(what, write) {
			if reading.Vectors == 0 || reading.OtherPartitions != 0 {
				t.Errorf("%s held %d locks on meaning_vectors, %d of them on other partitions; want some, none on another partition", what, reading.Vectors, reading.OtherPartitions)
			}
		}
	}
	// A source whose project_key names another project than its owner's (LOCK1, with a stale copy
	// there): a delete or a clear also deletes from LOCK1's partition, and locks that partition
	// and LABL's, no other. The partitions are read before the copies are, since that read locks
	// the partitions it names.
	exec(`alter table embeddings disable trigger meaning_vectors_relabel`)
	exec(`update embeddings set project_key = 'LOCK1' where kind = 'issue' and id = 'LABL-1'`)
	exec(`alter table embeddings enable trigger meaning_vectors_relabel`)
	exec(`insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'LOCK1', kind, id, owner_id, author_kind, model, embedding from meaning_vectors_p_labl where kind = 'issue' and id = 'LABL-1'`)
	labelRemoval := func(write string) func(tx pgx.Tx, _ int) {
		return func(tx pgx.Tx, _ int) {
			txExec(tx, write)
			var others []string
			if err := tx.QueryRow(ctx, `
				with tree as (select inhrelid as relid from pg_inherits where inhparent = 'public.meaning_vectors'::regclass)
				select coalesce(array_agg(distinct coalesce(i.indrelid, l.relation)::regclass::text), '{}')
				  from pg_locks l left join pg_index i on i.indexrelid = l.relation
				 where l.pid = pg_backend_pid() and l.locktype = 'relation'
				   and l.database = (select oid from pg_database where datname = current_database())
				   and coalesce(i.indrelid, l.relation) in (select relid from tree)
				   and coalesce(i.indrelid, l.relation) not in ('public.meaning_vectors'::regclass, 'public.meaning_vectors_p_labl'::regclass)`).Scan(&others); err != nil {
				t.Fatal(err)
			}
			if len(others) != 1 || others[0] != "meaning_vectors_p_lock1" {
				t.Fatalf("%q locked the partitions %v beside LABL's, want meaning_vectors_p_lock1 alone", write, others)
			}
			var left int
			if err := tx.QueryRow(ctx, `select (select count(*) from meaning_vectors_p_labl where kind = 'issue' and id = 'LABL-1')
				+ (select count(*) from meaning_vectors_p_lock1 where kind = 'issue' and id = 'LABL-1')`).Scan(&left); err != nil || left != 0 {
				t.Fatalf("%q left %d copies in LABL's and LOCK1's partitions (%v), want none", write, left, err)
			}
		}
	}
	for what, write := range map[string]string{
		"a source delete under another project_key": `delete from embeddings where kind = 'issue' and id = 'LABL-1'`,
		"a vector clear under another project_key":  `update embeddings set embedding = null, model = null where kind = 'issue' and id = 'LABL-1'`,
	} {
		for _, reading := range measure(what, labelRemoval(write)) {
			if reading.Vectors == 0 || reading.OtherPartitions >= 31 {
				t.Errorf("%s held %d locks on meaning_vectors, %d of them on other partitions; want some, on LOCK1's alone", what, reading.Vectors, reading.OtherPartitions)
			}
		}
	}
	exec(`delete from meaning_vectors where project_key = 'LOCK1' and kind = 'issue' and id = 'LABL-1'`)
	exec(`alter table embeddings disable trigger meaning_vectors_relabel`)
	exec(`update embeddings set project_key = 'LABL' where kind = 'issue' and id = 'LABL-1'`)
	exec(`alter table embeddings enable trigger meaning_vectors_relabel`)

	// Control: the delete the sync ran before reads every partition but the project's own.
	for _, reading := range measure("control: the former cross-partition delete", func(tx pgx.Tx, _ int) {
		txExec(tx, `delete from meaning_vectors where kind = 'issue' and id = 'LABL-1' and project_key is distinct from 'LABL'`)
	}) {
		if reading.OtherPartitions < 31 {
			t.Errorf("control: the former delete held %d locks on other partitions, want one at least on each of the 31 others", reading.OtherPartitions)
		}
	}
	// Control: without the WHEN clause, the enqueue's project_key target fires the sync on a text edit.
	exec(`drop trigger meaning_vectors_relabel on embeddings`)
	exec(`create trigger meaning_vectors_relabel after update of kind, id, project_key on embeddings
		for each row execute function meaning_vectors_embedding_update()`)
	for _, reading := range measure("control: a text edit under the trigger without WHEN", func(tx pgx.Tx, run int) {
		txExec(tx, `select embeddings_enqueue('issue', 'LABL-1', 'A control text ' || $1::int)`, run)
	}) {
		if reading.Vectors == 0 {
			t.Errorf("control: a text edit under the trigger without WHEN held no lock on meaning_vectors")
		}
	}
	// Control: under the default plan cache mode, the sync's sixth run builds a generic plan to
	// price it, and that plan locks every partition (ALTER FUNCTION drops the cached plans).
	exec(`alter function meaning_vectors_sync(text, text, text) reset plan_cache_mode`)
	if !slices.ContainsFunc(measure("control: a vector write under the default plan cache mode", vectorWrite), func(reading vectorLocks) bool {
		return reading.OtherPartitions >= 31
	}) {
		t.Errorf("control: no vector write under the default plan cache mode locked the other partitions")
	}
	// Control: the statement-level triggers' per-project deletes under the default plan cache mode.
	exec(`alter function meaning_vectors_embedding_delete_stmt() reset plan_cache_mode`)
	exec(`alter function meaning_vectors_embedding_clear_stmt() reset plan_cache_mode`)
	for what, write := range map[string]func(pgx.Tx, int){"a source delete": sourceDelete, "a vector clear": vectorClear} {
		if !slices.ContainsFunc(measure("control: "+what+" under the default plan cache mode", write), func(reading vectorLocks) bool {
			return reading.OtherPartitions >= 31
		}) {
			t.Errorf("control: no run of %s under the default plan cache mode locked the other partitions", what)
		}
	}
}

// forceGenericPlans sets plan_cache_mode = force_generic_plan for db's role in db's database, so
// every connection opened after it plans each prepared statement, and each statement a function
// runs, without its values from its first run, the plan PostgreSQL may keep from a statement's
// sixth run, except where a function sets the mode for its own body. The setting goes with the
// test's database.
func forceGenericPlans(t *testing.T, db *Store) {
	t.Helper()
	execFixture(t, testwait.Context(t), db, "plan_cache_mode = force_generic_plan for the role in this database", `do $$ begin
		execute format('alter role %I in database %I set plan_cache_mode = force_generic_plan', current_user, current_database());
	end $$`)
}

// genericPlanStore is a store over one connection of db's opened after forceGenericPlans, closed
// when t ends; it fails t where that connection does not run under the role's setting.
func genericPlanStore(t *testing.T, db *Store) *Store {
	t.Helper()
	planned := workerStore(t, db)
	var mode string
	if err := planned.Pool.QueryRow(testwait.Context(t), `select current_setting('plan_cache_mode')`).Scan(&mode); err != nil || mode != "force_generic_plan" {
		t.Fatalf("a connection opened after the role's setting runs plan_cache_mode %q (%v), want force_generic_plan", mode, err)
	}
	return planned
}

// defaultPartitionLocks are the modes of the locks tx holds on meaning_vectors_default and its
// indexes.
func defaultPartitionLocks(t *testing.T, tx pgx.Tx) []string {
	t.Helper()
	var modes []string
	if err := tx.QueryRow(testwait.Context(t), `
		select coalesce(array_agg(distinct l.mode order by l.mode), '{}')
		  from pg_locks l left join pg_index i on i.indexrelid = l.relation
		 where l.pid = pg_backend_pid() and l.locktype = 'relation' and l.granted
		   and l.database = (select oid from pg_database where datname = current_database())
		   and coalesce(i.indrelid, l.relation) = 'public.meaning_vectors_default'::regclass`).Scan(&modes); err != nil {
		t.Fatalf("read the transaction's locks of the default partition: %v", err)
	}
	return modes
}

// Under plan_cache_mode = force_generic_plan for the role, each write of meaning_vectors at this
// tree is read for the locks its transaction holds on the default partition, eight times on one
// connection, each run checked to have reached its statement. The functions that name a
// project's partition plan their statements with their values (force_custom_plan), which a
// function's own setting keeps over the role's, so PostgreSQL prunes the default partition at
// plan time and none of their statements locks it; a copy locks only the partition its row goes
// to, and the fill, which sets no mode, writes only copies. Only a delete that names no partition,
// for an owner that is gone, reads every partition and holds the default one ROW EXCLUSIVE:
// meaning_vectors_sync's for a source whose row names no project, an owner repair batch's delete
// phase, and the release before's owner repair. The control shows the reading sees the lock: each
// project-filtered delete under the generic form, its function's plan_cache_mode reset, holds the
// default partition in every run.
func TestUnderGenericPlansOnlyAWriteThatNamesNoPartitionLocksTheDefaultPartition(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "seed LOCK1 and LABL-2", `
		insert into projects (key, name, default_assignee) values ('LOCK1', 'Lock 1', 'alice@d.example');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('LABL-2', 'LABL', 2, 'An issue with no vector', '{"kind":"user","id":"alice"}', '00000002')`)
	attachMeaningVectorPartitions(t, db)
	execFixture(t, ctx, db, "LABL-1's text", `select embeddings_enqueue('issue', 'LABL-1', 'The first text')`)
	execFixture(t, ctx, db, "LABL-1's vector", `update embeddings set embedding = array_fill(0.01::real, array[1536])::vector(1536),
		model = 'test', embedded_hash = content_hash, embedded_at = now() where kind = 'issue' and id = 'LABL-1'`)
	execFixture(t, ctx, db, "the copies the writes remove", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select c.project_key, 'issue', c.id, c.id, 'user', 'test', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::halfvec(1536)
		  from (values ('LOCK1', 'LABL-1'), ('LABL', 'LABL-2'), ('LOCK1', 'LABL-2'), ('LABL', 'GONE-1')) c (project_key, id)`)
	forceGenericPlans(t, db)
	for _, function := range []string{"meaning_vectors_sync(text, text, text)", "meaning_vectors_embedding_delete_stmt()", "meaning_vectors_embedding_clear_stmt()",
		"meaning_vectors_repair_owner_batch(text, text, text, text, integer)", "meaning_vectors_repair_owner(text, text)"} {
		execFixture(t, ctx, db, "ctl-10: the generic form of "+function, `alter function `+function+` reset plan_cache_mode`)
	}
	generic := genericPlanStore(t, db)

	ownerKey := func(owner string) string {
		return `select pg_advisory_xact_lock(hashtextextended('meaning_vectors:issue/` + owner + `', 0))`
	}
	absent := func(partition, id string) string {
		return `not exists (select 1 from ` + partition + ` where kind = 'issue' and id = '` + id + `')`
	}
	present := `exists (select 1 from meaning_vectors_p_labl where kind = 'issue' and id = 'LABL-1')`
	takeCopy := `delete from meaning_vectors_p_labl where kind = 'issue' and id = 'LABL-1'`
	type write struct {
		what       string
		statements func(run int) []string
		reached    string
		locks      bool
		filtered   bool
	}
	fixed := func(statements ...string) func(int) []string { return func(int) []string { return statements } }
	writes := []write{
		{"meaning_vectors_sync's delete and copy of a vector (20261217104501:80, 84)", func(run int) []string {
			return []string{fmt.Sprintf(`update embeddings set embedding = array_fill(%v::real, array[1536])::vector(1536),
				model = 'test', embedded_hash = content_hash where kind = 'issue' and id = 'LABL-1'`, 0.02+float64(run)*0.001)}
		}, `exists (select 1 from meaning_vectors_p_labl v join embeddings e on e.kind = v.kind and e.id = v.id
			where v.kind = 'issue' and v.id = 'LABL-1' and v.embedding = e.embedding::halfvec(1536))`, false, true},
		{"meaning_vectors_sync's delete under the source row's earlier project (20261217104501:74)",
			fixed(`select meaning_vectors_sync('issue', 'LABL-1', 'LOCK1')`), absent("meaning_vectors_p_lock1", "LABL-1"), false, true},
		{"meaning_vectors_sync's deletes for a source holding no vector (20261217104501:60, 63)",
			fixed(`select meaning_vectors_sync('issue', 'LABL-2', 'LOCK1')`),
			absent("meaning_vectors_p_labl", "LABL-2") + " and " + absent("meaning_vectors_p_lock1", "LABL-2"), false, true},
		{"meaning_vectors_sync's delete for a source whose owner is gone and whose row names no project (20261217104501:57)",
			fixed(`select meaning_vectors_sync('issue', 'GONE-1', null)`), absent("meaning_vectors_p_labl", "GONE-1"), true, false},
		{"the source delete's delete of each project's copies (20261216010614:191)",
			fixed(`delete from embeddings where kind = 'issue' and id = 'LABL-1'`), absent("meaning_vectors_p_labl", "LABL-1"), false, true},
		{"the vector clear's delete of each project's copies (20261216010614:267)",
			fixed(`update embeddings set embedding = null, model = null where kind = 'issue' and id = 'LABL-1'`), absent("meaning_vectors_p_labl", "LABL-1"), false, true},
		{"an owner repair batch's delete phase for an owner whose project is known (20261218025452:77, 86)",
			fixed(ownerKey("LABL-1"), `select * from meaning_vectors_repair_owner_batch('issue', 'LABL-1', 'delete', null, 100)`),
			absent("meaning_vectors_p_lock1", "LABL-1"), false, true},
		{"an owner repair batch's insert phase (20261218025452:133)",
			fixed(takeCopy, ownerKey("LABL-1"), `select * from meaning_vectors_repair_owner_batch('issue', 'LABL-1', 'insert', null, 100)`),
			present, false, false},
		{"an owner repair batch's delete phase for an owner that is gone (20261218025452:94, 102)",
			fixed(ownerKey("GONE-1"), `select * from meaning_vectors_repair_owner_batch('issue', 'GONE-1', 'delete', null, 100)`),
			absent("meaning_vectors_p_labl", "GONE-1"), true, false},
		{"the fill's copy (20261216010614:356)",
			fixed(takeCopy, `update meaning_vectors_fill set kind = 'issue', id = '', done = false, paused = false, requires_backup = false`,
				`select * from meaning_vectors_fill_batch(100)`), present, false, false},
		{"the release before's owner repair of an owner whose project is known (20261216010614:408, 414)",
			fixed(`select meaning_vectors_repair_owner('issue', 'LABL-1')`), absent("meaning_vectors_p_lock1", "LABL-1"), false, true},
		{"the release before's owner repair of an owner that is gone (20261216010614:400)",
			fixed(`select meaning_vectors_repair_owner('issue', 'GONE-1')`), absent("meaning_vectors_p_labl", "GONE-1"), true, false},
	}
	read := func(what string, w write) [][]string {
		t.Helper()
		var readings [][]string
		for run := range 8 {
			tx, err := generic.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, statement := range w.statements(run) {
				if _, err := tx.Exec(ctx, statement); err != nil {
					t.Fatalf("%s: %s: %v", what, statement, err)
				}
			}
			var reached bool
			if err := tx.QueryRow(ctx, `select `+w.reached).Scan(&reached); err != nil || !reached {
				t.Fatalf("%s, run %d: its effect (%s) is %t, %v; want it seen, so the run reached the statement", what, run, w.reached, reached, err)
			}
			readings = append(readings, defaultPartitionLocks(t, tx))
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("%s: the default partition's locks of each run under generic plans: %v", what, readings)
		return readings
	}
	for _, w := range writes {
		for run, modes := range read(w.what, w) {
			if holds := slices.Contains(modes, "RowExclusiveLock"); w.locks != holds || !w.locks && len(modes) != 0 {
				t.Errorf("%s held %v on the default partition in run %d under generic plans; want ROW EXCLUSIVE %t", w.what, modes, run, w.locks)
			}
		}
	}

	// Control: the generic form, each function's own plan_cache_mode reset (ALTER FUNCTION drops
	// its cached plans), plans each project-filtered delete under the role's setting, and that
	// plan locks every partition.
	for _, function := range []string{
		"meaning_vectors_sync(text, text, text)",
		"meaning_vectors_embedding_delete_stmt()",
		"meaning_vectors_embedding_clear_stmt()",
		"meaning_vectors_repair_owner_batch(text, text, text, text, integer)",
		"meaning_vectors_repair_owner(text, text)",
	} {
		execFixture(t, ctx, db, "the generic form of "+function, `alter function `+function+` reset plan_cache_mode`)
	}
	for _, w := range writes {
		if !w.filtered {
			continue
		}
		for run, modes := range read("control: "+w.what, w) {
			if !slices.Contains(modes, "RowExclusiveLock") {
				t.Errorf("control: %s held %v on the default partition in run %d under its generic form, want ROW EXCLUSIVE", w.what, modes, run)
			}
		}
	}
}
