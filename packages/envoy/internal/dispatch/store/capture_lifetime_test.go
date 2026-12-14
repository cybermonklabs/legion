package store

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// captureFindings is what a capture scenario's checks said of the schema it ran on, one line for
// each check that failed, each starting with the case it belongs to.
type captureFindings []string

func (f *captureFindings) addf(format string, args ...any) {
	*f = append(*f, fmt.Sprintf(format, args...))
}

func (f captureFindings) has(prefix string) bool {
	return slices.ContainsFunc(f, func(line string) bool { return strings.HasPrefix(line, prefix) })
}

// requireCaptureControlFails fails t unless found, what a scenario's checks said of the control
// name, holds a finding that starts with each of want.
func requireCaptureControlFails(t *testing.T, name string, found captureFindings, want ...string) {
	t.Helper()
	if len(found) == 0 {
		t.Errorf("control %q passed every check, so the checks cannot tell it from the real schema", name)
		return
	}
	for _, prefix := range want {
		if !found.has(prefix) {
			t.Errorf("control %q fails the checks %q, but not the one that starts %q", name, found, prefix)
		}
	}
	t.Logf("control %q fails the checks, as it must: %s", name, strings.Join(found, "; "))
}

// captureDocument is a document of an issue with one owner row for each kind of capture row:
// version 2 owns a source, version 1 a classification, a carried review a capture, another
// review a witness, and the Keep of block a Keep input.
type captureDocument struct {
	artifact      string
	captureReview string
	witnessReview string
	block         string
}

const captureKeeper = "alice@example.com"

func sumOf(text string) []byte {
	sum := sha256.Sum256([]byte(text))
	return sum[:]
}

func hexSumOf(text string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
}

