package embedqueue

import (
	"context"
	_ "embed"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// mainCoverageQuery is the search coverage statement byte for byte as the Go of commit
// 948aeca5515454dbf0f194cd5de9aa382e9de5f0, the base of dispatch://INFRA-4241, built it as
// coverageQuery: the before text, kept as the oracle that the statement which replaced it is
// compared against, by the equality test below (TestCoverageAnswersWhatMainsStatementAnswers) and
// by the measurement of the two at production's size. The file testdata/main_coverage_query.sql
// is the statement: this package embeds it and cmd/dispatch's process tests read it
// (readCoverageOracles), so both hold the route to one text. The file must never be edited to
// follow a schema change: a copy edited to fit answers for nothing that was ever served. If the
// schema stops answering it, the oracle is retired with the tests that read it.
//
//go:embed testdata/main_coverage_query.sql
var mainCoverageQuery string

// coverageRow is one row of a coverage statement, all six of its columns: the kind, whether the
// report covers it, its items, how many are current and how many failed, and its oldest lacking
// age in seconds (null when nothing of it lacks).
type coverageRow struct {
	kind                   string
	indexed                bool
	items, current, failed int64
	oldest                 *int64
}

func (r coverageRow) String() string {
	oldest := "null"
	if r.oldest != nil {
		oldest = strconv.FormatInt(*r.oldest, 10)
	}
	return fmt.Sprintf("%s indexed=%t items=%d current=%d failed=%d oldest=%s", r.kind, r.indexed, r.items, r.current, r.failed, oldest)
}

// coverageRowsOf reads every row statement answers for identity ($1) in tx: each whole row
// rendered, in sorted order, so two answers compare as sets of rows, and the rows by kind. An
// oldest lacking age below 0 - a row pending since a moment after the statement's now() - is read
// as 0, as coverageRead reads it, so a statement's answer compares with the report's.
func coverageRowsOf(t *testing.T, tx pgx.Tx, statement, identity string) ([]string, map[string]coverageRow) {
	t.Helper()
	rows, err := tx.Query(context.Background(), statement, identity)
	if err != nil {
		t.Fatalf("run the coverage statement for %q: %v", identity, err)
	}
	defer rows.Close()
	var rendered []string
	byKind := map[string]coverageRow{}
	for rows.Next() {
		var row coverageRow
		if err := rows.Scan(&row.kind, &row.indexed, &row.items, &row.current, &row.failed, &row.oldest); err != nil {
			t.Fatalf("scan a coverage row: %v", err)
		}
		if row.oldest != nil && *row.oldest < 0 {
			*row.oldest = 0
		}
		rendered = append(rendered, row.String())
		byKind[row.kind] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the coverage statement for %q: %v", identity, err)
	}
	slices.Sort(rendered)
	return rendered, byKind
}

// reportRowsOf renders report, as coverageRead answers it, in coverageRowsOf's form: a row for each
// covered kind with its items, current, failed and oldest lacking age, and a row for each
// not-indexed kind with its items alone, so the report compares with a statement's answer row for
// row. A covered kind the report answers all zeros for, with no oldest lacking age, has no row, as
// main's statements answer none for a kind holding no item. A covered kind whose lacking is not
// its items less its current and failed carries it in its row, which then matches no statement's.
func reportRowsOf(report model.SearchCoverage) ([]string, map[string]coverageRow) {
	var rendered []string
	byKind := map[string]coverageRow{}
	for kind, counts := range map[string]model.SearchCoverageCounts{
		"issue": report.Kinds.Issue, "document_block": report.Kinds.DocumentBlock, "comment_block": report.Kinds.CommentBlock,
		"message_block": report.Kinds.MessageBlock, "ask_part": report.Kinds.AskPart,
	} {
		if counts == (model.SearchCoverageCounts{}) {
			continue
		}
		row := coverageRow{kind: kind, indexed: true, items: counts.Items, current: counts.Current, failed: counts.Failed, oldest: counts.OldestLackingSeconds}
		line := row.String()
		if counts.Lacking != counts.Items-counts.Current-counts.Failed {
			line += fmt.Sprintf(" lacking=%d", counts.Lacking)
		}
		rendered = append(rendered, line)
		byKind[kind] = row
	}
	for _, kind := range report.NotIndexed {
		row := coverageRow{kind: kind.Kind, items: kind.Items}
		rendered = append(rendered, row.String())
		byKind[kind.Kind] = row
	}
	slices.Sort(rendered)
	return rendered, byKind
}

// inSavepoint runs read in a savepoint of tx that it then rolls back, which undoes every setting
// read set local and leaves tx's snapshot as it was: a statement after it plans as though none had
// been set.
func inSavepoint(t *testing.T, tx pgx.Tx, read func(savepoint pgx.Tx)) {
	t.Helper()
	ctx := context.Background()
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("open a savepoint: %v", err)
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	read(savepoint)
}

// headRowsOf reads Coverage's read (coverageRead) for identity in tx as Coverage runs it, under
// the settings planCoverage sets, in a savepoint (inSavepoint), and answers the report as rows
// (reportRowsOf). A read that answers an error fails the test: the comparison is of counts.
func headRowsOf(t *testing.T, tx pgx.Tx, identity string) (rendered []string, byKind map[string]coverageRow) {
	t.Helper()
	inSavepoint(t, tx, func(savepoint pgx.Tx) {
		ctx := context.Background()
		if err := planCoverage(ctx, savepoint); err != nil {
			t.Fatalf("plan Coverage's read as Coverage does: %v", err)
		}
		report, err := coverageRead(ctx, savepoint, identity)
		if err != nil {
			t.Fatalf("Coverage's read (coverageRead) for %q answers %v, want the counts", identity, err)
		}
		rendered, byKind = reportRowsOf(report)
	})
	return rendered, byKind
}

// mainRouteRowsOf reads main's route statement (mainRouteCoverageStatement) for identity in tx
// under the settings main ran it under (mainRouteCoverageSettings), in a savepoint (inSavepoint).
func mainRouteRowsOf(t *testing.T, tx pgx.Tx, identity string) (rendered []string, byKind map[string]coverageRow) {
	t.Helper()
	inSavepoint(t, tx, func(savepoint pgx.Tx) {
		mustExec(t, savepoint, mainRouteCoverageSettings)
		rendered, byKind = coverageRowsOf(t, savepoint, mainRouteCoverageStatement, identity)
	})
	return rendered, byKind
}

// The three sides every comparison of the report's answers reads, as its failures name them.
const (
	headSide      = "Coverage's read (coverageRead)"
	mainRouteSide = "main's route statement (mainRouteCoverageStatement)"
	mainSide      = "the statement before it (mainCoverageQuery)"
)

// requireCoverageSidesAgree reads in tx, a REPEATABLE READ transaction, so at one snapshot and one
// now(), the three sides of the report's comparison for identity: Coverage's read (headRowsOf),
// main's route statement (mainRouteRowsOf) and the statement before it (mainCoverageQuery). It
// fails the test unless all three answer the same rows, whole - each kind and member with its
// items, current, failed and oldest lacking age - naming the side that differs and printing all
// three. It answers the rows mainCoverageQuery and Coverage's read gave, by kind.
func requireCoverageSidesAgree(t *testing.T, tx pgx.Tx, stage, identity string) (mains, heads map[string]coverageRow) {
	t.Helper()
	mainRows, mains := coverageRowsOf(t, tx, mainCoverageQuery, identity)
	routeRows, _ := mainRouteRowsOf(t, tx, identity)
	headRows, heads := headRowsOf(t, tx, identity)
	headRoute, headMain, routeMain := slices.Equal(headRows, routeRows), slices.Equal(headRows, mainRows), slices.Equal(routeRows, mainRows)
	var differs string
	switch {
	case headRoute && headMain:
		return mains, heads
	case routeMain:
		differs = headSide + " differs from the other two"
	case headMain:
		differs = mainRouteSide + " differs from the other two"
	case headRoute:
		differs = mainSide + " differs from the other two"
	default:
		differs = "all three sides differ"
	}
	t.Errorf("%s, identity %q, in one snapshot: %s:\n%s:\n  %s\n%s:\n  %s\n%s:\n  %s", stage, identity, differs,
		headSide, strings.Join(headRows, "\n  "), mainRouteSide, strings.Join(routeRows, "\n  "), mainSide, strings.Join(mainRows, "\n  "))
	return mains, heads
}

// requireMainsAnswer compares the report's three sides (requireCoverageSidesAgree) in one
// REPEATABLE READ, read-only transaction, so all read one snapshot and one now(), for the
// configured identity, for none ("") and for another identity. It answers the rows
// mainCoverageQuery and Coverage's read gave for the configured identity, by kind.
func requireMainsAnswer(t *testing.T, database *store.Store, stage string) (mains, heads map[string]coverageRow) {
	t.Helper()
	return requireMainsAnswerFor(t, database, stage, configuredIdentity)
}

// requireMainsAnswerFor is requireMainsAnswer with identity as the configured embedder's, as it is
// once the embedder has changed: it compares the three sides for identity, for configuredIdentity
// where identity is another, for none and for foreignIdentity, and answers the rows
// mainCoverageQuery and Coverage's read gave for identity, by kind.
func requireMainsAnswerFor(t *testing.T, database *store.Store, stage, identity string) (mains, heads map[string]coverageRow) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("%s: begin the snapshot every side reads: %v", stage, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	identities := []string{identity, "", foreignIdentity}
	if identity != configuredIdentity {
		identities = append(identities, configuredIdentity)
	}
	for _, compared := range identities {
		mainKinds, headKinds := requireCoverageSidesAgree(t, tx, stage, compared)
		if compared == identity {
			mains, heads = mainKinds, headKinds
		}
	}
	return mains, heads
}

// updateRow sets set (whose arguments are $3 on) on the embeddings row of kind and id ($1 and
// $2), failing unless it wrote exactly that one row.
func updateRow(t *testing.T, q querier, kind, id, set string, args ...any) {
	t.Helper()
	tag, err := q.Exec(context.Background(), `update embeddings set `+set+` where kind = $1 and id = $2`, append([]any{kind, id}, args...)...)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("update %s %s set %s: %v (rows %d)", kind, id, set, err, tag.RowsAffected())
	}
}

