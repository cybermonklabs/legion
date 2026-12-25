package refs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const blockRefListedFunction = "block_ref_listed(text[], text)"

func cloneBacklinkBuild(build *backlinkBuild) *backlinkBuild {
	changed := *build
	changed.nodeKinds = slices.Clone(build.nodeKinds)
	changed.relations, changed.views, changed.functions = slices.Clone(build.relations), slices.Clone(build.views), slices.Clone(build.functions)
	changed.credentials = maps.Clone(build.credentials)
	changed.visibility = maps.Clone(build.visibility)
	changed.definitions = maps.Clone(build.definitions)
	return &changed
}

func backlinkDefinitionIn(t *testing.T, q store.Queryer, build *backlinkBuild) BacklinkDefinition {
	t.Helper()
	catalog, err := readBacklinkCatalog(context.Background(), q, build, "")
	if err != nil {
		t.Fatal(err)
	}
	definition, err := backlinkDefinitionOf(build, catalog.fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	return definition
}

func changedFunctionDefinition(t *testing.T, q store.Queryer, signature, marker string) string {
	t.Helper()
	var definition string
	if err := q.QueryRow(context.Background(), `select pg_catalog.pg_get_functiondef(pg_catalog.to_regprocedure('public.' || $1))`, signature).Scan(&definition); err != nil {
		t.Fatalf("read the definition of %s: %v", signature, err)
	}
	changed := strings.Replace(definition, "AS $function$\n", "AS $function$\n-- "+marker+"\n", 1)
	if changed == definition {
		t.Fatalf("the definition of %s has no body to change:\n%s", signature, definition)
	}
	return changed
}

func installedDefinitionMD5(t *testing.T, q store.Queryer, signature string) string {
	t.Helper()
	var sum string
	if err := q.QueryRow(context.Background(), `select pg_catalog.md5(pg_catalog.pg_get_functiondef(pg_catalog.to_regprocedure('public.' || $1)))`, signature).Scan(&sum); err != nil {
		t.Fatalf("read the md5 of %s's definition: %v", signature, err)
	}
	return sum
}

const countedColumnTypeMigration = `
	create domain public.block_ref_artifact as uuid;
	alter table public.block_refs alter column artifact_id type public.block_ref_artifact`

// For each input the check reads the definition before and after a change
// of that input alone, the catalog's changes in a transaction of their own that rolls back, and
// requires the two identities to differ. The build's part: the statement, the node kinds, a
// relation of the lists, the name of the catalog rows function, the visibility predicate the arms
// render, the credential the author rule binds for one of its branches, and a statement of the
// code the credential rule runs, the author rule's (credential-rule) and the login fold's
// (login-normalization), each while every actor's credential stays what it was. The catalog's
// part: the type of a column the statement reads, the body of a function it calls, the query of a
// view in the lists (the check's own fixture view, since the statement reads none), and a mark
// trigger's text and its function's.
func TestDefinitionChanges(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	base := thisBacklinkBuild()
	buildOnly := func(change func(t *testing.T, changed *backlinkBuild)) func(t *testing.T, tx pgx.Tx) (BacklinkDefinition, BacklinkDefinition) {
		return func(t *testing.T, tx pgx.Tx) (BacklinkDefinition, BacklinkDefinition) {
			changed := cloneBacklinkBuild(base)
			change(t, changed)
			return backlinkDefinitionIn(t, tx, base), backlinkDefinitionIn(t, tx, changed)
		}
	}
	catalogOnly := func(what, statement string) func(t *testing.T, tx pgx.Tx) (BacklinkDefinition, BacklinkDefinition) {
		return func(t *testing.T, tx pgx.Tx) (BacklinkDefinition, BacklinkDefinition) {
			before := backlinkDefinitionIn(t, tx, base)
			execFixture(t, tx, what, statement)
			return before, backlinkDefinitionIn(t, tx, base)
		}
	}
	ruleStatement := func(file, old, replacement string) func(t *testing.T, changed *backlinkBuild) {
		return func(t *testing.T, changed *backlinkBuild) {
			changed.credentialRule = credentialRuleOf(t, credentialRuleOverlay(t, nil, file, old, replacement))
			if credentials := backlinkCredentials(); !maps.Equal(credentials, base.credentials) {
				t.Fatalf("the credentials moved from %v to %v: the case would change more than the source", base.credentials, credentials)
			}
		}
	}
	for _, c := range []struct {
		name   string
		change func(t *testing.T, tx pgx.Tx) (BacklinkDefinition, BacklinkDefinition)
	}{
		{"statement", buildOnly(func(t *testing.T, changed *backlinkBuild) {
			changed.statement = strings.Replace(base.statement, "count(*)::int", "count(1)::int", 1)
			if changed.statement == base.statement {
				t.Fatal("the statement counts no count(*)::int to change")
			}
		})},
		{"node-kinds", buildOnly(func(t *testing.T, changed *backlinkBuild) {
			changed.nodeKinds = append(changed.nodeKinds, "backlink_definition_kind")
		})},
		{"relation", buildOnly(func(t *testing.T, changed *backlinkBuild) {
			changed.relations = append(changed.relations, "projects:key")
		})},
		{"catalog-rows-function", buildOnly(func(t *testing.T, changed *backlinkBuild) {
			changed.catalogRowsFunction = "issue_backlink_count_catalog_rows_000000000000"
		})},
		{"keys-function", buildOnly(func(t *testing.T, changed *backlinkBuild) {
			changed.keysFunction = "issue_backlink_count_keys_000000000000"
		})},
		{"column", catalogOnly("change the type of block_refs.artifact_id, which the statement reads", countedColumnTypeMigration)},
		{"function-body", func(t *testing.T, tx pgx.Tx) (BacklinkDefinition, BacklinkDefinition) {
			return catalogOnly("replace block_ref_listed's body", changedFunctionDefinition(t, tx, blockRefListedFunction, "the check's change"))(t, tx)
		}},
		{"view", func(t *testing.T, tx pgx.Tx) (BacklinkDefinition, BacklinkDefinition) {
			execFixture(t, tx, "make the fixture view", `create view public.backlink_definition_fixture as select key from public.issues where parent_key is null`)
			withView := cloneBacklinkBuild(base)
			withView.views = []string{"backlink_definition_fixture"}
			before := backlinkDefinitionIn(t, tx, withView)
			execFixture(t, tx, "replace only the fixture view's filter", `
				create or replace view public.backlink_definition_fixture as select key from public.issues where parent_key is not null`)
			return before, backlinkDefinitionIn(t, tx, withView)
		}},
		{"visibility-predicate", buildOnly(func(t *testing.T, changed *backlinkBuild) {
			changed.visibility["row"] = fmt.Sprint(changed.visibility["row"]) + " and true"
		})},
		{"credential-branch", buildOnly(func(t *testing.T, changed *backlinkBuild) {
			changed.credentials["proved-unowned-session"] = `{"kind":"session","id":"another"}`
		})},
		{"credential-rule", buildOnly(ruleStatement("internal/dispatch/graphstore/author.go", "\treturn encoded\n", "\treturn any(encoded)\n"))},
		{"login-normalization", buildOnly(ruleStatement("internal/fold/fold.go", "b[j] += 'a' - 'A'", "b[j] += 32"))},
		{"trigger-text", catalogOnly("give refs' delete mark a when clause", `
			create or replace trigger issue_backlink_mark_refs_delete after delete on public.refs
			referencing old table as old_rows
			for each statement when (pg_catalog.current_setting('dispatch.never_set', true) is null)
			execute function public.issue_backlink_mark_refs()`)},
		{"trigger-function", func(t *testing.T, tx pgx.Tx) (BacklinkDefinition, BacklinkDefinition) {
			return catalogOnly("replace refs' mark function", changedFunctionDefinition(t, tx, "issue_backlink_mark_refs()", "the check's change"))(t, tx)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the change: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			before, after := c.change(t, tx)
			if before.ID == after.ID {
				t.Errorf("the definition stayed %s across the change", before.ID)
			}
		})
	}
}

// TestIdenticalSchemasInTwoDatabasesHaveOneDefinition holds the identity to names and no catalog
// oid: two databases the build migrated alike, each with a process of its own, register one
// definition, of one build's part and one catalog's part.
func TestIdenticalSchemasInTwoDatabasesHaveOneDefinition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var definitions []BacklinkDefinition
	for _, database := range []*store.Store{storetest.Open(t), storetest.Open(t)} {
		identity := NewBacklinkIdentity(database.Pool, "backlink-test", slog.New(slog.DiscardHandler))
		if err := identity.Refresh(ctx); err != nil {
			t.Fatalf("register the definition: %v", err)
		}
		definition, ok := identity.Current()
		if !ok {
			t.Fatal("the process holds no definition over a database its own build migrated")
		}
		var registered string
		if err := database.Pool.QueryRow(ctx, `select id from issue_backlink_count_definitions where catalog_fingerprint = $1`, definition.Catalog).Scan(&registered); err != nil {
			t.Fatalf("read the registered definition: %v", err)
		}
		if registered != definition.ID {
			t.Errorf("the database registers %s, and the process holds %s", registered, definition.ID)
		}
		definitions = append(definitions, definition)
	}
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(definitions[0].ID) {
		t.Errorf("the definition's id %q is no sha256 in lower-case hex", definitions[0].ID)
	}
	if definitions[0].ID != definitions[1].ID || definitions[0].Build != definitions[1].Build || definitions[0].Catalog != definitions[1].Catalog {
		t.Errorf("two databases of one schema hold the definitions %+v and %+v", definitions[0], definitions[1])
	}
}

