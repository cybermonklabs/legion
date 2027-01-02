package reviewer

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// The authors the seeded rows carry.
const (
	writerActor = `{"kind":"session","id":"s-writer"}`
	otherActor  = `{"kind":"session","id":"s-other"}`
	samiActor   = `{"kind":"user","id":"sami"}`
)

// recordAt is the time of the text the seeded records are read for.
var recordAt = time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)

// seeded are the ids of the rows seedRecords writes.
type seeded struct {
	ask, blockAsk, spec, decisions, notes, handbook string
}

type newestTexts struct{ database *store.Store }

func (n newestTexts) TextsNow(ctx context.Context, ids []string) (map[string]versions.Stored, error) {
	return versions.NewestTexts(ctx, n.database.Pool, ids)
}

type typedTexts struct {
	texts map[string]versions.Stored
	calls [][]string
}

func (n *typedTexts) TextsNow(_ context.Context, ids []string) (map[string]versions.Stored, error) {
	n.calls = append(n.calls, ids)
	return n.texts, nil
}

// seedRecords writes an issue with its primary document at two versions, its decisions document,
// a document with a decision block, a project document, an ask with replies, the writer's and
// another session's comments and messages, a comment thread anchored in the document, a direct
// message thread, and the reader's word records before and after recordAt.
func seedRecords(t *testing.T, database *store.Store) seeded {
	t.Helper()
	ctx := context.Background()
	exec := func(sql string, args ...any) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(ctx, sql, args...).Scan(&id); err != nil {
			t.Fatalf("seed %q: %v", strings.Fields(sql)[2], err)
		}
		return id
	}
	at := func(d time.Duration) time.Time { return recordAt.Add(d) }
	var s seeded
	exec(`insert into projects (key, name, default_assignee) values ('PRJ', 'Project One', 'sami') returning key`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank) values ('PRJ-1', 'PRJ', 1, 'Ship the reviewer', $1, 'a0') returning key`, samiActor)
	document := func(issue any, slug string, primary bool, role any) string {
		return exec(`insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, role, created_by)
			values ($1, 'PRJ', $2, $2, 'doc', $3, $4, $5) returning id`, issue, slug, primary, role, samiActor)
	}
	version := func(id string, number int, markdown string, written time.Time) {
		exec(`insert into artifact_versions (artifact_id, number, markdown, created_at) values ($1, $2, $3, $4) returning id`, id, number, markdown, written)
	}
	s.spec = document("PRJ-1", "spec", true, nil)
	version(s.spec, 1, "# Spec\n\nThe first version.\n", at(-48*time.Hour))
	version(s.spec, 2, "# Spec\n\nA version written after the text.\n", at(time.Hour))
	s.decisions = document("PRJ-1", "decisions-md", false, "decisions")
	version(s.decisions, 1, "# Decisions\n\n1. We keep one store.\n", at(-24*time.Hour))
	s.notes = document("PRJ-1", "notes", false, nil)
	version(s.notes, 1, "# Notes\n\nThe east region is the quiet one.\n\n:::ask{#blk urgency=\"med\" multiple=\"false\"}\nWhich store?\n\n"+
		"- A: one store\n- B: see [the memo](https://memo.test)\n:::\n", at(-24*time.Hour))
	s.handbook = document(nil, "handbook", false, nil)
	version(s.handbook, 1, "# Handbook\n\nHow we work.\n", at(-24*time.Hour))

	// An ask's row holds its options with no id, as every write of one stores them
	// (asks/routes): an option's id is its part's, which a read attaches.
	s.ask = exec(`insert into asks (issue_key, author, question, options, created_at) values ('PRJ-1', $1, 'Which store do we keep?',
		'[{"label":"One"},{"label":"Two","description":"Keep both"}]', $2) returning id`, writerActor, at(-3*time.Hour))
	s.blockAsk = exec(`insert into asks (issue_key, author, question, options, block_id, block_artifact_id, created_at) values ('PRJ-1', $1, 'Which store?',
		'[{"label":"A","description":"one store"},{"label":"B","description":"see the memo"}]', 'blk', $2, $3) returning id`, writerActor, s.notes, at(-24*time.Hour))
	comment := func(author string, body string, askID, replyTo, anchor any, written time.Time) string {
		return exec(`insert into comments (issue_key, author, body, ask_id, reply_to, anchor, created_at) values ('PRJ-1', $1, $2, $3, $4, $5, $6) returning id`,
			author, body, askID, replyTo, anchor, written)
	}
	comment(samiActor, "What is a store?", s.ask, nil, nil, at(-2*time.Hour))
	comment(writerActor, "The store is the database.", s.ask, nil, nil, at(-time.Hour))
	comment(samiActor, "A reply written after the text.", s.ask, nil, nil, at(time.Hour))
	comment(writerActor, "I moved the store.", nil, nil, nil, at(-5*time.Hour))
	comment(otherActor, "Another agent's comment.", nil, nil, nil, at(-4*time.Hour))
	root := comment(samiActor, "Why this region?", nil, nil, `{"artifact_id":"`+s.notes+`","quote":"the quiet one"}`, at(-6*time.Hour))
	comment(writerActor, "It has the least load.", nil, root, nil, at(-5*time.Hour-30*time.Minute))
	message := func(author, body string, issue, session, replyTo any, written time.Time) string {
		return exec(`insert into comments (issue_key, direct_session_id, author, body, reply_to, answers, created_at, moved)
			values ($1, $2, $3, $4, $5, $5, $6, true) returning id`,
			issue, session, author, body, replyTo, written)
	}
	message(writerActor, "Status: the tests pass.", "PRJ-1", nil, nil, at(-4*time.Hour-30*time.Minute))
	message(writerActor, "A message written after the text.", "PRJ-1", nil, nil, at(2*time.Hour))
	first := message(samiActor, "Can you explain the store?", nil, "s-writer", nil, at(-2*time.Hour))
	message(writerActor, "The store is the database.", nil, "s-writer", first, at(-time.Hour))

	for i, use := range []store.DefineUse{
		{Person: "sami", Words: []string{"Store"}, At: at(-48 * time.Hour)},
		{Person: "sami", Words: []string{"store"}, At: at(-24 * time.Hour)},
		{Person: "sami", Words: []string{"tombstone"}, At: at(time.Hour)},
		{Person: "ada", Words: []string{"shard"}, At: at(-24 * time.Hour)},
	} {
		use.DefinitionID = "d" + string(rune('0'+i))
		if err := database.RecordDefineUse(ctx, database.Pool, use); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

// entriesOf is each entry as "kind, author: text", in order.
func entriesOf(entries []Entry) []string {
	var out []string
	for _, entry := range entries {
		out = append(out, string(entry.Kind)+", "+entry.Author+": "+entry.Text)
	}
	return out
}

// The record of a held reply on an ask, at its time: the ask with its replies before it, the
// issue's primary document at the version current then, its title and decisions document, the
// writer's posts on the issue, each once as a comment, the message the base wrote among them, and
// the reader's words recorded before it.
func TestBuildRecordReadsTheRecordBeforeTheText(t *testing.T) {
	database := storetest.Open(t)
	s := seedRecords(t, database)
	held := Text{Kind: KindComment, Body: "The store keeps one copy."}
	record, err := BuildRecord(t.Context(), database, newestTexts{database}, Subject{
		Text: held, IssueKey: "PRJ-1", AskID: s.ask, Writer: "s-writer", Reader: "Sami", At: recordAt,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(record.Text, held) || record.Reader != "Sami" || record.IssueKey != "PRJ-1" || record.IssueTitle != "Ship the reviewer" || record.Project != "" {
		t.Errorf("record = %+v", record)
	}
	if want := []string{
		"comment, person sami: What is a store?",
		"comment, the writer agent: The store is the database.",
	}; !reflect.DeepEqual(entriesOf(record.Thread), want) {
		t.Errorf("thread = %q, want %q", entriesOf(record.Thread), want)
	}
	if want := (&Document{Name: "spec", Markdown: "# Spec\n\nThe first version.\n"}); !reflect.DeepEqual(record.Document, want) {
		t.Errorf("document = %+v, want the primary document's version current at the text's time", record.Document)
	}
	if record.Decisions != "# Decisions\n\n1. We keep one store.\n" {
		t.Errorf("decisions = %q", record.Decisions)
	}
	if want := []string{
		"comment, the writer agent: It has the least load.",
		"comment, the writer agent: I moved the store.",
		"comment, the writer agent: Status: the tests pass.",
		"comment, the writer agent: The store is the database.",
	}; !reflect.DeepEqual(entriesOf(record.WriterTexts), want) {
		t.Errorf("writer's texts = %q, want %q", entriesOf(record.WriterTexts), want)
	}
	// Only the words recorded before the text, never one recorded after it.
	if want := []string{"store"}; !reflect.DeepEqual(record.ReaderWords, want) {
		t.Errorf("reader words = %q, want %q", record.ReaderWords, want)
	}
	// A record read at no time reads the word recorded later too.
	later, err := BuildRecord(t.Context(), database, newestTexts{database}, Subject{Text: held, IssueKey: "PRJ-1", Reader: "sami"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"tombstone", "store"}; !reflect.DeepEqual(later.ReaderWords, want) {
		t.Errorf("reader words read at no time = %q, want %q", later.ReaderWords, want)
	}
}

func TestTheReaderWordsOfAPrivateProjectReachItsOwnTextsAlone(t *testing.T) {
	database := storetest.Open(t)
	s := seedRecords(t, database)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into projects (key, name, default_assignee) values ('HID', 'Hidden One', 'sami'), ('OPN', 'Open One', 'sami')`)
	exec(`insert into issues (key, project_key, number, title, created_by, rank) values ('HID-1', 'HID', 1, 'Move the vault', $1, 'a0')`, samiActor)
	var manual string
	if err := database.Pool.QueryRow(t.Context(), `insert into artifacts (project_key, slug, name, kind, created_by)
		values ('HID', 'manual', 'manual', 'doc', $1) returning id`, samiActor).Scan(&manual); err != nil {
		t.Fatal(err)
	}
	exec(`insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, '# Manual')`, manual)
	for i, use := range []store.DefineUse{
		{Project: "HID", Words: []string{"vault", "lease"}},
		{Project: "OPN", Words: []string{"lease"}},
		{Project: "PRJ", Words: []string{"shard"}},
	} {
		use.DefinitionID, use.Person, use.At = "of-a-project-"+string(rune('0'+i)), "sami", recordAt.Add(-time.Duration(i+1)*time.Hour)
		if err := database.RecordDefineUse(t.Context(), database.Pool, use); err != nil {
			t.Fatal(err)
		}
	}
	for _, state := range []struct {
		private        []string
		none, prj, hid []string
	}{
		{nil, []string{"lease", "shard", "store", "vault"}, []string{"lease", "shard", "store", "vault"}, []string{"lease", "shard", "store", "vault"}},
		{[]string{"HID"}, []string{"lease", "shard"}, []string{"lease", "shard"}, []string{"lease", "shard", "vault"}},
		{[]string{"HID", "PRJ"}, []string{"lease"}, []string{"lease", "shard"}, []string{"lease", "vault"}},
	} {
		exec(`update projects set visibility = 'private' where key = any($1)`, state.private)
		for text, row := range map[string]struct {
			subject Subject
			want    []string
		}{
			"a message of no project": {Subject{}, state.none},
			"an issue of PRJ":         {Subject{IssueKey: "PRJ-1"}, state.prj},
			"a document of PRJ":       {Subject{DocumentID: s.handbook}, state.prj},
			"an issue of HID":         {Subject{IssueKey: "HID-1"}, state.hid},
			"a document of HID":       {Subject{DocumentID: manual}, state.hid},
		} {
			row.subject.Text, row.subject.Reader, row.subject.At = Text{Kind: KindMessage, Body: "It keeps rows."}, "sami", recordAt
			record, err := BuildRecord(t.Context(), database, newestTexts{database}, row.subject)
			if err != nil {
				t.Fatalf("%s: %v", text, err)
			}
			if got := slices.Sorted(slices.Values(record.ReaderWords)); !slices.Equal(got, row.want) {
				t.Errorf("while %q are private, the reader's words for %s = %q, want %q", state.private, text, got, row.want)
			}
		}
	}
}

