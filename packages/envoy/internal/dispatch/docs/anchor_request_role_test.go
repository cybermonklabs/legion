package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var anchorEditRules = []store.OwnerRule{
	store.OwnerReadsAccess, store.OwnerFiltersIssueKeys, store.OwnerRecordsSessionUse, store.OwnerMaintainsRequestKeys,
	store.OwnerJudgesSpecForm, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork,
	store.OwnerStatesDerivedGraph, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences,
}

type anchorWriter struct {
	service    *Service
	requests   *store.Store
	artifactID string
	issueKey   *string
	viewer     store.Viewer
	actor      model.Actor
}

var anchorDocuments = []struct {
	name string
	open func(t *testing.T, markdown string) anchorWriter
}{
	{"an issue's document", newIssueAnchorWriter},
	{"a conversation's file", newConversationAnchorWriter},
}

func newIssueAnchorWriter(t *testing.T, markdown string) anchorWriter {
	t.Helper()
	database := storetest.Open(t)
	return newAnchorWriter(t, database, createDocument(t, database, "# First"), markdown, new("DOC-1"),
		store.Viewer{Person: "alice", Sees: []string{"DOC"}, Open: true})
}

func newConversationAnchorWriter(t *testing.T, markdown string) anchorWriter {
	t.Helper()
	database := storetest.Open(t)
	var artifactID string
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(t.Context(), `
			insert into artifacts (session_id, slug, name, kind, created_by)
			values ('session-0123456789abcdef', 'document-md', 'document.md', 'doc', '{"kind":"user","id":"alice"}')
			returning id::text
		`).Scan(&artifactID); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1, 1, '# First', '[{"kind":"user","id":"alice"}]')
		`, artifactID)
		return err
	}); err != nil {
		t.Fatalf("store the conversation's file: %v", err)
	}
	return newAnchorWriter(t, database, artifactID, markdown, nil, store.Viewer{Person: "alice"})
}

func newAnchorWriter(t *testing.T, database *store.Store, artifactID, markdown string, issueKey *string, viewer store.Viewer) anchorWriter {
	t.Helper()
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, markdown)
	return anchorWriter{
		service: service, requests: storetest.Request(t, database), artifactID: artifactID, issueKey: issueKey,
		viewer: viewer, actor: model.Actor{Kind: "user", ID: viewer.Person},
	}
}

func (w anchorWriter) context(t *testing.T) context.Context {
	t.Helper()
	return store.WithOwnerRules(store.WithViewer(t.Context(), w.viewer), "POST /api/v2/artifacts/{id}/edits", anchorEditRules)
}

func (w anchorWriter) mark(t *testing.T, kind MarkKind, id, quote string) {
	t.Helper()
	if _, err := joinedMarkQuote(w.service, w.artifactID, MarkSpec{
		Kind: kind, ID: id, By: model.Actor{Kind: "user", ID: "bob"},
	}, quote, nil); err != nil {
		t.Fatalf("mark %q: %v", quote, err)
	}
}

func (w anchorWriter) record(t *testing.T, kind MarkKind, id, markID, quote string, hidden bool) {
	t.Helper()
	anchor, err := json.Marshal(model.Anchor{ArtifactID: w.artifactID, MarkID: markID, Version: 1, Quote: quote})
	if err != nil {
		t.Fatalf("encode the anchor on %q: %v", quote, err)
	}
	author := w.actor
	var artifactID, reservedFor *string
	if w.issueKey == nil {
		artifactID = &w.artifactID
	}
	if hidden {
		author.ID = "bob"
		if w.issueKey != nil {
			reservedFor = &author.ID
		}
	}
	statement := `insert into comments (id, issue_key, artifact_id, author, body, anchor, reader_person)
		values ($1, $2, $3, $4, 'A comment.', $5, $6)`
	if kind == MarkAsk {
		statement = `insert into asks (id, issue_key, artifact_id, author, question, anchor, reader_person)
			values ($1, $2, $3, $4, 'A question?', $5, $6)`
	}
	if err := pgx.BeginFunc(t.Context(), w.service.store.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), statement, id, w.issueKey, artifactID, author, anchor, reservedFor); err != nil {
			return err
		}
		if kind != MarkAsk {
			return nil
		}
		_, err := w.service.events.Append(t.Context(), tx, model.Event{
			IssueKey: w.issueKey, ArtifactID: artifactID, Type: "ask.opened", Actor: author,
			Payload: model.NewAskEventPayload(model.Ask{ID: id}, model.ReferenceChanges{}, ""),
		})
		return err
	}); err != nil {
		t.Fatalf("record the %s on %q: %v", kind, quote, err)
	}
	readable, err := anchorReadable(w.context(t), w.requests.Pool, anchoredMark{id: id})
	if err != nil {
		t.Fatalf("read the %s on %q as its editor: %v", kind, quote, err)
	}
	if readable == hidden {
		t.Fatalf("the editor reads the %s on %q: %t, want %t", kind, quote, readable, !hidden)
	}
}

func (w anchorWriter) commit(t *testing.T, write func(ctx context.Context) error) []model.Event {
	t.Helper()
	ctx := w.context(t)
	tx, err := w.requests.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := w.service.Join(ctx, tx)
	defer ledger.Discard()
	if err := write(joined); err != nil {
		t.Fatalf("write as the editor: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	return slices.Clone(ledger.events)
}

func attemptOn(t *testing.T, ctx context.Context, service *Service, pool *store.Pool, write func(ctx context.Context, tx pgx.Tx) error) error {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the attempt: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	return write(joined, tx)
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestAnEditMovesTheAnchorsItsEditorCannotReadAndNamesThemNowhere(t *testing.T) {
	t.Parallel()
	rows := []struct {
		kind             MarkKind
		id, quote, moved string
		table, eventType string
		hidden           bool
	}{
		{MarkComment, "00000000-0000-4000-8000-0000000000c1", "brown", "browner", "comments", "comment.anchor_refreshed", true},
		{MarkAsk, "00000000-0000-4000-8000-0000000000a1", "lazy", "lazier", "asks", "ask.anchor_refreshed", true},
		{MarkComment, "00000000-0000-4000-8000-0000000000c2", "quick", "quicker", "comments", "comment.anchor_refreshed", false},
	}
	for _, document := range anchorDocuments {
		t.Run(document.name, func(t *testing.T) {
			writer := document.open(t, "The quick brown fox passes the lazy dog.\n")
			ops := make([]model.EditOp, 0, len(rows))
			for _, row := range rows {
				writer.mark(t, row.kind, row.id, row.quote)
				writer.record(t, row.kind, row.id, row.id, row.quote, row.hidden)
				ops = append(ops, model.EditOp{Op: "replace", Find: row.quote, With: row.moved})
			}
			var before int64
			if err := writer.service.store.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&before); err != nil {
				t.Fatal(err)
			}

			var outcome EditOutcome
			published := writer.commit(t, func(ctx context.Context) (err error) {
				outcome, err = writer.service.ApplyOps(ctx, writer.artifactID, ops, writer.actor, nil)
				return err
			})

			response, err := json.Marshal(outcome)
			if err != nil {
				t.Fatal(err)
			}
			announced, err := json.Marshal(published)
			if err != nil {
				t.Fatal(err)
			}
			var visible string
			if err := writer.requests.Pool.QueryRow(writer.context(t), `
				select coalesce(string_agg(type || ' ' || payload::text, E'\n' order by id), '') from events where id > $1
			`, before).Scan(&visible); err != nil {
				t.Fatalf("read the write's events as the editor: %v", err)
			}
			for _, row := range rows {
				if stored := loadAnchor(t, writer.service, row.table, row.id); stored.Quote != row.moved || stored.Orphaned {
					t.Errorf("the anchor of %s on %q is left at %q, orphaned %t, want it on %q", row.table, row.quote, stored.Quote, stored.Orphaned, row.moved)
				}
				var refreshes int
				if err := writer.service.store.Pool.QueryRow(t.Context(), `
					select count(*) from events where id > $1 and type = $2 and payload->>'id' = $3
				`, before, row.eventType, row.id).Scan(&refreshes); err != nil {
					t.Fatal(err)
				}
				if refreshes != 1 {
					t.Errorf("the edit stored %d %s events of %s, want one", refreshes, row.eventType, row.id)
				}
				for where, text := range map[string]string{
					"the events the editor reads": visible, "the events published for the editor's write": string(announced),
				} {
					if named := strings.Contains(text, row.id); named == row.hidden {
						t.Errorf("%s name %s %s: %t, want %t:\n%s", where, row.table, row.id, named, !row.hidden, text)
					}
				}
				if row.hidden && strings.Contains(string(response), row.id) {
					t.Errorf("the editor's answer names %s %s: %s", row.table, row.id, response)
				}
			}
		})
	}
}

func TestATableEditOverAHiddenMarkAnswersAsOverAMarkWithNoRecord(t *testing.T) {
	t.Parallel()
	const commentID, markID = "00000000-0000-4000-8000-0000000000c1", "mark-secret"
	reason := func(err error) string {
		var invalid *ErrInvalidOp
		if errors.As(err, &invalid) {
			return invalid.Reason
		}
		return errorText(err)
	}
	for _, document := range anchorDocuments {
		t.Run(document.name, func(t *testing.T) {
			writer := document.open(t, "| Key | Value |\n| --- | --- |\n| plain | secret |\n| other | words |\n")
			writer.mark(t, MarkComment, markID, "secret")
			ops := []model.EditOp{{
				Op: "delete_column", Block: liveTree(t, writer.service, writer.artifactID).Children[0].ID(), Index: []byte("1"),
			}}
			token := liveDocumentToken(t, writer.service, writer.artifactID)
			edits := []struct {
				name, want string
				write      func(ctx context.Context, tx pgx.Tx) error
			}{
				{"a conditional edit", "column index 1 has unindexed anchor marks: mark-secret", func(ctx context.Context, _ pgx.Tx) error {
					_, err := writer.service.ApplyOps(ctx, writer.artifactID, ops, writer.actor, token)
					return err
				}},
				{"an unconditional edit", "", func(ctx context.Context, _ pgx.Tx) error {
					_, err := writer.service.ApplyOps(ctx, writer.artifactID, ops, writer.actor, nil)
					return err
				}},
				{"the check under the document's lock", "column index 1 has unindexed anchor mark: mark-secret", func(ctx context.Context, tx pgx.Tx) error {
					return checkTableAnchorRows(ctx, tx, writer.artifactID, []tableAnchorSnapshot{{axis: "column", index: 1, markIDs: []string{markID}}})
				}},
			}
			missing := make([]error, len(edits))
			for index, edit := range edits {
				missing[index] = attemptOn(t, writer.context(t), writer.service, writer.requests.Pool, edit.write)
				if got := reason(missing[index]); got != edit.want {
					t.Fatalf("%s over a mark with no record answers %q, want %q", edit.name, got, edit.want)
				}
			}
			writer.record(t, MarkComment, commentID, markID, "secret", true)
			for index, edit := range edits {
				hidden := errorText(attemptOn(t, writer.context(t), writer.service, writer.requests.Pool, edit.write))
				if want := errorText(missing[index]); hidden != want {
					t.Errorf("%s over a hidden comment's mark answers %q, want the answer over a mark with no record, %q", edit.name, hidden, want)
				}
				named := errorText(attemptOn(t, t.Context(), writer.service, writer.service.store.Pool, edit.write))
				if !strings.Contains(named, "column index 1 would remove active anchors: comment "+commentID) {
					t.Errorf("%s with the owner's view answers %q, want it to name the comment, or this test decides nothing", edit.name, named)
				}
			}
		})
	}
}

func TestAnUploadThatLeavesAHiddenMarkNoPlaceOrphansItUnnamed(t *testing.T) {
	t.Parallel()
	const askID, quote = "00000000-0000-4000-8000-0000000000a1", "run the tests"
	const upload = "Intro.\n\n```\nrun the tests\n```\n"
	writer := newIssueAnchorWriter(t, "Intro.\n\nrun the tests\n")
	writer.mark(t, MarkAsk, askID, quote)
	writer.record(t, MarkAsk, askID, askID, quote, true)
	token := liveDocumentToken(t, writer.service, writer.artifactID)
	replace := func(ctx context.Context, _ pgx.Tx) error {
		_, err := writer.service.ReplaceText(ctx, writer.artifactID, upload, writer.actor, token)
		return err
	}
	if named := errorText(attemptOn(t, t.Context(), writer.service, writer.service.store.Pool, replace)); !strings.Contains(named, `the open ask anchored on "`+quote+`"`) {
		t.Fatalf("the upload with the owner's view answers %q, want it to name the ask, or this test decides nothing", named)
	}
	writer.commit(t, func(ctx context.Context) error { return replace(ctx, nil) })
	if stored := loadAnchor(t, writer.service, "asks", askID); !stored.Orphaned || stored.Quote != quote {
		t.Errorf("the hidden ask's anchor is at %q, orphaned %t, want it orphaned on %q", stored.Quote, stored.Orphaned, quote)
	}
}

func TestAReanchorFaultFailsOverAHiddenRowAndNamesOnlyARowItsWriterReads(t *testing.T) {
	t.Parallel()
	writer := newIssueAnchorWriter(t, "The quick brown fox.\n")
	for _, row := range []struct {
		kind      MarkKind
		id, quote string
		hidden    bool
	}{
		{MarkAsk, "00000000-0000-4000-8000-0000000000a1", "brown", true},
		{MarkComment, "00000000-0000-4000-8000-0000000000c1", "quick", false},
	} {
		writer.record(t, row.kind, row.id, row.id, row.quote, row.hidden)
		mark := anchoredMark{id: row.id, markType: string(row.kind), anchor: model.Anchor{MarkID: row.id, Quote: row.quote}}
		err := reanchorFault(writer.context(t), writer.requests.Pool, mark, fmt.Errorf("%w: mark %q on %q", pmdoc.ErrSchema, row.id, row.quote))
		if !errors.Is(err, ErrDocSchema) || errors.Is(err, ErrDocOutsideSchema) || errors.Is(err, ErrInvalidMarkdown) {
			t.Errorf("a fault over the %s on %q = %v, want a plain ErrDocSchema", row.kind, row.quote, err)
			continue
		}
		for _, identity := range []string{row.id, row.quote} {
			if named := strings.Contains(err.Error(), identity); named == row.hidden {
				t.Errorf("a fault over the %s on %q names %q: %t, want %t: %v", row.kind, row.quote, identity, named, !row.hidden, err)
			}
		}
	}
}

func TestAnchorStatementsSearchTheSameIndexColumnsForTheWriterAsForTheOwner(t *testing.T) {
	t.Parallel()
	fixture := newAnchorFixture(t)
	for _, statement := range []string{
		`insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select 'DOC-2', 'DOC', 'other-' || n, 'document.md', 'doc', false, '{"kind":"user","id":"alice"}'
			from generate_series(1, 200) n`,
		`insert into comments (id, issue_key, author, body, anchor)
			select gen_random_uuid(), 'DOC-2', '{"kind":"user","id":"alice"}'::jsonb, 'Comment on ' || slug,
				jsonb_build_object('artifact_id', id, 'mark_id', slug, 'version', 1, 'quote', 'Second')
			from artifacts where slug like 'other-%'`,
		`insert into asks (id, issue_key, author, question, anchor)
			select gen_random_uuid(), 'DOC-2', '{"kind":"user","id":"alice"}'::jsonb, 'Question on ' || slug,
				jsonb_build_object('artifact_id', id, 'mark_id', slug, 'version', 1, 'quote', 'Second')
			from artifacts where slug like 'other-%'`,
		`analyze comments`,
		`analyze asks`,
	} {
		if _, err := fixture.database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed the anchors of other documents: %v", err)
		}
	}
	for _, statement := range []struct {
		name, sql   string
		sentAsOwner bool
		want        []string
	}{
		{"openAnchoredMarks asks", openAnchoredMarksQuery(asksAnchorTarget), true, []string{"asks by anchor"}},
		{"openAnchoredMarks comments", openAnchoredMarksQuery(commentsAnchorTarget), true, []string{"comments by anchor"}},
		{"markedRowIDs", markedRowIDsQuery, true, []string{"asks by anchor", "comments by anchor"}},
		{"readable anchors", readableAnchorsQuery, false, []string{"asks by id", "comments by id"}},
		{"rejectUnindexedTableMarks", tableAnchorRecordsQuery, false, []string{"asks by id", "comments by id"}},
		{"rejectLiveTableAnchors", activeTableAnchorsQuery, false, []string{"asks by id", "comments by id"}},
		{"checkTableAnchorRows asks", tableAskAnchorsQuery, false, []string{"asks by id"}},
		{"checkTableAnchorRows comments", tableCommentAnchorsQuery, false, []string{"comments by id"}},
	} {
		t.Run(statement.name, func(t *testing.T) {
			if owner := anchorSearches(t, fixture.database, false, statement.sql); !slices.Equal(owner, statement.want) {
				t.Errorf("the owner searches %v, want %v", owner, statement.want)
			}
			writer := anchorSearches(t, fixture.database, true, statement.sql)
			if slices.Equal(writer, statement.want) == statement.sentAsOwner {
				t.Errorf("%s searches %v against the owner's %v; the statement is sent as the owner: %t", store.RequestRole, writer, statement.want, statement.sentAsOwner)
			}
		})
	}
}

var (
	indexCondLiteral = regexp.MustCompile(`'(?:[^']|'')*'`)
	indexCondWord    = regexp.MustCompile(`[a-z_][a-z0-9_]*`)
)