// TestTheBuildsExpectedDefinitionsAreCurrent holds the md5s the build carries
// (backlinkCountDefinitions) to its own migrations: over a database they migrated, each listed
// function's and view's installed definition has the md5 the build names, and it names no other
// object. Its control is a migration that changes block_ref_listed's body with the md5 left as it
// was, which the same comparison names.
func TestTheBuildsExpectedDefinitionsAreCurrent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	build := thisBacklinkBuild()
	listed := slices.Sorted(slices.Values(slices.Concat(build.views, build.functions)))
	if named := slices.Sorted(maps.Keys(backlinkCountDefinitions)); !slices.Equal(named, listed) {
		t.Errorf("the build names the md5s of %q, and its lists name %q", named, listed)
	}
	catalog, err := readBacklinkCatalog(ctx, database.Pool, build, "")
	if err != nil {
		t.Fatal(err)
	}
	if differ := build.unverifiable(catalog); len(differ) > 0 {
		t.Errorf("the installed definitions of %q are not the ones the build names: the database holds the md5s %v", differ, catalog.installed)
	}
	t.Run("control", func(t *testing.T) {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the migration: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		execFixture(t, tx, "replace block_ref_listed's body", changedFunctionDefinition(t, tx, blockRefListedFunction, "a later migration's body"))
		catalog, err := readBacklinkCatalog(ctx, tx, build, "")
		if err != nil {
			t.Fatal(err)
		}
		if differ := build.unverifiable(catalog); !slices.Equal(differ, []string{blockRefListedFunction}) {
			t.Errorf("after block_ref_listed's body changed, the comparison names %q, want %s alone", differ, blockRefListedFunction)
		}
	})
}

