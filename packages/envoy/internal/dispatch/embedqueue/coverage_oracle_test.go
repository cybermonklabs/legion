package embedqueue

import (
	"context"
	_ "embed"
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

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

func queueRow(t *testing.T, q querier, kind, id, set string, args ...any) {
	t.Helper()
	if kind == issueKind {
		enqueueIssueFixture(t, q, id)
	}
	tag, err := q.Exec(context.Background(), `update embedding_queue set `+set+` where kind = $1 and id = $2`, append([]any{kind, id}, args...)...)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("update the queued %s %s set %s: %v (rows %d)", kind, id, set, err, tag.RowsAffected())
	}
}

const refusedByTheModel = `dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $3`

func embedRowAs(t *testing.T, q querier, kind, id, identity string) {
	t.Helper()
	if kind == issueKind {
		saveHeadIssueVector(t, q, id, identity)
		return
	}
	embedWindowsAs(t, q, kind, []string{id}, identity)
}

func embedWindowsAs(t *testing.T, q querier, kind string, ids []string, identity string) {
	t.Helper()
	var hashes []string
	if err := q.QueryRow(context.Background(), `select array_agg(content_hash order by array_position($2::text[], id))
		from embedding_queue where kind = $1 and id = any($2)`, kind, ids).Scan(&hashes); err != nil || len(hashes) != len(ids) {
		t.Fatalf("the queue holds %d of the %d %s windows to embed: %v", len(hashes), len(ids), kind, err)
	}
	kinds, vectors := slices.Repeat([]string{kind}, len(ids)), slices.Repeat([]string{embed.Literal(oneVector())}, len(ids))
	mustExec(t, q, storeQueuedVector, kinds, ids, hashes, vectors, identity, false)
	mustExec(t, q, deleteStoredQueueRows, kinds, ids, hashes)
}

func queueStoredWindow(t *testing.T, q querier, kind, id string) {
	t.Helper()
	mustExec(t, q, `insert into embedding_queue (kind, id, text_snapshot, content_hash, covers, project_key)
		select kind, id, text_snapshot, content_hash, covers, project_key from embeddings where kind = $1 and id = $2`, kind, id)
}

func seedWindowStates(t *testing.T, q querier) {
	t.Helper()
	const olderText = "The older text it was embedded at"
	for position, kind := range windowCoverageKinds {
		owner := kind + "/oracle"
		window := func(state, text string) string {
			t.Helper()
			enqueueWindow(t, q, kind, owner, state, text, "b1")
			return owner + "#" + state
		}
		waited := func(hours int) string { return strconv.Itoa(position+hours) + " hours" }
		embedRowAs(t, q, kind, window("current", "A window embedded at its current text"), configuredIdentity)
		queueRow(t, q, kind, window("pending", "A window waiting for its first vector"), `pending_since = now() - $3::interval`, waited(1))
		queueRow(t, q, kind, window("dead", "A window whose text the model refused"), refusedByTheModel, configuredIdentity)
		embedRowAs(t, q, kind, window("dead-older", olderText), configuredIdentity)
		queueRow(t, q, kind, window("dead-older", "A window that died at a text after the one it was embedded at"), refusedByTheModel, configuredIdentity)
		embedRowAs(t, q, kind, window("foreign", "A window another identity embedded"), foreignIdentity)
		embedRowAs(t, q, kind, window("stale", olderText), configuredIdentity)
		queueRow(t, q, kind, window("stale", "A window embedded at an older text"), `pending_since = now() - $3::interval`, waited(2))
		queueRow(t, q, kind, window("blank", " \n\t "), `pending_since = now() - $3::interval`, waited(30))
		embedRowAs(t, q, kind, window("blank-embedded", "\t"), configuredIdentity)
		embedRowAs(t, q, kind, window("leading-space", "\n  A window that begins with white space"), configuredIdentity)
		queueRow(t, q, kind, window("non-ascii", "Ünïcödé, a window that begins outside ASCII"), `pending_since = now() - $3::interval`, waited(5))
	}
}

type coverageStates struct {
	titleRestored, specRestored, specRestoredDocument string
	titleEdited, specVersioned, specVersionedDocument string
	rowGone                                           string
}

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
	queueRow(t, q, issueKind, dead, refusedByTheModel, configuredIdentity)
	pending, _ := issue("An issue waiting for its first vector", "")
	queueRow(t, q, issueKind, pending, `pending_since = now() - interval '3 hours'`)
	foreign, _ := issue("An issue another identity embedded", "")
	embedRowAs(t, q, "issue", foreign, foreignIdentity)
	older, _ := issue("An issue embedded at an older text", "")
	saveIssueVectorAt(t, q, older, "An older title", "")
	noRow, _ := issue("An issue the queue holds no row of", "")
	mustExec(t, q, `update issues set created_at = now() - interval '7 hours' where key = $1`, noRow)

	var states coverageStates
	states.titleRestored = current("A title the trigger saw", "## Summary\n\nA spec.\n")
	states.specRestored, states.specRestoredDocument = issue("A spec changed in place", "## Summary\n\nThe first version.\n")
	addVersion(t, q, states.specRestoredDocument, 2, "## Summary\n\nThe latest version, as it was embedded.\n")
	embedRowAs(t, q, "issue", states.specRestored, configuredIdentity)
	states.titleEdited = current("A title its trigger sees edited", "")
	states.specVersioned, states.specVersionedDocument = issue("A spec that takes a new version", "## Summary\n\nThe first version.\n")
	embedRowAs(t, q, "issue", states.specVersioned, configuredIdentity)
	states.rowGone = current("An issue whose row goes once its source is recorded", "")

	seedWindowStates(t, q)
	return states
}

func requireStateCounts(t *testing.T, database *store.Store, stage string, want map[string]model.SearchCoverageCounts) {
	t.Helper()
	_, counted := reportRowsOf(readHeadCoverage(t, database, configuredIdentity))
	for kind, counts := range want {
		got := counted[kind]
		if got.items != counts.Items || got.current != counts.Current || got.failed != counts.Failed {
			t.Errorf("%s: %s, want items=%d current=%d failed=%d", stage, got, counts.Items, counts.Current, counts.Failed)
		}
	}
	requireHeadAnswer(t, database, stage)
}

func TestCoverageCountsEveryStateBeforeAndAfterItsInputsChange(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	states := seedEveryCoverageState(t, database)
	applyMarks(t, database)
	want := map[string]model.SearchCoverageCounts{issueKind: {Items: 18, Current: 13, Failed: 1}}
	for _, kind := range windowCoverageKinds {
		want[kind] = model.SearchCoverageCounts{Items: 8, Current: 2, Failed: 2}
	}
	requireStateCounts(t, database, "once the marks are applied", want)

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
	seedIssue(t, database, "ORCL", "ORCL-ADDED", "An issue embedded after the marks were applied")
	saveHeadIssueVector(t, database.Pool, "ORCL-ADDED", configuredIdentity)
	mustExec(t, database.Pool, `select embedding_windows_enqueue('document_block', 'document_block/oracle',
		'[{"suffix":"current","text":"A window rewritten at a new text","covers":["b1"]}]')`)

	recountCoverage(t, database)
	want[issueKind] = model.SearchCoverageCounts{Items: 19, Current: 9, Failed: 1}
	want["document_block"] = model.SearchCoverageCounts{Items: 8, Current: 1, Failed: 2}
	requireStateCounts(t, database, "after the inputs changed and one recount", want)
}