// A person's Rewrite of a stored ask reads the ask's own wording and leaves the ask out of its
// thread, and a rewrite of it that keeps its labels, their number and order and its choice keeps
// what a rewrite keeps; a decision block's record holds its document, by which a rewrite of an
// option line the document holds more of is not applied.
func TestAskSubjectReadsAStoredAsk(t *testing.T) {
	database := storetest.Open(t)
	s := seedRecords(t, database)
	subject, err := AskSubject(t.Context(), database, s.ask)
	if err != nil {
		t.Fatal(err)
	}
	want := Subject{
		Text: Text{Kind: KindAsk, Body: "Which store do we keep?", Options: []model.AskOption{{Label: "One"}, {Label: "Two", Description: "Keep both"}}},
		ID:   s.ask, AskID: s.ask, IssueKey: "PRJ-1", Writer: "s-writer",
	}
	if !reflect.DeepEqual(subject, want) {
		t.Errorf("subject = %+v, want %+v", subject, want)
	}
	record, err := BuildRecord(t.Context(), database, newestTexts{database}, subject)
	if err != nil {
		t.Fatal(err)
	}
	if got := entriesOf(record.Thread); len(got) != 3 || strings.HasPrefix(got[0], "ask") {
		t.Errorf("a stored ask's thread = %q, want its three replies and not the ask", got)
	}
	kept := record.Text
	kept.Body = "Which store do we keep: one, or both?"
	kept.Options = []model.AskOption{{Label: "One", Description: "Keep one store"}, {Label: "Two", Description: "Keep both stores"}}
	if got := Preserve(record, "", kept); got != nil {
		t.Errorf("a rewrite of the stored ask that keeps its labels and their order: %v", got)
	}

	subject, err = AskSubject(t.Context(), database, s.blockAsk)
	if err != nil {
		t.Fatal(err)
	}
	if subject.Text.Kind != KindDecisionBlock || subject.DocumentID != s.notes || subject.BlockID != "blk" {
		t.Fatalf("a decision block's subject = %+v", subject)
	}
	record, err = BuildRecord(t.Context(), database, newestTexts{database}, subject)
	if err != nil {
		t.Fatal(err)
	}
	if record.Document == nil || record.Document.Name != "notes" || !record.Document.Holds || record.Document.BlockID != "blk" {
		t.Fatalf("a decision block's document = %+v", record.Document)
	}
	if record.IssueKey != "PRJ-1" || record.Decisions == "" {
		t.Errorf("a decision block's issue = %q, decisions %q", record.IssueKey, record.Decisions)
	}
	rewrite := record.Text
	rewrite.Options = []model.AskOption{{Label: "A", Description: "one store"}, {Label: "B", Description: "wait for the memo"}}
	if got := Preserve(record, "", rewrite); got == nil || got.Rule != KeepOptionLines {
		t.Errorf("Preserve = %+v, want the option line the document holds more of", got)
	}
}