type backlinkProcess struct {
	identity *BacklinkIdentity
	logs     *logtest.Buffer
}

func newBacklinkProcess(t *testing.T, database *store.Store, name string, build *backlinkBuild) *backlinkProcess {
	t.Helper()
	logs := &logtest.Buffer{}
	process := &backlinkProcess{identity: newBacklinkIdentity(database.Pool, name, slog.New(slog.NewTextHandler(logs, nil)), build), logs: logs}
	process.refresh(t)
	return process
}

func (p *backlinkProcess) refresh(t *testing.T) {
	t.Helper()
	if err := p.identity.Refresh(context.Background()); err != nil {
		t.Fatalf("keep the process's definition current: %v", err)
	}
}

func (p *backlinkProcess) current(t *testing.T) BacklinkDefinition {
	t.Helper()
	definition, ok := p.identity.Current()
	if !ok {
		t.Fatalf("the process holds no definition; its lines:\n%s", p.logs.String())
	}
	return definition
}

func (p *backlinkProcess) fill(t *testing.T, database *store.Store) *BacklinkWorker {
	t.Helper()
	worker := p.identity.worker(p.current(t))
	fillToTheEnd(t, worker)
	settleBacklinks(t, database, worker)
	return worker
}

func fillToTheEnd(t *testing.T, worker *BacklinkWorker) {
	t.Helper()
	var failure error
	testwait.Eventually(t, "the fill to end", func() bool {
		round, err := worker.fill(context.Background(), 1)
		if err != nil {
			failure = err
			return true
		}
		return round.ended
	})
	if failure != nil {
		t.Fatalf("a round of the fill failed: %v", failure)
	}
}

func applyBacklinkTestMigration(t *testing.T, database *store.Store, version int64, statements string) {
	t.Helper()
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, fmt.Sprintf("apply migration %d", version), statements)
		execFixture(t, tx, fmt.Sprintf("record migration %d", version), `insert into schema_migrations (version) values ($1)`, version)
	})
}

func newestMigration(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var version int64
	if err := database.Pool.QueryRow(context.Background(), `select max(version) from schema_migrations`).Scan(&version); err != nil {
		t.Fatalf("read the newest migration: %v", err)
	}
	return version
}

func freeMigrationBelow(t *testing.T, database *store.Store, version int64) int64 {
	t.Helper()
	var free int64
	if err := database.Pool.QueryRow(context.Background(), `
		select max(v) from pg_catalog.generate_series($1::bigint - 1000, $1::bigint - 1) v where not exists (select 1 from schema_migrations where version = v)
	`, version).Scan(&free); err != nil {
		t.Fatalf("find a migration number below %d: %v", version, err)
	}
	return free
}

func requireStoredRead(t *testing.T, database *store.Store, issue, definition string, stored bool, when string) {
	t.Helper()
	read, err := ReadStoredBacklinkCount(context.Background(), database.Pool, issue, BacklinkDefinition{ID: definition}, model.Actor{})
	if err != nil {
		t.Fatalf("the stored read of %s %s: %v", issue, when, err)
	}
	switch q := baseBacklinkCount(t, database.Pool, issue, nil); {
	case stored && (!read.Stored || read.Count != q):
		t.Errorf("%s the stored read of %s under %s answers %s, want the stored count Q(NULL) = %d", when, issue, definition, storedReadText(read), q)
	case !stored && read.Stored:
		t.Errorf("%s the stored read of %s under %s answers the stored count %d, want none", when, issue, definition, read.Count)
	}
}

type backlinkGuardCalls struct {
	catalogRows, fingerprint int64
}