func anchorSearches(t *testing.T, database *store.Store, asWriter bool, statement string) []string {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	columns := make(map[string][]string, len(anchorTargets))
	for _, target := range anchorTargets {
		rows, err := tx.Query(ctx, `
			select attname::text from pg_attribute where attrelid = $1::text::regclass and attnum > 0 and not attisdropped
		`, target.table)
		if err != nil {
			t.Fatalf("list the columns of %s: %v", target.table, err)
		}
		if columns[target.table], err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatalf("list the columns of %s: %v", target.table, err)
		}
	}
	settings := []string{
		`select pg_restore_relation_stats('schemaname', 'public', 'relname', 'asks', 'relpages', 1, 'reltuples', 1000000::real)`,
		`select pg_restore_relation_stats('schemaname', 'public', 'relname', 'comments', 'relpages', 1, 'reltuples', 1000000::real)`,
	}
	for _, method := range []string{"seqscan", "hashjoin", "mergejoin", "material", "memoize", "bitmapscan"} {
		settings = append(settings, "set local enable_"+method+" = off")
	}
	if asWriter {
		settings = append(settings,
			`select set_config('dispatch.viewer_sees', 'DOC', true), set_config('dispatch.viewer_open', 'true', true)`,
			"set local role "+store.RequestRole)
	}
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	results, err := tx.Conn().PgConn().Exec(ctx, "explain (generic_plan, format json) "+statement).ReadAll()
	if err != nil {
		t.Fatalf("explain the statement: %v\n%s", err, statement)
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		t.Fatalf("explain answered %d results, want one plan", len(results))
	}
	var searches []string
	for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, results[0].Rows[0][0])) {
		if columns[node.Relation] == nil {
			continue
		}
		var searched []string
		for _, word := range indexCondWord.FindAllString(indexCondLiteral.ReplaceAllString(node.IndexCond, ""), -1) {
			if slices.Contains(columns[node.Relation], word) && !slices.Contains(searched, word) {
				searched = append(searched, word)
			}
		}
		slices.Sort(searched)
		searches = append(searches, fmt.Sprintf("%s by %s", node.Relation, strings.Join(searched, "+")))
	}
	slices.Sort(searches)
	return searches
}