// A text about a place of a document reads the document with the quoted place, and its issue; a
// project document's record names its project.
func TestBuildRecordReadsTheSubjectsDocument(t *testing.T) {
	database := storetest.Open(t)
	s := seedRecords(t, database)

	record, err := BuildRecord(t.Context(), database, newestTexts{database}, Subject{Text: Text{Kind: KindComment, Body: "Thanks."}, DocumentID: s.notes, Quote: "the quiet one", Writer: "s-writer", At: recordAt})
	if err != nil {
		t.Fatal(err)
	}
	if record.Document == nil || record.Document.Name != "notes" || !record.Document.Holds || record.Document.Quote != "the quiet one" || record.IssueKey != "PRJ-1" {
		t.Errorf("the document = %+v on issue %q, want the notes and the quoted place", record.Document, record.IssueKey)
	}
	if !strings.Contains(record.message(extra{}), "The east region is the quiet one.") {
		t.Error("the input does not show the quoted place")
	}

	record, err = BuildRecord(t.Context(), database, newestTexts{database}, Subject{Text: Text{Kind: KindMessage, Body: "It keeps rows."}, Writer: "s-writer", At: recordAt})
	if err != nil {
		t.Fatal(err)
	}
	if record.IssueKey != "" || record.Document != nil || len(record.WriterTexts) != 0 {
		t.Errorf("a direct conversation's record = %+v, want no issue", record)
	}

	record, err = BuildRecord(t.Context(), database, newestTexts{database}, Subject{Text: Text{Kind: KindDocument, Body: "# Handbook\n\nHow we work.\n"}, ID: s.handbook, DocumentID: s.handbook, Writer: "s-writer"})
	if err != nil {
		t.Fatal(err)
	}
	if record.Project != "Project One" || record.IssueKey != "" || record.Document == nil || record.Document.Name != "handbook" {
		t.Errorf("a project document's record = %+v, want its project's name", record)
	}
}