func storedBacklinkReadAndGuardCalls(t *testing.T, database *store.Store, issue, definition string) (StoredBacklinkCount, backlinkGuardCalls) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect to count the stored read's guard calls: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if _, err := conn.Exec(ctx, `set track_functions = 'all'`); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "42501" {
			testdb.SkipOutsideCI(t, "the test database's login, %s, may not set track_functions: %v", conn.Config().User, err)
		}
		t.Fatalf("count SQL function calls: %v", err)
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the stored read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	guardCalls := func(when string) backlinkGuardCalls {
		t.Helper()
		var calls backlinkGuardCalls
		if err := tx.QueryRow(ctx, `
			select coalesce(sum(calls) filter (where funcname = $1), 0)::bigint,
				coalesce(sum(calls) filter (where funcname = 'issue_backlink_count_fingerprint_of'), 0)::bigint
			from pg_stat_xact_user_functions where schemaname = 'public'`, backlinkCatalogRowsFunction.name).Scan(&calls.catalogRows, &calls.fingerprint); err != nil {
			t.Fatalf("read the guard's calls %s the stored read: %v", when, err)
		}
		return calls
	}
	before := guardCalls("before")
	read, err := ReadStoredBacklinkCount(ctx, tx, issue, BacklinkDefinition{ID: definition}, model.Actor{})
	if err != nil {
		t.Fatalf("read the stored backlink count of %s: %v", issue, err)
	}
	after := guardCalls("after")
	return read, backlinkGuardCalls{catalogRows: after.catalogRows - before.catalogRows, fingerprint: after.fingerprint - before.fingerprint}
}

func storedReadText(read StoredBacklinkCount) string {
	if !read.Stored {
		return "no stored count"
	}
	return fmt.Sprintf("the stored count %d", read.Count)
}

func requireTheLiveStatementIsQ(t *testing.T, database *store.Store, issue, when string) {
	t.Helper()
	counts, err := BacklinkCounts(context.Background(), database.Pool, model.Actor{}, "issue", []string{issue}, nil)
	if err != nil {
		t.Fatalf("count %s live %s: %v", issue, when, err)
	}
	if q := baseBacklinkCount(t, database.Pool, issue, nil); counts[issue] != q {
		t.Errorf("%s the live statement counts %s %d, want Q(NULL) = %d", when, issue, counts[issue], q)
	}
}