func mustExecCapture(t *testing.T, ctx context.Context, db *Store, what, sql string, args ...any) {
	t.Helper()
	if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// writeCaptureProject writes project key and its issue key-1, which every capture document of
// the project belongs to.
func writeCaptureProject(t *testing.T, ctx context.Context, db *Store, key string) {
	t.Helper()
	mustExecCapture(t, ctx, db, "write the project", `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, key)
	mustExecCapture(t, ctx, db, "write the issue", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1 || '-1', $1, 1, 'Capture', '{"kind":"user","id":"alice"}', 'U')`, key)
}

// writeCaptureDocument writes a document of issue project-1 with its owner rows, and no capture
// row.
func writeCaptureDocument(t *testing.T, ctx context.Context, db *Store, project, slug string) captureDocument {
	t.Helper()
	d := captureDocument{block: "decision-1"}
	if err := db.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ($1 || '-1', $1, $2, $2 || '.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`,
		project, slug).Scan(&d.artifact); err != nil {
		t.Fatalf("write the document %s: %v", slug, err)
	}
	mustExecCapture(t, ctx, db, "write the versions", `
		insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, '# One'), ($1, 2, '# Two')`, d.artifact)
	for _, review := range []*string{&d.captureReview, &d.witnessReview} {
		if err := db.Pool.QueryRow(ctx, `
			insert into artifact_reviews (artifact_id, version, state, kind, actor)
			values ($1, 2, 'approved', 'person', '{"kind":"user","id":"alice"}') returning id::text`, d.artifact).Scan(review); err != nil {
			t.Fatalf("write a review of %s: %v", slug, err)
		}
	}
	mustExecCapture(t, ctx, db, "write the Keep", `
		insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
		values ($1, $2, $3, 2, $4)`, d.artifact, d.block, hexSumOf("The decision."), captureKeeper)
	return d
}

// writeCaptureRows writes one capture row of each kind on d's owners, each in a transaction of
// its own.
func writeCaptureRows(t *testing.T, ctx context.Context, db *Store, d captureDocument) {
	t.Helper()
	mustExecCapture(t, ctx, db, "write the source", `
		insert into artifact_version_sources (artifact_id, version_number, markdown_sha256, codec_revision, source_bytes,
			content_digest, content_revision_p, content_revision_s, basis, recording_build)
		values ($1, 2, $2, 1, $3, $4, 1, 1, 'written', 'capture-test')`,
		d.artifact, sumOf("# Two"), []byte("proof-source\x00\x01two"), sumOf("the content of two"))
	mustExecCapture(t, ctx, db, "write the classification", `
		insert into version_source_classifications (artifact_id, version_number, markdown_sha256, bucket, cut_state,
			attempts, display_binding_status, classifying_build, display_mode, observer_context)
		values ($1, 1, $2, 'pre_migration', 'no retained cut', '[{"route":"auth_direct_cut","failure":"no retained cut"}]',
			'bound', 'capture-test', 'version', '{}')`, d.artifact, sumOf("# One"))
	mustExecCapture(t, ctx, db, "write the Keep input", `
		insert into decision_keep_inputs (artifact_id, block_id, changed_version, kept_by, kept_at, text_sha256, basis,
			consumed_bytes, reader_identity, renderer_identity, selector, content_digest, content_revision_p, content_revision_s)
		select k.artifact_id, k.block_id, k.changed_version, k.kept_by, k.kept_at, k.text_sha256, 'native',
			$3, 'decisionread', 'pmdoc', '{"blocks":["decision-1"]}', $4, 1, 1
		from decision_keeps k where k.artifact_id = $1 and k.block_id = $2`,
		d.artifact, d.block, []byte("The decision."), sumOf("the decision's content"))
	mustExecCapture(t, ctx, db, "write the review capture", `
		insert into artifact_review_capture (review_id, mechanism, structural_cases, compared_version)
		values ($1, 'structural', '{answerCase}', 1)`, d.captureReview)
	mustExecCapture(t, ctx, db, "write the witness", `
		insert into artifact_review_carry_witness (review_id, witness_revision, witness)
		values ($1, 1, '{"cases":["answerCase"]}')`, d.witnessReview)
}

// captureTable is one kind of capture row of a captureDocument: the table, the row's key, a
// change of its payload or binding, a re-derivation of its digest ("" where it holds none), and
// the delete of its owner row.
type captureTable struct {
	name     string
	where    string
	change   string
	rederive string
	owner    string
}

func (d captureDocument) tables() []captureTable {
	artifact, block := QuoteLiteral(d.artifact), QuoteLiteral(d.block)
	return []captureTable{
		{
			name:     "artifact_version_sources",
			where:    "artifact_id = " + artifact + " and version_number = 2",
			change:   "recording_build = 'another-build'",
			rederive: "content_digest = sha256('re-derived'::bytea), content_revision_p = 2",
			owner:    "delete from artifact_versions where artifact_id = " + artifact + " and number = 2",
		},
		{
			name:   "version_source_classifications",
			where:  "artifact_id = " + artifact + " and version_number = 1",
			change: "display_binding_status = 'refused'",
			owner:  "delete from artifact_versions where artifact_id = " + artifact + " and number = 1",
		},
		{
			name:     "decision_keep_inputs",
			where:    "artifact_id = " + artifact + " and block_id = " + block,
			change:   "consumed_bytes = 'Another decision.'::bytea",
			rederive: "content_digest = sha256('re-derived'::bytea), content_revision_s = 2",
			owner:    "delete from decision_keeps where artifact_id = " + artifact + " and block_id = " + block,
		},
		{
			name:   "artifact_review_capture",
			where:  "review_id = " + QuoteLiteral(d.captureReview),
			change: "compared_version = 2",
			owner:  "delete from artifact_reviews where id = " + QuoteLiteral(d.captureReview),
		},
		{
			name:   "artifact_review_carry_witness",
			where:  "review_id = " + QuoteLiteral(d.witnessReview),
			change: `witness = '{"cases":["restoreCase"]}'`,
			owner:  "delete from artifact_reviews where id = " + QuoteLiteral(d.witnessReview),
		},
	}
}

// inOneTransaction runs statements in a transaction of their own and answers where it failed:
// the error of the first statement that failed, else that of the commit.
func inOneTransaction(ctx context.Context, db *Store, statements ...string) (statementErr, commitErr error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return err, nil
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return err, nil
		}
	}
	return nil, tx.Commit(ctx)
}

func sqlStateOf(err error) string {
	code, _ := sqlState(err)
	return code
}

// The SQLSTATE a lifetime guard refuses a commit with, integrity_constraint_violation.
const captureGuardRefusal = "23000"

// judgeRefusedAtCommit adds a finding unless the statements ran and their commit was refused by
// a lifetime guard.
func judgeRefusedAtCommit(found *captureFindings, what string, statementErr, commitErr error) {
	switch {
	case statementErr != nil:
		found.addf("%s: refused before the commit, not at it: %v", what, statementErr)
	case commitErr == nil:
		found.addf("%s: committed", what)
	case sqlStateOf(commitErr) != captureGuardRefusal:
		found.addf("%s: the commit failed with %v, want SQLSTATE %s", what, commitErr, captureGuardRefusal)
	}
}

func judgeCommitted(found *captureFindings, what string, statementErr, commitErr error) {
	if err := errors.Join(statementErr, commitErr); err != nil {
		found.addf("%s: refused: %v", what, err)
	}
}

func countRows(t *testing.T, ctx context.Context, db *Store, sql string) int {
	t.Helper()
	var n int
	if err := db.Pool.QueryRow(ctx, sql).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", sql, err)
	}
	return n
}