func TestBuildRecordReadsTheTextAsItStandsNow(t *testing.T) {
	database := storetest.Open(t)
	s := seedRecords(t, database)
	typed := map[string]versions.Stored{
		s.spec:      {Text: "# Spec\n\nTyped into the spec.\n"},
		s.decisions: {Text: "# Decisions\n\nTyped into the decisions.\n"},
		s.notes: {Text: "# Notes\n\nTyped into the notes.\n\n:::ask{#blk urgency=\"med\" multiple=\"true\"}\n" +
			"Which store, by [the audit](https://audit.test)?\n\n- A: a typed line\n- C: a typed option\n:::\n"},
		s.handbook: {Text: "# Handbook\n\nTyped into the handbook.\n"},
	}
	subjectOf := func(id string) Subject {
		t.Helper()
		subject, err := AskSubject(t.Context(), database, id)
		if err != nil {
			t.Fatal(err)
		}
		return subject
	}
	read := func(subject Subject, wantCalls ...[]string) Record {
		t.Helper()
		now := &typedTexts{texts: typed}
		record, err := BuildRecord(t.Context(), database, now, subject)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(now.calls, wantCalls) {
			t.Errorf("the record asked for the text now of %v, want %v", now.calls, wantCalls)
		}
		return record
	}

	ask := read(subjectOf(s.ask), []string{s.spec, s.decisions})
	if ask.Document == nil || ask.Document.Markdown != typed[s.spec].Text || ask.Decisions != typed[s.decisions].Text {
		t.Errorf("an ask's record holds the spec %+v and the decisions %q, want the typed words of both", ask.Document, ask.Decisions)
	}
	if !reflect.DeepEqual(ask.Asked, ask.Text) || ask.Text.Body != "Which store do we keep?" {
		t.Errorf("an ask's record asks %+v and %+v, want the wording of its row twice", ask.Text, ask.Asked)
	}

	block := subjectOf(s.blockAsk)
	record := read(block, []string{s.notes, s.decisions})
	options := []model.AskOption{{Label: "A", Description: "a typed line"}, {Label: "C", Description: "a typed option"}}
	if want := (Text{Kind: KindDecisionBlock, Body: "Which store, by [the audit](https://audit.test)?", Options: options, Multiple: true}); !reflect.DeepEqual(record.Text, want) {
		t.Errorf("the block's record asks %+v, want %+v", record.Text, want)
	}
	if want := (Text{Kind: KindDecisionBlock, Body: "Which store, by the audit?", Options: options, Multiple: true}); !reflect.DeepEqual(record.Asked, want) {
		t.Errorf("the block's record holds the row's form %+v, want %+v", record.Asked, want)
	}
	if record.Document == nil || record.Document.Markdown != typed[s.notes].Text {
		t.Errorf("the block's record holds the document %+v, want its typed words", record.Document)
	}

	block.At = recordAt
	record = read(block)
	if record.Text.Body != "Which store?" || record.Text.Multiple || len(record.Text.Options) != 2 || record.Text.Options[0].Description != "one store" ||
		!strings.Contains(record.Document.Markdown, "The east region is the quiet one.") || record.Decisions != "# Decisions\n\n1. We keep one store.\n" {
		t.Errorf("the block's record at a time = %+v with the document %+v, want the words of the versions", record.Text, record.Document)
	}

	document := read(Subject{Text: Text{Kind: KindDocument, Body: "# Handbook\n\nHow we work.\n"}, ID: s.handbook, DocumentID: s.handbook})
	if document.Document == nil || document.Document.Markdown != "# Handbook\n\nHow we work.\n" {
		t.Errorf("a document's record holds %+v, want the words of its version", document.Document)
	}
}