// TestAProcessAcrossACatalogChange holds a running process's definition across a migration that
// commits while the process is alive with its identity loop held, as one process of a roll sees
// the other's migration: in a database of its own with the correctness seed, the process has
// registered and filled its definition, and ACME-2's count is stored.
//
//   - counted-function-newer-migration and counted-function-lower-numbered-after-higher: a
//     migration, numbered above the newest applied or below it and applied after it, replaces
//     block_ref_listed's body. At once the stored read misses and the live statement counts
//     Q(NULL); the process's next count is not stored; once its identity refreshes it logs
//     `definition unverifiable` naming block_ref_listed, once, holds no definition and so counts
//     and fills nothing; and a second process, whose build carries the new body's md5, registers,
//     fills and answers the stored count.
//   - helper-only-after-body-change: a first migration makes block_ref_listed call a new helper
//     and a second changes only that helper; the process answers no stored count after either.
//   - counted-column-type: a migration changes the type of a column the statement reads; the
//     process misses at once, and once its identity refreshes registers the definition over the
//     new catalog, fills it and answers.
//   - unread-column-type-kept, unrelated-table and unread-column: a migration changes the type of a
//     column of a counted relation the statement does not read, makes an unrelated table, or adds
//     to issues a column the statement does not read; the stored count is still answered, and a
//     refresh keeps the definition and writes no `definition unverifiable` line.
func TestAProcessAcrossACatalogChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	running := func(t *testing.T) (*store.Store, markSeed, *backlinkProcess, BacklinkDefinition, *BacklinkWorker) {
		t.Helper()
		database := storetest.Open(t)
		seed := newBacklinkSeed(t, database)
		process := newBacklinkProcess(t, database, "backlink-first", thisBacklinkBuild())
		worker := process.fill(t, database)
		definition := process.current(t)
		requireStoredRead(t, database, "ACME-2", definition.ID, true, "before the migration,")
		return database, seed, process, definition, worker
	}
	requireKept := func(t *testing.T, statements string) {
		t.Helper()
		database, _, process, definition, _ := running(t)
		applyBacklinkTestMigration(t, database, newestMigration(t, database)+1, statements)
		requireStoredRead(t, database, "ACME-2", definition.ID, true, "after the migration,")
		process.refresh(t)
		if after := process.current(t); after.ID != definition.ID {
			t.Errorf("the refresh moved the process's definition from %s to %s", definition.ID, after.ID)
		}
		requireStoredRead(t, database, "ACME-2", definition.ID, true, "after the refresh,")
		if lines := process.logs.Lines("definition unverifiable"); lines != "" {
			t.Errorf("the process logged an object it cannot verify:\n%s", lines)
		}
	}
	countedFunction := func(t *testing.T, version func(database *store.Store) int64) {
		t.Helper()
		database, seed, process, definition, worker := running(t)
		applyBacklinkTestMigration(t, database, version(database), changedFunctionDefinition(t, database.Pool, blockRefListedFunction, "a later migration's body"))
		requireStoredRead(t, database, "ACME-2", definition.ID, false, "once the migration committed,")
		requireTheLiveStatementIsQ(t, database, "ACME-2", "once the migration committed,")
		before := storedBacklinkParts(t, database.Pool, "ACME-2", definition.ID)
		citeFromTheComment(t, database, seed, "ACME-2")
		if _, err := worker.Pass(ctx); !errors.Is(err, ErrBacklinkCatalogMoved) {
			t.Errorf("the process's next pass answers %v, want its count refused (ErrBacklinkCatalogMoved)", err)
		}
		if after := storedBacklinkParts(t, database.Pool, "ACME-2", definition.ID); !maps.Equal(after, before) {
			t.Errorf("the process's next count stored ACME-2's parts %v over %v", after, before)
		}
		process.refresh(t)
		process.refresh(t)
		if lines := process.logs.Lines("definition unverifiable"); strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "block_ref_listed") ||
			!strings.Contains(lines, "process=backlink-first") {
			t.Errorf("after two refreshes the process logged\n%s\nwant one `definition unverifiable` line naming the process and block_ref_listed", lines)
		}
		if held, ok := process.identity.Current(); ok {
			t.Errorf("the process holds the definition %s over a body it cannot verify", held.ID)
		}
		requireStoredRead(t, database, "ACME-2", definition.ID, false, "once the identity refreshed,")
		var registered int
		if err := database.Pool.QueryRow(ctx, `select count(*) from issue_backlink_count_definitions`).Scan(&registered); err != nil {
			t.Fatal(err)
		}
		if registered != 1 {
			t.Errorf("%d definitions are registered once the identity refreshed, want the process's first alone", registered)
		}

		matching := cloneBacklinkBuild(thisBacklinkBuild())
		matching.definitions[blockRefListedFunction] = installedDefinitionMD5(t, database.Pool, blockRefListedFunction)
		second := newBacklinkProcess(t, database, "backlink-second", matching)
		next := second.fill(t, database)
		if next.Definition == definition.ID {
			t.Errorf("the second process registered the first's definition %s over a changed catalog", definition.ID)
		}
		requireStoredRead(t, database, "ACME-2", next.Definition, true, "once the second process filled,")
		requireBacklinkCountsAreQ(t, database, next.Definition, backlinkReaders)
	}
	// Subtests run in turn, since CI's cap on a test's time counts a parallel subtest's wait for a slot.
	t.Run("counted-function-newer-migration", func(t *testing.T) {
		countedFunction(t, func(database *store.Store) int64 { return newestMigration(t, database) + 1 })
	})
	t.Run("counted-function-lower-numbered-after-higher", func(t *testing.T) {
		countedFunction(t, func(database *store.Store) int64 {
			return freeMigrationBelow(t, database, newestMigration(t, database))
		})
	})
	t.Run("helper-only-after-body-change", func(t *testing.T) {
		database, _, process, definition, _ := running(t)
		newest := newestMigration(t, database)
		applyBacklinkTestMigration(t, database, newest+1, `
			create function public.backlink_listed_helper(to_types text[], to_id text) returns boolean language sql stable as $$
			  select $1 is null or not exists (select 1 from document_blocks t where t.node_id = $2 and not (t.type = any($1)))
			$$;
			create or replace function public.block_ref_listed(to_types text[], to_id text) returns boolean language sql stable as $$
			  select public.backlink_listed_helper($1, $2)
			$$`)
		requireStoredRead(t, database, "ACME-2", definition.ID, false, "after the first migration,")
		process.refresh(t)
		if held, ok := process.identity.Current(); ok {
			t.Errorf("after the first migration the process holds the definition %s", held.ID)
		}
		applyBacklinkTestMigration(t, database, newest+2, `
			create or replace function public.backlink_listed_helper(to_types text[], to_id text) returns boolean language sql stable as $$
			  select to_types is null or not exists (select 1 from document_blocks t where t.node_id = to_id and not (t.type = any(to_types)))
			$$`)
		requireStoredRead(t, database, "ACME-2", definition.ID, false, "after the second migration,")
		process.refresh(t)
		if held, ok := process.identity.Current(); ok {
			t.Errorf("after the second migration the process holds the definition %s", held.ID)
			requireStoredRead(t, database, "ACME-2", held.ID, false, "after the second migration,")
		}
	})
	t.Run("unread-column-type-kept", func(t *testing.T) {
		requireKept(t, `alter table public.document_blocks alter column excerpt type character varying(100000)`)
	})
	t.Run("counted-column-type", func(t *testing.T) {
		database, seed, process, definition, worker := running(t)
		applyBacklinkTestMigration(t, database, newestMigration(t, database)+1, countedColumnTypeMigration)
		requireStoredRead(t, database, "ACME-2", definition.ID, false, "once the migration committed,")
		citeFromTheComment(t, database, seed, "ACME-2")
		if _, err := worker.Pass(ctx); !errors.Is(err, ErrBacklinkCatalogMoved) {
			t.Errorf("the process's next pass answers %v, want its count refused (ErrBacklinkCatalogMoved)", err)
		}
		process.refresh(t)
		next := process.current(t)
		if next.ID == definition.ID || next.Catalog == definition.Catalog {
			t.Errorf("after the refresh the process holds %+v, want the definition over the new catalog", next)
		}
		if lines := process.logs.Lines("definition unverifiable"); lines != "" {
			t.Errorf("the process logged an object it cannot verify:\n%s", lines)
		}
		refilled := process.fill(t, database)
		requireStoredRead(t, database, "ACME-2", refilled.Definition, true, "once the process filled again,")
		requireBacklinkCountsAreQ(t, database, refilled.Definition, backlinkReaders)
	})
	t.Run("unrelated-table", func(t *testing.T) {
		requireKept(t, `create table public.backlink_unrelated (id int primary key)`)
	})
	t.Run("unread-column", func(t *testing.T) {
		requireKept(t, `alter table public.issues add column backlink_unread text`)
	})
}

