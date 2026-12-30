package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const (
	olderRunDatabaseName = "older_server_run"
	olderRunRounds       = 12
	olderRunParagraphs   = 6
	olderRunMerged       = "merged"
	olderRunControl      = "control"
)

var olderRunCommented = []string{"brown fox stays", "the noted place", "fixed cell words"}

// olderRunPrevious names, for each phase, the phase whose facts it starts from.
var olderRunPrevious = map[string]string{"newer": "", "older": "newer", "broken": "older", "newer-again": "older"}

func TestTheReleaseBeforeServesAMergedHistory(t *testing.T) {
	phase, out := os.Getenv("OLDER_RUN_PHASE"), os.Getenv("OLDER_RUN_OUT")
	previous, known := olderRunPrevious[phase]
	if !known || out == "" {
		t.Fatalf("OLDER_RUN_PHASE=%q OLDER_RUN_OUT=%q, want a phase and a directory", phase, out)
	}
	database := olderRunDatabase(t, phase)
	for _, name := range []string{olderRunMerged, olderRunControl} {
		t.Run(name, func(t *testing.T) {
			run := &olderRun{name: name, phase: phase, out: out, database: database}
			run.captureLog(t)
			if previous != "" {
				run.load(t, previous)
			}
			switch phase {
			case "newer":
				run.newer(t)
			case "older":
				run.older(t)
			case "broken":
				run.broken(t)
			case "newer-again":
				run.newerAgain(t)
			}
		})
	}
}