func TestBuildRecordReadsTheDocumentOfEachSpellingOfItsID(t *testing.T) {
	database := storetest.Open(t)
	s := seedRecords(t, database)
	for _, spelling := range []string{strings.ToUpper(s.notes), "{" + s.notes + "}"} {
		subject := Subject{Text: Text{Kind: KindAsk, Body: "Which store?"}, DocumentID: spelling, Quote: "the quiet one"}
		now := &typedTexts{texts: map[string]versions.Stored{
			s.notes:     {Text: "# Notes\n\nTyped: the quiet one.\n"},
			s.decisions: {Text: "# Decisions\n\nTyped.\n"},
		}}
		record, err := BuildRecord(t.Context(), database, now, subject)
		if err != nil {
			t.Fatal(err)
		}
		if want := [][]string{{s.notes, s.decisions}}; !reflect.DeepEqual(now.calls, want) {
			t.Errorf("a record of document %s asked for the text now of %v, want %v", spelling, now.calls, want)
		}
		if record.Document == nil || record.Document.Markdown != "# Notes\n\nTyped: the quiet one.\n" {
			t.Errorf("a record of document %s holds %+v, want the document's words", spelling, record.Document)
		}

		subject.At = recordAt
		if record, err = BuildRecord(t.Context(), database, now, subject); err != nil {
			t.Fatal(err)
		}
		if record.Document == nil || !strings.Contains(record.Document.Markdown, "The east region is the quiet one.") {
			t.Errorf("a record of document %s at a time holds %+v, want the words of its version", spelling, record.Document)
		}
	}
}