func registeredCatalogRows(t *testing.T, q store.Queryer, definition string) (stamp, version string) {
	t.Helper()
	if err := q.QueryRow(context.Background(), `
		select catalog_rows, xmin::text from issue_backlink_count_definitions where id = $1
	`, definition).Scan(&stamp, &version); err != nil {
		t.Fatalf("read the catalog row stamp of %s: %v", definition, err)
	}
	return stamp, version
}

// TestACatalogRowChangeKeepsTheDefinitionAndCounts recreates a counted function with its exact
// text in a separate committed transaction. Only its catalog row version changes: reads answer
// the original stored count through the fingerprint before the refresh and through G2 before the
// recreation and after the refresh, without a worker pass, a refill or a wake. The owed write keeps
// that stored value distinct from live.
func TestACatalogRowChangeKeepsTheDefinitionAndCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	process := newBacklinkProcess(t, database, "backlink-catalog-rows", thisBacklinkBuild())
	process.fill(t, database)
	definition := process.current(t)
	before := storedBacklinkRows(t, database.Pool, "ACME-2", definition.ID)
	started, ended := fillTimes(t, database, definition.ID)
	if started.IsZero() || ended.IsZero() {
		t.Fatal("the fixture's fill has not ended")
	}
	stamp, _ := registeredCatalogRows(t, database.Pool, definition.ID)
	process.identity.marksRegistered.clear()
	process.identity.fillRegistered.clear()
	process.identity.released.clear()
	citeFromTheComment(t, database, seed, "ACME-2")
	if q := baseBacklinkCount(t, database.Pool, "ACME-2", nil); q == before[""].count {
		t.Fatal("the owed write did not distinguish the stored count from live")
	}
	requireRead := func(wantCalls int64, when string) {
		t.Helper()
		read, calls := storedBacklinkReadAndGuardCalls(t, database, "ACME-2", definition.ID)
		if !read.Stored || read.Count != before[""].count {
			t.Errorf("%s the read answers %+v, want the original stored count %d", when, read, before[""].count)
		}
		if calls.fingerprint != wantCalls {
			t.Errorf("%s the stored read called issue_backlink_count_fingerprint_of %d times, want %d", when, calls.fingerprint, wantCalls)
		}
	}
	requireRead(0, "before the identical-text recreation,")

	var text, version string
	if err := database.Pool.QueryRow(ctx, `
		select pg_catalog.pg_get_functiondef(p.oid), p.xmin::text from pg_catalog.pg_proc p
		where p.oid = pg_catalog.to_regprocedure('public.' || $1)
	`, blockRefListedFunction).Scan(&text, &version); err != nil {
		t.Fatalf("read the counted function: %v", err)
	}
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "recreate the counted function with exactly its installed text", text)
	})
	var recreated string
	if err := database.Pool.QueryRow(ctx, `
		select p.xmin::text from pg_catalog.pg_proc p
		where p.oid = pg_catalog.to_regprocedure('public.' || $1)
	`, blockRefListedFunction).Scan(&recreated); err != nil {
		t.Fatal(err)
	}
	if recreated == version {
		t.Fatal("recreating the function did not move its catalog row version")
	}
	if after := backlinkDefinitionIn(t, database.Pool, thisBacklinkBuild()); after.ID != definition.ID || after.Catalog != definition.Catalog {
		t.Fatalf("identical function text changed the full fingerprint or identity: before %+v, after %+v", definition, after)
	}
	requireRead(1, "after the identical-text recreation and before the refresh,")
	requireTheLiveStatementIsQ(t, database, "ACME-2", "before the refresh,")

	process.refresh(t)
	if after := process.current(t); after.ID != definition.ID || after.Catalog != definition.Catalog {
		t.Errorf("the refresh moved the definition from %+v to %+v", definition, after)
	}
	moved, rowVersion := registeredCatalogRows(t, database.Pool, definition.ID)
	if moved == stamp {
		t.Error("the refresh did not store the moved G2 stamp")
	}
	requireRead(0, "after one refresh,")
	if after := storedBacklinkRows(t, database.Pool, "ACME-2", definition.ID); !maps.EqualFunc(before, after, backlinkStoredRow.equal) {
		t.Errorf("the refresh changed stored parts or generations: before %v, after %v", before, after)
	}
	if start, end := fillTimes(t, database, definition.ID); !start.Equal(started) || !end.Equal(ended) {
		t.Errorf("the refresh moved fill progress from (%s, %s) to (%s, %s)", started, ended, start, end)
	}
	if len(process.identity.marksRegistered)+len(process.identity.fillRegistered)+len(process.identity.released) != 0 {
		t.Error("refreshing only the stamp woke a worker loop")
	}
	if lines := process.logs.Lines("definition registered"); strings.Count(lines, "\n") != 1 {
		t.Errorf("refreshing only the stamp registered a definition again:\n%s", lines)
	}
	if lines := process.logs.Lines("definition unverifiable"); lines != "" {
		t.Errorf("identical function text became unverifiable:\n%s", lines)
	}
	var definitions int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issue_backlink_count_definitions`).Scan(&definitions); err != nil {
		t.Fatal(err)
	}
	if definitions != 1 {
		t.Errorf("the refresh left %d definitions, want the original alone", definitions)
	}
	process.refresh(t)
	if _, unchanged := registeredCatalogRows(t, database.Pool, definition.ID); unchanged != rowVersion {
		t.Error("an unchanged-catalog refresh rewrote the definition row")
	}
}

// TestStartupRefreshRepairsTheCatalogRowStamp holds the pre-serving Refresh to a persisted stamp
// that no longer describes the database. A fresh identity repairs it on re-registration, retaining
// the definition, every stored part and its generation, and the completed fill, without a recount.
// Its first read uses G2 without calling the full fingerprint.
func TestStartupRefreshRepairsTheCatalogRowStamp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	first := newBacklinkProcess(t, database, "backlink-before-restart", thisBacklinkBuild())
	first.fill(t, database)
	definition := first.current(t)
	before := storedBacklinkRows(t, database.Pool, "ACME-2", definition.ID)
	started, ended := fillTimes(t, database, definition.ID)
	stamp, _ := registeredCatalogRows(t, database.Pool, definition.ID)
	citeFromTheComment(t, database, seed, "ACME-2")
	if q := baseBacklinkCount(t, database.Pool, "ACME-2", nil); q == before[""].count {
		t.Fatal("the owed write did not distinguish the stored count from live")
	}
	if _, err := database.Pool.Exec(ctx, `
		update issue_backlink_count_definitions set catalog_rows = 'stale-at-startup' where id = $1
	`, definition.ID); err != nil {
		t.Fatal(err)
	}

	fresh := newBacklinkProcess(t, database, "backlink-after-restart", thisBacklinkBuild())
	if after := fresh.current(t); after.ID != definition.ID || after.Catalog != definition.Catalog {
		t.Errorf("startup changed the definition from %+v to %+v", definition, after)
	}
	if repaired, _ := registeredCatalogRows(t, database.Pool, definition.ID); repaired != stamp || repaired == "stale-at-startup" {
		t.Errorf("startup kept the stamp %q, want the current stamp %q before its first serving read", repaired, stamp)
	}
	read, calls := storedBacklinkReadAndGuardCalls(t, database, "ACME-2", fresh.current(t).ID)
	if !read.Stored || read.Count != before[""].count {
		t.Errorf("the first read after startup answers %+v, want the original stored count %d", read, before[""].count)
	}
	if calls.fingerprint != 0 {
		t.Errorf("the first read after startup called issue_backlink_count_fingerprint_of %d times, want 0", calls.fingerprint)
	}
	if after := storedBacklinkRows(t, database.Pool, "ACME-2", definition.ID); !maps.EqualFunc(before, after, backlinkStoredRow.equal) {
		t.Errorf("startup changed stored parts or generations: before %v, after %v", before, after)
	}
	if start, end := fillTimes(t, database, definition.ID); !start.Equal(started) || !end.Equal(ended) {
		t.Errorf("startup moved fill progress from (%s, %s) to (%s, %s)", started, ended, start, end)
	}
	var definitions int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issue_backlink_count_definitions`).Scan(&definitions); err != nil {
		t.Fatal(err)
	}
	if definitions != 1 {
		t.Errorf("startup left %d definitions, want the original alone", definitions)
	}
}

