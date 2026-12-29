package refs

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const closureMeasureKey = "CORE-1"

const closureMeasureFixtureReaders = "server;shared-token;token:alice:PRIV:" + model.ScopePerson + ";token:bob::"

const (
	closureOwnTargetByAnyDocument = `(r.to_kind = 'block' and exists (select 1 from document_blocks held where held.node_id = r.to_id))`
	closureOwnTargetByRefKey      = `(case r.to_kind
					when 'issue' then r.to_id = $1
					when 'artifact' then r.to_id in (select own_target.ref_key from own_documents own_target)
					when 'block' then split_part(r.to_id, '#', 1) in (select own_target.ref_key from own_documents own_target)
					else false end)`
)

type closureMeasureNamedReader struct {
	name string
	who  model.Actor
}

func seedClosureMeasureFixture(t *testing.T) *store.Store {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, project := range []string{"CORE", "PUB", "PRIV"} {
		createReferenceProject(t, tx, project)
		createReferenceIssue(t, tx, project+"-1", project)
	}
	execFixture(t, tx, "make PRIV private", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	declare := func(attribute, blockType, attributes string) {
		t.Helper()
		execFixture(t, tx, "declare "+attribute, `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('attribute', $1, 'attribute', 'project', 'live', $2::jsonb, now(), '{}', 0)`, attribute, attributes)
		execFixture(t, tx, "give "+attribute+" to "+blockType, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('attribute', $1, 'attribute_of', 'supertag', $2, now(), '{}', 0, true)`, attribute, blockType)
	}
	declare("narrow/shaped", "narrow", `{"name": "shaped", "targets": ["wanted"]}`)
	declare("narrow/serves", "narrow", `{"name": "serves", "targets": ["other"]}`)
	declare("open/shaped", "open", `{"name": "shaped"}`)
	document := func(issue, project, slug string) (id, refKey string) {
		t.Helper()
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, $2, $3, $3, 'doc', '{"kind":"user","id":"alice"}')
			returning id::text, ref_key`, issue, project, slug).Scan(&id, &refKey); err != nil {
			t.Fatalf("create the document %s of %s: %v", slug, issue, err)
		}
		return id, refKey
	}
	block := func(artifact, id, node, blockType string) {
		t.Helper()
		execFixture(t, tx, "write the block "+node, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1::uuid, $2, $3, $4, 'sha', 'excerpt', 1, now())`, artifact, id, node, blockType)
	}
	pointer := func(artifact, documentKey, name, blockType, kind, toKind, toID string, reserved bool) {
		t.Helper()
		node := documentKey + "#" + name
		block(artifact, name, node, blockType)
		if reserved {
			reserveForAuthor(t, tx, BlockNodeKind, node)
		} else {
			execFixture(t, tx, "name the block "+node, `
				insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ('block', $1, 'block', 'project', 'live', now(), '{}', 0)`, node)
		}
		execFixture(t, tx, "point "+node, `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version, node_kind, node_address)
			values ($1::uuid, $2, $3, $4, $5, $6, 1, 'block', $3)`, artifact, name, node, toKind, toID, kind)
	}
	stored := func(fromKind, fromID, toKind, toID, kind string) {
		t.Helper()
		execFixture(t, tx, "store the link "+fromKind+" "+fromID+" to "+toKind+" "+toID, `
			insert into refs (from_kind, from_id, to_kind, to_id, kind) values ($1, $2, $3, $4, $5)`, fromKind, fromID, toKind, toID, kind)
	}

	spec, specKey := document(closureMeasureKey, "CORE", "spec")
	notes, notesKey := document(closureMeasureKey, "CORE", "notes")
	target, targetKey := document("PUB-1", "PUB", "target")
	refused, refusedKey := document("PUB-1", "PUB", "refused")
	_, servedKey := document("PUB-1", "PUB", "served")
	home, homeKey := document("PUB-1", "PUB", "moved-home")
	secret, secretKey := document("PRIV-1", "PRIV", "secret")
	block(spec, "wanted", specKey+"#wanted", "wanted")
	block(spec, "other", specKey+"#other", "other")
	block(target, "w", targetKey+"#w", "wanted")
	block(target, "o", targetKey+"#o", "other")
	block(refused, "o", refusedKey+"#o", "other")
	block(home, "m", homeKey+"#m", "paragraph")
	block(secret, "w", secretKey+"#w", "wanted")
	execFixture(t, tx, "move a block no document holds any more out of the spec", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('block', $1, 'moved_to', 'block', $2, now(), '{}', 0, true)`, specKey+"#moved", homeKey+"#m")

	pointer(spec, specKey, "own-wanted", "narrow", "shaped", "block", specKey+"#wanted", false)
	pointer(spec, specKey, "own-other", "narrow", "shaped", "block", specKey+"#other", false)
	pointer(spec, specKey, "own-notes", "narrow", "mentions", "artifact", notesKey, false)
	pointer(spec, specKey, "own-issue", "narrow", "mentions", "issue", closureMeasureKey, false)
	pointer(spec, specKey, "own-moved", "narrow", "mentions", "block", specKey+"#moved", false)
	pointer(spec, specKey, "own-unheld", "narrow", "mentions", "block", specKey+"#nowhere", false)
	pointer(spec, specKey, "far-wanted", "narrow", "shaped", "block", targetKey+"#w", false)
	pointer(spec, specKey, "far-refused", "narrow", "shaped", "block", refusedKey+"#o", false)
	pointer(spec, specKey, "far-serves", "narrow", "serves", "block", targetKey+"#o", false)
	pointer(spec, specKey, "far-open", "open", "shaped", "block", targetKey+"#o", false)
	pointer(spec, specKey, "far-secret", "narrow", "shaped", "block", secretKey+"#w", false)
	pointer(spec, specKey, "far-reserved", "narrow", "serves", "block", targetKey+"#o", true)
	pointer(spec, specKey, "far-served", "narrow", "mentions", "artifact", servedKey, false)
	stored("artifact", spec, "block", targetKey+"#w", "mentions")
	stored("artifact", spec, "block", specKey+"#other", "mentions")
	stored("artifact", spec, "artifact", servedKey, "serves")
	stored("artifact", notes, "issue", "PUB-1", "mentions")

	citer, citerKey := document("PUB-1", "PUB", "citer")
	citerRefused, citerRefusedKey := document("PUB-1", "PUB", "citer-refused")
	pointer(citer, citerKey, "c-wanted", "narrow", "shaped", "block", specKey+"#wanted", false)
	pointer(citer, citerKey, "c-spec", "narrow", "mentions", "artifact", specKey, false)
	pointer(citerRefused, citerRefusedKey, "c-other", "narrow", "shaped", "block", specKey+"#other", false)
	pointer(secret, secretKey, "s-wanted", "narrow", "shaped", "block", specKey+"#wanted", false)
	stored("artifact", citer, "artifact", specKey, "mentions")
	stored("artifact", citer, "issue", closureMeasureKey, "mentions")
	stored("issue", "PUB-1", "issue", closureMeasureKey, "mentions")
	stored("issue", "PRIV-1", "issue", closureMeasureKey, "mentions")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture: %v", err)
	}
	return database
}

