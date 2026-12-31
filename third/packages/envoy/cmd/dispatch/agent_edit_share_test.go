package main

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	shareMarker = "Heliotrope"
	shareCaller = "session-0123456789abcdef"
)

var (
	shareFrom = time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
	shareNoon = shareFrom.Add(8 * time.Hour)
)

type shareRequest struct {
	at         time.Time
	elapsed    time.Duration
	method     string
	route      string
	path       string
	callerKind string
	status     int
}

func editOf(document string) shareRequest {
	return shareRequest{
		at: shareNoon, elapsed: 120 * time.Millisecond, method: http.MethodPost, route: "/api/v2/artifacts/{id}/edits",
		path: "/api/v2/artifacts/" + document + "/edits", callerKind: accesslog.KindSession, status: http.StatusOK,
	}
}

func (r shareRequest) line(t *testing.T) string {
	t.Helper()
	var out bytes.Buffer
	record := slog.NewRecord(r.at, slog.LevelInfo, accesslog.Message, 0)
	record.Add("method", r.method, "route", r.route, "path", r.path, "caller_kind", r.callerKind, "caller", shareCaller,
		"user_agent", shareMarker, "status", r.status, "elapsed_ms", r.elapsed.Milliseconds())
	if err := logging.NewCloudHandler(&out).Handle(t.Context(), record); err != nil {
		t.Fatalf("write the request's line: %v", err)
	}
	return out.String()
}

func shareOf(t *testing.T, databaseURL string, requests ...shareRequest) (int, string) {
	t.Helper()
	var lines strings.Builder
	for _, request := range requests {
		lines.WriteString(request.line(t))
	}
	var out bytes.Buffer
	code := agentEditShare(t.Context(), []string{"--from", shareFrom.Format(time.RFC3339), "--hours", "24"}, databaseURL, strings.NewReader(lines.String()), &out)
	return code, out.String()
}

func requireShareLines(t *testing.T, out string, want ...string) {
	t.Helper()
	for _, line := range want {
		if !strings.Contains("\n"+out, "\n"+agentEditShareLabel+": "+line+"\n") {
			t.Errorf("the report holds no line %q:\n%s", line, out)
		}
	}
}

type storedStep struct {
	ago         time.Duration
	tree        *pmdoc.Node
	unversioned bool
	again       bool
}

func markLastBlockAgain(doc *crdt.Doc, fragment *crdt.YXmlFragment) {
	blocks := fragment.Children()
	text := blocks[len(blocks)-1].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
	run := text.ToDelta()[0]
	again := crdt.Attributes{}
	for name, value := range run.Attributes {
		again[name+"--AAAAAAAA"] = value
	}
	doc.Transact(func(txn *crdt.Transaction) { text.Format(txn, 0, len(run.Insert.(string)), again) })
}

func shareBlocks(blocks ...*pmdoc.Node) *pmdoc.Node {
	tree := &pmdoc.Node{Type: "doc", Children: append([]*pmdoc.Node{shareParagraph(shareText("The words of " + shareMarker + "."))}, blocks...)}
	pmdoc.EnsureBlockIDs(tree)
	return tree
}

func shareParagraph(children ...*pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: children}
}

func shareText(text string, marks ...pmdoc.Mark) *pmdoc.Node {
	return &pmdoc.Node{Type: "text", Text: text, Marks: marks}
}

func shareHTML(value string) *pmdoc.Node {
	return shareParagraph(&pmdoc.Node{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some(value)}}}, shareText(" and words."))
}