// TestAStoredReadThatFindsNoCountComputesNoCatalogGuard holds the stored read's guard to the reads
// that find the issue's count row. With the definition's stamp made stale, any evaluation of the
// guard calls G2's function (backlinkCatalogRowsFunction) and falls through to
// issue_backlink_count_fingerprint_of, and the read counts the calls of both: before the fill the
// read finds no count and calls neither, and once the fill stored the count the read calls each
// once and answers the count, as every stored read did before.
func TestAStoredReadThatFindsNoCountComputesNoCatalogGuard(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	newBacklinkSeed(t, database)
	process := newBacklinkProcess(t, database, "backlink-guard-on-a-miss", thisBacklinkBuild())
	definition := process.current(t)
	staleStamp := func() {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `
			update issue_backlink_count_definitions set catalog_rows = 'stale' where id = $1
		`, definition.ID); err != nil {
			t.Fatal(err)
		}
	}

	staleStamp()
	read, calls := storedBacklinkReadAndGuardCalls(t, database, "ACME-2", definition.ID)
	if read.Stored {
		t.Errorf("before the fill the read answers the stored count %d, want none", read.Count)
	}
	if calls != (backlinkGuardCalls{}) {
		t.Errorf("a read that found no stored count called %s %d times and issue_backlink_count_fingerprint_of %d times, want neither",
			backlinkCatalogRowsFunction.name, calls.catalogRows, calls.fingerprint)
	}

	process.fill(t, database)
	staleStamp()
	read, calls = storedBacklinkReadAndGuardCalls(t, database, "ACME-2", definition.ID)
	if q := baseBacklinkCount(t, database.Pool, "ACME-2", nil); !read.Stored || read.Count != q {
		t.Errorf("after the fill the read answers %s, want the stored count Q(NULL) = %d", storedReadText(read), q)
	}
	if want := (backlinkGuardCalls{catalogRows: 1, fingerprint: 1}); calls != want {
		t.Errorf("a read that found the stored count called %s %d times and issue_backlink_count_fingerprint_of %d times, want each once",
			backlinkCatalogRowsFunction.name, calls.catalogRows, calls.fingerprint)
	}
}