func TestBuildRecordRefusesADocumentWithNoTextNow(t *testing.T) {
	database := storetest.Open(t)
	s := seedRecords(t, database)
	var file string
	if err := database.Pool.QueryRow(t.Context(), `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('PRJ-1', 'PRJ', 'chart', 'chart.csv', 'file', $1) returning id::text`, samiActor).Scan(&file); err != nil {
		t.Fatal(err)
	}
	subjectOf := func(document string, at time.Time) Subject {
		return Subject{Text: Text{Kind: KindAsk, Body: "Which store?"}, DocumentID: document, At: at}
	}
	for _, row := range []struct {
		name    string
		missing string
		subject Subject
	}{
		{"the document that the text is about", s.notes, subjectOf(s.notes, time.Time{})},
		{"the decisions of the issue", s.decisions, subjectOf(s.notes, time.Time{})},
		{"the spec of the issue", s.spec, Subject{Text: Text{Kind: KindAsk, Body: "Which store?"}, IssueKey: "PRJ-1"}},
	} {
		texts := map[string]versions.Stored{s.notes: {Text: "# Notes\n"}, s.decisions: {Text: "# Decisions\n"}, s.spec: {Text: "# Spec\n"}}
		delete(texts, row.missing)
		if record, err := BuildRecord(t.Context(), database, &typedTexts{texts: texts}, row.subject); err == nil || !strings.Contains(err.Error(), row.missing) {
			t.Errorf("%s has no text: record of %+v and %v, want an error that names it", row.name, record.Document, err)
		}
	}
	for _, row := range []struct {
		name    string
		subject Subject
	}{
		{"a file", subjectOf(file, time.Time{})},
		{"a document that had no version yet at the time", subjectOf(s.notes, recordAt.Add(-30*24*time.Hour))},
	} {
		record, err := BuildRecord(t.Context(), database, newestTexts{database}, row.subject)
		if err != nil {
			t.Errorf("the record of %s: %v", row.name, err)
		} else if record.Document == nil || record.Document.Markdown != "" {
			t.Errorf("the record of %s holds %+v, want its name and no text", row.name, record.Document)
		}
	}
}