// lifetimeScenario holds each kind of capture row to its lifetime: while its owner row stands, an
// update of anything but its digest and the digest's revision, and its delete, are refused at
// the commit, also while the owner's document is marked deleted; a digest-only re-derivation
// commits. A delete of the owner and the capture row together, in one statement or in one
// transaction, commits, and a delete of the owner alone leaves the capture row an orphan, which a
// later delete removes.
func lifetimeScenario(t *testing.T, ctx context.Context, db *Store, project string) captureFindings {
	t.Helper()
	var found captureFindings
	writeCaptureProject(t, ctx, db, project)

	standing := writeCaptureDocument(t, ctx, db, project, "standing")
	writeCaptureRows(t, ctx, db, standing)
	for _, table := range standing.tables() {
		update := fmt.Sprintf("update %s set %s where %s", table.name, table.change, table.where)
		statementErr, commitErr := inOneTransaction(ctx, db, update)
		judgeRefusedAtCommit(&found, table.name+": a direct update while its owner stands", statementErr, commitErr)
		if table.rederive != "" {
			rederive := fmt.Sprintf("update %s set %s where %s", table.name, table.rederive, table.where)
			statementErr, commitErr := inOneTransaction(ctx, db, rederive)
			judgeCommitted(&found, table.name+": a digest re-derivation", statementErr, commitErr)
		}
		statementErr, commitErr = inOneTransaction(ctx, db, fmt.Sprintf("delete from %s where %s", table.name, table.where))
		judgeRefusedAtCommit(&found, table.name+": a direct delete while its owner stands", statementErr, commitErr)
	}

	mustExecCapture(t, ctx, db, "mark the document deleted", `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
		values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, standing.artifact)
	for _, table := range standing.tables() {
		statementErr, commitErr := inOneTransaction(ctx, db, fmt.Sprintf("delete from %s where %s", table.name, table.where))
		judgeRefusedAtCommit(&found, table.name+": a direct delete while its owner's document is marked deleted", statementErr, commitErr)
	}
	for _, table := range standing.tables() {
		if n := countRows(t, ctx, db, fmt.Sprintf("select count(*) from %s where %s", table.name, table.where)); n != 1 {
			found.addf("%s: the document's capture row: %d rows after the refused writes, want 1", table.name, n)
		}
	}

	together := writeCaptureDocument(t, ctx, db, project, "together")
	writeCaptureRows(t, ctx, db, together)
	for _, table := range together.tables() {
		statement := fmt.Sprintf("with owner as (%s), capture as (delete from %s where %s) select 1", table.owner, table.name, table.where)
		statementErr, commitErr := inOneTransaction(ctx, db, statement)
		judgeCommitted(&found, table.name+": a delete of the owner and the capture row in one statement", statementErr, commitErr)
	}

	inTransaction := writeCaptureDocument(t, ctx, db, project, "in-transaction")
	writeCaptureRows(t, ctx, db, inTransaction)
	for _, table := range inTransaction.tables() {
		statementErr, commitErr := inOneTransaction(ctx, db, fmt.Sprintf("delete from %s where %s", table.name, table.where), table.owner)
		judgeCommitted(&found, table.name+": a delete of the capture row, then its owner, in one transaction", statementErr, commitErr)
	}

	orphaned := writeCaptureDocument(t, ctx, db, project, "orphaned")
	writeCaptureRows(t, ctx, db, orphaned)
	for _, table := range orphaned.tables() {
		statementErr, commitErr := inOneTransaction(ctx, db, table.owner)
		judgeCommitted(&found, table.name+": a delete of the owner alone", statementErr, commitErr)
		left := fmt.Sprintf("select count(*) from %s where %s", table.name, table.where)
		if n := countRows(t, ctx, db, left); n != 1 {
			found.addf("%s: a delete of the owner alone left %d capture rows, want the 1 orphan", table.name, n)
		}
		statementErr, commitErr = inOneTransaction(ctx, db, fmt.Sprintf("delete from %s where %s", table.name, table.where))
		judgeCommitted(&found, table.name+": a delete of the orphan", statementErr, commitErr)
		if n := countRows(t, ctx, db, left); n != 0 {
			found.addf("%s: the orphan's delete left %d rows", table.name, n)
		}
	}
	return found
}

// captureGuardTriggers are the lifetime guards of the capture rows, by table.
var captureGuardTriggers = map[string][]string{
	"artifact_version_sources":       {"artifact_version_sources_lifetime_updated", "artifact_version_sources_lifetime_deleted"},
	"version_source_classifications": {"version_source_classifications_lifetime_updated", "version_source_classifications_lifetime_deleted"},
	"decision_keep_inputs":           {"decision_keep_inputs_lifetime_updated", "decision_keep_inputs_lifetime_deleted"},
	"artifact_review_capture":        {"artifact_review_capture_lifetime_updated", "artifact_review_capture_lifetime_deleted"},
	"artifact_review_carry_witness":  {"artifact_review_carry_witness_lifetime_updated", "artifact_review_carry_witness_lifetime_deleted"},
}

// TestACaptureRowKeepsItsPayloadAndBindingWhileItsOwnerStands holds the lifetime guards of the
// version source, the classification, the Keep input, the review capture and the carry witness
// to lifetimeScenario. The guards judge at the commit, so a reset that deletes owners and capture
// rows in one statement of sibling deletes, as e2e/seed.ts's resetDatabaseOnce does, commits.
//
// Controls: with every guard trigger dropped, each direct update and each direct delete commits;
// with the decision_keep_inputs delete guard disabled, that table's direct deletes commit.
func TestACaptureRowKeepsItsPayloadAndBindingWhileItsOwnerStands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if found := lifetimeScenario(t, ctx, openTestStore(t), "LIFE"); len(found) > 0 {
		t.Errorf("the lifetime guards: %s", strings.Join(found, "; "))
	}

	dropped := openTestStore(t)
	var want []string
	for _, table := range slices.Sorted(maps.Keys(captureGuardTriggers)) {
		for _, trigger := range captureGuardTriggers[table] {
			mustExecCapture(t, ctx, dropped, "drop a lifetime guard", fmt.Sprintf("drop trigger %s on %s", trigger, table))
		}
		want = append(want, table+": a direct update while its owner stands: committed", table+": a direct delete while its owner stands: committed",
			table+": a direct delete while its owner's document is marked deleted: committed")
	}
	requireCaptureControlFails(t, "every lifetime guard dropped", lifetimeScenario(t, ctx, dropped, "LIFE"), want...)

	disabled := openTestStore(t)
	mustExecCapture(t, ctx, disabled, "disable the Keep input's delete guard",
		"alter table decision_keep_inputs disable trigger decision_keep_inputs_lifetime_deleted")
	found := lifetimeScenario(t, ctx, disabled, "LIFE")
	requireCaptureControlFails(t, "the Keep input's delete guard disabled", found,
		"decision_keep_inputs: a direct delete while its owner stands: committed")
	if found.has("artifact_version_sources: ") {
		t.Errorf("control %q also failed another table's checks, so the checks do not tell the tables apart: %s", "the Keep input's delete guard disabled", strings.Join(found, "; "))
	}
}

// keepInputFromKeep is a B′ Keep write's input insert for the Keep of the artifact and block it
// names: bound to the fields of the Keep row its upsert left, in the same transaction.
const keepInputFromKeep = `
	insert into decision_keep_inputs (artifact_id, block_id, changed_version, kept_by, kept_at, text_sha256, basis,
		consumed_bytes, reader_identity, renderer_identity, selector, content_digest, content_revision_p, content_revision_s)
	select k.artifact_id, k.block_id, k.changed_version, k.kept_by, k.kept_at, k.text_sha256, 'native',
		convert_to(k.kept_by, 'UTF8'), 'decisionread', 'pmdoc', '{"blocks":[]}', sha256(convert_to(k.kept_by, 'UTF8')), 1, 1
	from decision_keeps k where k.artifact_id = %s and k.block_id = %s`

// keepUpsert is the decision_keeps upsert both Keep writers send, by keeper.
const keepUpsert = `
	insert into decision_keeps (artifact_id, block_id, text_sha256, changed_version, kept_by)
	values (%s, %s, %s, 2, %s)
	on conflict (artifact_id, block_id) do update
		set text_sha256 = excluded.text_sha256, changed_version = excluded.changed_version,
			kept_by = excluded.kept_by, kept_at = now()`

// keepState is what the store holds of one Keep's key: its inputs, by keeper and writer
// transaction, and its owed rows, by transaction.
type keepState struct {
	inputs []string
	owed   []string
}

func readKeepState(t *testing.T, ctx context.Context, db *Store, artifact, block string) keepState {
	t.Helper()
	var state keepState
	if err := db.Pool.QueryRow(ctx, `
		select coalesce((select array_agg(i.kept_by || '@' || i.writer_txid::text order by i.kept_by)
		                   from decision_keep_inputs i where i.artifact_id = $1 and i.block_id = $2), '{}'),
		       coalesce((select array_agg(o.owed_txid::text) from decision_keep_owed o where o.artifact_id = $1 and o.block_id = $2), '{}')`,
		artifact, block).Scan(&state.inputs, &state.owed); err != nil {
		t.Fatalf("read the Keep's input and owed rows: %v", err)
	}
	return state
}

// keepWrite runs statements in one transaction and answers its transaction id, or the error of
// a statement or of the commit.
func keepWrite(ctx context.Context, db *Store, statements ...string) (string, error) {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var txid string
	if err := tx.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&txid); err != nil {
		return "", err
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return "", err
		}
	}
	return txid, tx.Commit(ctx)
}

// keepInvalidationScenario holds T3 to its rule on decision_keeps: a write of a Keep's row by a
// transaction other than the one that wrote the Keep's current input invalidates that input and
// owes the Keep, a B′ Keep write (the decision_keeps upsert, then the new input) leaves exactly
// one current input and nothing owed, a write of decision_keeps alone leaves the Keep owed, and a
// Keep's delete, or the removal of its document, is refused by no input.
func keepInvalidationScenario(t *testing.T, ctx context.Context, db *Store, project string) captureFindings {
	t.Helper()
	var found captureFindings
	writeCaptureProject(t, ctx, db, project)
	d := writeCaptureDocument(t, ctx, db, project, "keeps")
	artifact, block := QuoteLiteral(d.artifact), QuoteLiteral(d.block)
	upsert := func(keeper string) string {
		return fmt.Sprintf(keepUpsert, artifact, block, QuoteLiteral(hexSumOf("The decision.")), QuoteLiteral(keeper))
	}
	input := fmt.Sprintf(keepInputFromKeep, artifact, block)
	expect := func(what string, txid string, err error, inputs []string, owed bool) {
		if err != nil {
			found.addf("%s: refused: %v", what, err)
			return
		}
		state := readKeepState(t, ctx, db, d.artifact, d.block)
		if !slices.Equal(state.inputs, inputs) {
			found.addf("%s: the Keep's inputs are %v, want %v", what, state.inputs, inputs)
		}
		switch {
		case owed && !slices.Equal(state.owed, []string{txid}):
			found.addf("%s: the Keep's owed rows are %v, want one owed by the write's transaction %s", what, state.owed, txid)
		case !owed && len(state.owed) > 0:
			found.addf("%s: the Keep's owed rows are %v, want none", what, state.owed)
		}
	}

	txid, err := keepWrite(ctx, db, upsert("alice@example.com"), input)
	expect("a B′ Keep over the fixture's Keep", txid, err, []string{"alice@example.com@" + txid}, false)

	txid, err = keepWrite(ctx, db, upsert("bob@example.com"), input)
	expect("a second keeper's B′ Keep", txid, err, []string{"bob@example.com@" + txid}, false)

	txid, err = keepWrite(ctx, db, upsert("carol@example.com"))
	expect("a Keep written alone", txid, err, nil, true)

	txid, err = keepWrite(ctx, db, upsert("alice@example.com"), input)
	expect("a B′ Keep of an owed Keep", txid, err, []string{"alice@example.com@" + txid}, false)

	txid, err = keepWrite(ctx, db, fmt.Sprintf("update decision_keeps set changed_version = 3 where artifact_id = %s and block_id = %s", artifact, block))
	expect("an update of the Keep by another transaction", txid, err, nil, true)

	txid, err = keepWrite(ctx, db, upsert("bob@example.com"), input,
		fmt.Sprintf("update decision_keeps set kept_at = clock_timestamp() where artifact_id = %s and block_id = %s", artifact, block))
	expect("an update of the Keep by the transaction that wrote its input", txid, err, []string{"bob@example.com@" + txid}, false)

	before := readKeepState(t, ctx, db, d.artifact, d.block)
	txid, err = keepWrite(ctx, db, fmt.Sprintf("update decision_keeps set kept_by = kept_by where artifact_id = %s and block_id = %s", artifact, block))
	expect("an update of the Keep that changes none of its fields", txid, err, before.inputs, false)

	newBlock := QuoteLiteral("decision-2")
	txid, err = keepWrite(ctx, db, fmt.Sprintf(keepUpsert, artifact, newBlock, QuoteLiteral(hexSumOf("Another.")), QuoteLiteral("carol@example.com")))
	if err != nil {
		found.addf("a new Keep written alone: refused: %v", err)
	} else if state := readKeepState(t, ctx, db, d.artifact, "decision-2"); !slices.Equal(state.owed, []string{txid}) || len(state.inputs) > 0 {
		found.addf("a new Keep written alone: the Keep holds inputs %v and owed rows %v, want none and one owed by %s", state.inputs, state.owed, txid)
	}

	if _, err := keepWrite(ctx, db, fmt.Sprintf("delete from decision_keeps where artifact_id = %s and block_id = %s", artifact, block)); err != nil {
		found.addf("a Keep's delete: refused: %v", err)
	} else if state := readKeepState(t, ctx, db, d.artifact, d.block); len(state.inputs) != 1 || len(state.owed) != 0 {
		found.addf("a Keep's delete: the key holds inputs %v and owed rows %v, want its input left an orphan and nothing owed", state.inputs, state.owed)
	}

	removed := writeCaptureDocument(t, ctx, db, project, "removed")
	removedArtifact, removedBlock := QuoteLiteral(removed.artifact), QuoteLiteral(removed.block)
	if _, err := keepWrite(ctx, db, fmt.Sprintf(keepUpsert, removedArtifact, removedBlock, QuoteLiteral(hexSumOf("The decision.")), QuoteLiteral("bob@example.com")),
		fmt.Sprintf(keepInputFromKeep, removedArtifact, removedBlock)); err != nil {
		t.Fatalf("keep a decision of the document to remove: %v", err)
	}
	if _, err := keepWrite(ctx, db,
		"delete from artifact_reviews where artifact_id = "+removedArtifact,
		"delete from artifact_versions where artifact_id = "+removedArtifact,
		"delete from artifacts where id = "+removedArtifact); err != nil {
		found.addf("the removal of a kept document: refused: %v", err)
	} else if n := countRows(t, ctx, db, "select count(*) from decision_keeps where artifact_id = "+removedArtifact); n != 0 {
		found.addf("the removal of a kept document: %d of its Keeps stand", n)
	}
	return found
}

// TestAnotherTransactionsKeepWriteOwesTheKeepItsInput holds T3 to keepInvalidationScenario.
//
// Control: with T3's triggers dropped (the invalidation on decision_keeps and the input's
// settling of the owed row), a second keeper's B′ Keep collides with the input it replaces, and a
// Keep written alone leaves the earlier keeper's input standing with nothing owed.
func TestAnotherTransactionsKeepWriteOwesTheKeepItsInput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	if found := keepInvalidationScenario(t, ctx, openTestStore(t), "KEEP"); len(found) > 0 {
		t.Errorf("T3: %s", strings.Join(found, "; "))
	}

	dropped := openTestStore(t)
	for _, statement := range []string{
		"drop trigger decision_keeps_owe_input_inserted on decision_keeps",
		"drop trigger decision_keeps_owe_input_updated on decision_keeps",
		"drop trigger decision_keep_inputs_settle_owed on decision_keep_inputs",
	} {
		mustExecCapture(t, ctx, dropped, "drop a trigger of T3", statement)
	}
	requireCaptureControlFails(t, "T3 dropped", keepInvalidationScenario(t, ctx, dropped, "KEEP"),
		"a second keeper's B′ Keep: refused", "a Keep written alone: the Keep's inputs", "a Keep written alone: the Keep's owed rows")
}

// captureRow is one row a check case inserts, by column.
type captureRow map[string]any

// with is row with the columns of changes set over it; a nil value writes null.
func (row captureRow) with(changes captureRow) captureRow {
	merged := maps.Clone(row)
	maps.Copy(merged, changes)
	return merged
}

// insertCaptureRow inserts row into table in a transaction it rolls back, and answers the
// insert's error.
func insertCaptureRow(ctx context.Context, db *Store, table string, row captureRow) error {
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	return execCaptureRow(ctx, tx, table, row)
}

func execCaptureRow(ctx context.Context, q interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, table string, row captureRow) error {
	columns := slices.Sorted(maps.Keys(row))
	places := make([]string, len(columns))
	args := make([]any, len(columns))
	for i, column := range columns {
		places[i] = fmt.Sprintf("$%d", i+1)
		args[i] = row[column]
	}
	_, err := q.Exec(ctx, fmt.Sprintf("insert into %s (%s) values (%s)", table, strings.Join(columns, ", "), strings.Join(places, ", ")), args...)
	return err
}

type captureCheckCase struct {
	name  string
	table string
	row   captureRow
	ok    bool
}

func captureCheckCases() []captureCheckCase {
	const someID = "6f8e2a4c-1b3d-4e5f-8a9b-0c1d2e3f4a5b"
	sum := sumOf("a")
	short, long := sum[:31], append(slices.Clone(sum), 0)
	evidence := json.RawMessage(`{"reader":"upload"}`)
	source := captureRow{
		"artifact_id": someID, "version_number": 1, "markdown_sha256": sum, "codec_revision": 1,
		"source_bytes": []byte("proof-source\x00\x01"), "content_digest": sum, "content_revision_p": 1,
		"content_revision_s": 1, "basis": "written", "recording_build": "capture-test",
	}
	auth := source.with(captureRow{"basis": "auth_direct_cut", "qualification_evidence": evidence})
	upload := source.with(captureRow{"basis": "upload_positive_origin", "qualification_evidence": evidence, "original_upload_bytes": []byte("# Upload\n")})
	native := captureRow{
		"artifact_id": someID, "block_id": "decision-1", "changed_version": 2, "kept_by": captureKeeper,
		"kept_at": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "text_sha256": hexSumOf("a"), "basis": "native",
		"consumed_bytes": []byte("a"), "reader_identity": "decisionread", "renderer_identity": "pmdoc",
		"selector": json.RawMessage(`{"blocks":["decision-1"]}`), "content_digest": sum, "content_revision_p": 1, "content_revision_s": 1,
	}
	recorded := native.with(captureRow{"basis": "recorded_text"})
	terminal := native.with(captureRow{
		"basis": "unconfirmed_shown_changed", "consumed_bytes": nil, "reader_identity": nil, "renderer_identity": nil,
		"selector": nil, "content_digest": nil, "content_revision_p": nil, "content_revision_s": nil,
	})
	origin := captureRow{
		"original_artifact_id": someID, "original_block_id": "heading-1", "original_changed_version": 1,
		"original_kept_by": captureKeeper, "original_kept_at": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		"original_text_sha256": hexSumOf("b"), "transfer_outcome": "matched",
	}
	converted := native.with(origin)
	event := captureRow{"original_event_id": int64(7), "original_actor": json.RawMessage(`{"kind":"user","id":"alice@example.com","proven":true}`)}
	sameText := captureRow{"review_id": someID, "mechanism": "same_text_restore", "compared_version": 1}
	structural := sameText.with(captureRow{"mechanism": "structural", "structural_cases": []string{"answerCase"}})
	witness := captureRow{"review_id": someID, "witness_revision": 1, "witness": json.RawMessage(`{"cases":["answerCase"]}`)}
	classification := captureRow{
		"artifact_id": someID, "version_number": 1, "markdown_sha256": sum, "bucket": "pre_migration",
		"cut_state": "no retained cut", "attempts": json.RawMessage(`[{"route":"auth_direct_cut","failure":"no retained cut"}]`),
		"display_binding_status": "bound", "classifying_build": "capture-test", "display_mode": "version",
		"observer_context": json.RawMessage(`{}`),
	}

	const (
		sources         = "artifact_version_sources"
		inputs          = "decision_keep_inputs"
		captures        = "artifact_review_capture"
		witnesses       = "artifact_review_carry_witness"
		classifications = "version_source_classifications"
	)
	return []captureCheckCase{
		{"a written source", sources, source, true},
		{"an AUTH source with its evidence", sources, auth, true},
		{"a Route U source with its upload bytes and evidence", sources, upload, true},
		{"a written source with evidence", sources, source.with(captureRow{"qualification_evidence": evidence}), false},
		{"a written source with upload bytes", sources, source.with(captureRow{"original_upload_bytes": []byte("x")}), false},
		{"an AUTH source with no evidence", sources, auth.with(captureRow{"qualification_evidence": nil}), false},
		{"an AUTH source with upload bytes", sources, auth.with(captureRow{"original_upload_bytes": []byte("x")}), false},
		{"a Route U source with no upload bytes", sources, upload.with(captureRow{"original_upload_bytes": nil}), false},
		{"a Route U source with no evidence", sources, upload.with(captureRow{"qualification_evidence": nil}), false},
		{"evidence that is no object", sources, auth.with(captureRow{"qualification_evidence": json.RawMessage(`["upload"]`)}), false},
		{"a source of another basis", sources, source.with(captureRow{"basis": "native"}), false},
		{"a Markdown hash of 31 bytes", sources, source.with(captureRow{"markdown_sha256": short}), false},
		{"a content digest of 33 bytes", sources, source.with(captureRow{"content_digest": long}), false},
		{"codec revision 0", sources, source.with(captureRow{"codec_revision": 0}), false},
		{"content revision P 0", sources, source.with(captureRow{"content_revision_p": 0}), false},
		{"no source bytes", sources, source.with(captureRow{"source_bytes": []byte{}}), false},
		{"no recording build", sources, source.with(captureRow{"recording_build": ""}), false},

		{"a native input", inputs, native, true},
		{"a native input with its unprojected source", inputs, native.with(captureRow{"source_bytes": []byte("proof-source\x00\x01"), "source_codec_revision": 1}), true},
		{"recorded text", inputs, recorded, true},
		{"a terminal unconfirmed Keep", inputs, terminal, true},
		{"a matched conversion", inputs, converted, true},
		{"an unconfirmed conversion with its input and its original event", inputs, converted.with(event).with(captureRow{"transfer_outcome": "unconfirmed"}), true},
		{"an unconfirmed conversion with no input", inputs, terminal.with(origin).with(captureRow{"transfer_outcome": "unconfirmed"}), true},
		{"a terminal Keep with consumed bytes", inputs, terminal.with(captureRow{"consumed_bytes": []byte("a")}), false},
		{"a terminal Keep with a digest", inputs, terminal.with(captureRow{"content_digest": sum, "content_revision_p": 1, "content_revision_s": 1}), false},
		{"a terminal Keep with a selector", inputs, terminal.with(captureRow{"selector": json.RawMessage(`{}`)}), false},
		{"a matched conversion with no input", inputs, terminal.with(origin), false},
		{"a native input with no bytes", inputs, native.with(captureRow{"consumed_bytes": nil}), false},
		{"a native input with no digest", inputs, native.with(captureRow{"content_digest": nil, "content_revision_p": nil, "content_revision_s": nil}), false},
		{"a native input with no selector", inputs, native.with(captureRow{"selector": nil}), false},
		{"a native input with no reader", inputs, native.with(captureRow{"reader_identity": nil}), false},
		{"a native input with an empty renderer", inputs, native.with(captureRow{"renderer_identity": ""}), false},
		{"recorded text with a native source", inputs, recorded.with(captureRow{"source_bytes": []byte("x"), "source_codec_revision": 1}), false},
		{"a source with no codec revision", inputs, native.with(captureRow{"source_bytes": []byte("x")}), false},
		{"a digest with no revision", inputs, native.with(captureRow{"content_revision_s": nil}), false},
		{"a Keep digest of 31 bytes", inputs, native.with(captureRow{"content_digest": short}), false},
		{"a selector that is no object", inputs, native.with(captureRow{"selector": json.RawMessage(`["decision-1"]`)}), false},
		{"a transfer outcome with no original Keep", inputs, native.with(captureRow{"transfer_outcome": "matched"}), false},
		{"an original Keep with no transfer outcome", inputs, converted.with(captureRow{"transfer_outcome": nil}), false},
		{"an original event with no actor", inputs, converted.with(captureRow{"original_event_id": int64(7)}), false},
		{"another transfer outcome", inputs, converted.with(captureRow{"transfer_outcome": "partial"}), false},
		{"another input basis", inputs, native.with(captureRow{"basis": "written"}), false},

		{"a same-text restore", captures, sameText, true},
		{"a structural carry", captures, structural, true},
		{"a structural carry of two cases", captures, structural.with(captureRow{"structural_cases": []string{"conversionCase", "restoreCase"}}), true},
		{"a same-text restore with cases", captures, sameText.with(captureRow{"structural_cases": []string{"answerCase"}}), false},
		{"a structural carry with no cases", captures, structural.with(captureRow{"structural_cases": nil}), false},
		{"a structural carry with an empty case list", captures, structural.with(captureRow{"structural_cases": []string{}}), false},
		{"a case of another name", captures, structural.with(captureRow{"structural_cases": []string{"answerCase", "guessCase"}}), false},
		{"a case named twice", captures, structural.with(captureRow{"structural_cases": []string{"answerCase", "readingCase", "answerCase"}}), false},
		{"another mechanism", captures, sameText.with(captureRow{"mechanism": "reason_text"}), false},
		{"compared version 0", captures, sameText.with(captureRow{"compared_version": 0}), false},

		{"a witness", witnesses, witness, true},
		{"witness revision 0", witnesses, witness.with(captureRow{"witness_revision": 0}), false},
		{"a witness that is no object", witnesses, witness.with(captureRow{"witness": json.RawMessage(`[]`)}), false},

		{"a pre-migration classification", classifications, classification, true},
		{"a window classification", classifications, classification.with(captureRow{"bucket": "b_to_bprime_window"}), true},
		{"another bucket", classifications, classification.with(captureRow{"bucket": "post_activation"}), false},
		{"no attempted route", classifications, classification.with(captureRow{"attempts": json.RawMessage(`[]`)}), false},
		{"attempts that are no list", classifications, classification.with(captureRow{"attempts": json.RawMessage(`{}`)}), false},
		{"a classification's Markdown hash of 31 bytes", classifications, classification.with(captureRow{"markdown_sha256": short}), false},
		{"no classifying build", classifications, classification.with(captureRow{"classifying_build": ""}), false},
		{"an observer context that is no object", classifications, classification.with(captureRow{"observer_context": json.RawMessage(`[]`)}), false},
	}
}

// TestTheCaptureChecksAdmitOnlyTheRowsEachBasisMeans holds each capture table's check constraints
// to the combinations its basis, mechanism or outcome means: each row a writer can mean is
// written, and each impossible one is refused with check_violation.
func TestTheCaptureChecksAdmitOnlyTheRowsEachBasisMeans(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := openTestStore(t)
	for _, c := range captureCheckCases() {
		err := insertCaptureRow(ctx, db, c.table, c.row)
		switch {
		case c.ok && err != nil:
			t.Errorf("%s (%s): refused: %v", c.name, c.table, err)
		case !c.ok && err == nil:
			t.Errorf("%s (%s): written, want refused", c.name, c.table)
		case !c.ok && sqlStateOf(err) != "23514":
			t.Errorf("%s (%s): refused with %v, want check_violation", c.name, c.table, err)
		}
	}
}