// embedRowAs commits to the row of kind and id a vector of identity at the row's current text,
// as commitEmbeddings commits one.
func embedRowAs(t *testing.T, q querier, kind, id, identity string) {
	t.Helper()
	updateRow(t, q, kind, id, `embedding = $3::vector, model = $4, embedded_hash = content_hash, embedded_at = now()`,
		embed.Literal(oneVector()), identity)
}

// seedWindowStates writes, for each window kind, one row in each state a window row can be in
// that the report tells apart, as the writer of windows writes it (enqueueWindow) and the queue
// then leaves it: embedded at its text by the configured identity, by another, or at an older
// text; waiting for its first vector; dead with no vector or with an older one; and the three
// shapes of text the blank test reads - white space alone, embedded or waiting, and text that
// begins with white space or outside ASCII. Each kind's rows waited a time of their own, so each
// kind's oldest lacking age is its own, and a blank row waited longest of all, so counting one
// would move that age.
func seedWindowStates(t *testing.T, q querier) {
	t.Helper()
	for position, kind := range windowCoverageKinds {
		owner := kind + "/oracle"
		window := func(state, text string) string {
			t.Helper()
			enqueueWindow(t, q, kind, owner, state, text, "b1")
			return owner + "#" + state
		}
		waited := func(hours int) string { return strconv.Itoa(position+hours) + " hours" }
		embedRowAs(t, q, kind, window("current", "A window embedded at its current text"), configuredIdentity)
		updateRow(t, q, kind, window("pending", "A window waiting for its first vector"), `pending_since = now() - $3::interval`, waited(1))
		updateRow(t, q, kind, window("dead", "A window whose text the model refused"),
			`dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $3`, configuredIdentity)
		older := window("dead-older", "A window that died at a text after the one it was embedded at")
		embedRowAs(t, q, kind, older, configuredIdentity)
		updateRow(t, q, kind, older, `embedded_hash = 'an older text', dead = true, confirmed_failures = 10, dead_model = $3`, configuredIdentity)
		embedRowAs(t, q, kind, window("foreign", "A window another identity embedded"), foreignIdentity)
		stale := window("stale", "A window embedded at an older text")
		embedRowAs(t, q, kind, stale, configuredIdentity)
		updateRow(t, q, kind, stale, `embedded_hash = 'an older text', pending_since = now() - $3::interval`, waited(2))
		updateRow(t, q, kind, window("blank", " \n\t "), `pending_since = now() - $3::interval`, waited(30))
		embedRowAs(t, q, kind, window("blank-embedded", "\t"), configuredIdentity)
		embedRowAs(t, q, kind, window("leading-space", "\n  A window that begins with white space"), configuredIdentity)
		updateRow(t, q, kind, window("non-ascii", "Ünïcödé, a window that begins outside ASCII"), `pending_since = now() - $3::interval`, waited(5))
	}
}