func olderRunDatabase(t *testing.T, phase string) *store.Store {
	t.Helper()
	serverURL := os.Getenv(storetest.DatabaseURLEnv)
	server, err := testdb.ServerOf(storetest.DatabaseURLEnv, serverURL)
	if err != nil {
		t.Fatal(err)
	}
	if phase == "newer" {
		connection, err := testdb.Connect(t.Context(), storetest.DatabaseURLEnv, serverURL)
		if err != nil {
			t.Fatal(err)
		}
		defer connection.Close(context.Background())
		if err := testdb.Drop(t.Context(), connection, olderRunDatabaseName); err != nil {
			t.Fatal(err)
		}
		for _, statement := range []string{
			"create database " + olderRunDatabaseName + " template template0 strategy file_copy encoding 'UTF8'",
			testdb.WithoutJIT(olderRunDatabaseName),
			testdb.WithRoleStatementTimeout(olderRunDatabaseName, store.RoleStatementTimeout),
		} {
			if _, err := connection.Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	database, err := store.Open(t.Context(), testdb.DatabaseURL(server, olderRunDatabaseName), store.WithDecorator(asof.Decorate))
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	storetest.WithTestDeadline(t, database)
	testcleanup.Add(t, database.Pool.Close)
	migrations := func() (count int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from schema_migrations`).Scan(&count); err != nil {
			t.Fatalf("count the applied migrations: %v", err)
		}
		return count
	}
	before := 0
	if phase != "newer" {
		before = migrations()
	}
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("FINDING: the program of phase %q refuses the database, which holds %d migrations: %v", phase, before, err)
	}
	t.Logf("DATABASE phase %s: %d migrations before this program's Migrate, %d after it", phase, before, migrations())
	return database
}

type olderRun struct {
	name, phase, out string
	database         *store.Store
	logger           *slog.Logger
	handler          http.Handler
	documents        *docs.Service
	stop             func()
	facts            olderRunFacts
}

type olderRunFacts struct {
	Artifact string
	Comments []string
	Stored   string
	State    olderRunState
}

type olderRunState struct {
	Text     string
	Blocks   []olderRunBlock
	Tree     []olderRunNode
	Comments []olderRunComment
}

type olderRunBlock struct{ ID, Type, Rest string }

// olderRunNode is one element or one run of text. It is read from the Yjs types rather than from
// pmdoc's tree, whose Go types may differ between the two programs.
type olderRunNode struct {
	Depth                            int
	Element, Attributes, Text, Marks string
}

type olderRunComment struct {
	ID, Body, Block, Quote string
	Orphaned               bool
	MarkBlock, MarkWords   string
}

func (r *olderRun) newer(t *testing.T) {
	r.start(t)
	issue := createInteractionIssue(t, r.handler, strings.ToUpper(r.name), "A long history", "A spec")
	r.facts.Artifact = uploadDocument(t, r.handler, "/api/v1/issues/"+issue.Key, "history.md", olderRunMarkdown(0)).Artifact.ID
	awaitSettledDocuments(t, r.database)
	for _, words := range olderRunCommented {
		comment := createThreadComment(t, r.handler, issue.Key, map[string]any{
			"body": "About " + words, "anchor": map[string]string{"artifact": r.facts.Artifact, "quote": words},
		}, "alice")
		r.facts.Comments = append(r.facts.Comments, comment.ID)
	}
	awaitSettledDocuments(t, r.database)

	r.rewrite(t, 1, olderRunRounds/2)
	r.stop()
	if r.name == olderRunMerged {
		r.requireMerge(t, "halfway")
	}
	r.start(t)
	r.rewrite(t, olderRunRounds/2+1, olderRunRounds)
	r.facts.State = r.read(t)
	for index, comment := range r.facts.State.Comments {
		if words := olderRunCommented[index]; comment.Quote != words || comment.MarkWords != words || comment.Orphaned {
			t.Fatalf("the comment on %q stands at %+v", words, comment)
		}
	}
	if stale := fmt.Sprintf("round %d ", olderRunRounds-1); strings.Contains(r.facts.State.Text, stale) {
		t.Fatalf("the text still holds %q:\n%s", stale, r.facts.State.Text)
	}
	r.stop()

	if r.name == olderRunMerged {
		r.requireMerge(t, "at the end")
	} else {
		size := r.size(t)
		t.Logf("STORED %s, which no compaction touched: %+v", r.name, size)
		if size.Rows < 2 || size.Mergeable <= 0 {
			t.Fatalf("the control holds %+v, want several rows with history left to merge", size)
		}
	}
	r.start(t)
	r.check(t, "loaded again by the newer program")
	r.stop()
	r.save(t)
	if r.name == olderRunControl {
		merged := &olderRun{name: olderRunMerged, phase: r.phase, out: r.out}
		merged.load(t, r.phase)
		if merged.facts.State.Text != r.facts.State.Text {
			t.Errorf("the two documents differ in text:\n%s\nand\n%s", merged.facts.State.Text, r.facts.State.Text)
		}
	}
}

func (r *olderRun) older(t *testing.T) {
	r.requireStoredAsLeft(t)
	r.start(t)
	r.check(t, "loaded by the older program")
	r.agentEdit(t, fmt.Sprintf("round %d of part 2 writes", olderRunRounds), "the release before wrote this and")
	r.check(t, "after an agent's guarded edit")
	r.pageEdit(t, "nobody rewrites", "one page has edited")
	r.check(t, "after a page's edit in bold text beside a comment")
	r.stop()
	size := r.compact(t, "by the older program")
	if r.name == olderRunControl && size.Mergeable <= 0 {
		t.Errorf("the control holds %+v after the older program's compaction, want history left to merge", size)
	}
	r.start(t)
	r.check(t, "loaded again after the older program's compaction")
	r.stop()
	r.save(t)
}

func (r *olderRun) newerAgain(t *testing.T) {
	r.requireStoredAsLeft(t)
	r.start(t)
	r.check(t, "loaded by the newer program from what the older one stored")
	r.agentEdit(t, fmt.Sprintf("round %d of part 4 writes", olderRunRounds), "the newer program wrote this and")
	r.check(t, "after an agent's guarded edit")
	r.stop()
	r.compact(t, "by the newer program")
	r.start(t)
	r.check(t, "loaded again after the newer program's compaction")
	r.stop()
	r.save(t)
}

func (r *olderRun) broken(t *testing.T) {
	r.start(t)
	got := r.read(t)
	r.stop()
	if found := olderRunDifferences(r.facts.State, got); len(found) != 0 {
		t.Fatalf("the unchanged facts differ from the document:\n%s", strings.Join(found, "\n"))
	}
	t.Logf("BROKEN %s: the unchanged facts show no difference", r.name)
	for _, broken := range []struct {
		what   string
		change func(*olderRunState) (names string)
	}{
		{"one block's id", func(state *olderRunState) string {
			held := state.Blocks[2].ID
			state.Blocks[2].ID = "another-block"
			return held
		}},
		{"the block one comment stands in", func(state *olderRunState) string {
			state.Comments[1].Block = state.Blocks[0].ID
			return state.Comments[1].ID
		}},
		{"the words one comment's mark covers", func(state *olderRunState) string {
			state.Comments[1].MarkWords = "other words"
			return state.Comments[1].ID
		}},
	} {
		facts := r.facts.State
		facts.Blocks, facts.Comments = slices.Clone(facts.Blocks), slices.Clone(facts.Comments)
		names := broken.change(&facts)
		found := olderRunDifferences(facts, got)
		if len(found) != 1 || !strings.Contains(found[0], names) {
			t.Errorf("with %s changed, the comparison finds %q, want one difference that names %s", broken.what, found, names)
			continue
		}
		t.Logf("BROKEN %s: with %s changed, the comparison finds: %s", r.name, broken.what, found[0])
	}
}

func olderRunParts(round int) []string {
	parts := []string{fmt.Sprintf("round %[1]d writes beside it until round %[1]d", round)}
	for part := range olderRunParagraphs {
		parts = append(parts, fmt.Sprintf("round %[2]d of part %[1]d writes **bold words %[2]d.%[1]d** and *italic words %[2]d.%[1]d* and "+
			"[link words %[2]d.%[1]d](https://example.test/%[2]d/%[1]d) and `code words %[2]d.%[1]d` in round %[2]d", part, round))
	}
	for _, place := range []string{"first point", "second point", "first cell", "second cell", "code"} {
		parts = append(parts, fmt.Sprintf("round %[2]d of the %[1]s, written in round %[2]d", place, round))
	}
	return parts
}

func olderRunMarkdown(round int) string {
	parts := olderRunParts(round)
	var text strings.Builder
	fmt.Fprintf(&text, "# A long history\n\nKept from the start: the **quick** brown fox stays as it was written.\n\n"+
		"Before it: %s the noted place **holds a remark that nobody rewrites** to its end.\n\n## Paragraphs\n\n", parts[0])
	for part := range olderRunParagraphs {
		fmt.Fprintf(&text, "Part %d opens: %s and closes.\n\n", part, parts[1+part])
	}
	rest := parts[1+olderRunParagraphs:]
	fmt.Fprintf(&text, "## List, table and code\n\n- %s\n- %s\n- a point that stays\n\n| Place | Words |\n| --- | --- |\n"+
		"| first | %s |\n| second | %s |\n| third | fixed cell words |\n\n```\n%s\na line of code that stays\n```\n",
		rest[0], rest[1], rest[2], rest[3], rest[4])
	return text.String()
}

func (r *olderRun) start(t *testing.T) {
	t.Helper()
	// Some of these fields are promoted from an embedded struct in one program only, so no
	// composite literal that names them compiles in both.
	var options testServerOptions
	options.store = r.database
	options.logger = r.logger
	options.documentLogger = r.logger
	options.documentSocket = true
	options.noCompactionQueue = true
	handler, deps, _, stop := newStoppableTestServer(t, options)
	testcleanup.Add(t, stop)
	r.handler, r.documents, r.stop = handler, deps.Docs.(*docs.Service), stop
	if rooms := r.documents.ResidentRooms(); len(rooms) != 0 {
		t.Fatalf("a new server holds the rooms %v, want none", rooms)
	}
}

func (r *olderRun) get(t *testing.T, target string) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, r.handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("%s: GET %s: status=%d body=%s", r.name, target, response.Code, response.Body.String())
	}
	return response
}

func (r *olderRun) blocks(t *testing.T) []model.ArtifactBlock {
	t.Helper()
	return decodeBody[[]model.ArtifactBlock](t, r.get(t, "/api/v1/artifacts/"+r.facts.Artifact+"/blocks"))
}

func (r *olderRun) read(t *testing.T) olderRunState {
	t.Helper()
	state := olderRunState{Text: decodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, r.get(t, "/api/v1/artifacts/"+r.facts.Artifact+"/text")).Markdown}
	// A block's token and offsets are left out: the token is each program's own hash, and an edit
	// moves the offsets of every block after it.
	for _, block := range r.blocks(t) {
		state.Blocks = append(state.Blocks, olderRunBlock{ID: block.ID, Type: block.Type, Rest: olderRunJSON(t, map[string]any{
			"block_id": block.BlockID, "references": block.References, "attributes": block.Attributes, "table": block.Table,
		})})
	}

	peer := connectBrowserPeer(t, r.documents, r.facts.Artifact)
	state.Tree = olderRunTree(t, olderRunDocument(t, crdt.EncodeStateAsUpdateV1(peer.doc, nil)))
	peer.closeAndWait(t)
	awaitSettledDocuments(t, r.database)
	stored := olderRunTree(t, olderRunDocument(t, olderRunUpdates(r.rows(t))...))
	for _, difference := range olderRunUnequal("node of the stored tree, against the page's", state.Tree, stored) {
		t.Errorf("%s: %s", r.name, difference)
	}

	for _, id := range r.facts.Comments {
		comment := decodeBody[struct {
			Comment model.Comment `json:"comment"`
		}](t, r.get(t, "/api/v1/comments/"+id)).Comment
		if comment.Anchor == nil {
			t.Fatalf("%s: the comment %s has no anchor", r.name, id)
		}
		held := olderRunComment{ID: id, Body: comment.Body, Quote: comment.Anchor.Quote, Orphaned: comment.Anchor.Orphaned}
		if comment.Anchor.BlockID != nil {
			held.Block = *comment.Anchor.BlockID
		}
		block := ""
		for _, node := range state.Tree {
			if own := olderRunBlockID(t, node); own != "" {
				block = own
			}
			if strings.Contains(node.Marks, id) {
				held.MarkBlock = block
				held.MarkWords += node.Text
			}
		}
		state.Comments = append(state.Comments, held)
	}
	return state
}

func (r *olderRun) check(t *testing.T, step string) {
	t.Helper()
	got := r.read(t)
	found := olderRunDifferences(r.facts.State, got)
	for _, difference := range found {
		t.Errorf("%s, %s: %s", r.name, step, difference)
	}
	t.Logf("CHECK %s, %s: %d differences over %d bytes of text, %d blocks, %d tree nodes, %d comments",
		r.name, step, len(found), len(got.Text), len(got.Blocks), len(got.Tree), len(got.Comments))
}

func olderRunDifferences(want, got olderRunState) []string {
	return slices.Concat(
		olderRunUnequal("line of text", strings.Split(want.Text, "\n"), strings.Split(got.Text, "\n")),
		olderRunUnequal("block", want.Blocks, got.Blocks),
		olderRunUnequal("node of the tree", want.Tree, got.Tree),
		olderRunUnequal("comment", want.Comments, got.Comments),
	)
}

func olderRunUnequal[T comparable](what string, want, got []T) []string {
	var found []string
	for index := range max(len(want), len(got)) {
		switch {
		case index >= len(got):
			found = append(found, fmt.Sprintf("%s %d is gone: %+v", what, index, want[index]))
		case index >= len(want):
			found = append(found, fmt.Sprintf("%s %d is new: %+v", what, index, got[index]))
		case want[index] != got[index]:
			found = append(found, fmt.Sprintf("%s %d: want %+v, got %+v", what, index, want[index], got[index]))
		}
	}
	return found
}

func (r *olderRun) edits(t *testing.T, body map[string]any, status int) {
	t.Helper()
	body["actor"] = sessionActor()
	response := sessionRequest(t, r.handler, http.MethodPost, "/api/v1/artifacts/"+r.facts.Artifact+"/edits", body)
	if response.Code != status {
		t.Fatalf("%s: edits %v: status=%d, want %d, body=%s", r.name, body, response.Code, status, response.Body.String())
	}
}

func (r *olderRun) rewrite(t *testing.T, from, to int) {
	t.Helper()
	for round := from; round <= to; round++ {
		var ops []map[string]string
		before := olderRunParts(round - 1)
		for index, words := range olderRunParts(round) {
			ops = append(ops, map[string]string{"op": "replace", "find": before[index], "with": words})
		}
		r.edits(t, map[string]any{"ops": ops}, http.StatusOK)
	}
	awaitSettledDocuments(t, r.database)
}

func (r *olderRun) agentEdit(t *testing.T, find, with string) {
	t.Helper()
	id := ""
	for _, node := range r.facts.State.Tree {
		if node.Depth == 0 {
			id = olderRunBlockID(t, node)
		}
		if strings.Contains(node.Text, find) {
			break
		}
	}
	blocks := r.blocks(t)
	index := slices.IndexFunc(blocks, func(block model.ArtifactBlock) bool { return block.ID == id })
	if index < 0 {
		t.Fatalf("%s: no block %q, which holds %q, is listed", r.name, id, find)
	}
	guard := map[string]any{"blocks": []map[string]string{{"id": id, "token": blocks[index].Token}}}
	r.edits(t, map[string]any{"ops": []map[string]string{{"op": "replace", "find": find, "with": with}}, "precondition": guard}, http.StatusOK)
	r.facts.State = r.facts.State.edited(t, find, with)
	// The guard's token is stale now, so a refusal shows that the program read it.
	r.edits(t, map[string]any{"ops": []map[string]string{{"op": "replace", "find": with, "with": "unguarded words"}}, "precondition": guard}, http.StatusConflict)
	awaitSettledDocuments(t, r.database)
}

func (r *olderRun) pageEdit(t *testing.T, find, with string) {
	t.Helper()
	peer := connectBrowserPeer(t, r.documents, r.facts.Artifact)
	peer.edit(t, func(tree *pmdoc.Node) error {
		if !replaceInTextRun(tree, find, with) {
			return fmt.Errorf("no run of the page's text holds %q", find)
		}
		return nil
	})
	peer.barrier(t)
	peer.closeAndWait(t)
	awaitSettledDocuments(t, r.database)
	r.facts.State = r.facts.State.edited(t, find, with)
}

func (s olderRunState) edited(t *testing.T, find, with string) olderRunState {
	t.Helper()
	runs := 0
	s.Tree = slices.Clone(s.Tree)
	for index, node := range s.Tree {
		runs += strings.Count(node.Text, find)
		s.Tree[index].Text = strings.ReplaceAll(node.Text, find, with)
	}
	if lines := strings.Count(s.Text, find); lines != 1 || runs != 1 {
		t.Fatalf("%q stands %d times in the recorded text and %d times in its tree, want once in each", find, lines, runs)
	}
	s.Text = strings.Replace(s.Text, find, with, 1)
	return s
}

type olderRunRow struct {
	Version int64
	Update  []byte
}

func (r *olderRun) rows(t *testing.T) []olderRunRow {
	t.Helper()
	query, err := r.database.Pool.Query(context.Background(), `select version, update from doc_updates where artifact_id = $1 order by version`, r.facts.Artifact)
	if err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	rows, err := pgx.CollectRows(query, pgx.RowToStructByPos[olderRunRow])
	if err != nil {
		t.Fatalf("read the stored rows: %v", err)
	}
	return rows
}

func olderRunUpdates(rows []olderRunRow) [][]byte {
	var updates [][]byte
	for _, row := range rows {
		updates = append(updates, row.Update)
	}
	return updates
}

func (r *olderRun) stored(t *testing.T) string {
	t.Helper()
	sum := sha256.New()
	for _, row := range r.rows(t) {
		fmt.Fprintf(sum, "%d %d\n", row.Version, len(row.Update))
		sum.Write(row.Update)
	}
	return hex.EncodeToString(sum.Sum(nil))
}

func (r *olderRun) requireStoredAsLeft(t *testing.T) {
	t.Helper()
	r.keepRows(t, "as the program before left them")
	t.Logf("STORED %s, as the program before left it: %+v", r.name, r.size(t))
	if stored := r.stored(t); stored != r.facts.Stored {
		t.Fatalf("%s: the stored rows hash to %s, want the %s the program before left", r.name, stored, r.facts.Stored)
	}
}

// olderRunSize measures a stored history. State is what a compaction stores that merges nothing,
// and Mergeable is how many bytes merging the deleted items takes from it.
type olderRunSize struct{ Rows, Bytes, State, Mergeable int }

func (r *olderRun) size(t *testing.T) olderRunSize {
	t.Helper()
	rows := r.rows(t)
	size := olderRunSize{Rows: len(rows)}
	for _, row := range rows {
		size.Bytes += len(row.Update)
	}
	doc := olderRunDocument(t, olderRunUpdates(rows)...)
	size.State = len(crdt.EncodeStateAsUpdateV1(doc, nil))
	crdt.RunGC(doc)
	size.Mergeable = size.State - len(crdt.EncodeStateAsUpdateV1(doc, nil))
	return size
}

func (r *olderRun) compact(t *testing.T, step string) olderRunSize {
	t.Helper()
	r.keepRows(t, "before the compaction "+step)
	before := r.size(t)
	deleted, err := docs.NewPgVersioned(r.database).Compact(context.Background(), r.facts.Artifact, 1)
	r.keepRows(t, "after the compaction "+step)
	after := r.size(t)
	t.Logf("STORED %s, compacted %s: %+v before, %+v after", r.name, step, before, after)
	if err != nil || deleted == 0 || after.Rows != 1 {
		t.Fatalf("%s: the compaction %s deleted %d rows and left %d: %v", r.name, step, deleted, after.Rows, err)
	}
	return after
}

func (r *olderRun) requireMerge(t *testing.T, step string) {
	t.Helper()
	before := r.size(t)
	after := r.compact(t, step)
	if before.Mergeable <= 0 || after.Bytes >= before.State || after.Mergeable*10 > before.Mergeable {
		t.Fatalf("the compaction %s took %+v to %+v, want its deleted history merged", step, before, after)
	}
}

func (r *olderRun) keepRows(t *testing.T, step string) {
	t.Helper()
	r.write(t, "rows-"+strings.ReplaceAll(step, " ", "-"), r.rows(t))
}

func (r *olderRun) write(t *testing.T, what string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", " ")
	if err != nil {
		t.Fatalf("encode %s: %v", what, err)
	}
	if err := os.WriteFile(filepath.Join(r.out, r.name+"-"+r.phase+"-"+what+".json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func (r *olderRun) save(t *testing.T) {
	t.Helper()
	r.facts.Stored = r.stored(t)
	r.write(t, "facts", r.facts)
}

func (r *olderRun) load(t *testing.T, phase string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.out, r.name+"-"+phase+"-facts.json"))
	if err != nil {
		t.Fatalf("phase %s left no facts: %v", phase, err)
	}
	if err := json.Unmarshal(data, &r.facts); err != nil {
		t.Fatalf("decode the facts of phase %s: %v", phase, err)
	}
}

func olderRunDocument(t *testing.T, updates ...[]byte) *crdt.Doc {
	t.Helper()
	doc := crdt.New(crdt.WithFormatCleanup(false))
	for index, update := range updates {
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			t.Fatalf("decode update %d of %d: %v", index+1, len(updates), err)
		}
	}
	return doc
}

func olderRunTree(t *testing.T, doc *crdt.Doc) []olderRunNode {
	t.Helper()
	root := doc.GetXmlFragment("prosemirror")
	if _, err := pmdoc.Read(root); err != nil {
		t.Fatalf("the program cannot read the tree: %v", err)
	}
	var nodes []olderRunNode
	var walk func(parent *crdt.YXmlFragment, depth int)
	walk = func(parent *crdt.YXmlFragment, depth int) {
		for _, child := range parent.Children() {
			switch child := child.(type) {
			case *crdt.YXmlElement:
				nodes = append(nodes, olderRunNode{Depth: depth, Element: child.NodeName, Attributes: olderRunJSON(t, child.GetAttributeValues())})
				walk(&child.YXmlFragment, depth+1)
			case *crdt.YXmlText:
				for _, run := range child.ToDelta() {
					words, isText := run.Insert.(string)
					if !isText {
						t.Fatalf("a run of text holds %T", run.Insert)
					}
					nodes = append(nodes, olderRunNode{Depth: depth, Text: words, Marks: olderRunJSON(t, run.Attributes)})
				}
			default:
				t.Fatalf("the tree holds %T", child)
			}
		}
	}
	walk(root, 0)
	return nodes
}

func olderRunBlockID(t *testing.T, node olderRunNode) string {
	t.Helper()
	if node.Element == "" {
		return ""
	}
	var attributes map[string]any
	if err := json.Unmarshal([]byte(node.Attributes), &attributes); err != nil {
		t.Fatalf("decode the attributes of %+v: %v", node, err)
	}
	id, _ := attributes[pmdoc.BlockIDAttr].(string)
	return id
}

func olderRunJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %#v: %v", value, err)
	}
	return string(data)
}

var (
	olderRunTrouble = regexp.MustCompile(`(?i)repair|rebuil|replaced|unload|do not fold|lost|refused a (page|browser)|outside proof schema|cannot read`)
	olderRunSubject = regexp.MustCompile(`(?i)document|room|compact|settle|block|update|mark|load`)
)

type olderRunLog struct {
	slog.Handler
	found *olderRunFound
}

type olderRunFound struct {
	mu                sync.Mutex
	failures, notable []string
}

func (l olderRunLog) Handle(ctx context.Context, record slog.Record) error {
	line := record.Level.String() + " " + record.Message
	record.Attrs(func(attr slog.Attr) bool {
		line += " " + attr.String()
		return true
	})
	l.found.mu.Lock()
	switch {
	case record.Level >= slog.LevelError, olderRunTrouble.MatchString(record.Message),
		record.Level >= slog.LevelWarn && olderRunSubject.MatchString(record.Message):
		l.found.failures = append(l.found.failures, line)
	case record.Level >= slog.LevelWarn:
		l.found.notable = append(l.found.notable, line)
	}
	l.found.mu.Unlock()
	return l.Handler.Handle(ctx, record)
}

func (l olderRunLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	return olderRunLog{Handler: l.Handler.WithAttrs(attrs), found: l.found}
}

func (l olderRunLog) WithGroup(name string) slog.Handler {
	return olderRunLog{Handler: l.Handler.WithGroup(name), found: l.found}
}

// captureLog judges the log in a cleanup, which runs after those of the servers the run starts.
func (r *olderRun) captureLog(t *testing.T) {
	t.Helper()
	file, err := os.Create(filepath.Join(r.out, r.name+"-"+r.phase+"-server.log"))
	if err != nil {
		t.Fatal(err)
	}
	found := &olderRunFound{}
	r.logger = slog.New(olderRunLog{Handler: slog.NewTextHandler(file, nil), found: found})
	// A compaction outside a server logs to the default logger.
	previous := slog.Default()
	slog.SetDefault(r.logger)
	testcleanup.Add(t, func() {
		slog.SetDefault(previous)
		found.mu.Lock()
		defer found.mu.Unlock()
		for _, line := range found.failures {
			t.Errorf("LOG %s: %s", r.name, line)
		}
		for _, line := range found.notable {
			t.Logf("LOG %s, not about a document: %s", r.name, line)
		}
		t.Logf("LOG %s: %d lines tell of an error, a repair or a lost update", r.name, len(found.failures))
		if err := file.Close(); err != nil {
			t.Errorf("close the server's log: %v", err)
		}
	})
}