func closureMeasureConn(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	pooled, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("take a connection: %v", err)
	}
	testcleanup.Add(t, pooled.Release)
	return pooled.Conn()
}

func closureMeasureReadersOf(t *testing.T, q store.Queryer) []closureMeasureNamedReader {
	t.Helper()
	parsed, err := parseClosureMeasureReaders(closureMeasureFixtureReaders)
	if err != nil {
		t.Fatal(err)
	}
	var readers []closureMeasureNamedReader
	for _, reader := range parsed {
		who, err := reader.resolved(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		readers = append(readers, closureMeasureNamedReader{reader.name + " (" + reader.spec + ")", who})
	}
	return append(readers,
		closureMeasureNamedReader{"alice at a browser", recordedReader(t, q, privateAuthor)},
		closureMeasureNamedReader{"bob at a browser", recordedReader(t, q, privateReader)},
		closureMeasureNamedReader{"an outsider of PRIV", accessOutsider},
		closureMeasureNamedReader{"a restricted outsider of PRIV", restrictedOutsider},
		closureMeasureNamedReader{"alice, seeing every row", model.Actor{Kind: "user", ID: "alice", Viewer: &model.Viewer{Person: "alice", Open: true}}},
	)
}

func requireClosureMeasureVariantsAnswerAsToday(t *testing.T, conn *pgx.Conn, key string, readers []closureMeasureNamedReader) map[string]bool {
	t.Helper()
	variants, err := ClosureLinkVariants()
	if err != nil {
		t.Fatal(err)
	}
	run := &closureMeasureRun{timeout: time.Minute}
	read := map[string]bool{}
	for _, reader := range readers {
		statements, err := ClosureLinkStatements(key, reader.who)
		if err != nil {
			t.Fatalf("the link statements of %s for %s: %v", key, reader.name, err)
		}
		for _, statement := range statements {
			read[statement.Name] = true
			today := variants[0].Text(statement.Name)
			compared := map[string]bool{today: true}
			for _, variant := range variants[1:] {
				text := variant.Text(statement.Name)
				if compared[text] {
					continue
				}
				compared[text] = true
				difference, err := run.difference(t.Context(), conn, today, text, statement.Args)
				if err != nil {
					t.Fatalf("compare %s's %s statement with today's for %s: %v", variant.Name, statement.Name, reader.name, err)
				}
				if difference.OldOnly+difference.NewOnly > 0 {
					t.Errorf("%s's %s statement of %s for %s answers %d rows today's does not and leaves out %d of today's:\n%s",
						variant.Name, statement.Name, key, reader.name, difference.NewOnly, difference.OldOnly, strings.Join(difference.Rows, "\n"))
				}
			}
		}
	}
	return read
}

// TestClosureMeasureVariantsAnswerAsTodayForEveryReaderOfOwnTargetsAndPointers holds each variant
// of ClosureLinkVariants to today's rows, by `(old except all new) union all (new except all
// old)`, for every reader of the fixture: the server, the shared token and two personal tokens
// resolved as production resolves them, two persons at a browser, an outsider and a restricted
// outsider of the private project, and a reader who sees every row. The fixture's spec points at
// its own blocks, document and issue, at a block no document holds and one that moved to another
// issue, and at other issues' blocks its declarations allow and refuse; stored mentions sit beside
// block links of the same source and target; and documents of a public and a private project
// point into the spec.
func TestClosureMeasureVariantsAnswerAsTodayForEveryReaderOfOwnTargetsAndPointers(t *testing.T) {
	t.Parallel()
	database := seedClosureMeasureFixture(t)
	conn := closureMeasureConn(t, database)
	read := requireClosureMeasureVariantsAnswerAsToday(t, conn, closureMeasureKey, closureMeasureReadersOf(t, database.Pool))
	for _, statement := range closureStatementNames {
		if !read[statement] {
			t.Errorf("no reader of the fixture reads the %s statement, so its variants are not compared", statement)
		}
	}
}

// TestClosureMeasureVariantsAnswerAsTodayOnTheOneHopFixture holds each variant to today's rows on
// the one-hop fixture, whose content holds every kind of link the read reads, for the server and
// for a person, whose credential the author-reserved tests compare.
func TestClosureMeasureVariantsAnswerAsTodayOnTheOneHopFixture(t *testing.T) {
	t.Parallel()
	fixture := newOneHopFixture(t)
	readers := []closureMeasureNamedReader{
		{"the server", model.ServerReader},
		{edgeReaderName(edgeReaders[0]), recordedReader(t, fixture.database.Pool, edgeReaders[0])},
	}
	requireClosureMeasureVariantsAnswerAsToday(t, closureMeasureConn(t, fixture.database), fixture.issue, readers)
}

// TestClosureMeasureControlsThatChangeOwnTargetsPointersOrMentionsAnswerOtherwise gives the
// comparison a variant that changes what the read answers for each change a variant makes: an
// own-target test that drops another issue's held block, or a block by its ref_key that moved out
// of the issue; the pointer test left out of either statement; and a stored link of any kind
// dropped beside a block link. Each must answer rows that today's does not, or leave some out. The
// fixture holds four own-target rows that S2 drops, and six by the ref_key alone.
func TestClosureMeasureControlsThatChangeOwnTargetsPointersOrMentionsAnswerOtherwise(t *testing.T) {
	t.Parallel()
	database := seedClosureMeasureFixture(t)
	conn := closureMeasureConn(t, database)
	ctx := t.Context()
	for _, own := range []struct {
		name, test string
		rows       int
	}{{"S2's own-target test", closureOwnTarget, 4}, {"the own-target test by ref_key alone", closureOwnTargetByRefKey, 6}} {
		var rows int
		if err := conn.QueryRow(ctx, `
			with own_documents as (select a.id, a.ref_key from artifacts a where a.issue_key = $1)
			select count(*) from own_documents o join block_refs r on r.artifact_id = o.id
			where `+own.test, closureMeasureKey).Scan(&rows); err != nil {
			t.Fatalf("count the rows %s holds: %v", own.name, err)
		}
		if rows != own.rows {
			t.Errorf("%s holds %d rows of the fixture's own block_refs, want %d", own.name, rows, own.rows)
		}
	}

	today := closureTodayTexts()
	spliced := func(text string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	withoutPointerTest := func(statement, read string, places int) string {
		t.Helper()
		if count := strings.Count(today[statement], read); count != places {
			t.Fatalf("the %s statement reads a pointer's declared targets at %d places, want %d", statement, count, places)
		}
		return strings.ReplaceAll(today[statement], read, "null::text[]")
	}
	outPointer := blockPointerTargets("r")
	if strings.Contains(today[ClosureOut], declaredPointerTargets("r")) {
		outPointer = declaredPointerTargets("r")
	}
	controls := []struct {
		name, statement, text string
		who                   model.Actor
	}{
		{"S2 that drops each held block's row, of any document", ClosureOut,
			spliced(withOwnTargetsDropped(today[ClosureOut], closureOwnTargetByAnyDocument)), model.ServerReader},
		{"S2 that drops a block by its ref_key alone, held or moved", ClosureOut,
			spliced(withOwnTargetsDropped(today[ClosureOut], closureOwnTargetByRefKey)), model.ServerReader},
		{"the out statement with no pointer test", ClosureOut,
			withoutPointerTest(ClosureOut, outPointer, 1), model.ServerReader},
		{"the in statement with no pointer test", ClosureIn,
			withoutPointerTest(ClosureIn, declaredPointerTargets("r"), 2), model.ServerReader},
		{"the held in statement with no pointer test", ClosureHeldIn,
			withoutPointerTest(ClosureHeldIn, declaredPointerTargets("r"), 2), accessOutsider},
		{"S4 that drops a stored link of any kind beside a block link", ClosureOut,
			spliced(spliceOnce(ClosureOut, today[ClosureOut], closureMentionAntiJoin(ClosureOut),
				"where (s.kind, s.id, r.to_kind, r.to_id) not in (select h.from_kind, h.from_id, h.to_kind, h.to_id from block_links h)")),
			model.ServerReader},
	}
	run := &closureMeasureRun{timeout: time.Minute}
	for _, control := range controls {
		statements, err := ClosureLinkStatements(closureMeasureKey, control.who)
		if err != nil {
			t.Fatal(err)
		}
		index := slices.IndexFunc(statements, func(statement ClosureLinkStatement) bool { return statement.Name == control.statement })
		if index < 0 {
			t.Fatalf("%s: the reader sends no %s statement", control.name, control.statement)
		}
		difference, err := run.difference(ctx, conn, today[control.statement], control.text, statements[index].Args)
		if err != nil {
			t.Fatalf("%s: compare with today's rows: %v", control.name, err)
		}
		if difference.OldOnly+difference.NewOnly == 0 {
			t.Errorf("%s, the control, answers today's rows, so the comparison cannot tell a variant that changes them from one that keeps them", control.name)
			continue
		}
		t.Logf("%s answers %d rows today's does not and leaves out %d, as the control must:\n%s",
			control.name, difference.NewOnly, difference.OldOnly, strings.Join(difference.Rows, "\n"))
	}
}

// TestClosureMeasurePrintsTheStatementsClosureSends holds ClosureLinkStatements to the link
// statements and arguments that refs.Closure sends for each reader of the fixture.
func TestClosureMeasurePrintsTheStatementsClosureSends(t *testing.T) {
	t.Parallel()
	database := seedClosureMeasureFixture(t)
	for _, reader := range closureMeasureReadersOf(t, database.Pool) {
		recorder := &statementRecorder{Queryer: database.Pool}
		if _, err := Closure(t.Context(), recorder, reader.who, closureMeasureKey, text.Origins{}); err != nil {
			t.Fatalf("read the references of %s for %s: %v", closureMeasureKey, reader.name, err)
		}
		printed, err := ClosureLinkStatements(closureMeasureKey, reader.who)
		if err != nil {
			t.Fatal(err)
		}
		if len(recorder.statements) < len(printed) {
			t.Fatalf("refs.Closure sent %d statements for %s, fewer than the %d printed", len(recorder.statements), reader.name, len(printed))
		}
		for index, statement := range printed {
			sent := recorder.statements[index]
			if sent.sql != statement.SQL || !reflect.DeepEqual(sent.args, statement.Args) {
				t.Errorf("for %s the printed %s statement is not the one refs.Closure sends:\nprinted %v\nsent %v\n%s",
					reader.name, statement.Name, statement.Args, sent.args, statement.SQL)
			}
		}
	}
}

// TestClosureMeasureWritesItsFilesOverAReadOnlyConnection runs the measurement of
// TestClosureMeasureLinkStatements over the fixture with EXPLAIN ANALYZE and the comparison on,
// through the connection it opens, which refuses a write, and finds each file it names.
func TestClosureMeasureWritesItsFilesOverAReadOnlyConnection(t *testing.T) {
	t.Parallel()
	database := seedClosureMeasureFixture(t)
	conn := openClosureMeasureConn(t, database.Pool.Config().ConnString())
	_, err := conn.Exec(t.Context(), `update projects set name = name`)
	if state := store.ReadSQLState(err); !state.Is(pgerrcode.ReadOnlySQLTransaction) {
		t.Fatalf("the measurement connection took an update (%v), want it refused as read_only_sql_transaction", err)
	}
	readers, err := parseClosureMeasureReaders("server;shared-token;token:alice:PRIV:" + model.ScopePerson)
	if err != nil {
		t.Fatal(err)
	}
	run := &closureMeasureRun{keys: []string{closureMeasureKey}, readers: readers, out: t.TempDir(), timeout: time.Minute, analyze: true, compare: true}
	run.measure(t, conn)
	variants, err := ClosureLinkVariants()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"readers.json", "closure-measure.jsonl", "closure-measure.md"}
	for _, reader := range readers {
		want = append(want, closureMeasureFileName(closureMeasureKey, reader.name, "args")+".json")
		statement := ClosureIn
		if reader.name != "server" {
			statement = ClosureHeldIn
		}
		for _, name := range []string{ClosureOut, statement} {
			for _, variant := range variants {
				if variant.Name != ClosureToday && variant.Text(name) == variants[0].Text(name) {
					continue
				}
				base := closureMeasureFileName(closureMeasureKey, reader.name, name, variant.Name)
				want = append(want, base+".sql", base+".psql", base+".generic.plan.json", base+".custom.plan.json")
				if variant.Name != ClosureToday {
					want = append(want, base+".difference.txt")
				}
			}
		}
	}
	for _, file := range want {
		if _, err := os.Stat(filepath.Join(run.out, file)); err != nil {
			t.Errorf("the measurement wrote no %s: %v", file, err)
		}
	}
	for _, reading := range run.readings {
		if reading.Kind == "plan" && (reading.Execution == nil || reading.Planning == nil) {
			t.Errorf("the analyzed plan %s holds no planning and execution time", reading.File)
		}
	}
	var arguments map[string][]ClosureBoundArgument
	raw, err := os.ReadFile(filepath.Join(run.out, closureMeasureFileName(closureMeasureKey, "token1", "args")+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &arguments); err != nil {
		t.Fatal(err)
	}
	if held := arguments[ClosureHeldIn]; len(held) != 4 || held[0].Literal != "'"+closureMeasureKey+"'" || held[3].Type != "jsonb" {
		t.Errorf("the token's held in statement binds %+v, want the key first and its access as jsonb fourth", held)
	}
}

// TestClosureMeasureRefusesAReaderItCannotResolve refuses a reader the environment names in a form
// it does not read, rather than measure a reader nobody asked for.
func TestClosureMeasureRefusesAReaderItCannotResolve(t *testing.T) {
	t.Parallel()
	for _, spec := range []string{"tokn", "token:alice", "token::PRIV:person", "server;", "shared-token;token:alice:PRIV"} {
		if readers, err := parseClosureMeasureReaders(spec); err == nil {
			t.Errorf("the readers %q are read as %+v, want a refusal", spec, readers)
		}
	}
}