func TestAuthor(t *testing.T) {
	for _, test := range []struct {
		actor model.Actor
		want  string
	}{
		{model.Actor{Kind: "session", ID: "s-writer"}, "the writer agent"},
		{model.Actor{Kind: "user", ID: "sami", Act: &model.ActorAct{Session: "s-writer"}}, "the writer agent"},
		{model.Actor{Kind: "user", ID: "sami"}, "person sami"},
		{model.Actor{Kind: "user", ID: "sami", Act: &model.ActorAct{Session: "s-other"}}, "another agent"},
		{model.Actor{Kind: "session", ID: "s-other"}, "another agent"},
		{model.Actor{Kind: "system", ID: "dispatch"}, "Dispatch"},
	} {
		if got := Author(test.actor, "s-writer"); got != test.want {
			t.Errorf("Author(%+v) = %q, want %q", test.actor, got, test.want)
		}
	}
}

// A decision block's record holds its question as the document holds it, picture and link with
// it, which the ask's row leaves out; every other kind's text, a block the version does not
// hold yet, and a version the parser cannot read keep the text they were given.
func TestBlockQuestionReadsTheDecisionBlocksMarkdown(t *testing.T) {
	const (
		markdown = "# Rollout\n\n:::ask{#flip urgency=\"med\" multiple=\"false\" state=\"open\"}\n" +
			"Run the audit first? See [the run](https://ci.test/runs/7) ![Flip rate](https://ci.test/flip.png)\n\n" +
			"- Ship: Release it\n- Hold: Wait\n:::\n"
		unreadable = "<div>\nblock HTML\n</div>\n"
	)
	for name, test := range map[string]struct {
		kind     Kind
		markdown string
		blockID  string
		want     string
	}{
		"decision block": {KindDecisionBlock, markdown, "flip", "Run the audit first? See [the run](https://ci.test/runs/7) ![Flip rate](https://ci.test/flip.png)"},
		"ask":            {KindAsk, markdown, "flip", "the row's question"},
		"block not held": {KindDecisionBlock, markdown, "elsewhere", "the row's question"},
		"unparseable":    {KindDecisionBlock, unreadable, "flip", "the row's question"},
	} {
		text := Text{Kind: test.kind, Body: "the row's question"}
		record := Record{Text: text, Asked: text, Document: &Document{Markdown: test.markdown, BlockID: test.blockID}}
		record.askAsTheBlockStands()
		if record.Text.Body != test.want {
			t.Errorf("%s: the record's question is %q, want %q", name, record.Text.Body, test.want)
		}
	}
}