func seedShareDocument(t *testing.T, database *store.Store, slug string, compacted bool, steps ...storedStep) string {
	t.Helper()
	ctx := t.Context()
	var id string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('EDIT-1', 'EDIT', $1, $1 || '.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text
	`, slug).Scan(&id); err != nil {
		t.Fatalf("seed the document %s: %v", slug, err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	for at, step := range steps {
		cursor := int64(at + 1)
		before := crdt.EncodeStateVectorV1(doc)
		var written error
		doc.Transact(func(txn *crdt.Transaction) { written = pmdoc.Update(txn, fragment, step.tree) })
		if written != nil {
			t.Fatalf("write step %d of %s: %v", cursor, slug, written)
		}
		tree := step.tree
		if step.again {
			markLastBlockAgain(doc, fragment)
			read, err := pmdoc.Read(fragment)
			if err != nil {
				t.Fatalf("read step %d of %s: %v", cursor, slug, err)
			}
			tree = read
		}
		vector, err := crdt.DecodeStateVectorV1(before)
		if err != nil {
			t.Fatalf("read the state before step %d of %s: %v", cursor, slug, err)
		}
		stored := shareNoon.Add(-step.ago)
		if _, err := database.Pool.Exec(ctx, `
			insert into doc_updates (artifact_id, version, update, content_changed, created_at) values ($1, $2, $3, true, $4)
		`, id, cursor, crdt.EncodeStateAsUpdateV1(doc, vector), stored); err != nil {
			t.Fatalf("store step %d of %s: %v", cursor, slug, err)
		}
		if step.unversioned {
			continue
		}
		markdown, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatalf("render step %d of %s: %v", cursor, slug, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, doc_update_version, created_at, renderer_version, authors)
			values ($1, $2, $3, $4, $5, $6, '[{"kind":"user","id":"alice"}]')
		`, id, at+1, markdown, cursor, stored, pmdoc.RendererVersion); err != nil {
			t.Fatalf("store the version of step %d of %s: %v", cursor, slug, err)
		}
	}
	if compacted {
		if _, err := database.Pool.Exec(ctx, `delete from doc_updates where artifact_id = $1`, id); err != nil {
			t.Fatalf("compact %s: %v", slug, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into doc_updates (artifact_id, version, update, content_changed, created_at) values ($1, $2, $3, true, $4)
		`, id, len(steps)+1, crdt.EncodeStateAsUpdateV1(doc, nil), shareNoon.Add(time.Hour)); err != nil {
			t.Fatalf("store the base of %s: %v", slug, err)
		}
	}
	return id
}

func openShareStore(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('EDIT', 'Edits', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
		 values ('EDIT-1', 'EDIT', 1, 'The measured documents', 'todo', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed the issue: %v", err)
		}
	}
	return database
}

func TestTheShareClassesEachEditByTheStatesItCouldHaveSeen(t *testing.T) {
	t.Parallel()
	database := openShareStore(t)
	struck := pmdoc.Mark{Type: "strike_through"}
	plain, fence, unclosed := func() *pmdoc.Node { return shareBlocks() }, func() *pmdoc.Node { return shareBlocks(shareHTML("~~~")) }, func() *pmdoc.Node { return shareBlocks(shareHTML("<!--")) }
	footnote := func(label string) *pmdoc.Node {
		return &pmdoc.Node{Type: "footnote_definition", Attrs: pmdoc.Attrs{Core: pmdoc.FootnoteAttrs{Label: pmdoc.Some(label)}}, Children: []*pmdoc.Node{shareParagraph(shareText("a note"))}}
	}
	const hour = time.Hour
	for _, row := range []struct {
		name      string
		steps     []storedStep
		compacted bool
		change    func(*shareRequest)
		code      int
		want      []string
	}{
		{name: "a plain document", steps: []storedStep{{ago: hour, tree: plain()}, {tree: plain()}}, want: []string{
			"agent edits=1 flagged=0 not_flagged=1 uncertain=0", "share low=0.00 high=0.00", "narrowed share low=0.00 high=0.00",
			"current trees holding any edits=0 share=0.00", "diagnostic exact_class flagged_markdown_flagged=0 flagged_markdown_not_flagged=0 not_flagged_markdown_flagged=0 not_flagged_markdown_not_flagged=2",
		}},
		{name: "text that opens a fence", steps: []storedStep{{ago: hour, tree: fence()}}, code: 1, want: []string{
			"agent edits=1 flagged=1 not_flagged=0 uncertain=0", `cause "verbatim text" flagged=1`, "narrowed share low=1.00 high=1.00",
			"current trees documents=1 flagged=1 not_flagged=0 no_state=0 refused=0 flagged_edits=1 share=1.00",
		}},
		{name: "a tag that reads back", steps: []storedStep{{ago: hour, tree: shareBlocks(shareHTML("<span>"))}}, want: []string{
			"agent edits=1 flagged=1 not_flagged=0 uncertain=0", "narrowed agent edits=1 flagged=0 not_flagged=1 uncertain=0", "current trees holding any edits=0 share=0.00",
		}},
		{name: "a fence that the edit takes out", steps: []storedStep{{ago: hour, tree: fence()}, {tree: plain()}}, code: 1, want: []string{
			"uncertain states_differ=1 unknown_state=0 no_state=0 caller_kind=0 reference=0", "narrowed share low=0.00 high=1.00", "current trees holding any edits=0 share=0.00",
		}},
		{name: "a change stored within 15 minutes after the edit", steps: []storedStep{{ago: hour, tree: plain()}, {ago: -14 * time.Minute, tree: fence(), unversioned: true}}, code: 1, want: []string{
			"uncertain states_differ=1 unknown_state=0 no_state=0 caller_kind=0 reference=0",
		}},
		{name: "a change stored later than that", steps: []storedStep{{ago: hour, tree: plain()}, {ago: -16 * time.Minute, tree: fence(), unversioned: true}}, code: 1, want: []string{
			"agent edits=1 flagged=0 not_flagged=1 uncertain=0", "narrowed share low=0.00 high=0.00", "narrowed current trees documents=1 flagged=1 not_flagged=0 no_state=0 refused=0 flagged_edits=1 unknown_edits=0 share low=1.00 high=1.00",
		}},
		{name: "a version that a write of 10 minutes could have held back", steps: []storedStep{{ago: hour, tree: fence()}, {ago: 9 * time.Minute, tree: plain()}}, code: 1, want: []string{
			"uncertain states_differ=1 unknown_state=0 no_state=0 caller_kind=0 reference=0",
		}},
		{name: "a version older than that", steps: []storedStep{{ago: hour, tree: fence()}, {ago: 11 * time.Minute, tree: plain()}}, want: []string{
			"agent edits=1 flagged=0 not_flagged=1 uncertain=0",
		}},
		{name: "a state that only its markdown holds", steps: []storedStep{{ago: hour, tree: plain()}}, compacted: true, want: []string{
			"agent edits=1 flagged=0 not_flagged=1 uncertain=0", "narrowed states exact=0 exact_flagged=0 markdown=1 markdown_flagged=0 unread=0",
			"diagnostic unknown_state before flagged=0 not_flagged=1 no_markdown=0 refused=0 share_flagged=0.00 share_not_flagged=1.00",
		}},
		{name: "a markdown that reads as another document", steps: []storedStep{{ago: hour, tree: fence()}}, compacted: true, code: 1, want: []string{
			"narrowed states markdown unmarked_change=1", "narrowed uncertain states_differ=0 unknown_state=1 no_state=0 caller_kind=0 reference=0",
		}},
		{name: "a markdown that the parser refuses", steps: []storedStep{{ago: hour, tree: unclosed()}}, compacted: true, code: 1, want: []string{
			"uncertain states_differ=0 unknown_state=1 no_state=0 caller_kind=0 reference=0", "narrowed states exact=0 exact_flagged=0 markdown=0 markdown_flagged=0 unread=1",
		}},
		{name: "a document with no stored state", code: 1, want: []string{
			"uncertain states_differ=0 unknown_state=0 no_state=1 caller_kind=0 reference=0", "current trees holding unknown edits=1 share=1.00", "current trees holding any edits=1 share=1.00",
		}},
		{name: "a person's edit", steps: []storedStep{{ago: hour, tree: plain()}}, code: 1, change: func(r *shareRequest) { r.callerKind = accesslog.KindUser }, want: []string{
			"uncertain states_differ=0 unknown_state=0 no_state=0 caller_kind=1 reference=0",
		}},
		{name: "a route that names no document id", steps: []storedStep{{ago: hour, tree: plain()}}, code: 1, change: func(r *shareRequest) {
			r.route, r.path = "/api/v1/issues/{key}/artifacts/{slug}/edits", ""
		}, want: []string{
			"uncertain states_differ=0 unknown_state=0 no_state=0 caller_kind=0 reference=1", "documents edited low=0 high=1", "current trees holding any edits=1 share=1.00",
		}},
		{name: "a server error", steps: []storedStep{{ago: hour, tree: fence()}}, code: 3, change: func(r *shareRequest) { r.status = http.StatusInternalServerError }, want: []string{
			"unknown outcome lines=1 status_500=1", "agent edits=0 flagged=0 not_flagged=0 uncertain=0", "verdict inconclusive",
		}},
		{name: "a refusal", steps: []storedStep{{ago: hour, tree: fence()}}, code: 3, change: func(r *shareRequest) { r.status = http.StatusConflict }, want: []string{
			"unknown outcome lines=0", "agent edits=0 flagged=0 not_flagged=0 uncertain=0",
		}},
		{name: "an edit that began before the window's end", steps: []storedStep{{ago: hour, tree: plain()}}, change: func(r *shareRequest) {
			r.at, r.elapsed = shareFrom.Add(24*time.Hour+30*time.Second), time.Minute
		}, want: []string{"edit lines in_window=1 outside_window=0 other_routes=0"}},
		{name: "an edit after the window", steps: []storedStep{{ago: hour, tree: plain()}}, code: 3, change: func(r *shareRequest) { r.at = shareFrom.Add(25 * time.Hour) }, want: []string{
			"edit lines in_window=0 outside_window=1 other_routes=0",
		}},
		{name: "a request longer than 10 minutes", steps: []storedStep{{ago: hour, tree: plain()}}, code: 3, change: func(r *shareRequest) { r.elapsed = 11 * time.Minute }, want: []string{
			"agent edits=1 flagged=0 not_flagged=1 uncertain=0", "verdict inconclusive",
		}},
		{name: "a paragraph of a line break alone", steps: []storedStep{{ago: hour, tree: shareBlocks(shareParagraph(&pmdoc.Node{Type: "hardbreak"}), shareParagraph(shareText("after")))}}, code: 1, want: []string{
			"narrowed share low=0.00 high=0.00", "current trees holding reads_as_others edits=1 share=1.00", "current trees holding any edits=1 share=1.00", "verdict fail",
		}},
		{name: "a text struck twice", steps: []storedStep{{ago: hour, tree: shareBlocks(shareParagraph(shareText("struck", struck))), again: true}}, code: 1, want: []string{
			"share low=0.00 high=0.00", "current trees holding mark_twice edits=1 share=1.00", "verdict fail",
		}},
		{name: "two spellings of one footnote label", steps: []storedStep{{ago: hour, tree: shareBlocks(footnote("Note"), footnote("note"))}}, want: []string{
			"folded labels requests low=1 high=1 share low=1.00 high=1.00", "narrowed share low=0.00 high=0.00",
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			id := seedShareDocument(t, database, strings.ReplaceAll(row.name, " ", "-"), row.compacted, row.steps...)
			request := editOf(id)
			if row.change != nil {
				row.change(&request)
			}
			code, out := shareOf(t, database.Pool.Config().ConnString(), request)
			if code != row.code {
				t.Errorf("the command exited %d, want %d:\n%s", code, row.code, out)
			}
			requireShareLines(t, out, row.want...)
			for _, secret := range []string{shareMarker, shareCaller, id} {
				if strings.Contains(out, secret) {
					t.Errorf("the report holds %q:\n%s", secret, out)
				}
			}
		})
	}
}

func TestTheSharePassesUpToTenPercentAndFailsAbove(t *testing.T) {
	t.Parallel()
	database := openShareStore(t)
	plain := editOf(seedShareDocument(t, database, "plain", false, storedStep{ago: time.Hour, tree: shareBlocks()}))
	flagged := editOf(seedShareDocument(t, database, "flagged", false, storedStep{ago: time.Hour, tree: shareBlocks(shareHTML("~~~"))}))
	for _, row := range []struct {
		plain, code int
		verdict     string
	}{{9, 0, "verdict pass"}, {8, 1, "verdict fail"}} {
		requests := []shareRequest{flagged}
		for range row.plain {
			requests = append(requests, plain)
		}
		code, out := shareOf(t, database.Pool.Config().ConnString(), requests...)
		if code != row.code {
			t.Errorf("one flagged edit of %d exited %d, want %d:\n%s", row.plain+1, code, row.code, out)
		}
		requireShareLines(t, out, row.verdict)
	}
}

func TestTheShareRefusesALogItCannotReadWhole(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	in := editOf("00000000-0000-4000-8000-000000000000").line(t) + "a line cut in " + shareMarker + "\n"
	code := agentEditShare(t.Context(), []string{"--from", shareFrom.Format(time.RFC3339), "--hours", "24"}, "postgres://unused.invalid/dispatch", strings.NewReader(in), &out)
	if code != 2 || !strings.Contains(out.String(), "line 2:") || strings.Contains(out.String(), shareMarker) {
		t.Errorf("a cut log exited %d and printed %q, want 2 and the number of the line alone", code, out.String())
	}
}

func TestTheShareReadsAsALoginThatMayOnlyReadItsTables(t *testing.T) {
	t.Parallel()
	database := openShareStore(t)
	id := seedShareDocument(t, database, "read-only", true, storedStep{ago: time.Hour, tree: shareBlocks()})
	reader := repackReaderURL(t, database, nil)
	login := pgx.Identifier{reader.User.Username()}.Sanitize()
	t.Cleanup(func() {
		if _, err := database.Pool.Exec(context.Background(), `drop owned by `+login); err != nil {
			t.Errorf("take the read login's grants back: %v", err)
		}
	})
	if _, err := database.Pool.Exec(t.Context(), `grant select on artifact_versions, artifact_version_forms, doc_updates, doc_guarded_ranges to `+login); err != nil {
		t.Fatalf("grant the read login its tables: %v", err)
	}
	var held []*pgx.Conn
	connect := func(ctx context.Context) (*pgx.Conn, error) {
		for _, conn := range held {
			if !conn.IsClosed() {
				t.Error("the command opened a connection while it held another")
			}
		}
		conn, err := store.Connect(ctx, reader.String(), "agent-edit-share test")
		if err == nil {
			held = append(held, conn)
		}
		return conn, err
	}
	refused, err := connect(t.Context())
	if err != nil {
		t.Fatalf("connect as the read login: %v", err)
	}
	if _, err := refused.Exec(t.Context(), `delete from doc_updates`); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Fatalf("a delete as the read login answered %v, want it refused", err)
	}
	if err := refused.Close(t.Context()); err != nil {
		t.Fatalf("close the read login's connection: %v", err)
	}
	window, ok := readAgentEditWindow(shareFrom.Format(time.RFC3339), 24, &bytes.Buffer{})
	if !ok {
		t.Fatal("the test's window is refused")
	}
	measured := newAgentEditMeasurement(window)
	measured.requests = []agentEditRequest{{document: id, start: shareNoon, end: shareNoon, callerKind: accesslog.KindSession}}
	if err := measured.classify(t.Context(), connect); err != nil {
		t.Fatalf("measure as the read login: %v", err)
	}
	if measured.requests[0].uncertain() || len(held) != 4 {
		t.Errorf("the edit is uncertain: %t, after %d connections; want its states read, over three connections of the command", measured.requests[0].uncertain(), len(held)-1)
	}
	for _, conn := range held {
		if !conn.IsClosed() {
			t.Error("the command left a connection open")
		}
	}
}