var blockRefListedCall = regexp.MustCompile(`block_ref_listed\((?:[^()]|\([^()]*\))*\)`)

// Two builds keep separate dependency lists across a migration one build's statement reads and
// the other's does not. Over one database, A is this build, whose lists name block_ref_listed, and B a build
// whose statement, written through WithCountStatement, calls no block_ref_listed and whose lists,
// read from that statement's own pg_depend rows, name none; each has filled. A migration replaces
// only block_ref_listed's body: A's stored read misses at once, its live statement counts Q(NULL),
// and B's stored count is still answered, its process holding its definition.
func TestTwoBuildsKeepTheirOwnDependencyLists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	newBacklinkSeed(t, database)
	rewritten, _, err := backlinkCountStatement(WithCountStatement(ctx, func(statement, _ string, _ []string, _ bool) string {
		return blockRefListedCall.ReplaceAllString(statement, "true")
	}), model.Actor{}, "issue", []string{"ACME-2"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(rewritten, "block_ref_listed") || rewritten == thisBacklinkBuild().statement {
		t.Fatalf("B's statement still calls block_ref_listed, or is A's:\n%s", rewritten)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	reads, err := readStatementReads(ctx, tx, rewritten, []string{"text", "text[]", "jsonb"})
	_ = tx.Rollback(ctx)
	if err != nil {
		t.Fatalf("read what B's statement reads: %v", err)
	}
	b := cloneBacklinkBuild(thisBacklinkBuild())
	b.statement, b.relations, b.views, b.functions = rewritten, reads.fingerprintRelations(), reads.views, reads.functions
	b.definitions = map[string]string{}
	for _, name := range slices.Concat(b.views, b.functions) {
		b.definitions[name] = backlinkCountDefinitions[name]
	}
	if slices.Contains(b.functions, blockRefListedFunction) {
		t.Fatalf("B's statement reads %q: it should call no block_ref_listed", b.functions)
	}

	first := newBacklinkProcess(t, database, "backlink-a", thisBacklinkBuild())
	a := first.fill(t, database)
	second := newBacklinkProcess(t, database, "backlink-b", b)
	bWorker := second.fill(t, database)
	if a.Definition == bWorker.Definition {
		t.Fatalf("A and B registered one definition, %s", a.Definition)
	}
	requireBacklinkCountsAreQ(t, database, a.Definition, backlinkReaders)
	readB := func(when string) {
		t.Helper()
		statement, args := storedBacklinkCountStatement("ACME-2", bWorker.Definition, b, VisibilityArg(model.Actor{}))
		rows, err := database.Pool.Query(ctx, statement, args...)
		if err != nil {
			t.Fatalf("B's stored read %s: %v", when, err)
		}
		defer rows.Close()
		var read StoredBacklinkCount
		if err := ScanStoredBacklinkCount(rows, &read); err != nil {
			t.Fatalf("B's stored read %s: %v", when, err)
		}
		if q := baseBacklinkCount(t, database.Pool, "ACME-2", nil); !read.Stored || read.Count != q {
			t.Errorf("%s B's stored read of ACME-2 answers %s, want the stored count Q(NULL) = %d", when, storedReadText(read), q)
		}
	}
	readB("before the migration,")

	applyBacklinkTestMigration(t, database, newestMigration(t, database)+1, changedFunctionDefinition(t, database.Pool, blockRefListedFunction, "a migration B's statement does not read"))
	requireStoredRead(t, database, "ACME-2", a.Definition, false, "once the migration committed,")
	requireTheLiveStatementIsQ(t, database, "ACME-2", "once the migration committed,")
	readB("once the migration committed,")
	second.refresh(t)
	if held := second.current(t); held.ID != bWorker.Definition {
		t.Errorf("after its identity refreshed B's process holds %s, want its definition %s", held.ID, bWorker.Definition)
	}
	readB("once B's identity refreshed,")
}