// coverageStates names what seedEveryCoverageState wrote that changeInputsAfterRecording changes.
type coverageStates struct {
	// titleRestored and specRestored are issues whose inputs change with their triggers off: a
	// title, and the markdown of the latest version of specRestoredDocument, in place.
	titleRestored, specRestored, specRestoredDocument string
	// titleEdited and specVersioned are issues whose inputs change with their triggers on: a title
	// edit, and a new version of specVersionedDocument.
	titleEdited, specVersioned, specVersionedDocument string
	// rowGone is an issue whose embeddings row is deleted.
	rowGone string
}

// seedEveryCoverageState writes every state an item can be in, the windows' (seedWindowStates)
// and the issue's: embedded at its title and spec, with no primary document, with a primary
// document that has no version, with a spec that is blank, with a blank or white-space title and
// a spec, with a blank or white-space title and none (no item), with a title that begins with
// white space or outside ASCII, dead, waiting for its first vector, embedded by another identity,
// embedded at an older text, and with no embeddings row at all; and the issues whose inputs
// changeInputsAfterRecording changes, each embedded at its current text.
func seedEveryCoverageState(t *testing.T, database *store.Store) coverageStates {
	t.Helper()
	const project = "ORCL"
	q := database.Pool
	number := 0
	issue := func(title, spec string) (key, document string) {
		t.Helper()
		number++
		key = fmt.Sprintf("%s-%d", project, number)
		seedIssue(t, database, project, key, title)
		if spec != "" {
			document = seedSpec(t, q, project, key, spec)
		}
		return key, document
	}
	current := func(title, spec string) string {
		t.Helper()
		key, _ := issue(title, spec)
		embedRowAs(t, q, "issue", key, configuredIdentity)
		return key
	}

	current("An issue embedded at its title and spec", "## Summary\n\nThe spec it was embedded at.\n")
	current("An issue with no primary document", "")
	noVersion, _ := issue("An issue whose primary document has no version", "")
	mustExec(t, q, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, $2, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')`, noVersion, project)
	embedRowAs(t, q, "issue", noVersion, configuredIdentity)
	current("An issue whose spec is blank", " \n\t\n")
	current("", "A spec under a blank title")
	current("\t", "A spec under a white-space title")
	issue("", "")
	issue(" \t ", "")
	current("  A title that begins with white space", "")
	current("Ünïcödé, a title that begins outside ASCII", "## Summary\n\nNaïve café.\n")
	dead, _ := issue("An issue whose text the model refused", "")
	updateRow(t, q, "issue", dead, `dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $3`, configuredIdentity)
	pending, _ := issue("An issue waiting for its first vector", "")
	updateRow(t, q, "issue", pending, `pending_since = now() - interval '3 hours'`)
	foreign, _ := issue("An issue another identity embedded", "")
	embedRowAs(t, q, "issue", foreign, foreignIdentity)
	older := current("An issue embedded at an older text", "")
	updateRow(t, q, "issue", older, `embedded_hash = 'an older text'`)
	// With no row the item ages from its write, which is the oldest of any issue's.
	noRow, _ := issue("An issue the queue holds no row of", "")
	mustExec(t, q, `delete from embeddings where kind = 'issue' and id = $1`, noRow)
	mustExec(t, q, `update issues set created_at = now() - interval '7 hours' where key = $1`, noRow)

	var states coverageStates
	states.titleRestored = current("A title the trigger saw", "## Summary\n\nA spec.\n")
	states.specRestored, states.specRestoredDocument = issue("A spec changed in place", "## Summary\n\nThe first version.\n")
	addVersion(t, q, states.specRestoredDocument, 2, "## Summary\n\nThe latest version, as it was embedded.\n")
	enqueueOwedText(t, q, states.specRestored)
	embedRowAs(t, q, "issue", states.specRestored, configuredIdentity)
	states.titleEdited = current("A title its trigger sees edited", "")
	states.specVersioned, states.specVersionedDocument = issue("A spec that takes a new version", "## Summary\n\nThe first version.\n")
	embedRowAs(t, q, "issue", states.specVersioned, configuredIdentity)
	states.rowGone = current("An issue whose row goes once its source is recorded", "")

	seedWindowStates(t, q)
	return states
}

// changeInputsAfterRecording changes, after the record step has recorded every issue's source,
// each input an issue's text is built from: a title and the latest version's markdown, in place,
// each with its table's triggers off (withTableTriggersOff), which leave the issue's row embedded
// at its old text; a title edit with its trigger on and a new spec version, each of which leaves
// the row embedded at its old text and the issue owed its new one (embeddings_issue_owed,
// migrations 20261209213003 and 20261221032447); and an issue's row deleted. It also adds an
// issue embedded at its text that no record run has seen, and rewrites a window at a new text, as
// its writer would. The owed issues wait a moment, where the issue its row deleted has waited
// hours, so main's statements, which read an issue's wait from its row's pending_since alone, name
// the same oldest lacking issue as the report does.
func changeInputsAfterRecording(t *testing.T, database *store.Store, states coverageStates) {
	t.Helper()
	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `update issues set title = 'A title restored with its trigger off' where key = $1`, states.titleRestored)
	})
	withTableTriggersOff(t, database, "artifact_versions", func(q querier) {
		mustExec(t, q, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 2`,
			states.specRestoredDocument, "## Summary\n\nThe latest version, changed in place.\n")
	})
	mustExec(t, database.Pool, `update issues set title = 'A title edited with its trigger on' where key = $1`, states.titleEdited)
	addVersion(t, database.Pool, states.specVersionedDocument, 2, "## Summary\n\nA new version.\n")
	mustExec(t, database.Pool, `delete from embeddings where kind = 'issue' and id = $1`, states.rowGone)
	seedIssue(t, database, "ORCL", "ORCL-UNRECORDED", "An issue embedded after the record run")
	embedRowAs(t, database.Pool, "issue", "ORCL-UNRECORDED", configuredIdentity)
	enqueueWindow(t, database.Pool, "document_block", "document_block/oracle", "current", "A window rewritten at a new text", "b1")
}

// trustedIssues counts the issue items (issues whose text has something to embed) whose row
// holds a vector of identity at that row's content_hash: the issues a statement that took
// content_hash for the hash of the issue's current text would count current. stale is how many
// of them have a content_hash that is not that hash: the issues whose inputs changed with their
// triggers off, and those owed a spec's text the queue has not written yet. It is spelled from the
// pass's own text and hash expressions (issueText, contentHash, nothingToEmbed), not from the
// report's.
func trustedIssues(t *testing.T, database *store.Store, identity string) (trusted, stale int64) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), count(*) filter (where e.content_hash <> `+contentHash(issueText)+`)
		from issues i join embeddings e on e.kind = 'issue' and e.id = i.key
		where not `+nothingToEmbed(issueText)+`
		  and e.embedding is not null and e.model = $1 and e.embedded_hash = e.content_hash`, identity,
	).Scan(&trusted, &stale); err != nil {
		t.Fatalf("count the issues whose row holds a vector of %q at its content_hash: %v", identity, err)
	}
	return trusted, stale
}

// The report's read (coverageRead) answers what main's statements (mainRouteCoverageStatement and
// mainCoverageQuery) answered, row for row, each under its settings (requireMainsAnswer), over
// every state an item can be in (seedEveryCoverageState), filled once after the seed, for the
// configured identity, for none and for another, read in one snapshot: before any record run,
// when every issue builds and hashes its text; once the record step has recorded every issue's
// source, when main's route statement reads most issues' hashes from their rows; and once every
// input an issue's text is built from has changed after its source was recorded
// (changeInputsAfterRecording) and one recount (CountsDeps.recount) has run.
//
// Two of those changes, a title and the latest version's markdown, are written with their tables'
// triggers off, so no counting trigger fires for them, and the counts follow such a write at the
// counts loop's next recount, not at once. So the last stage
// reads the report after one recount, for the configured identity, as a server with an embedder
// reads it, and for none, as a server with no embedder does. It is not vacuous: the two issues
// whose inputs changed with their triggers off, the one whose title was edited and the one whose
// spec took a version the queue has not embedded still hold a vector of the configured identity at
// their rows' content_hash, so a report that trusted a recorded source beyond the inputs it names
// would count them current. Both statements count them lacking, and so do the counts once recounted.
func TestCoverageAnswersWhatMainsStatementAnswers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	states := seedEveryCoverageState(t, database)
	fillCounts(t, database)
	requireIssuesCurrent := func(stage string, mains, heads map[string]coverageRow, want int64) {
		t.Helper()
		for name, rows := range map[string]map[string]coverageRow{"main's statement": mains, "Coverage's read": heads} {
			if got := rows["issue"].current; got != want {
				t.Errorf("%s: %s counts %d issues current, want %d: %v", stage, name, got, want, rows["issue"])
			}
		}
	}

	var sources int
	if err := database.Pool.QueryRow(ctx, `select count(*) from embedding_issue_sources`).Scan(&sources); err != nil || sources != 0 {
		t.Fatalf("embedding_issue_sources holds %d rows before any record run (%v), want none", sources, err)
	}
	requireMainsAnswer(t, database, "before any record run")

	if recordOnce(t, database) == 0 {
		t.Fatal("the record step recorded no issue's source, so the refresh would read no hash from a row")
	}
	mains, heads := requireMainsAnswer(t, database, "after the record step")
	trusted, stale := trustedIssues(t, database, configuredIdentity)
	if stale != 0 {
		t.Fatalf("after the record step %d issues hold a vector at a content_hash that is not their text's, want none yet", stale)
	}
	requireIssuesCurrent("after the record step", mains, heads, trusted)

	changeInputsAfterRecording(t, database, states)
	if err := (CountsDeps{Store: database}).recount(ctx); err != nil {
		t.Fatalf("recount after the inputs changed: %v", err)
	}
	mains, heads = requireMainsAnswer(t, database, "after the inputs changed and one recount")
	trusted, stale = trustedIssues(t, database, configuredIdentity)
	if stale != 4 {
		t.Fatalf("after the inputs changed %d issues hold a vector at a content_hash that is not their text's, want the 2 changed with their triggers off and the 2 owed their new title's and new spec's texts", stale)
	}
	requireIssuesCurrent("after the inputs changed and one recount", mains, heads, trusted-stale)
}

// The report's two window indexes (migrations 20261124011835 and 20261124011836).
const (
	windowEmbeddedIndex   = "embeddings_window_embedded_since"
	windowUnembeddedIndex = "embeddings_window_unembedded_since"
)
